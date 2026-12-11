package portal

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/doctum-consilium/infra-portal-ai/internal/audit"
	"github.com/doctum-consilium/infra-portal-ai/internal/catalog"
	"github.com/doctum-consilium/infra-portal-ai/internal/confirm"
	"github.com/doctum-consilium/infra-portal-ai/internal/gitops"
	"github.com/doctum-consilium/infra-portal-ai/internal/llm"
	"github.com/doctum-consilium/infra-portal-ai/internal/runner"
	"github.com/doctum-consilium/infra-portal-ai/internal/store"
)

const (
	planCreate  = `{"resource_changes":[{"address":"module.this.terraform_data.record","change":{"actions":["create"]}}]}`
	planUpdate  = `{"resource_changes":[{"address":"module.this.terraform_data.record","change":{"actions":["update"]}}]}`
	planDestroy = `{"resource_changes":[{"address":"module.this.terraform_data.record","change":{"actions":["delete"]}}]}`
	planNoOp    = `{"resource_changes":[{"address":"module.this.terraform_data.record","change":{"actions":["no-op"]}}]}`

	conftestClean = `[{"filename":"plan.json","successes":6}]`
	conftestDeny  = `[{"filename":"plan.json","failures":[{"msg":"Le plan détruit module.this.terraform_data.record.","metadata":{"rule":"no-destroy"}}]}]`

	argoSecret = "jeton-argocd-de-test"
)

// kit monte un portail complet sur un exécuteur simulé. Terraform, tfsec,
// conftest et argocd sont simulés. Git est réel quand un dépôt est demandé :
// c'est un outil local, et le vrai dit plus qu'un faux.
type kit struct {
	t         *testing.T
	svc       *Service
	dataDir   string
	auditPath string
	clock     time.Time
	remote    string

	mu           sync.Mutex
	lines        []string
	envs         []map[string]string
	planJSON     string
	tfsecOut     string
	conftestOut  string
	conftestCode int
	applyCode    int
	argoCode     int
	// onRun, s'il est posé, est appelé avant chaque commande simulée : un
	// test s'en sert pour retenir une chaîne ou observer son contexte.
	onRun func(ctx context.Context, cmd runner.Command) error
}

type kitOption func(*kit, *Options)

func withDryRun(k *kit, o *Options)  { o.DryRun = true }
func withCluster(k *kit, o *Options) { o.ClusterAccessFile = filepath.Join(k.dataDir, "cluster.yaml") }

// withGitOps crée un vrai dépôt Git nu avec un premier commit, et branche le portail dessus.
func withGitOps(k *kit, o *Options) {
	k.remote = filepath.Join(k.t.TempDir(), "gitops.git")
	seed := filepath.Join(k.t.TempDir(), "seed")
	k.gitSetup("", "init", "--quiet", "--bare", "-b", "main", k.remote)
	k.gitSetup("", "clone", "--quiet", k.remote, seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("# Dépôt GitOps de test\n"), 0o600); err != nil {
		k.t.Fatal(err)
	}
	k.gitSetup(seed, "add", "README.md")
	k.gitSetup(seed, "commit", "--quiet", "-m", "chore: premier commit")
	k.gitSetup(seed, "push", "--quiet", "origin", "HEAD:main")
	o.Repo = &gitops.Repo{URL: k.remote, Branch: "main", CloneDir: filepath.Join(k.dataDir, "gitops"), AuthorName: "infra-portal", AuthorEmail: "portal@example.invalid"}
	o.Argo = &gitops.Argo{App: "portal-apps", Server: "argocd.example:443", Token: argoSecret, TimeoutSeconds: 180, Dir: k.dataDir}
}

// gitSetup lance git pour préparer ou inspecter le dépôt de test, hors du portail.
func (k *kit) gitSetup(dir string, args ...string) string {
	k.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	// Environnement propre : pas de GIT_DIR hérité, pas de configuration du poste.
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + k.t.TempDir(), "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.invalid",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		k.t.Fatalf("git %s : %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// remoteFiles liste les fichiers du dépôt distant, sur la branche main.
func (k *kit) remoteFiles() string {
	return k.gitSetup("", "--git-dir", k.remote, "ls-tree", "-r", "--name-only", "main")
}

func (k *kit) remoteHead() string {
	return k.gitSetup("", "--git-dir", k.remote, "rev-parse", "main")
}

func newKit(t *testing.T, options ...kitOption) *kit {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git absent")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Load(filepath.Join(root, "catalog"))
	if err != nil {
		t.Fatal(err)
	}
	k := &kit{
		t: t, dataDir: t.TempDir(), clock: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
		planJSON: planCreate, tfsecOut: `{"results":null}`, conftestOut: conftestClean,
	}
	k.auditPath = filepath.Join(k.dataDir, "audit.jsonl")
	journal, err := audit.New(k.auditPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	history, err := store.NewFile(filepath.Join(k.dataDir, "history"))
	if err != nil {
		t.Fatal(err)
	}
	opt := Options{
		Catalog: cat, Store: history, Audit: journal, LLM: llm.Mock{},
		DataDir: k.dataDir, PolicyDir: filepath.Join(root, "policies"),
		Now: func() time.Time { k.clock = k.clock.Add(time.Second); return k.clock },
	}
	opt.Tokens = confirm.NewStore(15*time.Minute, func() time.Time { return k.clock })
	for _, option := range options {
		option(k, &opt)
	}
	paths := runner.Paths{DataDir: k.dataDir, PolicyDir: opt.PolicyDir, CloneDir: filepath.Join(k.dataDir, "gitops"), GitBranch: "main"}
	if opt.Repo != nil {
		paths.GitRepoURL, paths.ArgoApp, paths.ArgoServer = opt.Repo.URL, opt.Argo.App, opt.Argo.Server
	}
	guarded := &runner.Guarded{
		Allow: runner.NewAllowlist(paths), Next: k,
		Observe: func(ctx context.Context, cmd runner.Command, res runner.Result, err error) {
			outcome := audit.OK
			if err != nil {
				outcome = audit.Refused
			}
			journal.Record("portail", "commande", runner.RequestID(ctx), outcome, map[string]any{"bin": cmd.Bin, "args": cmd.Args, "exit_code": res.ExitCode})
		},
	}
	opt.Runner = guarded
	if opt.Repo != nil {
		opt.Repo.Runner, opt.Argo.Runner = guarded, guarded
	}
	k.svc = New(opt)
	return k
}

// Run reçoit les commandes qui ont passé la liste blanche.
func (k *kit) Run(ctx context.Context, cmd runner.Command) (runner.Result, error) {
	k.mu.Lock()
	k.lines = append(k.lines, cmd.Bin+" "+strings.Join(cmd.Args, " "))
	k.envs = append(k.envs, cmd.Env)
	onRun := k.onRun
	k.mu.Unlock()
	if onRun != nil {
		if err := onRun(ctx, cmd); err != nil {
			return runner.Result{ExitCode: -1}, err
		}
	}

	switch cmd.Bin {
	case "git":
		return runner.Exec{}.Run(ctx, cmd)
	case "tfsec":
		return runner.Result{Stdout: k.tfsecOut}, nil
	case "conftest":
		return runner.Result{Stdout: k.conftestOut, ExitCode: k.conftestCode}, nil
	case "argocd":
		return runner.Result{ExitCode: k.argoCode, Stderr: "sortie argocd"}, nil
	}
	switch cmd.Args[0] {
	case "plan":
		code, _ := os.ReadFile(filepath.Join(cmd.Dir, "main.tf"))
		if err := os.WriteFile(filepath.Join(cmd.Dir, "tfplan"), append([]byte("plan binaire simulé de :\n"), code...), 0o600); err != nil {
			return runner.Result{}, err
		}
	case "show":
		if cmd.Args[1] == "-json" {
			return runner.Result{Stdout: k.planJSON}, nil
		}
		return runner.Result{Stdout: "Plan: simulé."}, nil
	case "apply":
		return runner.Result{Stdout: "Apply complete!", ExitCode: k.applyCode}, nil
	}
	return runner.Result{}, nil
}

// count compte les commandes lancées qui commencent par prefix.
func (k *kit) count(prefix string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	n := 0
	for _, l := range k.lines {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

func (k *kit) commands() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.lines...)
}

func (k *kit) auditText() string {
	data, err := os.ReadFile(k.auditPath)
	if err != nil {
		k.t.Fatal(err)
	}
	return string(data)
}

var (
	recordParams = map[string]any{"team": "paiement", "service": "api", "owner_email": "lea@example.com"}
	webParams    = map[string]any{"team": "paiement", "name": "vitrine", "image": "nginxinc/nginx-unprivileged:1.29-alpine"}
)

func (k *kit) submit(module string, params map[string]any) *Planned {
	k.t.Helper()
	out, err := k.svc.Submit(context.Background(), "lea", Submission{Module: module, Params: params})
	if err != nil {
		k.t.Fatalf("Submit : %v", err)
	}
	return out
}

func (k *kit) approve(p *Planned) {
	k.t.Helper()
	req, err := k.svc.Approve(context.Background(), "marc", p.Request.ID, p.Token)
	if err != nil {
		k.t.Fatalf("Approve : %v", err)
	}
	if req.Status != "appliquee" {
		k.t.Fatalf("livraison en échec : %s %v", req.Status, req.Errors)
	}
}

func merge(base map[string]any, extra map[string]any) map[string]any {
	out := map[string]any{}
	for key, v := range base {
		out[key] = v
	}
	for key, v := range extra {
		out[key] = v
	}
	return out
}
