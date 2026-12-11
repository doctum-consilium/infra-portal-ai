//go:build integration

// Tests d'intégration : ils lancent le vrai terraform, le vrai tfsec, le vrai
// conftest et le vrai git, derrière la liste blanche. Aucun cluster, aucun
// compte cloud. Lancement : go test -tags integration ./tests/integration/
package integration

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/doctum-consilium/infra-portal-ai/internal/assemble"
	"github.com/doctum-consilium/infra-portal-ai/internal/audit"
	"github.com/doctum-consilium/infra-portal-ai/internal/catalog"
	"github.com/doctum-consilium/infra-portal-ai/internal/confirm"
	"github.com/doctum-consilium/infra-portal-ai/internal/gitops"
	"github.com/doctum-consilium/infra-portal-ai/internal/llm"
	"github.com/doctum-consilium/infra-portal-ai/internal/model"
	"github.com/doctum-consilium/infra-portal-ai/internal/pipeline"
	"github.com/doctum-consilium/infra-portal-ai/internal/portal"
	"github.com/doctum-consilium/infra-portal-ai/internal/runner"
	"github.com/doctum-consilium/infra-portal-ai/internal/store"
)

var ctx = context.Background()

type rig struct {
	t       *testing.T
	svc     *portal.Service
	runner  runner.Runner
	dataDir string
	root    string
	cache   string
	remote  string
	cat     *catalog.Catalog
}

// pluginCache garde les providers entre deux lancements, hors du dossier temporaire.
func pluginCache(t *testing.T) string {
	t.Helper()
	base, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "infra-portal-ai", "plugin-cache")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newRig(t *testing.T, withGit bool, allowDestroy bool) *rig {
	t.Helper()
	return newRigWith(t, withGit, allowDestroy, nil)
}

// newRigWith laisse un test ajuster les options du portail avant sa construction.
func newRigWith(t *testing.T, withGit bool, allowDestroy bool, adjust func(*portal.Options)) *rig {
	t.Helper()
	for _, bin := range []string{"terraform", "tfsec", "conftest", "git"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Fatalf("%s est requis pour les tests d'intégration", bin)
		}
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Load(filepath.Join(root, "catalog"))
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, dataDir: t.TempDir(), root: root, cache: pluginCache(t), cat: cat}
	journal, _ := audit.New(filepath.Join(r.dataDir, "audit.jsonl"), nil)
	history, _ := store.NewFile(filepath.Join(r.dataDir, "history"))
	paths := runner.Paths{DataDir: r.dataDir, PolicyDir: filepath.Join(root, "policies"), CloneDir: filepath.Join(r.dataDir, "gitops"), GitBranch: "main"}
	var repo *gitops.Repo
	if withGit {
		r.remote = filepath.Join(t.TempDir(), "gitops.git")
		seed := filepath.Join(t.TempDir(), "seed")
		r.git("", "init", "--quiet", "--bare", "-b", "main", r.remote)
		r.git("", "clone", "--quiet", r.remote, seed)
		if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("# GitOps\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r.git(seed, "add", "README.md")
		r.git(seed, "commit", "--quiet", "-m", "chore: premier commit")
		r.git(seed, "push", "--quiet", "origin", "HEAD:main")
		paths.GitRepoURL = r.remote
		repo = &gitops.Repo{URL: r.remote, Branch: "main", CloneDir: paths.CloneDir, AuthorName: "infra-portal", AuthorEmail: "portal@example.invalid"}
	}
	r.runner = &runner.Guarded{Allow: runner.NewAllowlist(paths), Next: runner.Exec{Timeout: 3 * time.Minute}}
	if repo != nil {
		repo.Runner = r.runner
	}
	options := portal.Options{
		Catalog: cat, Store: history, Audit: journal, Tokens: confirm.NewStore(15*time.Minute, nil), Runner: r.runner, LLM: llm.Mock{},
		DataDir: r.dataDir, PolicyDir: paths.PolicyDir, PluginCacheDir: r.cache, Repo: repo, AllowDestroy: allowDestroy,
	}
	if adjust != nil {
		adjust(&options)
	}
	r.svc = portal.New(options)
	return r
}

func (r *rig) exec(dir, bin string, args ...string) (string, error) {
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "TF_IN_AUTOMATION=1", "TF_PLUGIN_CACHE_DIR=" + r.cache,
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.invalid",
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r *rig) git(dir string, args ...string) string {
	r.t.Helper()
	out, err := r.exec(dir, "git", args...)
	if err != nil {
		r.t.Fatalf("git %s : %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(out)
}

func (r *rig) submit(module string, params map[string]any) *portal.Planned {
	r.t.Helper()
	p, err := r.svc.Submit(ctx, "lea", portal.Submission{Module: module, Params: params})
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

func (r *rig) mustAwait(p *portal.Planned) {
	r.t.Helper()
	if p.Request.Status != model.StatusAwaiting {
		for _, s := range p.Request.Steps {
			r.t.Logf("étape %s ok=%v\n%s", s.Name, s.OK, s.Output)
		}
		r.t.Fatalf("attendu une demande en attente, obtenu %s %v %+v", p.Request.Status, p.Request.Errors, p.Request.Findings)
	}
}

func (r *rig) approve(p *portal.Planned) *model.Request {
	r.t.Helper()
	req, err := r.svc.Approve(ctx, "marc", p.Request.ID, p.Token)
	if err != nil {
		r.t.Fatal(err)
	}
	if req.Status != model.StatusApplied {
		r.t.Fatalf("livraison en échec : %v\n%s", req.Errors, req.ApplyOutput)
	}
	return req
}

// state lit la fiche enregistrée dans l'état Terraform local.
func (r *rig) state(stack string) map[string]any {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.dataDir, "stacks", filepath.FromSlash(stack), "terraform.tfstate"))
	if err != nil {
		r.t.Fatal(err)
	}
	var st struct {
		Outputs map[string]struct {
			Value map[string]any `json:"value"`
		} `json:"outputs"`
		Resources []struct {
			Type      string `json:"type"`
			Instances []struct {
				Attributes map[string]any `json:"attributes"`
			} `json:"instances"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(data, &st); err != nil {
		r.t.Fatal(err)
	}
	for _, res := range st.Resources {
		if res.Type == "terraform_data" {
			raw, _ := json.Marshal(res.Instances[0].Attributes["output"])
			var wrapped struct {
				Value map[string]any `json:"value"`
			}
			_ = json.Unmarshal(raw, &wrapped)
			return wrapped.Value
		}
	}
	r.t.Fatal("fiche absente de l'état")
	return nil
}

var record = map[string]any{"team": "paiement", "service": "api", "owner_email": "lea@example.com"}

// La chaîne complète avec les vrais outils : fmt, init, validate, plan, tfsec,
// conftest, apply du plan enregistré, mise à jour, puis retour arrière.
func TestRealTerraformPlanApplyUpdateAndRollback(t *testing.T) {
	r := newRig(t, false, false)

	v1 := r.submit("service-record", record)
	r.mustAwait(v1)
	if v1.Request.Summary != (model.PlanSummary{Add: 2}) {
		t.Fatalf("2 créations attendues : %+v", v1.Request.Summary)
	}
	for _, step := range v1.Request.Steps {
		if !step.OK {
			t.Fatalf("étape en échec : %s\n%s", step.Name, step.Output)
		}
	}
	if len(v1.Request.Steps) != 9 || !strings.Contains(v1.Request.Diff, "Plan: 2 to add, 0 to change, 0 to destroy.") {
		t.Fatalf("étapes ou plan inattendus (%d étapes) :\n%s", len(v1.Request.Steps), v1.Request.Diff)
	}
	if _, err := os.Stat(filepath.Join(r.dataDir, "stacks", "service-record", "paiement", "api", "terraform.tfstate")); err == nil {
		t.Fatal("un état existe avant l'approbation")
	}
	applied := r.approve(v1)
	if !strings.Contains(applied.ApplyOutput, "Apply complete! Resources: 2 added, 0 changed, 0 destroyed.") {
		t.Fatalf("sortie d'apply inattendue :\n%s", applied.ApplyOutput)
	}
	first := r.state("service-record/paiement/api")
	if first["tier"] != "standard" || !strings.HasPrefix(first["id"].(string), "svc-paiement-api-") {
		t.Fatalf("fiche inattendue : %v", first)
	}

	same := r.submit("service-record", record)
	if same.Request.Status != model.StatusNoChange {
		t.Fatalf("la même demande ne change rien : %s", same.Request.Status)
	}

	v2 := r.submit("service-record", map[string]any{"team": "paiement", "service": "api", "owner_email": "lea@example.com", "tier": "critical", "on_call": true})
	r.mustAwait(v2)
	if v2.Request.Summary != (model.PlanSummary{Change: 1}) || !strings.Contains(v2.Request.Diff, `"standard" -> "critical"`) {
		t.Fatalf("une modification sur place attendue : %+v\n%s", v2.Request.Summary, v2.Request.Diff)
	}
	r.approve(v2)
	second := r.state("service-record/paiement/api")
	if second["tier"] != "critical" || second["id"] != first["id"] {
		t.Fatalf("la fiche doit être modifiée sur place, sans changer d'identifiant : %v", second)
	}

	rb, err := r.svc.Rollback(ctx, "lea", v2.Request.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.mustAwait(rb)
	if r.state("service-record/paiement/api")["tier"] != "critical" {
		t.Fatal("le retour arrière a agi avant sa confirmation")
	}
	r.approve(rb)
	back := r.state("service-record/paiement/api")
	if back["tier"] != "standard" || back["on_call"] != false || back["id"] != first["id"] {
		t.Fatalf("la fiche doit être revenue à la version 1 : %v", back)
	}
}

// Le jeton est lié au plan : un plan refait à la main dans le dossier de
// travail rend le jeton inutilisable, et le vrai terraform n'applique rien.
func TestRealPlanChangedAfterTokenIsNotApplied(t *testing.T) {
	r := newRig(t, false, false)
	p := r.submit("service-record", record)
	r.mustAwait(p)
	dir := filepath.Join(r.dataDir, "requests", p.Request.ID)
	mainTF := filepath.Join(dir, "main.tf")
	src, _ := os.ReadFile(mainTF)
	if err := os.WriteFile(mainTF, []byte(strings.Replace(string(src), `"standard"`, `"critical"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := r.exec(dir, "terraform", "plan", "-input=false", "-no-color", "-out=tfplan"); err != nil {
		t.Fatalf("plan manuel : %v\n%s", err, out)
	}
	if _, err := r.svc.Approve(ctx, "marc", p.Request.ID, p.Token); err == nil || !strings.Contains(err.Error(), "a changé") {
		t.Fatalf("l'approbation aurait dû être refusée, obtenu %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.dataDir, "stacks", "service-record", "paiement", "api", "terraform.tfstate")); err == nil {
		t.Fatal("un état a été écrit malgré le refus")
	}
}

// Une valeur hostile qui aurait contourné la validation reste une chaîne
// pour le vrai terraform : le plan ne contient que les deux ressources du module.
func TestRealTerraformTreatsHostileValuesAsData(t *testing.T) {
	r := newRig(t, false, false)
	m, _ := r.cat.Get("service-record")
	hostile := `x"; rm -rf / ; ${file("/etc/passwd")} %{ if true }y%{ endif }` + "\n" + `resource "terraform_data" "pirate" {}`
	dir := filepath.Join(r.dataDir, "requests", "hostile")
	params := map[string]any{"team": hostile, "service": "api", "owner_email": hostile, "tier": "standard", "on_call": false, "retention_days": int64(30)}
	if err := assemble.WriteTerraformWorkdir(dir, m, params, "terraform.tfstate"); err != nil {
		t.Fatal(err)
	}
	tf := &pipeline.Terraform{Runner: r.runner, PluginCacheDir: r.cache}
	res := tf.Plan(ctx, dir)
	if !res.OK {
		t.Fatalf("le plan aurait dû passer : %+v", res.Steps)
	}
	var plan struct {
		Variables       map[string]any `json:"variables"`
		ResourceChanges []struct {
			Address string `json:"address"`
			Change  struct {
				After map[string]any `json:"after"`
			} `json:"change"`
		} `json:"resource_changes"`
	}
	if err := json.Unmarshal([]byte(res.PlanJSON), &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.ResourceChanges) != 2 {
		t.Fatalf("2 ressources attendues, obtenu %d", len(plan.ResourceChanges))
	}
	for _, rc := range plan.ResourceChanges {
		if strings.Contains(rc.Address, "pirate") {
			t.Fatal("la valeur hostile a créé une ressource")
		}
		if input, ok := rc.Change.After["input"].(map[string]any); ok && input["team"] != hostile {
			t.Fatalf("la valeur a été interprétée : %q", input["team"])
		}
	}
}

// prevent_destroy est réel : le vrai terraform refuse de planifier la destruction.
func TestRealPreventDestroyStopsADestroyPlan(t *testing.T) {
	r := newRig(t, false, false)
	p := r.submit("service-record", record)
	r.mustAwait(p)
	r.approve(p)
	out, err := r.exec(filepath.Join(r.dataDir, "requests", p.Request.ID), "terraform", "plan", "-destroy", "-input=false", "-no-color")
	if err == nil || !strings.Contains(out, "prevent_destroy") {
		t.Fatalf("terraform aurait dû refuser la destruction :\n%s", out)
	}
}

// destroyPlan fabrique un vrai plan qui détruit une ressource, avec un module jetable sans protection.
func (r *rig) destroyPlan() string {
	r.t.Helper()
	dir := filepath.Join(r.dataDir, "requests", "destroy-fixture")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		r.t.Fatal(err)
	}
	write := func(src string) {
		if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(src), 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
	run := func(args ...string) string {
		out, err := r.exec(dir, "terraform", args...)
		if err != nil {
			r.t.Fatalf("terraform %s : %v\n%s", args[0], err, out)
		}
		return out
	}
	write("resource \"terraform_data\" \"jetable\" {}\n")
	run("init", "-input=false", "-no-color")
	run("apply", "-input=false", "-no-color", "-auto-approve")
	write("# la ressource a été retirée du code\n")
	run("plan", "-input=false", "-no-color", "-out=tfplan")
	planJSON := run("show", "-json", "tfplan")
	if err := os.WriteFile(filepath.Join(dir, "plan.json"), []byte(planJSON), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return dir
}

// Garde-fou 3 — destruction : le vrai conftest bloque un vrai plan qui détruit.
// Avec la dérogation, le constat devient un avertissement.
func TestRealConftestDeniesARealDestroyPlan(t *testing.T) {
	r := newRig(t, false, false)
	dir := r.destroyPlan()

	strict := &pipeline.Scanner{Runner: r.runner, PolicyDir: filepath.Join(r.root, "policies")}
	step, findings := strict.Conftest(ctx, dir, "terraform", "plan.json")
	if !step.OK || len(findings) != 1 || findings[0].Rule != "no-destroy" || findings[0].Severity != model.SeverityBlocking {
		t.Fatalf("attendu un constat bloquant no-destroy : %+v %+v", step, findings)
	}
	if !strings.Contains(findings[0].Message, "terraform_data.jetable") {
		t.Fatalf("le constat doit nommer la ressource : %s", findings[0].Message)
	}

	waived := &pipeline.Scanner{Runner: r.runner, PolicyDir: filepath.Join(r.root, "policies"), AllowDestroy: true}
	step, findings = waived.Conftest(ctx, dir, "terraform", "plan.json")
	if !step.OK || len(findings) != 1 || findings[0].Severity != model.SeverityWarning {
		t.Fatalf("avec la dérogation, un avertissement est attendu : %+v %+v", step, findings)
	}
}

// Le vrai tfsec tourne sur chaque module du catalogue, et sait bloquer : une
// NetworkPolicy ouverte à tout Internet est un constat HIGH.
func TestRealTfsecPassesTheCatalogAndBlocksAnOpenNetworkPolicy(t *testing.T) {
	r := newRig(t, false, false)
	scanner := &pipeline.Scanner{Runner: r.runner}
	for _, m := range r.cat.List() {
		if m.Kind != catalog.KindTerraform {
			continue
		}
		dir := filepath.Join(r.dataDir, "requests", "tfsec-"+m.Name)
		params, errs := m.Validate(sample(m))
		if errs != nil {
			t.Fatal(errs)
		}
		if err := assemble.WriteTerraformWorkdir(dir, m, params, "terraform.tfstate"); err != nil {
			t.Fatal(err)
		}
		step, findings := scanner.Tfsec(ctx, dir)
		if !step.OK || pipeline.HasBlocking(findings) {
			t.Errorf("%s : tfsec %+v %+v", m.Name, step, findings)
		}
	}

	bad := filepath.Join(r.dataDir, "requests", "tfsec-open")
	if err := os.MkdirAll(bad, 0o750); err != nil {
		t.Fatal(err)
	}
	src := `resource "kubernetes_network_policy" "open" {
  metadata {
    name      = "open"
    namespace = "team-x"
  }
  spec {
    pod_selector {}
    policy_types = ["Ingress"]
    ingress {
      from {
        ip_block {
          cidr = "0.0.0.0/0"
        }
      }
    }
  }
}
`
	if err := os.WriteFile(filepath.Join(bad, "main.tf"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	step, findings := scanner.Tfsec(ctx, bad)
	if !step.OK || !pipeline.HasBlocking(findings) || findings[0].Rule != "kubernetes-network-no-public-ingress" {
		t.Fatalf("attendu un constat bloquant de tfsec : %+v %+v", step, findings)
	}
}

func sample(m *catalog.Module) map[string]any {
	all := map[string]any{"team": "paiement", "service": "api", "owner_email": "lea@example.com"}
	out := map[string]any{}
	for _, p := range m.Params {
		if v, ok := all[p.Name]; ok {
			out[p.Name] = v
		}
	}
	return out
}

// Voie GitOps avec le vrai conftest et le vrai git : une image « latest »
// est bloquée, une image épinglée est commitée après approbation, puis annulée.
func TestRealGitOpsRouteWithRealPolicies(t *testing.T) {
	r := newRig(t, true, false)
	head := func() string { return r.git("", "--git-dir", r.remote, "rev-parse", "main") }
	start := head()

	latest := r.submit("web-app", map[string]any{"team": "paiement", "name": "vitrine", "image": "nginx:latest"})
	if latest.Request.Status != model.StatusBlocked || latest.Token != "" {
		t.Fatalf("une image latest doit être bloquée : %s %+v", latest.Request.Status, latest.Request.Steps)
	}
	rules := map[string]bool{}
	for _, f := range latest.Request.Findings {
		rules[f.Rule] = f.Severity == model.SeverityBlocking
	}
	if !rules["no-latest-image"] {
		t.Fatalf("constat no-latest-image attendu : %+v", latest.Request.Findings)
	}

	single := r.submit("web-app", map[string]any{"team": "paiement", "name": "vitrine", "image": "nginxinc/nginx-unprivileged:1.29-alpine", "replicas": float64(1)})
	r.mustAwait(single)
	if len(single.Request.Findings) != 1 || single.Request.Findings[0].Rule != "single-replica" || single.Request.Findings[0].Severity != model.SeverityWarning {
		t.Fatalf("un avertissement single-replica attendu : %+v", single.Request.Findings)
	}

	ok := r.submit("web-app", map[string]any{"team": "paiement", "name": "vitrine", "image": "nginxinc/nginx-unprivileged:1.29-alpine"})
	r.mustAwait(ok)
	if len(ok.Request.Findings) != 0 || head() != start {
		t.Fatalf("aucun constat et aucun commit avant approbation : %+v", ok.Request.Findings)
	}
	applied := r.approve(ok)
	if applied.Commit != head() || !strings.Contains(r.git("", "--git-dir", r.remote, "ls-tree", "-r", "--name-only", "main"), "apps/web-app/paiement/vitrine/deployment.yaml") {
		t.Fatal("le commit doit être dans le dépôt distant")
	}

	rb, err := r.svc.Rollback(ctx, "lea", ok.Request.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.mustAwait(rb)
	r.approve(rb)
	if strings.Contains(r.git("", "--git-dir", r.remote, "ls-tree", "-r", "--name-only", "main"), "apps/web-app") {
		t.Fatal("le revert doit retirer les manifestes")
	}
}

// Deux plans en attente sur le même objet : une fois le premier appliqué, le
// second est périmé. Le vrai terraform refuse de l'appliquer, et l'état garde
// la première version.
func TestRealStalePlanIsRefusedByTerraform(t *testing.T) {
	r := newRig(t, false, false)
	first := r.submit("service-record", record)
	r.mustAwait(first)
	second := r.submit("service-record", map[string]any{"team": "paiement", "service": "api", "owner_email": "lea@example.com", "tier": "critical"})
	r.mustAwait(second)

	r.approve(first)
	req, err := r.svc.Approve(ctx, "marc", second.Request.ID, second.Token)
	if err != nil {
		t.Fatal(err)
	}
	if req.Status != model.StatusApplyFailed || !strings.Contains(req.ApplyOutput, "Saved plan is stale") {
		t.Fatalf("terraform aurait dû refuser le plan périmé : %s\n%s", req.Status, req.ApplyOutput)
	}
	if tier := r.state("service-record/paiement/api")["tier"]; tier != "standard" {
		t.Fatalf("l'état doit garder la première version, obtenu %v", tier)
	}
}
