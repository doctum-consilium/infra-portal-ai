// Package portal est le cœur du portail : il reçoit une demande, la valide,
// la planifie, l'analyse, attend une approbation humaine, puis la livre.
package portal

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/doctum-consilium/infra-portal-ai/internal/assemble"
	"github.com/doctum-consilium/infra-portal-ai/internal/audit"
	"github.com/doctum-consilium/infra-portal-ai/internal/catalog"
	"github.com/doctum-consilium/infra-portal-ai/internal/confirm"
	"github.com/doctum-consilium/infra-portal-ai/internal/gitops"
	"github.com/doctum-consilium/infra-portal-ai/internal/llm"
	"github.com/doctum-consilium/infra-portal-ai/internal/model"
	"github.com/doctum-consilium/infra-portal-ai/internal/pipeline"
	"github.com/doctum-consilium/infra-portal-ai/internal/runner"
	"github.com/doctum-consilium/infra-portal-ai/internal/store"
)

// Error est une erreur destinée à l'utilisateur, avec son code HTTP.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

func fail(status int, format string, args ...any) *Error {
	return &Error{Status: status, Message: fmt.Sprintf(format, args...)}
}

// Options rassemble ce dont le service a besoin.
type Options struct {
	Catalog *catalog.Catalog
	Store   store.Store
	Audit   *audit.Log
	Tokens  *confirm.Store
	// Runner : la seule porte vers les commandes externes.
	Runner runner.Runner
	LLM    llm.Interpreter

	DataDir   string
	PolicyDir string
	// PluginCacheDir : cache des providers Terraform. Vide : <DataDir>/plugin-cache.
	PluginCacheDir string
	// ClusterAccessFile : accès au cluster donné à Terraform. Vide : les
	// modules qui demandent un cluster sont indisponibles.
	ClusterAccessFile string
	// Repo : dépôt GitOps. nil : la voie GitOps est indisponible.
	Repo *gitops.Repo
	// Argo : synchronisation ArgoCD. nil ou sans serveur : commit seulement.
	Argo *gitops.Argo

	// TerraformCLIConfig : fichier de configuration CLI de Terraform. Dans
	// l'image, il n'autorise que le miroir local des fournisseurs. Vide :
	// Terraform télécharge depuis le registre (développement).
	TerraformCLIConfig string

	// MaxQueue : demandes qui peuvent attendre derrière la chaîne en cours.
	MaxQueue int
	// MaxRequests : demandes gardées dans l'historique.
	MaxRequests int
	// WorkdirTTL : âge au-delà duquel un dossier de travail est supprimé.
	WorkdirTTL time.Duration
	// BaseContext : annulé à l'arrêt forcé du portail. Il interrompt une
	// livraison en cours. nil : jamais annulé.
	BaseContext context.Context

	DryRun       bool
	AllowDestroy bool
	Now          func() time.Time
	Registry     prometheus.Registerer
}

// Service orchestre une demande de bout en bout.
type Service struct {
	opt  Options
	tf   *pipeline.Terraform
	scan *pipeline.Scanner
	// gate : une seule chaîne à la fois, file d'attente bornée.
	gate *gate
	// closed : l'arrêt est demandé, plus aucune chaîne ne démarre.
	closed atomic.Bool

	requests   *prometheus.CounterVec
	findings   *prometheus.CounterVec
	decisions  *prometheus.CounterVec
	rejections *prometheus.CounterVec
	purged     *prometheus.CounterVec
	chains     *prometheus.HistogramVec
}

// New construit le service.
func New(opt Options) *Service {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.PluginCacheDir == "" {
		opt.PluginCacheDir = filepath.Join(opt.DataDir, "plugin-cache")
	}
	if opt.MaxQueue <= 0 {
		opt.MaxQueue = DefaultMaxQueue
	}
	if opt.MaxRequests <= 0 {
		opt.MaxRequests = DefaultMaxRequests
	}
	if opt.WorkdirTTL <= 0 {
		opt.WorkdirTTL = DefaultWorkdirTTL
	}
	if opt.BaseContext == nil {
		opt.BaseContext = context.Background()
	}
	s := &Service{
		opt:  opt,
		gate: newGate(opt.MaxQueue),
		tf: &pipeline.Terraform{
			Runner: opt.Runner, PluginCacheDir: opt.PluginCacheDir,
			ClusterAccessFile: opt.ClusterAccessFile, CLIConfigFile: opt.TerraformCLIConfig,
		},
		scan: &pipeline.Scanner{Runner: opt.Runner, PolicyDir: opt.PolicyDir, AllowDestroy: opt.AllowDestroy},
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "infra_portal_requests_total", Help: "Demandes reçues, par module et état après planification.",
		}, []string{"module", "status"}),
		findings: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "infra_portal_findings_total", Help: "Constats d'analyse, par source et sévérité.",
		}, []string{"source", "severity"}),
		decisions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "infra_portal_decisions_total", Help: "Approbations et rejets, par issue.",
		}, []string{"action", "outcome"}),
		rejections: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "infra_portal_rejections_total", Help: "Requêtes refusées par une borne de ressources, par motif.",
		}, []string{"reason"}),
		purged: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "infra_portal_purged_total", Help: "Éléments supprimés du dossier de données par la purge, par genre.",
		}, []string{"kind"}),
		chains: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "infra_portal_chain_duration_seconds", Help: "Durée d'une chaîne (plan ou livraison), par issue.",
			Buckets: []float64{0.5, 1, 2, 5, 10, 20, 30, 60, 120, 300, 600},
		}, []string{"chain", "outcome"}),
	}
	if opt.Registry != nil {
		opt.Registry.MustRegister(s.requests, s.findings, s.decisions, s.rejections, s.purged, s.chains,
			prometheus.NewGaugeFunc(prometheus.GaugeOpts{
				Name: "infra_portal_queue_depth", Help: "Demandes qui attendent leur tour derrière la chaîne en cours.",
			}, func() float64 { return float64(s.gate.depth()) }),
			prometheus.NewGaugeFunc(prometheus.GaugeOpts{
				Name: "infra_portal_chain_running", Help: "1 si une chaîne tourne, 0 sinon.",
			}, func() float64 { return float64(s.gate.busy()) }),
			prometheus.NewGaugeFunc(prometheus.GaugeOpts{
				Name: "infra_portal_queue_capacity", Help: "Taille maximale de la file d'attente (MAX_QUEUE).",
			}, func() float64 { return float64(opt.MaxQueue) }),
		)
	}
	return s
}

// ModuleInfo est un module du catalogue et sa disponibilité sur ce portail.
type ModuleInfo struct {
	*catalog.Module
	Available bool `json:"available"`
	// Reason : pourquoi le module est indisponible ici.
	Reason string `json:"reason,omitempty"`
}

// Catalog rend les modules et dit lesquels sont utilisables ici.
func (s *Service) Catalog() []ModuleInfo {
	var out []ModuleInfo
	for _, m := range s.opt.Catalog.List() {
		reason := s.unavailable(m)
		out = append(out, ModuleInfo{Module: m, Available: reason == "", Reason: reason})
	}
	return out
}

func (s *Service) unavailable(m *catalog.Module) string {
	switch {
	case m.Kind == catalog.KindManifests && s.opt.Repo == nil:
		return "Ce module livre par GitOps : aucun dépôt n'est configuré sur ce portail (GITOPS_REPO_URL)."
	case m.RequiresCluster && s.opt.ClusterAccessFile == "":
		return "Ce module a besoin d'un cluster : aucun accès n'est configuré sur ce portail (TF_KUBECONFIG)."
	}
	return ""
}

// Submission est une demande entrante.
type Submission struct {
	Module string         `json:"module"`
	Params map[string]any `json:"params"`
	Source string         `json:"source"`
	Prompt string         `json:"prompt"`
}

// Planned est une demande planifiée. Token n'est rempli que si elle attend
// une approbation ; il n'est rendu qu'une fois et n'est jamais stocké.
type Planned struct {
	Request *model.Request `json:"request"`
	Token   string         `json:"token,omitempty"`
}

// Submit valide, assemble, planifie et analyse une demande. Rien n'est
// livré : au mieux, la demande attend une approbation.
func (s *Service) Submit(ctx context.Context, actor string, sub Submission) (*Planned, error) {
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	defer s.gate.leave()

	req := s.newRequest(actor)
	req.Source = "formulaire"
	if sub.Source == "texte_libre" {
		req.Source = "texte_libre"
		req.Prompt = truncate(sub.Prompt, 2000)
	}
	req.Module = truncate(sub.Module, 60)
	req.Params = sub.Params

	m, ok := s.opt.Catalog.Get(sub.Module)
	if !ok {
		req.Params = nil
		return s.refuse(req, actor, "module inconnu : seuls les modules du catalogue peuvent être demandés")
	}
	params, errs := m.Validate(sub.Params)
	if errs != nil {
		req.Params = nil
		return s.refuse(req, actor, errs...)
	}
	if reason := s.unavailable(m); reason != "" {
		return s.refuse(req, actor, reason)
	}
	req.Params = params
	return s.plan(ctx, actor, req, m)
}

// plan lance la chaîne d'une demande déjà validée, puis fixe son état.
func (s *Service) plan(ctx context.Context, actor string, req *model.Request, m *catalog.Module) (*Planned, error) {
	started := time.Now()
	ctx = runner.WithRequestID(ctx, req.ID)
	req.ModuleVersion, req.Kind, req.StackKey = m.Version, string(m.Kind), m.StackKey(req.Params)

	var ok bool
	switch {
	case m.Kind == catalog.KindTerraform:
		ok = s.planTerraform(ctx, req, m)
	case req.RollbackOf != "":
		ok = s.planRevert(ctx, req)
	default:
		ok = s.planManifests(ctx, req, m)
	}

	req.Blocking = pipeline.HasBlocking(req.Findings)
	req.Destructive = req.Summary.Destroy > 0
	for _, f := range req.Findings {
		s.findings.WithLabelValues(f.Source, f.Severity).Inc()
	}

	out := &Planned{Request: req}
	switch {
	case !ok:
		req.Status = model.StatusFailed
	case req.Blocking:
		req.Status = model.StatusBlocked
	case req.Summary == (model.PlanSummary{}):
		req.Status = model.StatusNoChange
	case s.opt.DryRun:
		req.Status = model.StatusDryRun
	default:
		token, expires, err := s.opt.Tokens.Issue(req.ID, req.Fingerprint)
		if err != nil {
			return nil, err
		}
		req.Status, req.TokenExpiresAt, out.Token = model.StatusAwaiting, &expires, token
	}
	if req.Findings == nil {
		req.Findings = []model.Finding{}
	}
	if err := s.opt.Store.Save(req); err != nil {
		return nil, err
	}
	s.requests.WithLabelValues(req.Module, string(req.Status)).Inc()
	s.chains.WithLabelValues("plan", string(req.Status)).Observe(time.Since(started).Seconds())
	s.opt.Audit.Record(actor, "demande.planifiee", req.ID, audit.OK, map[string]any{
		"module": req.Module, "params": req.Params, "status": req.Status, "source": req.Source,
		"fingerprint": req.Fingerprint, "summary": req.Summary, "blocking": req.Blocking,
		"findings": len(req.Findings), "rollback_of": req.RollbackOf,
	})
	s.sweep()
	return out, nil
}

func (s *Service) refuse(req *model.Request, actor string, reasons ...string) (*Planned, error) {
	req.Status, req.Errors, req.Findings = model.StatusRefused, reasons, []model.Finding{}
	if err := s.opt.Store.Save(req); err != nil {
		return nil, err
	}
	s.requests.WithLabelValues("refuse", string(req.Status)).Inc()
	s.opt.Audit.Record(actor, "demande.refusee", req.ID, audit.Refused, map[string]any{"module": req.Module, "errors": reasons})
	s.sweep()
	return &Planned{Request: req}, nil
}

// sweep lance la purge après chaque demande enregistrée : le dossier de
// données ne dépasse jamais ses bornes. Un échec est journalisé, pas rendu.
func (s *Service) sweep() {
	if err := s.housekeep(); err != nil {
		s.opt.Audit.Record("portail", "purge", "", audit.Error, map[string]any{"error": err.Error()})
	}
}

func (s *Service) workdir(id string) string {
	return filepath.Join(s.opt.DataDir, "requests", id)
}

// planTerraform : assemble la racine, puis fmt, init, validate, plan, tfsec
// et politiques OPA. Un analyseur en panne fait échouer la demande : sans
// analyse, pas d'approbation.
func (s *Service) planTerraform(ctx context.Context, req *model.Request, m *catalog.Module) bool {
	dir := s.workdir(req.ID)
	// Défense en profondeur : même validée en amont, une clé ne sort jamais du dossier de données.
	key := filepath.FromSlash(req.StackKey)
	if !filepath.IsLocal(key) || !filepath.IsLocal(m.Name) {
		return s.stepError(req, "préparation", fmt.Errorf("clé d'état refusée : %q", req.StackKey))
	}
	stack := filepath.Join(s.opt.DataDir, "stacks", m.Name, key)
	if err := os.MkdirAll(stack, 0o750); err != nil {
		return s.stepError(req, "préparation", err)
	}
	statePath, err := filepath.Rel(dir, filepath.Join(stack, "terraform.tfstate"))
	if err != nil {
		return s.stepError(req, "préparation", err)
	}
	if err := assemble.WriteTerraformWorkdir(dir, m, req.Params, statePath); err != nil {
		return s.stepError(req, "assemblage du code", err)
	}
	mainTF, err := os.ReadFile(filepath.Join(dir, "main.tf")) // #nosec G304 -- dossier de travail du portail
	if err != nil {
		return s.stepError(req, "assemblage du code", err)
	}
	req.Code = map[string]string{"main.tf": string(mainTF)}
	req.Steps = append(req.Steps, model.Step{Name: "assemblage du code", OK: true})

	plan := s.tf.Plan(ctx, dir)
	req.Steps = append(req.Steps, plan.Steps...)
	if !plan.OK {
		return false
	}
	req.Diff, req.Summary = plan.PlanText, plan.Summary

	step, findings := s.scan.Tfsec(ctx, dir)
	req.Steps = append(req.Steps, step)
	req.Findings = append(req.Findings, findings...)
	if !step.OK {
		return false
	}
	step, findings = s.scan.Conftest(ctx, dir, "terraform", "plan.json")
	req.Steps = append(req.Steps, step)
	req.Findings = append(req.Findings, findings...)
	if !step.OK {
		return false
	}
	if req.Fingerprint, err = assemble.FingerprintDir(dir); err != nil {
		return s.stepError(req, "empreinte", err)
	}
	return true
}

func gitopsPath(req *model.Request) string {
	return "apps/" + req.Module + "/" + req.StackKey
}

// planManifests : rend les gabarits, évalue les politiques, puis compare au
// dépôt GitOps. Rien n'est écrit dans le dépôt.
func (s *Service) planManifests(ctx context.Context, req *model.Request, m *catalog.Module) bool {
	files, err := assemble.RenderManifests(m, req.Params)
	if err != nil {
		return s.stepError(req, "rendu des manifestes", err)
	}
	req.Code = files
	dir := s.workdir(req.ID)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return s.stepError(req, "rendu des manifestes", err)
	}
	names := make([]string, 0, len(files))
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			return s.stepError(req, "rendu des manifestes", err)
		}
		names = append(names, name)
	}
	req.Steps = append(req.Steps, model.Step{Name: "rendu des manifestes", OK: true})

	step, findings := s.scan.Conftest(ctx, dir, "kubernetes", names...)
	req.Steps = append(req.Steps, step)
	req.Findings = append(req.Findings, findings...)
	if !step.OK {
		return false
	}

	head, err := s.opt.Repo.Refresh(ctx)
	if err != nil {
		return s.stepError(req, "lecture du dépôt GitOps", err)
	}
	diff, summary, err := s.opt.Repo.Diff(gitopsPath(req), files)
	if err != nil {
		return s.stepError(req, "diff GitOps", err)
	}
	req.Steps = append(req.Steps, model.Step{Name: "diff avec le dépôt GitOps", OK: true})
	req.Diff, req.Summary, req.BaseCommit = diff, summary, head
	req.Fingerprint = manifestsFingerprint(req, head)
	return true
}

func manifestsFingerprint(req *model.Request, head string) string {
	return assemble.FingerprintFiles(req.Code, "chemin="+gitopsPath(req), "base="+head)
}

// planRevert prépare l'annulation d'un commit GitOps : il montre le diff
// inverse, sans rien écrire.
func (s *Service) planRevert(ctx context.Context, req *model.Request) bool {
	target, err := s.opt.Store.Get(req.RollbackOf)
	if err != nil {
		return s.stepError(req, "lecture de la demande à annuler", err)
	}
	head, err := s.opt.Repo.Refresh(ctx)
	if err != nil {
		return s.stepError(req, "lecture du dépôt GitOps", err)
	}
	diff, summary, err := s.opt.Repo.RevertPreview(ctx, target.Commit)
	if err != nil {
		return s.stepError(req, "préparation du git revert", err)
	}
	req.Steps = append(req.Steps, model.Step{Name: "préparation du git revert", OK: true})
	req.Diff, req.Summary, req.BaseCommit = diff, summary, head
	req.Fingerprint = revertFingerprint(target.Commit, head)
	return true
}

func revertFingerprint(commit, head string) string {
	return assemble.FingerprintFiles(nil, "revert="+commit, "base="+head)
}

func (s *Service) stepError(req *model.Request, name string, err error) bool {
	req.Steps = append(req.Steps, model.Step{Name: name, Output: err.Error()})
	return false
}

// Approve est le second temps : un humain rend le jeton reçu avec le plan.
// Le jeton est vérifié contre l'empreinte recalculée de ce qui va être livré.
func (s *Service) Approve(ctx context.Context, actor, id, token string) (*model.Request, error) {
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	defer s.gate.leave()
	started := time.Now()
	ctx, cancel := s.deliveryContext(runner.WithRequestID(ctx, id))
	defer cancel()

	req, err := s.get(id)
	if err != nil {
		return nil, err
	}
	deny := func(status int, reason string) (*model.Request, error) {
		s.decisions.WithLabelValues("approbation", audit.Refused).Inc()
		s.opt.Audit.Record(actor, "demande.approbation", id, audit.Refused, map[string]any{"reason": reason})
		return nil, fail(status, "%s", reason)
	}
	if s.opt.DryRun {
		s.opt.Audit.Record(actor, "demande.approbation", id, audit.DryRun, map[string]any{"reason": "mode dry-run"})
		return nil, fail(http.StatusConflict, "mode dry-run : le portail planifie et analyse, il ne livre rien")
	}
	if req.Status != model.StatusAwaiting {
		return deny(http.StatusConflict, "cette demande n'attend pas d'approbation (état : "+string(req.Status)+")")
	}
	if req.Blocking {
		return deny(http.StatusConflict, "un constat bloquant interdit l'approbation")
	}

	current, err := s.currentFingerprint(ctx, req)
	if err != nil {
		return deny(http.StatusConflict, "empreinte incalculable : "+err.Error())
	}
	if err := s.opt.Tokens.Consume(token, id, current); err != nil {
		return deny(http.StatusForbidden, err.Error())
	}

	req.Decision = &model.Decision{By: actor, At: s.opt.Now().UTC(), Action: "approuvee"}
	req.TokenExpiresAt = nil
	deliverErr := s.deliver(ctx, req)
	outcome := audit.OK
	if deliverErr != nil {
		req.Status, outcome = model.StatusApplyFailed, audit.Error
		req.Errors = append(req.Errors, deliverErr.Error())
	} else {
		req.Status = model.StatusApplied
	}
	if err := s.opt.Store.Save(req); err != nil {
		return nil, err
	}
	if deliverErr == nil && req.RollbackOf != "" {
		if target, err := s.opt.Store.Get(req.RollbackOf); err == nil {
			target.RolledBackBy = req.ID
			_ = s.opt.Store.Save(target)
		}
	}
	s.decisions.WithLabelValues("approbation", outcome).Inc()
	s.chains.WithLabelValues("livraison", outcome).Observe(time.Since(started).Seconds())
	s.opt.Audit.Record(actor, "demande.livree", id, outcome, map[string]any{
		"module": req.Module, "kind": req.Kind, "fingerprint": req.Fingerprint, "commit": req.Commit,
		"sync": req.Sync, "destructive": req.Destructive, "rollback_of": req.RollbackOf, "errors": req.Errors,
	})
	return req, nil
}

// currentFingerprint recalcule l'empreinte de ce qui serait livré maintenant.
func (s *Service) currentFingerprint(ctx context.Context, req *model.Request) (string, error) {
	if req.Kind == string(catalog.KindTerraform) {
		return assemble.FingerprintDir(s.workdir(req.ID))
	}
	head, err := s.opt.Repo.Refresh(ctx)
	if err != nil {
		return "", err
	}
	if req.RollbackOf != "" {
		target, err := s.opt.Store.Get(req.RollbackOf)
		if err != nil {
			return "", err
		}
		return revertFingerprint(target.Commit, head), nil
	}
	return manifestsFingerprint(req, head), nil
}

// deliver livre une demande approuvée : apply du plan enregistré, ou commit
// (ou revert) dans le dépôt GitOps puis synchronisation ArgoCD.
func (s *Service) deliver(ctx context.Context, req *model.Request) error {
	if req.Kind == string(catalog.KindTerraform) {
		out, err := s.tf.Apply(ctx, s.workdir(req.ID))
		req.ApplyOutput = out
		return err
	}
	var commit string
	var err error
	if req.RollbackOf != "" {
		target, gerr := s.opt.Store.Get(req.RollbackOf)
		if gerr != nil {
			return gerr
		}
		commit, err = s.opt.Repo.Revert(ctx, target.Commit)
	} else {
		message := fmt.Sprintf("feat(%s): livre %s (demande %s)\n\nDemandé par %s, approuvé par %s.",
			req.Module, req.StackKey, req.ID, req.Requester, req.Decision.By)
		commit, err = s.opt.Repo.Commit(ctx, gitopsPath(req), req.Code, message)
	}
	if err != nil {
		return err
	}
	req.Commit = commit
	if !s.opt.Argo.Enabled() {
		req.Sync = "ArgoCD non configuré : commit poussé, synchronisation laissée à ArgoCD"
		return nil
	}
	req.Sync, err = s.opt.Argo.Sync(ctx)
	if err != nil {
		req.Sync = "échec de la synchronisation"
	}
	return err
}

// Reject : un humain refuse la demande. Le jeton en attente est détruit.
func (s *Service) Reject(ctx context.Context, actor, id string) (*model.Request, error) {
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	defer s.gate.leave()
	req, err := s.get(id)
	if err != nil {
		return nil, err
	}
	if req.Status != model.StatusAwaiting {
		return nil, fail(http.StatusConflict, "cette demande n'attend pas de décision (état : %s)", req.Status)
	}
	s.opt.Tokens.Revoke(id)
	req.Status, req.TokenExpiresAt = model.StatusRejected, nil
	req.Decision = &model.Decision{By: actor, At: s.opt.Now().UTC(), Action: "rejetee"}
	if err := s.opt.Store.Save(req); err != nil {
		return nil, err
	}
	s.decisions.WithLabelValues("rejet", audit.OK).Inc()
	s.opt.Audit.Record(actor, "demande.rejetee", id, audit.OK, nil)
	return req, nil
}

// Rollback prépare le retour arrière d'une demande livrée. Il ne livre rien :
// il crée une nouvelle demande, planifiée, qui devra elle aussi être
// approuvée par jeton.
//
// Voie GitOps : `git revert` du commit. Voie Terraform : nouvelle application
// des paramètres de la version précédente.
func (s *Service) Rollback(ctx context.Context, actor, id string) (*Planned, error) {
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	defer s.gate.leave()
	deny := func(status int, reason string) (*Planned, error) {
		s.opt.Audit.Record(actor, "retour_arriere.refuse", id, audit.Refused, map[string]any{"reason": reason})
		return nil, fail(status, "%s", reason)
	}
	target, err := s.get(id)
	if err != nil {
		return nil, err
	}
	if target.Status != model.StatusApplied {
		return deny(http.StatusConflict, "seule une demande livrée peut être annulée")
	}
	if target.RolledBackBy != "" {
		return deny(http.StatusConflict, "cette demande a déjà été annulée par "+target.RolledBackBy)
	}
	m, ok := s.opt.Catalog.Get(target.Module)
	if !ok {
		return deny(http.StatusConflict, "le module de cette demande n'est plus au catalogue")
	}
	history, err := s.applied(target.Module, target.StackKey)
	if err != nil {
		return nil, err
	}
	if len(history) == 0 || history[len(history)-1].ID != target.ID {
		return deny(http.StatusConflict, "seule la dernière livraison d'un objet peut être annulée : annulez d'abord les suivantes")
	}

	req := s.newRequest(actor)
	req.Source, req.Module, req.RollbackOf = "retour_arriere", target.Module, target.ID
	req.Params = target.Params

	if m.Kind == catalog.KindTerraform {
		if len(history) < 2 {
			return deny(http.StatusConflict, "pas de version précédente : le portail ne détruit jamais une ressource Terraform. Voir docs/ROLLBACK.md pour le retrait manuel")
		}
		previous := history[len(history)-2]
		params, errs := m.Validate(previous.Params)
		if errs != nil {
			return deny(http.StatusConflict, "les paramètres de la version précédente ne respectent plus le schéma : "+strings.Join(errs, " ; "))
		}
		req.Params = params
	} else {
		if s.opt.Repo == nil || target.Commit == "" {
			return deny(http.StatusConflict, "aucun commit GitOps à annuler pour cette demande")
		}
		// Les paramètres relus du stockage reprennent leurs types sûrs.
		if params, errs := m.Validate(target.Params); errs == nil {
			req.Params = params
		}
	}
	if reason := s.unavailable(m); reason != "" {
		return deny(http.StatusConflict, reason)
	}
	return s.plan(ctx, actor, req, m)
}

// applied rend les demandes livrées d'un objet, de la plus ancienne à la plus récente.
func (s *Service) applied(module, stackKey string) ([]*model.Request, error) {
	all, err := s.opt.Store.List()
	if err != nil {
		return nil, err
	}
	var out []*model.Request
	for _, r := range all {
		if r.Module == module && r.StackKey == stackKey && r.Status == model.StatusApplied && r.Decision != nil {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Decision.At.Before(out[j].Decision.At) })
	return out, nil
}

// Interpretation est la proposition du modèle, confrontée au schéma.
type Interpretation struct {
	Module string         `json:"module"`
	Params map[string]any `json:"params"`
	Valid  bool           `json:"valid"`
	Errors []string       `json:"errors,omitempty"`
}

// Interpret traduit un texte libre en proposition. Elle ne crée aucune
// demande : l'humain relit la proposition dans le formulaire, puis l'envoie.
func (s *Service) Interpret(ctx context.Context, actor, text string) (*Interpretation, error) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 2000 {
		return nil, fail(http.StatusBadRequest, "texte vide ou trop long (2000 caractères au plus)")
	}
	proposal, err := s.opt.LLM.Interpret(ctx, text, s.opt.Catalog)
	if err != nil {
		s.opt.Audit.Record(actor, "texte_libre.interprete", "", audit.Refused, map[string]any{"prompt": text, "reason": err.Error()})
		return nil, fail(http.StatusUnprocessableEntity, "%s", err.Error())
	}
	m, ok := s.opt.Catalog.Get(proposal.Module)
	if !ok {
		s.opt.Audit.Record(actor, "texte_libre.interprete", "", audit.Refused, map[string]any{"prompt": text, "reason": "module hors catalogue"})
		return nil, fail(http.StatusUnprocessableEntity, "le modèle a proposé un module hors catalogue : proposition refusée")
	}
	out := &Interpretation{Module: m.Name, Params: proposal.Params}
	if _, errs := m.Validate(proposal.Params); errs != nil {
		out.Errors = errs
		out.Params = knownParams(m, proposal.Params)
	} else {
		out.Valid = true
	}
	s.opt.Audit.Record(actor, "texte_libre.interprete", "", audit.OK, map[string]any{"prompt": text, "module": m.Name, "valid": out.Valid})
	return out, nil
}

// knownParams ne garde que les paramètres déclarés, pour préremplir le formulaire.
func knownParams(m *catalog.Module, raw map[string]any) map[string]any {
	out := map[string]any{}
	for _, p := range m.Params {
		if v, ok := raw[p.Name]; ok {
			out[p.Name] = v
		}
	}
	return out
}

// Get rend une demande.
func (s *Service) Get(id string) (*model.Request, error) { return s.get(id) }

// List rend l'historique, du plus récent au plus ancien.
func (s *Service) List() ([]*model.Request, error) { return s.opt.Store.List() }

func (s *Service) get(id string) (*model.Request, error) {
	req, err := s.opt.Store.Get(id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fail(http.StatusNotFound, "demande introuvable")
	}
	return req, err
}

func (s *Service) newRequest(actor string) *model.Request {
	now := s.opt.Now().UTC()
	suffix := make([]byte, 3)
	_, _ = rand.Read(suffix)
	return &model.Request{
		ID:        now.Format("20060102-150405") + "-" + hex.EncodeToString(suffix),
		CreatedAt: now, Requester: actor,
	}
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
