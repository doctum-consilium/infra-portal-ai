// Package gitops porte la voie GitOps : le portail écrit des manifestes dans
// un dépôt Git, puis demande à ArgoCD de synchroniser. Il ne parle jamais à
// l'API Kubernetes.
package gitops

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/doctum-consilium/infra-portal-ai/internal/model"
	"github.com/doctum-consilium/infra-portal-ai/internal/runner"
)

// Repo est le clone de travail du dépôt GitOps.
type Repo struct {
	Runner      runner.Runner
	URL         string
	Branch      string
	CloneDir    string
	AuthorName  string
	AuthorEmail string
}

// env isole git de la configuration du poste : ni hooks, ni alias, ni invite.
func (r *Repo) env() map[string]string {
	return map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_TERMINAL_PROMPT": "0",
		"GIT_AUTHOR_NAME": r.AuthorName, "GIT_AUTHOR_EMAIL": r.AuthorEmail,
		"GIT_COMMITTER_NAME": r.AuthorName, "GIT_COMMITTER_EMAIL": r.AuthorEmail,
	}
}

func (r *Repo) git(ctx context.Context, args ...string) (string, error) {
	full := append([]string{"-C", r.CloneDir}, args...)
	return r.run(ctx, r.CloneDir, full)
}

func (r *Repo) run(ctx context.Context, dir string, args []string) (string, error) {
	res, err := r.Runner.Run(ctx, runner.Command{Bin: "git", Args: args, Dir: dir, Env: r.env()})
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("git %s : %s", verb(args), strings.TrimSpace(res.Stderr+"\n"+res.Stdout))
	}
	return res.Stdout, nil
}

func verb(args []string) string {
	if len(args) > 2 && args[0] == "-C" {
		return args[2]
	}
	return args[0]
}

// Refresh aligne le clone sur la branche distante et rend le commit courant.
// Le clone est créé au premier appel.
func (r *Repo) Refresh(ctx context.Context) (string, error) {
	if _, err := os.Stat(filepath.Join(r.CloneDir, ".git")); os.IsNotExist(err) {
		parent := filepath.Dir(r.CloneDir)
		if _, err := r.run(ctx, parent, []string{"clone", "--quiet", "--branch", r.Branch, "--", r.URL, r.CloneDir}); err != nil {
			return "", err
		}
	}
	if _, err := r.git(ctx, "fetch", "--quiet", "origin", r.Branch); err != nil {
		return "", err
	}
	if _, err := r.git(ctx, "reset", "--quiet", "--hard", "origin/"+r.Branch); err != nil {
		return "", err
	}
	return r.Head(ctx)
}

// Head rend le commit courant du clone.
func (r *Repo) Head(ctx context.Context) (string, error) {
	out, err := r.git(ctx, "rev-parse", "HEAD")
	return strings.TrimSpace(out), err
}

// Diff compare des fichiers rendus à ceux du clone, sous path. Il ne touche
// à rien. Le résumé compte les fichiers ajoutés et modifiés.
func (r *Repo) Diff(path string, files map[string]string) (string, model.PlanSummary, error) {
	var b strings.Builder
	var sum model.PlanSummary
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rel := filepath.Join(path, name)
		// Défense en profondeur : même validé en amont, un chemin ne sort jamais du clone.
		if !filepath.IsLocal(rel) {
			return "", sum, fmt.Errorf("chemin refusé hors du dépôt : %q", rel)
		}
		old, err := os.ReadFile(filepath.Join(r.CloneDir, rel)) // #nosec G304 -- chemin issu de paramètres validés
		from := "a/" + rel
		switch {
		case os.IsNotExist(err):
			sum.Add++
			from = "/dev/null"
		case err != nil:
			return "", sum, err
		case string(old) == files[name]:
			continue
		default:
			sum.Change++
		}
		text, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
			A: difflib.SplitLines(string(old)), B: difflib.SplitLines(files[name]),
			FromFile: from, ToFile: "b/" + rel, Context: 3,
		})
		if err != nil {
			return "", sum, err
		}
		b.WriteString(text)
	}
	return b.String(), sum, nil
}

// Commit écrit les fichiers sous path, les enregistre et pousse la branche.
// Il rend le commit créé. En cas d'échec, le clone est remis sur la branche
// distante au prochain Refresh.
func (r *Repo) Commit(ctx context.Context, path string, files map[string]string, message string) (string, error) {
	dir := filepath.Join(r.CloneDir, path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			return "", err
		}
	}
	if _, err := r.git(ctx, "add", "--", path); err != nil {
		return "", err
	}
	if _, err := r.git(ctx, "commit", "--quiet", "-m", message); err != nil {
		return "", err
	}
	return r.push(ctx)
}

// RevertPreview montre ce qu'annuler un commit changerait : le diff inverse.
func (r *Repo) RevertPreview(ctx context.Context, sha string) (string, model.PlanSummary, error) {
	out, err := r.git(ctx, "diff", "--no-color", sha, sha+"~1")
	if err != nil {
		return "", model.PlanSummary{}, err
	}
	return out, SummarizeDiff(out), nil
}

// Revert annule un commit par un commit inverse (l'historique n'est jamais
// réécrit), pousse, et rend le nouveau commit.
func (r *Repo) Revert(ctx context.Context, sha string) (string, error) {
	if _, err := r.git(ctx, "revert", "--no-edit", sha); err != nil {
		return "", err
	}
	return r.push(ctx)
}

func (r *Repo) push(ctx context.Context) (string, error) {
	head, err := r.Head(ctx)
	if err != nil {
		return "", err
	}
	if _, err := r.git(ctx, "push", "--quiet", "origin", "HEAD:"+r.Branch); err != nil {
		return "", err
	}
	return head, nil
}

// SummarizeDiff compte les fichiers ajoutés, modifiés et supprimés d'un diff git.
func SummarizeDiff(diff string) model.PlanSummary {
	var s model.PlanSummary
	for _, line := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			s.Change++
		case strings.HasPrefix(line, "new file mode"):
			s.Change--
			s.Add++
		case strings.HasPrefix(line, "deleted file mode"):
			s.Change--
			s.Destroy++
		}
	}
	return s
}

// Argo demande une synchronisation à ArgoCD par sa ligne de commande.
type Argo struct {
	Runner runner.Runner
	App    string
	Server string
	// Token : jeton du compte ArgoCD du portail. Il passe par
	// l'environnement, jamais par les arguments : il n'apparaît donc ni dans
	// la liste des processus ni dans le journal d'audit.
	Token string
	// Plaintext : vrai si le serveur ArgoCD écoute sans TLS (démo locale).
	Plaintext      bool
	TimeoutSeconds int
	// Dir : dossier de travail de la commande.
	Dir string
}

// Enabled dit si une synchronisation ArgoCD est configurée.
func (a *Argo) Enabled() bool { return a != nil && a.Server != "" }

// Sync lance `argocd app sync` puis attend que l'application soit saine.
func (a *Argo) Sync(ctx context.Context) (string, error) {
	transport := "--insecure"
	if a.Plaintext {
		transport = "--plaintext"
	}
	timeout := fmt.Sprint(a.TimeoutSeconds)
	env := map[string]string{"ARGOCD_AUTH_TOKEN": a.Token}
	for _, args := range [][]string{
		{"app", "sync", a.App, "--prune", "--timeout", timeout, "--server", a.Server, transport},
		{"app", "wait", a.App, "--sync", "--health", "--timeout", timeout, "--server", a.Server, transport},
	} {
		res, err := a.Runner.Run(ctx, runner.Command{Bin: "argocd", Args: args, Dir: a.Dir, Env: env})
		if err != nil {
			return "", err
		}
		if res.ExitCode != 0 {
			return "", fmt.Errorf("argocd %s %s : %s", args[0], args[1], lastLines(res.Stderr+"\n"+res.Stdout, 5))
		}
	}
	return "synchronisé par ArgoCD (application " + a.App + ")", nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
