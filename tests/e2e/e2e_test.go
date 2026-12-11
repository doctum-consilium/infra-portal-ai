//go:build e2e

// Tests de bout en bout : ils parlent au portail lancé par
// `./scripts/demo.sh up`, et vérifient le résultat dans le cluster k3d avec
// kubectl. Le portail, lui, n'utilise jamais kubectl.
//
//	./scripts/demo.sh up
//	go test -tags e2e -count=1 ./tests/e2e/
//
// Le test n'utilise que le fichier .kube/demo.yaml du dépôt, et refuse de
// tourner si ce fichier ne désigne pas le cluster k3d de la démo. Il ne
// retombe jamais sur le kubeconfig de la personne qui le lance.
package e2e

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var (
	portalURL = env("PORTAL_URL", "http://localhost:18082")
	argoAddr  = env("ARGOCD_SERVER", "localhost:18084")
	root      = repoRoot()
	// kubeconfig est toujours celui de la démo, jamais celui de l'utilisateur.
	kubeconfig = filepath.Join(root, ".kube", "demo.yaml")
)

const demoContext = "k3d-portal-demo"

func TestMain(m *testing.M) {
	if _, err := os.Stat(kubeconfig); err != nil {
		fmt.Fprintln(os.Stderr, "kubeconfig de démo introuvable : lancez ./scripts/demo.sh up")
		os.Exit(1)
	}
	if ctx, err := kubectl("config", "current-context"); err != nil || ctx != demoContext {
		fmt.Fprintf(os.Stderr, "refus : le contexte est « %s », attendu « %s »\n", ctx, demoContext)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func repoRoot() string {
	abs, _ := filepath.Abs(filepath.Join("..", ".."))
	return abs
}

type finding struct {
	Rule     string `json:"rule"`
	Severity string `json:"severity"`
}

type request struct {
	ID          string         `json:"id"`
	Status      string         `json:"status"`
	Errors      []string       `json:"errors"`
	Params      map[string]any `json:"params"`
	Diff        string         `json:"diff"`
	Findings    []finding      `json:"findings"`
	Destructive bool           `json:"destructive"`
	Commit      string         `json:"commit"`
	Sync        string         `json:"sync"`
	Summary     struct {
		Add, Change, Destroy int
	} `json:"summary"`
	Steps []struct {
		Name   string `json:"name"`
		OK     bool   `json:"ok"`
		Output string `json:"output"`
	} `json:"steps"`
}

type planned struct {
	Request request `json:"request"`
	Token   string  `json:"token"`
}

func call(t *testing.T, method, path string, body any, into any) int {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req, _ := http.NewRequest(method, portalURL+path, &buf)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-User", "e2e")
	client := &http.Client{Timeout: 6 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s : %v (le portail tourne-t-il ? ./scripts/demo.sh up)", method, path, err)
	}
	defer resp.Body.Close()
	if into != nil {
		if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
			t.Fatalf("%s %s : réponse illisible : %v", method, path, err)
		}
	}
	return resp.StatusCode
}

func submit(t *testing.T, module string, params map[string]any) planned {
	t.Helper()
	var p planned
	if code := call(t, "POST", "/api/requests", map[string]any{"module": module, "params": params}, &p); code != http.StatusCreated {
		t.Fatalf("création : code %d", code)
	}
	return p
}

func mustAwait(t *testing.T, p planned) {
	t.Helper()
	if p.Request.Status != "attente_approbation" || p.Token == "" {
		for _, s := range p.Request.Steps {
			t.Logf("étape %s ok=%v\n%s", s.Name, s.OK, s.Output)
		}
		t.Fatalf("attendu une demande en attente, obtenu %s %v %+v", p.Request.Status, p.Request.Errors, p.Request.Findings)
	}
}

func approve(t *testing.T, p planned) request {
	t.Helper()
	var r request
	code := call(t, "POST", "/api/requests/"+p.Request.ID+"/approve", map[string]string{"token": p.Token}, &r)
	if code != http.StatusOK || r.Status != "appliquee" {
		t.Fatalf("approbation : code %d, état %s, erreurs %v, sync %s", code, r.Status, r.Errors, r.Sync)
	}
	return r
}

func rollback(t *testing.T, id string) planned {
	t.Helper()
	var p planned
	if code := call(t, "POST", "/api/requests/"+id+"/rollback", nil, &p); code != http.StatusCreated {
		t.Fatalf("retour arrière : code %d", code)
	}
	return p
}

// kubectl est l'outil du test, pas du portail.
func kubectl(args ...string) (string, error) {
	cmd := exec.Command("kubectl", append([]string{"--kubeconfig", kubeconfig}, args...)...)
	cmd.Env = append(os.Environ(), "KUBECONFIG="+kubeconfig)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func mustKubectl(t *testing.T, args ...string) string {
	t.Helper()
	out, err := kubectl(args...)
	if err != nil {
		t.Fatalf("kubectl %s : %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func exists(args ...string) bool {
	_, err := kubectl(append([]string{"get"}, args...)...)
	return err == nil
}

func eventually(t *testing.T, what string, timeout time.Duration, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("toujours pas vrai après %s : %s", timeout, what)
}

// argocdAsPortal lance argocd avec le jeton du compte « portal ».
func argocdAsPortal(t *testing.T, args ...string) (string, error) {
	t.Helper()
	token, err := os.ReadFile(env("ARGOCD_TOKEN_FILE", filepath.Join(root, ".kube", "portal-argocd.token")))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("argocd", append(args, "--server", argoAddr, "--plaintext")...)
	cmd.Env = append(os.Environ(), "ARGOCD_AUTH_TOKEN="+strings.TrimSpace(string(token)))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=e2e", "GIT_AUTHOR_EMAIL=e2e@example.invalid", "GIT_COMMITTER_NAME=e2e", "GIT_COMMITTER_EMAIL=e2e@example.invalid",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s : %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

var remote = env("GITOPS_REMOTE", filepath.Join(root, "data", "demo", "remote", "gitops.git"))

func remoteHead(t *testing.T) string {
	return git(t, "", "--git-dir", remote, "rev-parse", "main")
}

// team : un nom d'équipe neuf à chaque lancement, pour rejouer les tests sur le même cluster.
var team = func() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return "e2e" + hex.EncodeToString(b)
}()

var ns = "team-" + team

func TestPortalIsUpWithGitOpsArgoAndCluster(t *testing.T) {
	var health map[string]string
	if call(t, "GET", "/healthz", nil, &health) != 200 || health["status"] != "ok" {
		t.Fatal("/healthz")
	}
	var info map[string]any
	call(t, "GET", "/api/info", nil, &info)
	if info["gitops"] != true || info["argocd"] != true || info["cluster"] != true || info["dry_run"] != false {
		t.Fatalf("le portail de démo doit avoir GitOps, ArgoCD et un cluster : %v", info)
	}
}

// Voie Terraform, contre le vrai cluster : texte libre, plan, approbation,
// l'objet existe ; mise à jour ; retour arrière, l'objet revient à l'état d'avant.
func TestTerraformRouteCreatesUpdatesAndRollsBackATeamNamespace(t *testing.T) {
	var proposal struct {
		Module string         `json:"module"`
		Params map[string]any `json:"params"`
		Valid  bool           `json:"valid"`
	}
	text := fmt.Sprintf("Crée un namespace pour l'équipe %s avec 2 CPU et 4 Go", team)
	if code := call(t, "POST", "/api/interpret", map[string]string{"text": text}, &proposal); code != 200 || !proposal.Valid || proposal.Module != "team-namespace" {
		t.Fatalf("proposition inattendue : %d %+v", code, proposal)
	}

	v1 := submit(t, proposal.Module, proposal.Params)
	mustAwait(t, v1)
	if v1.Request.Summary.Add != 4 || len(v1.Request.Findings) != 0 {
		t.Fatalf("4 créations sans constat attendues : %+v %+v", v1.Request.Summary, v1.Request.Findings)
	}
	if exists("namespace", ns) {
		t.Fatal("le namespace existe avant l'approbation")
	}
	approve(t, v1)

	labels := mustKubectl(t, "get", "namespace", ns, "-o", "jsonpath={.metadata.labels}")
	if !strings.Contains(labels, `"team":"`+team+`"`) || !strings.Contains(labels, `"app.kubernetes.io/managed-by":"infra-portal"`) {
		t.Fatalf("étiquettes du namespace : %s", labels)
	}
	quota := func() string {
		return mustKubectl(t, "-n", ns, "get", "resourcequota", "team-quota", "-o", "jsonpath={.spec.hard.limits\\.cpu}/{.spec.hard.limits\\.memory}")
	}
	if quota() != "2/4Gi" {
		t.Fatalf("quota inattendu : %s", quota())
	}
	mustKubectl(t, "-n", ns, "get", "networkpolicy", "same-namespace-only")
	mustKubectl(t, "-n", ns, "get", "limitrange", "team-defaults")

	v2 := submit(t, "team-namespace", map[string]any{"team": team, "cpu_limit": 12, "memory_limit_gi": 8})
	mustAwait(t, v2)
	if v2.Request.Summary.Change != 1 || v2.Request.Summary.Destroy != 0 {
		t.Fatalf("une modification sur place attendue : %+v", v2.Request.Summary)
	}
	if len(v2.Request.Findings) != 1 || v2.Request.Findings[0].Rule != "large-quota" || v2.Request.Findings[0].Severity != "avertissement" {
		t.Fatalf("un avertissement large-quota attendu : %+v", v2.Request.Findings)
	}
	if quota() != "2/4Gi" {
		t.Fatal("le quota a changé avant l'approbation")
	}
	approve(t, v2)
	if quota() != "12/8Gi" {
		t.Fatalf("quota après mise à jour : %s", quota())
	}

	rb := rollback(t, v2.Request.ID)
	mustAwait(t, rb)
	if quota() != "12/8Gi" {
		t.Fatal("le retour arrière a agi avant sa confirmation")
	}
	approve(t, rb)
	if quota() != "2/4Gi" {
		t.Fatalf("le quota doit être revenu à la version 1 : %s", quota())
	}

	var refused map[string]string
	if code := call(t, "POST", "/api/requests/"+v2.Request.ID+"/rollback", nil, &refused); code != http.StatusConflict {
		t.Fatalf("une demande déjà annulée ne s'annule pas deux fois : %d", code)
	}
}

// Voie GitOps : demande, plan, approbation, commit, sync ArgoCD, l'objet
// existe ; puis retour arrière, l'objet a disparu.
func TestGitOpsRouteDeploysThenRollsBackAWebApp(t *testing.T) {
	if !exists("namespace", ns) {
		approve(t, func() planned {
			p := submit(t, "team-namespace", map[string]any{"team": team})
			mustAwait(t, p)
			return p
		}())
	}
	web := map[string]any{"team": team, "name": "vitrine", "image": "nginxinc/nginx-unprivileged:1.29-alpine"}

	latest := submit(t, "web-app", map[string]any{"team": team, "name": "vitrine", "image": "nginx:latest"})
	if latest.Request.Status != "bloquee" || latest.Token != "" {
		t.Fatalf("une image latest doit être bloquée : %s", latest.Request.Status)
	}

	before := remoteHead(t)
	p := submit(t, "web-app", web)
	mustAwait(t, p)
	if p.Request.Summary.Add != 2 || !strings.Contains(p.Request.Diff, "+++ b/apps/web-app/"+team+"/vitrine/deployment.yaml") {
		t.Fatalf("diff inattendu : %+v\n%s", p.Request.Summary, p.Request.Diff)
	}
	if remoteHead(t) != before || exists("-n", ns, "deployment", "vitrine") {
		t.Fatal("un commit ou un objet existe avant l'approbation")
	}

	var denied map[string]string
	if code := call(t, "POST", "/api/requests/"+p.Request.ID+"/approve", map[string]string{"token": "faux"}, &denied); code != http.StatusForbidden {
		t.Fatalf("un faux jeton doit rendre 403 : %d", code)
	}
	applied := approve(t, p)
	if applied.Commit == "" || applied.Commit != remoteHead(t) || !strings.Contains(applied.Sync, "synchronisé") {
		t.Fatalf("commit ou synchronisation inattendus : %q %q", applied.Commit, applied.Sync)
	}
	mustKubectl(t, "-n", ns, "rollout", "status", "deployment/vitrine", "--timeout=180s")
	if got := mustKubectl(t, "-n", ns, "get", "deployment", "vitrine", "-o", "jsonpath={.status.readyReplicas}/{.spec.template.spec.containers[0].image}"); got != "2/nginxinc/nginx-unprivileged:1.29-alpine" {
		t.Fatalf("déploiement inattendu : %s", got)
	}
	mustKubectl(t, "-n", ns, "get", "service", "vitrine")

	rb := rollback(t, p.Request.ID)
	mustAwait(t, rb)
	if !rb.Request.Destructive || rb.Request.Summary.Destroy != 2 {
		t.Fatalf("le retour arrière doit annoncer 2 suppressions : %+v", rb.Request.Summary)
	}
	if !exists("-n", ns, "deployment", "vitrine") {
		t.Fatal("le retour arrière a agi avant sa confirmation")
	}
	reverted := approve(t, rb)
	if reverted.Commit == applied.Commit || !strings.HasPrefix(git(t, "", "--git-dir", remote, "log", "-1", "--format=%s", "main"), "Revert ") {
		t.Fatal("le retour arrière doit être un commit de revert")
	}
	eventually(t, "le Deployment et le Service ont disparu", 90*time.Second, func() bool {
		return !exists("-n", ns, "deployment", "vitrine") && !exists("-n", ns, "service", "vitrine")
	})
}

// Garde-fou 2 — droits minimaux, sur le vrai ArgoCD : le jeton du portail
// synchronise, et rien d'autre.
func TestPortalArgoTokenCanOnlySync(t *testing.T) {
	if out, err := argocdAsPortal(t, "app", "sync", "portal-apps", "--prune", "--timeout", "120"); err != nil {
		t.Fatalf("le portail doit pouvoir synchroniser : %v\n%s", err, out)
	}
	denied := map[string][]string{
		"supprimer l'application":  {"app", "delete", "portal-apps", "--yes"},
		"modifier l'application":   {"app", "set", "portal-apps", "--sync-policy", "automated"},
		"créer une application":    {"app", "create", "pirate", "--repo", "http://host.k3d.internal:18083/gitops.git", "--path", "apps", "--dest-server", "https://kubernetes.default.svc", "--dest-namespace", "default", "--project", "default"},
		"ajouter un dépôt":         {"repo", "add", "https://example.invalid/x.git"},
		"lire le projet":           {"proj", "get", "portal"},
		"modifier le projet":       {"proj", "add-destination", "portal", "https://kubernetes.default.svc", "kube-system"},
		"créer un jeton de compte": {"account", "generate-token", "--account", "admin"},
	}
	for name, args := range denied {
		out, err := argocdAsPortal(t, args...)
		if err == nil || !strings.Contains(strings.ToLower(out), "permission") {
			t.Errorf("%s : aurait dû être refusé pour manque de droit\n%s", name, out)
		}
	}
	for _, list := range [][]string{{"cluster", "list", "-o", "json"}, {"repo", "list", "-o", "json"}} {
		out, err := argocdAsPortal(t, list...)
		if err == nil && strings.TrimSpace(out) != "[]" && strings.TrimSpace(out) != "null" {
			t.Errorf("argocd %s : le portail ne doit rien voir, obtenu %s", strings.Join(list, " "), out)
		}
	}
}

// Défense en profondeur : même si un manifeste hostile arrivait dans le dépôt
// (ici poussé à la main, hors du portail), le projet ArgoCD refuse de le déployer.
func TestArgoProjectRefusesAClusterRoleBindingPushedByHand(t *testing.T) {
	work := filepath.Join(t.TempDir(), "attaquant")
	git(t, "", "clone", "--quiet", remote, work)
	hostile := `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: e2e-pirate
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: cluster-admin
subjects:
  - kind: ServiceAccount
    name: default
    namespace: default
`
	if err := os.MkdirAll(filepath.Join(work, "apps", "pirate"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "apps", "pirate", "crb.yaml"), []byte(hostile), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", "apps/pirate/crb.yaml")
	git(t, work, "commit", "--quiet", "-m", "test: manifeste hostile")
	git(t, work, "push", "--quiet", "origin", "HEAD:main")
	defer func() {
		git(t, work, "revert", "--no-edit", "HEAD")
		git(t, work, "push", "--quiet", "origin", "HEAD:main")
		if out, err := argocdAsPortal(t, "app", "sync", "portal-apps", "--prune", "--timeout", "120"); err != nil {
			t.Errorf("la synchronisation doit repasser après le retrait du manifeste hostile : %v\n%s", err, out)
		}
	}()

	out, err := argocdAsPortal(t, "app", "sync", "portal-apps", "--prune", "--timeout", "60")
	if err == nil {
		t.Fatalf("la synchronisation aurait dû échouer :\n%s", out)
	}
	if !strings.Contains(out, "not permitted in project") {
		t.Fatalf("le refus doit venir du projet ArgoCD :\n%s", out)
	}
	if exists("clusterrolebinding", "e2e-pirate") {
		t.Fatal("le ClusterRoleBinding hostile a été créé")
	}
}

// Garde-fou 2 — droits minimaux, sur le vrai cluster : le compte de service
// prévu pour le portail ne peut rien lire, Secrets compris.
func TestPortalServiceAccountHasNoRightsInTheCluster(t *testing.T) {
	mustKubectl(t, "apply", "-f", filepath.Join(root, "deploy", "portal", "namespace.yaml"), "-f", filepath.Join(root, "deploy", "portal", "serviceaccount.yaml"))
	mustKubectl(t, "apply", "--dry-run=server", "-k", filepath.Join(root, "deploy", "portal"))
	sa := "system:serviceaccount:infra-portal:infra-portal"
	for _, check := range [][]string{
		{"get", "secrets", "-A"}, {"list", "secrets", "-n", "infra-portal"}, {"get", "pods", "-A"}, {"create", "deployments", "-n", ns},
		{"delete", "namespaces"}, {"patch", "deployments", "-n", "infra-portal"}, {"get", "configmaps", "-n", "argocd"},
	} {
		out, _ := kubectl(append(append([]string{"auth", "can-i"}, check...), "--as="+sa)...)
		// La réponse est la dernière ligne ; kubectl peut la faire précéder d'un avertissement.
		if lines := strings.Split(out, "\n"); lines[len(lines)-1] != "no" {
			t.Errorf("can-i %s : attendu no, obtenu %s", strings.Join(check, " "), out)
		}
	}
}

// Le journal d'audit du portail réel trace les commandes, sans kubectl ni jeton.
func TestAuditShowsCommandsAndNeverKubectlNorTokens(t *testing.T) {
	var entries []struct {
		Action string         `json:"action"`
		Detail map[string]any `json:"detail"`
	}
	call(t, "GET", "/api/audit?limit=500", nil, &entries)
	bins := map[string]int{}
	for _, e := range entries {
		if e.Action == "commande" {
			bins[fmt.Sprint(e.Detail["bin"])]++
		}
	}
	for _, want := range []string{"terraform", "tfsec", "conftest", "git", "argocd"} {
		if bins[want] == 0 {
			t.Errorf("aucune commande %s dans le journal : %v", want, bins)
		}
	}
	if len(bins) != 5 {
		t.Errorf("binaires inattendus dans le journal : %v", bins)
	}
	raw, _ := json.Marshal(entries)
	token, _ := os.ReadFile(env("ARGOCD_TOKEN_FILE", filepath.Join(root, ".kube", "portal-argocd.token")))
	if secret := strings.TrimSpace(string(token)); secret == "" || strings.Contains(string(raw), secret) {
		t.Fatal("le jeton ArgoCD est absent du poste de test, ou présent dans le journal d'audit")
	}
}
