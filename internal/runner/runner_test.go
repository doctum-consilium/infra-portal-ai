package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

var testPaths = Paths{
	DataDir: "/srv/portal/data", PolicyDir: "/srv/portal/policies", CloneDir: "/srv/portal/data/gitops",
	GitRepoURL: "https://git.example/infra/gitops.git", GitBranch: "main",
	ArgoApp: "portal-apps", ArgoServer: "argocd.example:443",
}

const (
	workdir = "/srv/portal/data/requests/20261210-120000-abcdef"
	sha     = "0123456789abcdef0123456789abcdef01234567"
)

func cmd(bin string, args ...string) Command {
	return Command{Bin: bin, Args: args, Dir: workdir}
}

func git(args ...string) Command {
	return Command{Bin: "git", Args: append([]string{"-C", testPaths.CloneDir}, args...), Dir: testPaths.CloneDir}
}

// Garde-fou — exécution : jamais de shell.
func TestGuardrailNoShellIsEverAllowed(t *testing.T) {
	allow := NewAllowlist(testPaths)
	shells := []string{"sh", "bash", "dash", "zsh", "ash", "env", "xargs", "python3", "kubectl", "helm", "curl"}
	for _, r := range allow.Rules {
		for _, s := range shells {
			if r.Bin == s {
				t.Fatalf("la liste blanche contient %s", s)
			}
		}
	}
	for _, s := range shells {
		if err := allow.Check(cmd(s, "-c", "terraform apply")); err == nil {
			t.Errorf("%s aurait dû être refusé", s)
		}
	}
	bins := map[string]bool{}
	for _, r := range allow.Rules {
		bins[r.Bin] = true
	}
	if len(bins) != 5 || !bins["terraform"] || !bins["git"] || !bins["tfsec"] || !bins["conftest"] || !bins["argocd"] {
		t.Fatalf("binaires permis inattendus : %v", bins)
	}
}

// Garde-fou — exécution : une commande dangereuse ne correspond à aucune règle.
func TestGuardrailAllowlistRefusesDangerousCommands(t *testing.T) {
	allow := NewAllowlist(testPaths)
	refused := map[string]Command{
		"terraform destroy":              cmd("terraform", "destroy", "-auto-approve"),
		"apply sans plan enregistré":     cmd("terraform", "apply", "-input=false", "-no-color", "-lock-timeout=30s", "-auto-approve"),
		"apply -destroy":                 cmd("terraform", "apply", "-destroy", "-input=false", "-no-color", "tfplan"),
		"apply d'un autre plan":          cmd("terraform", "apply", "-input=false", "-no-color", "-lock-timeout=30s", "../autre/tfplan"),
		"plan -destroy":                  cmd("terraform", "plan", "-destroy", "-input=false", "-no-color", "-out=tfplan"),
		"plan avec -var":                 cmd("terraform", "plan", "-input=false", "-no-color", "-lock-timeout=30s", "-out=tfplan", "-var=x=y"),
		"terraform state rm":             cmd("terraform", "state", "rm", "module.this"),
		"terraform console":              cmd("terraform", "console"),
		"init sans verrou":               cmd("terraform", "init", "-input=false", "-no-color", "-upgrade"),
		"chemin de binaire":              cmd("/usr/bin/terraform", "validate", "-no-color"),
		"git push --force":               git("push", "--force", "origin", "HEAD:main"),
		"git push autre branche":         git("push", "--quiet", "origin", "HEAD:prod"),
		"git push autre dépôt":           git("push", "--quiet", "https://ailleurs.example/x.git", "HEAD:main"),
		"git hors du clone":              {Bin: "git", Args: []string{"-C", "/srv/portal/data/requests", "rev-parse", "HEAD"}, Dir: workdir},
		"git clone autre adresse":        {Bin: "git", Args: []string{"clone", "--quiet", "--branch", "main", "--", "https://ailleurs.example/x.git", testPaths.CloneDir}, Dir: testPaths.DataDir},
		"git clone avec option injectée": {Bin: "git", Args: []string{"clone", "--quiet", "--branch", "main", "--", "--upload-pack=id", testPaths.CloneDir}, Dir: testPaths.DataDir},
		"git add hors du dépôt":          git("add", "--", "../../etc/passwd"),
		"git add option":                 git("add", "--", "-A"),
		"git commit option injectée":     git("commit", "--quiet", "-m", "--amend"),
		"git config":                     git("config", "core.sshCommand", "id"),
		"git revert référence libre":     git("revert", "--no-edit", "HEAD~3"),
		"git reset ailleurs":             git("reset", "--quiet", "--hard", "HEAD~10"),
		"git rebase":                     git("rebase", "-i", "HEAD~2"),
		"argocd app delete":              {Bin: "argocd", Args: []string{"app", "delete", "portal-apps"}, Dir: testPaths.DataDir},
		"argocd sync autre application":  {Bin: "argocd", Args: []string{"app", "sync", "argocd", "--prune", "--timeout", "180", "--server", testPaths.ArgoServer, "--insecure"}, Dir: testPaths.DataDir},
		"argocd autre serveur":           {Bin: "argocd", Args: []string{"app", "sync", "portal-apps", "--prune", "--timeout", "180", "--server", "ailleurs:443", "--insecure"}, Dir: testPaths.DataDir},
		"argocd cluster add":             {Bin: "argocd", Args: []string{"cluster", "add", "prod"}, Dir: testPaths.DataDir},
		"argocd jeton en argument":       {Bin: "argocd", Args: []string{"app", "sync", "portal-apps", "--prune", "--timeout", "180", "--server", testPaths.ArgoServer, "--insecure", "--auth-token", "x"}, Dir: testPaths.DataDir},
		"conftest politiques d'ailleurs": cmd("conftest", "test", "--no-color", "--output", "json", "--policy", "/tmp/laxiste", "--namespace", "terraform", "--data", workdir+"/policy-data.json", workdir+"/plan.json"),
		"conftest fichier d'ailleurs":    cmd("conftest", "test", "--no-color", "--output", "json", "--policy", testPaths.PolicyDir+"/terraform", "--namespace", "terraform", "--data", workdir+"/policy-data.json", "/etc/shadow"),
		"conftest chemin qui remonte":    cmd("conftest", "test", "--no-color", "--output", "json", "--policy", testPaths.PolicyDir+"/terraform", "--namespace", "terraform", "--data", workdir+"/policy-data.json", testPaths.DataDir+"/../../../etc/shadow"),
		"tfsec sans analyse":             cmd("tfsec", ".", "--format", "json", "--no-color", "--soft-fail", "--exclude", "all"),
		"dossier hors données":           {Bin: "terraform", Args: []string{"validate", "-no-color"}, Dir: "/etc"},
		"dossier relatif":                {Bin: "terraform", Args: []string{"validate", "-no-color"}, Dir: "data"},
		"dossier voisin au même préfixe": {Bin: "terraform", Args: []string{"validate", "-no-color"}, Dir: "/srv/portal/data-evil"},
		"variable d'environnement":       {Bin: "terraform", Args: []string{"validate", "-no-color"}, Dir: workdir, Env: map[string]string{"LD_PRELOAD": "/tmp/x.so"}},
		"TF_CLI_ARGS":                    {Bin: "terraform", Args: []string{"validate", "-no-color"}, Dir: workdir, Env: map[string]string{"TF_CLI_ARGS_apply": "-auto-approve"}},
		"GIT_SSH_COMMAND":                {Bin: "git", Args: []string{"-C", testPaths.CloneDir, "rev-parse", "HEAD"}, Dir: testPaths.CloneDir, Env: map[string]string{"GIT_SSH_COMMAND": "id"}},
	}
	for name, c := range refused {
		if err := allow.Check(c); err == nil {
			t.Errorf("%s : aurait dû être refusé (%s %s)", name, c.Bin, strings.Join(c.Args, " "))
		}
	}
}

func TestAllowlistAcceptsThePortalCommands(t *testing.T) {
	allow := NewAllowlist(testPaths)
	accepted := []Command{
		cmd("terraform", "fmt", "-check", "-diff", "-no-color"),
		cmd("terraform", "init", "-input=false", "-no-color", "-lockfile=readonly"),
		cmd("terraform", "validate", "-no-color"),
		cmd("terraform", "plan", "-input=false", "-no-color", "-lock-timeout=30s", "-out=tfplan"),
		cmd("terraform", "show", "-json", "tfplan"),
		cmd("terraform", "apply", "-input=false", "-no-color", "-lock-timeout=30s", "tfplan"),
		cmd("tfsec", ".", "--format", "json", "--no-color", "--soft-fail", "--no-module-downloads"),
		cmd("conftest", "test", "--no-color", "--output", "json", "--policy", testPaths.PolicyDir+"/kubernetes", "--namespace", "kubernetes", "--data", workdir+"/policy-data.json", workdir+"/deployment.yaml", workdir+"/service.yaml"),
		{Bin: "git", Args: []string{"clone", "--quiet", "--branch", "main", "--", testPaths.GitRepoURL, testPaths.CloneDir}, Dir: testPaths.DataDir},
		git("fetch", "--quiet", "origin", "main"),
		git("reset", "--quiet", "--hard", "origin/main"),
		git("add", "--", "apps/web-app/paiement/vitrine"),
		git("commit", "--quiet", "-m", "feat(web-app): livre paiement/vitrine"),
		git("diff", "--no-color", sha, sha+"~1"),
		git("revert", "--no-edit", sha),
		git("push", "--quiet", "origin", "HEAD:main"),
		{Bin: "argocd", Args: []string{"app", "sync", "portal-apps", "--prune", "--timeout", "180", "--server", testPaths.ArgoServer, "--plaintext"}, Dir: testPaths.DataDir, Env: map[string]string{"ARGOCD_AUTH_TOKEN": "x"}},
	}
	for _, c := range accepted {
		if err := allow.Check(c); err != nil {
			t.Errorf("%s %s : refus inattendu : %v", c.Bin, strings.Join(c.Args, " "), err)
		}
	}
}

func TestGuardedNeverRunsARefusedCommand(t *testing.T) {
	fake := &Fake{}
	var seen []error
	g := &Guarded{Allow: NewAllowlist(testPaths), Next: fake, Observe: func(_ context.Context, _ Command, _ Result, err error) {
		seen = append(seen, err)
	}}
	_, err := g.Run(context.Background(), cmd("terraform", "destroy"))
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("attendu ErrRefused, obtenu %v", err)
	}
	if len(fake.Calls) != 0 {
		t.Fatal("la commande refusée a été transmise au Runner")
	}
	if len(seen) != 1 || !errors.Is(seen[0], ErrRefused) {
		t.Fatal("le refus n'a pas été signalé à l'observateur")
	}
	if _, err := g.Run(context.Background(), cmd("terraform", "validate", "-no-color")); err != nil || len(fake.Calls) != 1 {
		t.Fatalf("la commande permise aurait dû passer : %v", err)
	}
}

// Garde-fou — exécution : les arguments ne sont jamais interprétés par un shell.
func TestGuardrailExecPassesArgumentsLiterally(t *testing.T) {
	hostile := `a"; echo pirate; $(id) ` + "`id`" + ` && rm -rf /`
	res, err := Exec{}.Run(context.Background(), Command{Bin: "printf", Args: []string{"%s", hostile}, Dir: t.TempDir()})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("printf : %v (code %d)", err, res.ExitCode)
	}
	if res.Stdout != hostile {
		t.Fatalf("l'argument a été interprété : %q", res.Stdout)
	}
}

func TestExecGivesAMinimalEnvironment(t *testing.T) {
	t.Setenv("PORTAL_TEST_SECRET", "ne-doit-pas-fuiter")
	res, err := Exec{}.Run(context.Background(), Command{Bin: "env", Dir: t.TempDir(), Env: map[string]string{"TF_IN_AUTOMATION": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Stdout, "PORTAL_TEST_SECRET") {
		t.Fatal("l'environnement du portail a fuité vers la commande")
	}
	if !strings.Contains(res.Stdout, "TF_IN_AUTOMATION=1") {
		t.Fatal("la variable demandée n'a pas été transmise")
	}
}

func TestExecReportsExitCodeWithoutError(t *testing.T) {
	res, err := Exec{}.Run(context.Background(), Command{Bin: "false", Dir: t.TempDir()})
	if err != nil || res.ExitCode != 1 {
		t.Fatalf("attendu code 1 sans erreur, obtenu %d, %v", res.ExitCode, err)
	}
	if _, err := (Exec{}).Run(context.Background(), Command{Bin: "binaire-qui-n-existe-pas", Dir: t.TempDir()}); err == nil {
		t.Fatal("un binaire absent doit rendre une erreur")
	}
}

// Borne de ressources — délai : à l'échéance, la commande ET ses enfants sont
// tués. Sans groupe de processus, le `sleep` lancé par le shell survivrait.
func TestExecKillsTheWholeProcessGroupOnTimeout(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "enfant.pid")
	// Le shell n'est ici qu'un moyen de fabriquer un enfant ; Exec est appelé
	// sans la liste blanche, qui le refuserait.
	script := `sleep 300 & echo $! > "$1"; wait`
	start := time.Now()
	res, err := Exec{Timeout: 300 * time.Millisecond}.Run(context.Background(), Command{Bin: "sh", Args: []string{"-c", script, "sh", pidFile}, Dir: dir})
	if !errors.Is(err, ErrTimeout) || res.ExitCode != -1 {
		t.Fatalf("attendu ErrTimeout, obtenu %v (code %d)", err, res.ExitCode)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("la commande n'a pas été tuée à l'échéance : %s", elapsed)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("l'enfant %d a survécu à l'échéance", pid)
}

func TestExecKillsTheCommandWhenTheContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	_, err := Exec{}.Run(ctx, Command{Bin: "sleep", Args: []string{"300"}, Dir: t.TempDir()})
	if err == nil || errors.Is(err, ErrTimeout) || time.Since(start) > 5*time.Second {
		t.Fatalf("attendu une annulation rapide, obtenu %v après %s", err, time.Since(start))
	}
}

// Borne de ressources — mémoire : la sortie gardée est plafonnée.
func TestExecCapsTheOutputKeptInMemory(t *testing.T) {
	res, err := Exec{}.Run(context.Background(), Command{Bin: "head", Args: []string{"-c", "9000000", "/dev/zero"}, Dir: t.TempDir()})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("head : %v (code %d)", err, res.ExitCode)
	}
	if len(res.Stdout) != maxOutput || !res.Truncated {
		t.Fatalf("sortie de %d octets, tronquée=%v ; attendu %d octets tronqués", len(res.Stdout), res.Truncated, maxOutput)
	}
}
