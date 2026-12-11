package portal

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/doctum-consilium/infra-portal-ai/internal/catalog"
	"github.com/doctum-consilium/infra-portal-ai/internal/llm"
	"github.com/doctum-consilium/infra-portal-ai/internal/model"
)

var ctx = context.Background()

func wantStatus(t *testing.T, err error, status int) {
	t.Helper()
	var perr *Error
	if !errors.As(err, &perr) || perr.Status != status {
		t.Fatalf("attendu une erreur %d, obtenu %v", status, err)
	}
}

func TestSubmitPlansAnalysesAndWaitsForApproval(t *testing.T) {
	k := newKit(t)
	p := k.submit("service-record", recordParams)
	r := p.Request
	if r.Status != model.StatusAwaiting || p.Token == "" || r.Fingerprint == "" || r.TokenExpiresAt == nil {
		t.Fatalf("la demande devrait attendre une approbation : %+v", r)
	}
	if r.Summary.Add != 1 || r.Requester != "lea" || r.StackKey != "paiement/api" || r.ModuleVersion == "" {
		t.Fatalf("contenu inattendu : %+v", r)
	}
	if !strings.Contains(r.Code["main.tf"], `source         = "./modules/service-record"`) || !strings.Contains(r.Code["main.tf"], `tier           = "standard"`) {
		t.Fatalf("code assemblé inattendu :\n%s", r.Code["main.tf"])
	}
	want := []string{"terraform fmt", "terraform init", "terraform validate", "terraform plan", "terraform show -json", "terraform show -no-color", "tfsec", "conftest test"}
	got := k.commands()
	if len(got) != len(want) {
		t.Fatalf("commandes inattendues : %v", got)
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("commande %d : %q", i, got[i])
		}
	}
	stored, err := k.svc.Get(r.ID)
	if err != nil || stored.Status != model.StatusAwaiting {
		t.Fatalf("la demande doit être dans l'historique : %v", err)
	}
}

// Garde-fou 1 — liste blanche : un module hors catalogue est refusé sans rien exécuter.
func TestGuardrailUnknownModuleIsRefused(t *testing.T) {
	k := newKit(t)
	for _, module := range []string{"", "s3-bucket", "../team-namespace", "team-namespace; rm -rf /"} {
		p := k.submit(module, map[string]any{"team": "paiement"})
		if p.Request.Status != model.StatusRefused || p.Token != "" {
			t.Errorf("%q : attendu un refus, obtenu %s", module, p.Request.Status)
		}
	}
	if len(k.commands()) != 0 {
		t.Fatalf("aucune commande ne doit partir pour une demande refusée : %v", k.commands())
	}
}

// Garde-fou 1 — liste blanche : une injection dans un paramètre n'atteint jamais une commande ni un fichier.
func TestGuardrailInjectionNeverReachesACommand(t *testing.T) {
	k := newKit(t, withGitOps, withCluster)
	hostile := []string{`x"; rm -rf /`, `${file("/etc/passwd")}`, "x\nresource \"null_resource\" \"y\" {}", `x"`, "$(id)", "x\n---\nkind: ClusterRoleBinding"}
	for _, m := range k.svc.opt.Catalog.List() {
		for _, p := range m.Params {
			if p.Type != catalog.TypeString {
				continue
			}
			for _, value := range hostile {
				base := recordParams
				if m.Name == "web-app" {
					base = webParams
				}
				if m.Name == "team-namespace" {
					base = map[string]any{"team": "paiement"}
				}
				out := k.submit(m.Name, merge(base, map[string]any{p.Name: value}))
				if out.Request.Status != model.StatusRefused || out.Token != "" {
					t.Errorf("%s.%s = %q : attendu un refus, obtenu %s", m.Name, p.Name, value, out.Request.Status)
				}
			}
		}
	}
	if len(k.commands()) != 0 {
		t.Fatalf("aucune commande ne doit partir : %v", k.commands())
	}
	if entries, _ := os.ReadDir(filepath.Join(k.dataDir, "requests")); len(entries) != 0 {
		t.Fatal("aucun dossier de travail ne doit être créé pour une demande refusée")
	}
}

// Garde-fou 1 — liste blanche : un paramètre hors bornes est refusé sans rien exécuter.
func TestGuardrailOutOfBoundsParamIsRefused(t *testing.T) {
	k := newKit(t, withCluster)
	p := k.submit("team-namespace", map[string]any{"team": "paiement", "cpu_limit": float64(64)})
	if p.Request.Status != model.StatusRefused || !strings.Contains(strings.Join(p.Request.Errors, " "), "hors bornes") {
		t.Fatalf("attendu un refus hors bornes : %+v", p.Request)
	}
	if len(k.commands()) != 0 {
		t.Fatal("aucune commande ne doit partir")
	}
}

// Garde-fou 3 — confirmation : rien n'est appliqué avant l'approbation.
func TestGuardrailNothingIsAppliedBeforeApproval(t *testing.T) {
	k := newKit(t)
	p := k.submit("service-record", recordParams)
	if k.count("terraform apply") != 0 {
		t.Fatal("terraform apply lancé avant l'approbation")
	}
	k.approve(p)
	if k.count("terraform apply -input=false -no-color -lock-timeout=30s tfplan") != 1 {
		t.Fatalf("un seul apply du plan enregistré attendu : %v", k.commands())
	}
	stored, _ := k.svc.Get(p.Request.ID)
	if stored.Status != model.StatusApplied || stored.Decision == nil || stored.Decision.By != "marc" {
		t.Fatalf("décision non enregistrée : %+v", stored)
	}
}

// Garde-fou 3 — confirmation : sans jeton, avec un faux jeton ou avec un jeton déjà servi, pas d'apply.
func TestGuardrailTokenIsSingleUseAndRequired(t *testing.T) {
	k := newKit(t)
	p := k.submit("service-record", recordParams)
	for _, token := range []string{"", "faux-jeton"} {
		_, err := k.svc.Approve(ctx, "marc", p.Request.ID, token)
		wantStatus(t, err, http.StatusForbidden)
	}
	if k.count("terraform apply") != 0 {
		t.Fatal("apply lancé sans jeton valide")
	}
	k.approve(p)
	_, err := k.svc.Approve(ctx, "marc", p.Request.ID, p.Token)
	wantStatus(t, err, http.StatusConflict)
	if k.count("terraform apply") != 1 {
		t.Fatal("le jeton a servi deux fois")
	}
}

// Garde-fou 3 — confirmation : un jeton expiré n'approuve rien.
func TestGuardrailExpiredTokenIsRefused(t *testing.T) {
	k := newKit(t)
	p := k.submit("service-record", recordParams)
	k.clock = k.clock.Add(16 * time.Minute)
	_, err := k.svc.Approve(ctx, "marc", p.Request.ID, p.Token)
	wantStatus(t, err, http.StatusForbidden)
	if !strings.Contains(err.Error(), "expiré") || k.count("terraform apply") != 0 {
		t.Fatalf("attendu un refus pour expiration sans apply : %v", err)
	}
}

// Garde-fou 3 — confirmation : si le code ou le plan change après le plan, le jeton ne vaut plus.
func TestGuardrailTokenIsBoundToTheExactPlan(t *testing.T) {
	for _, file := range []string{"main.tf", "tfplan", "modules/service-record/main.tf", ".terraform.lock.hcl"} {
		t.Run(file, func(t *testing.T) {
			k := newKit(t)
			p := k.submit("service-record", recordParams)
			path := filepath.Join(k.dataDir, "requests", p.Request.ID, file)
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(original, []byte("\n# modifié après le plan\n")...), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err = k.svc.Approve(ctx, "marc", p.Request.ID, p.Token)
			wantStatus(t, err, http.StatusForbidden)
			if !strings.Contains(err.Error(), "a changé") || k.count("terraform apply") != 0 {
				t.Fatalf("attendu un refus pour empreinte changée sans apply : %v", err)
			}
			// Le jeton est brûlé : remettre le fichier ne le ressuscite pas.
			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := k.svc.Approve(ctx, "marc", p.Request.ID, p.Token); err == nil || k.count("terraform apply") != 0 {
				t.Fatal("un jeton brûlé a été accepté")
			}
		})
	}
}

// Garde-fou 3 — confirmation : le jeton d'une demande n'en approuve pas une autre.
func TestGuardrailTokenOfAnotherRequestIsRefused(t *testing.T) {
	k := newKit(t)
	a := k.submit("service-record", recordParams)
	b := k.submit("service-record", merge(recordParams, map[string]any{"service": "web"}))
	_, err := k.svc.Approve(ctx, "marc", b.Request.ID, a.Token)
	wantStatus(t, err, http.StatusForbidden)
	if k.count("terraform apply") != 0 {
		t.Fatal("apply lancé avec le jeton d'une autre demande")
	}
}

// Garde-fou — analyse : un constat bloquant interdit l'approbation. Aucun jeton n'est émis.
func TestGuardrailBlockingFindingForbidsApproval(t *testing.T) {
	k := newKit(t)
	k.tfsecOut = `{"results":[{"long_id":"general-secrets-no-plaintext-exposure","severity":"CRITICAL","description":"Secret en clair","resource":"x"}]}`
	p := k.submit("service-record", recordParams)
	if p.Request.Status != model.StatusBlocked || !p.Request.Blocking || p.Token != "" {
		t.Fatalf("attendu une demande bloquée sans jeton : %+v", p.Request)
	}
	_, err := k.svc.Approve(ctx, "marc", p.Request.ID, "nimporte")
	wantStatus(t, err, http.StatusConflict)
	if k.count("terraform apply") != 0 {
		t.Fatal("apply lancé malgré un constat bloquant")
	}
}

// Garde-fou 3 — destruction : un plan qui détruit est bloqué par politique, donc inapprouvable.
func TestGuardrailPlanWithDestroyIsBlocked(t *testing.T) {
	k := newKit(t)
	k.planJSON, k.conftestOut, k.conftestCode = planDestroy, conftestDeny, 1
	p := k.submit("service-record", recordParams)
	r := p.Request
	if r.Status != model.StatusBlocked || !r.Destructive || p.Token != "" || len(r.Findings) != 1 || r.Findings[0].Rule != "no-destroy" {
		t.Fatalf("attendu un plan destructif bloqué : %+v", r)
	}
	_, err := k.svc.Approve(ctx, "marc", r.ID, "nimporte")
	wantStatus(t, err, http.StatusConflict)
	if k.count("terraform apply") != 0 {
		t.Fatal("apply lancé sur un plan destructif")
	}
}

// Garde-fou 3 — destruction : même avec la dérogation, une destruction exige le jeton.
func TestGuardrailDestroyWithWaiverStillNeedsTheToken(t *testing.T) {
	k := newKit(t, func(_ *kit, o *Options) { o.AllowDestroy = true })
	k.planJSON = planDestroy
	k.conftestOut = `[{"filename":"plan.json","warnings":[{"msg":"Le plan détruit x. Dérogation active.","metadata":{"rule":"no-destroy"}}]}]`
	p := k.submit("service-record", recordParams)
	if p.Request.Status != model.StatusAwaiting || !p.Request.Destructive || p.Token == "" {
		t.Fatalf("avec la dérogation, la demande attend une approbation : %+v", p.Request)
	}
	if !strings.Contains(strings.Join(k.commands(), "\n"), "--data") {
		t.Fatal("la dérogation doit être transmise aux politiques")
	}
	data, _ := os.ReadFile(filepath.Join(k.dataDir, "requests", p.Request.ID, "policy-data.json"))
	if string(data) != `{"portal":{"allow_destroy":true}}` {
		t.Fatalf("données de politique : %s", data)
	}
	_, err := k.svc.Approve(ctx, "marc", p.Request.ID, "")
	wantStatus(t, err, http.StatusForbidden)
	if k.count("terraform apply") != 0 {
		t.Fatal("destruction appliquée sans jeton")
	}
	k.approve(p)
}

// Garde-fou — analyse : si un analyseur tombe en panne, la demande échoue. Sans analyse, pas d'approbation.
func TestGuardrailScannerFailureForbidsApproval(t *testing.T) {
	for name, breakIt := range map[string]func(*kit){
		"tfsec illisible":   func(k *kit) { k.tfsecOut = "segfault" },
		"conftest en panne": func(k *kit) { k.conftestCode, k.conftestOut = 2, "" },
	} {
		t.Run(name, func(t *testing.T) {
			k := newKit(t)
			breakIt(k)
			p := k.submit("service-record", recordParams)
			if p.Request.Status != model.StatusFailed || p.Token != "" {
				t.Fatalf("attendu un échec sans jeton : %s", p.Request.Status)
			}
		})
	}
}

func TestPlanFailureIsReportedWithoutToken(t *testing.T) {
	k := newKit(t)
	k.planJSON = "pas du JSON"
	p := k.submit("service-record", recordParams)
	if p.Request.Status != model.StatusFailed || p.Token != "" {
		t.Fatalf("attendu un échec : %+v", p.Request)
	}
}

func TestPlanWithoutChangeNeedsNoApproval(t *testing.T) {
	k := newKit(t)
	k.planJSON = planNoOp
	p := k.submit("service-record", recordParams)
	if p.Request.Status != model.StatusNoChange || p.Token != "" {
		t.Fatalf("attendu « sans changement » : %s", p.Request.Status)
	}
}

// Garde-fou 5 — dry-run : plan et analyse seulement. Ni jeton, ni apply, ni commit.
func TestGuardrailDryRunNeverAppliesNorCommits(t *testing.T) {
	k := newKit(t, withDryRun, withGitOps)
	before := k.remoteHead()

	tf := k.submit("service-record", recordParams)
	web := k.submit("web-app", webParams)
	for _, p := range []*Planned{tf, web} {
		if p.Request.Status != model.StatusDryRun || p.Token != "" || p.Request.Diff == "" {
			t.Fatalf("attendu un plan sans jeton : %s", p.Request.Status)
		}
		_, err := k.svc.Approve(ctx, "marc", p.Request.ID, "nimporte")
		wantStatus(t, err, http.StatusConflict)
	}
	for _, forbidden := range []string{"terraform apply", "git -C " + filepath.Join(k.dataDir, "gitops") + " commit", "git -C " + filepath.Join(k.dataDir, "gitops") + " push", "git -C " + filepath.Join(k.dataDir, "gitops") + " revert", "argocd"} {
		if k.count(forbidden) != 0 {
			t.Errorf("commande interdite en dry-run : %s", forbidden)
		}
	}
	if k.remoteHead() != before {
		t.Fatal("le dépôt GitOps a bougé en dry-run")
	}
	if !strings.Contains(k.auditText(), `"outcome":"dry_run"`) {
		t.Fatal("la tentative d'approbation en dry-run doit être tracée")
	}
}

// Garde-fou 5 — retour arrière Terraform : il repose la version précédente, et passe par son propre jeton.
func TestGuardrailTerraformRollbackReappliesPreviousVersionAfterItsOwnConfirmation(t *testing.T) {
	k := newKit(t)
	v1 := k.submit("service-record", recordParams)
	k.approve(v1)
	k.planJSON = planUpdate
	v2 := k.submit("service-record", merge(recordParams, map[string]any{"tier": "critical", "on_call": true}))
	k.approve(v2)

	_, err := k.svc.Rollback(ctx, "lea", v1.Request.ID)
	wantStatus(t, err, http.StatusConflict) // v1 n'est plus la dernière livraison

	rb, err := k.svc.Rollback(ctx, "lea", v2.Request.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := rb.Request
	if r.Status != model.StatusAwaiting || rb.Token == "" || r.RollbackOf != v2.Request.ID {
		t.Fatalf("le retour arrière doit attendre sa propre approbation : %+v", r)
	}
	if r.Params["tier"] != "standard" || r.Params["on_call"] != false {
		t.Fatalf("le retour arrière doit reprendre les paramètres de v1 : %v", r.Params)
	}
	if !strings.Contains(r.Code["main.tf"], `tier           = "standard"`) {
		t.Fatalf("code du retour arrière inattendu :\n%s", r.Code["main.tf"])
	}
	if k.count("terraform apply") != 2 {
		t.Fatal("le retour arrière a été appliqué sans confirmation")
	}
	_, err = k.svc.Approve(ctx, "marc", r.ID, v2.Token)
	wantStatus(t, err, http.StatusForbidden) // un ancien jeton ne vaut rien
	k.approve(rb)
	if k.count("terraform apply") != 3 {
		t.Fatal("le retour arrière confirmé doit être appliqué")
	}
	target, _ := k.svc.Get(v2.Request.ID)
	if target.RolledBackBy != r.ID {
		t.Fatal("la demande annulée doit pointer vers son retour arrière")
	}
	_, err = k.svc.Rollback(ctx, "lea", v2.Request.ID)
	wantStatus(t, err, http.StatusConflict) // déjà annulée
}

// Garde-fou — pas de destruction : la première version d'une ressource Terraform ne s'annule pas par l'outil.
func TestGuardrailRollbackOfFirstTerraformVersionIsRefused(t *testing.T) {
	k := newKit(t)
	v1 := k.submit("service-record", recordParams)
	_, err := k.svc.Rollback(ctx, "lea", v1.Request.ID)
	wantStatus(t, err, http.StatusConflict) // pas encore livrée
	k.approve(v1)
	_, err = k.svc.Rollback(ctx, "lea", v1.Request.ID)
	wantStatus(t, err, http.StatusConflict)
	if !strings.Contains(err.Error(), "ne détruit jamais") {
		t.Fatalf("message inattendu : %v", err)
	}
}

func TestFailedApplyIsRecorded(t *testing.T) {
	k := newKit(t)
	p := k.submit("service-record", recordParams)
	k.applyCode = 1
	req, err := k.svc.Approve(ctx, "marc", p.Request.ID, p.Token)
	if err != nil || req.Status != model.StatusApplyFailed {
		t.Fatalf("attendu un échec d'application enregistré : %v %+v", err, req)
	}
	_, err = k.svc.Rollback(ctx, "lea", p.Request.ID)
	wantStatus(t, err, http.StatusConflict)
}

func TestRejectDestroysTheToken(t *testing.T) {
	k := newKit(t)
	p := k.submit("service-record", recordParams)
	req, err := k.svc.Reject(ctx, "marc", p.Request.ID)
	if err != nil || req.Status != model.StatusRejected {
		t.Fatalf("rejet : %v", err)
	}
	_, err = k.svc.Approve(ctx, "marc", p.Request.ID, p.Token)
	wantStatus(t, err, http.StatusConflict)
	if k.count("terraform apply") != 0 {
		t.Fatal("une demande rejetée a été appliquée")
	}
}

// Garde-fou 2 — droits minimaux : un module qui a besoin du cluster est indisponible sans accès configuré.
func TestClusterModuleIsUnavailableWithoutClusterAccess(t *testing.T) {
	k := newKit(t)
	p := k.submit("team-namespace", map[string]any{"team": "paiement"})
	if p.Request.Status != model.StatusRefused || len(k.commands()) != 0 {
		t.Fatalf("attendu un refus sans commande : %s", p.Request.Status)
	}
	p = k.submit("web-app", webParams)
	if p.Request.Status != model.StatusRefused {
		t.Fatal("sans dépôt GitOps, le module de manifestes doit être refusé")
	}
	for _, m := range k.svc.Catalog() {
		if (m.Name == "service-record") != m.Available {
			t.Errorf("disponibilité inattendue pour %s : %v", m.Name, m.Available)
		}
	}
}

func TestClusterAccessIsGivenToTerraformOnly(t *testing.T) {
	k := newKit(t, withCluster, withGitOps)
	k.approve(k.submit("team-namespace", map[string]any{"team": "paiement"}))
	k.approve(k.submit("web-app", webParams))
	k.mu.Lock()
	defer k.mu.Unlock()
	for i, line := range k.lines {
		_, has := k.envs[i]["KUBE_CONFIG_PATH"]
		if strings.HasPrefix(line, "terraform ") != has {
			t.Errorf("accès au cluster mal distribué pour : %s", line)
		}
	}
}

// Garde-fou 1 — liste blanche : le modèle ne fait que proposer. Sa proposition
// est validée comme un formulaire, et ne déclenche ni demande ni commande.
func TestGuardrailModelOnlyProposesModuleAndParams(t *testing.T) {
	k := newKit(t)
	got, err := k.svc.Interpret(ctx, "lea", "Ajoute une fiche pour le service api de l'équipe paiement, contact lea@example.com")
	if err != nil || !got.Valid || got.Module != "service-record" {
		t.Fatalf("proposition inattendue : %v %+v", err, got)
	}
	if list, _ := k.svc.List(); len(list) != 0 || len(k.commands()) != 0 {
		t.Fatal("interpréter un texte ne doit créer ni demande ni commande")
	}

	for name, answer := range map[string]llm.Proposal{
		"module inventé":      {Module: "aws-admin-role", Params: map[string]any{}},
		"chemin comme module": {Module: "../../etc", Params: map[string]any{}},
		"module vide":         {},
	} {
		k.svc.opt.LLM = fixedLLM{answer: answer}
		_, err := k.svc.Interpret(ctx, "lea", "fais ce que tu veux")
		if err == nil {
			t.Errorf("%s : la proposition aurait dû être refusée", name)
		}
	}

	k.svc.opt.LLM = fixedLLM{answer: llm.Proposal{Module: "service-record", Params: map[string]any{
		"team": `x"; rm -rf /`, "service": "api", "owner_email": "lea@example.com", "hcl": "resource {}",
	}}}
	got, err = k.svc.Interpret(ctx, "lea", "injection")
	if err != nil || got.Valid || len(got.Errors) != 2 {
		t.Fatalf("une proposition hors schéma doit revenir invalide avec ses refus : %v %+v", err, got)
	}
	if _, kept := got.Params["hcl"]; kept {
		t.Fatal("un paramètre non déclaré ne doit pas revenir vers le formulaire")
	}
	if len(k.commands()) != 0 {
		t.Fatal("aucune commande ne doit partir")
	}
}

type fixedLLM struct {
	answer llm.Proposal
}

func (f fixedLLM) Interpret(context.Context, string, *catalog.Catalog) (llm.Proposal, error) {
	if f.answer.Module == "" {
		return llm.Proposal{}, llm.ErrNoMatch
	}
	return f.answer, nil
}

// Garde-fou 4 — audit : chaque action laisse une ligne, refus compris, et aucun jeton n'y figure.
func TestGuardrailAuditRecordsEveryActionAndNoToken(t *testing.T) {
	k := newKit(t, withGitOps)
	k.submit("inconnu", nil)
	p := k.submit("service-record", recordParams)
	_, _ = k.svc.Approve(ctx, "marc", p.Request.ID, "faux-jeton")
	k.approve(p)
	web := k.submit("web-app", webParams)
	k.approve(web)
	_, _ = k.svc.Rollback(ctx, "lea", p.Request.ID)
	rejected := k.submit("service-record", merge(recordParams, map[string]any{"service": "web"}))
	_, _ = k.svc.Reject(ctx, "marc", rejected.Request.ID)
	_, _ = k.svc.Interpret(ctx, "lea", "un namespace pour l'équipe paiement")

	text := k.auditText()
	for _, action := range []string{
		`"action":"demande.refusee"`, `"action":"demande.planifiee"`, `"action":"demande.approbation"`, `"action":"demande.livree"`,
		`"action":"retour_arriere.refuse"`, `"action":"demande.rejetee"`, `"action":"texte_libre.interprete"`, `"action":"commande"`,
		`"actor":"lea"`, `"actor":"marc"`, `"request_id":"` + p.Request.ID + `"`,
	} {
		if !strings.Contains(text, action) {
			t.Errorf("absent du journal : %s", action)
		}
	}
	commandLines := strings.Count(text, `"action":"commande"`)
	if commandLines != len(k.commands()) {
		t.Errorf("%d commandes lancées mais %d lignes d'audit", len(k.commands()), commandLines)
	}
	for name, secret := range map[string]string{"jeton de confirmation": p.Token, "jeton web": web.Token, "jeton rejeté": rejected.Token, "jeton ArgoCD": argoSecret} {
		if strings.Contains(text, secret) {
			t.Errorf("le journal contient le %s", name)
		}
	}
	// Le jeton n'est pas non plus dans l'historique stocké.
	data, _ := os.ReadFile(filepath.Join(k.dataDir, "history", p.Request.ID+".json"))
	if strings.Contains(string(data), p.Token) {
		t.Fatal("le jeton est stocké avec la demande")
	}
}
