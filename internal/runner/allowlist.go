package runner

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// Matcher accepte ou refuse un argument.
type Matcher func(arg string) bool

// Rule décrit une forme de commande permise : un binaire, une suite fixe
// d'arguments, puis éventuellement une suite libre d'arguments du même genre.
type Rule struct {
	Bin  string
	Args []Matcher
	// Rest, s'il est posé, accepte un ou plusieurs arguments de plus.
	Rest Matcher
	// Why dit à quoi sert la règle. Il sert à la documentation et aux messages.
	Why string
}

// Allowlist est la liste complète de ce que le portail a le droit de lancer.
type Allowlist struct {
	Rules []Rule
	// Roots : les dossiers de travail permis.
	Roots []string
	// EnvKeys : les variables d'environnement qu'une commande peut recevoir.
	EnvKeys map[string]bool
}

// Paths rassemble les emplacements que la liste blanche doit connaître.
type Paths struct {
	// DataDir : dossier des données d'exécution (plans, clone GitOps).
	DataDir string
	// PolicyDir : dossier des politiques Rego.
	PolicyDir string
	// CloneDir : clone local du dépôt GitOps, le seul dossier où git travaille.
	CloneDir string
	// GitRepoURL : adresse du dépôt GitOps, la seule que git peut cloner.
	GitRepoURL string
	// GitBranch : la seule branche lue et poussée.
	GitBranch string
	// ArgoApp : la seule application ArgoCD que le portail peut synchroniser.
	ArgoApp string
	// ArgoServer : adresse du serveur ArgoCD.
	ArgoServer string
}

var (
	shaRe      = regexp.MustCompile(`^[0-9a-f]{40}$`)
	parentRe   = regexp.MustCompile(`^[0-9a-f]{40}~1$`)
	relPathRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{0,200}$`)
	rego       = regexp.MustCompile(`^[a-z][a-z0-9_]{0,40}$`)
	secondsRe  = regexp.MustCompile(`^[0-9]{1,4}$`)
	messageMax = 500
)

// Lit n'accepte qu'une valeur exacte.
func Lit(want string) Matcher { return func(a string) bool { return a == want } }

// Re accepte ce qui correspond entièrement au motif.
func Re(re *regexp.Regexp) Matcher { return func(a string) bool { return re.MatchString(a) } }

// Under accepte un chemin absolu, propre, situé sous l'une des racines.
func Under(roots ...string) Matcher {
	return func(a string) bool { return isUnder(a, roots) }
}

func isUnder(path string, roots []string) bool {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		if path == root || strings.HasPrefix(path, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// relPath accepte un chemin relatif simple, sans « .. » ni tiret initial.
func relPath(a string) bool {
	return relPathRe.MatchString(a) && !strings.Contains(a, "..")
}

// message accepte le texte d'un commit : borné, sans retour chariot isolé ni octet nul.
func message(a string) bool {
	return a != "" && len(a) <= messageMax && !strings.HasPrefix(a, "-") && !strings.ContainsAny(a, "\x00\r")
}

// NewAllowlist construit la liste blanche. C'est le seul inventaire des
// commandes du portail : pour savoir ce qu'il peut faire, il suffit de lire
// cette fonction.
func NewAllowlist(p Paths) *Allowlist {
	data := Under(p.DataDir)
	policy := Under(p.PolicyDir)
	clone := Lit(p.CloneDir)
	branch := Lit(p.GitBranch)
	lits := func(args ...string) []Matcher {
		out := make([]Matcher, len(args))
		for i, a := range args {
			out[i] = Lit(a)
		}
		return out
	}
	git := func(why string, args ...Matcher) Rule {
		return Rule{Bin: "git", Args: append([]Matcher{Lit("-C"), clone}, args...), Why: why}
	}

	rules := []Rule{
		// Terraform : jamais `destroy`, jamais `-auto-approve`, jamais de plan implicite.
		{Bin: "terraform", Args: lits("fmt", "-check", "-diff", "-no-color"), Why: "vérifier la mise en forme"},
		{Bin: "terraform", Args: lits("init", "-input=false", "-no-color", "-lockfile=readonly"), Why: "installer les providers épinglés"},
		{Bin: "terraform", Args: lits("validate", "-no-color"), Why: "valider la configuration"},
		{Bin: "terraform", Args: lits("plan", "-input=false", "-no-color", "-lock-timeout=30s", "-out=tfplan"), Why: "calculer le plan et l'enregistrer"},
		{Bin: "terraform", Args: lits("show", "-json", "tfplan"), Why: "lire le plan en JSON"},
		{Bin: "terraform", Args: lits("show", "-no-color", "tfplan"), Why: "lire le plan en clair"},
		{Bin: "terraform", Args: lits("apply", "-input=false", "-no-color", "-lock-timeout=30s", "tfplan"), Why: "appliquer le plan enregistré, et lui seul"},

		// Analyse statique.
		{Bin: "tfsec", Args: lits(".", "--format", "json", "--no-color", "--soft-fail", "--no-module-downloads"), Why: "analyser le code Terraform"},
		{Bin: "conftest", Args: []Matcher{Lit("test"), Lit("--no-color"), Lit("--output"), Lit("json"), Lit("--policy"), policy, Lit("--namespace"), Re(rego), Lit("--data"), data}, Rest: data, Why: "évaluer les politiques OPA"},

		// Git : un seul dépôt, une seule branche, jamais de --force.
		{Bin: "git", Args: []Matcher{Lit("clone"), Lit("--quiet"), Lit("--branch"), branch, Lit("--"), Lit(p.GitRepoURL), clone}, Why: "cloner le dépôt GitOps"},
		git("récupérer la branche", Lit("fetch"), Lit("--quiet"), Lit("origin"), branch),
		git("aligner le clone sur le dépôt", Lit("reset"), Lit("--quiet"), Lit("--hard"), Lit("origin/"+p.GitBranch)),
		git("lire le commit courant", Lit("rev-parse"), Lit("HEAD")),
		git("indexer les manifestes rendus", Lit("add"), Lit("--"), relPath),
		git("enregistrer le commit", Lit("commit"), Lit("--quiet"), Lit("-m"), message),
		git("préparer l'annulation d'un commit", Lit("diff"), Lit("--no-color"), Re(shaRe), Re(parentRe)),
		git("annuler un commit par un commit inverse", Lit("revert"), Lit("--no-edit"), Re(shaRe)),
		git("pousser la branche", Lit("push"), Lit("--quiet"), Lit("origin"), Lit("HEAD:"+p.GitBranch)),

		// ArgoCD : synchroniser une application, rien d'autre.
		{Bin: "argocd", Args: []Matcher{Lit("app"), Lit("sync"), Lit(p.ArgoApp), Lit("--prune"), Lit("--timeout"), Re(secondsRe), Lit("--server"), Lit(p.ArgoServer), Re(regexp.MustCompile(`^--(plaintext|insecure)$`))}, Why: "demander la synchronisation à ArgoCD"},
		{Bin: "argocd", Args: []Matcher{Lit("app"), Lit("wait"), Lit(p.ArgoApp), Lit("--sync"), Lit("--health"), Lit("--timeout"), Re(secondsRe), Lit("--server"), Lit(p.ArgoServer), Re(regexp.MustCompile(`^--(plaintext|insecure)$`))}, Why: "attendre que l'application soit saine"},
	}
	return &Allowlist{
		Rules: rules,
		Roots: []string{p.DataDir},
		EnvKeys: map[string]bool{
			"TF_IN_AUTOMATION": true, "TF_PLUGIN_CACHE_DIR": true, "TF_PLUGIN_CACHE_MAY_BREAK_DEPENDENCY_LOCK_FILE": true,
			"CHECKPOINT_DISABLE": true, "KUBE_CONFIG_PATH": true, "TF_CLI_CONFIG_FILE": true,
			"GIT_AUTHOR_NAME": true, "GIT_AUTHOR_EMAIL": true, "GIT_COMMITTER_NAME": true, "GIT_COMMITTER_EMAIL": true,
			"GIT_CONFIG_GLOBAL": true, "GIT_CONFIG_NOSYSTEM": true, "GIT_TERMINAL_PROMPT": true,
			"ARGOCD_AUTH_TOKEN": true,
		},
	}
}

// Check refuse toute commande qui ne correspond à aucune règle.
func (a *Allowlist) Check(cmd Command) error {
	if cmd.Bin == "" || strings.ContainsAny(cmd.Bin, `/\ `) {
		return fmt.Errorf("binaire refusé : %q", cmd.Bin)
	}
	if !isUnder(cmd.Dir, a.Roots) {
		return fmt.Errorf("dossier de travail hors du dossier de données : %q", cmd.Dir)
	}
	for k := range cmd.Env {
		if !a.EnvKeys[k] {
			return fmt.Errorf("variable d'environnement refusée : %s", k)
		}
	}
	known := false
	for _, r := range a.Rules {
		if r.Bin != cmd.Bin {
			continue
		}
		known = true
		if r.matches(cmd.Args) {
			return nil
		}
	}
	if !known {
		return fmt.Errorf("binaire hors liste : %s", cmd.Bin)
	}
	return fmt.Errorf("arguments hors liste pour %s", cmd.Bin)
}

func (r Rule) matches(args []string) bool {
	if len(args) < len(r.Args) {
		return false
	}
	if r.Rest == nil && len(args) != len(r.Args) {
		return false
	}
	if r.Rest != nil && len(args) == len(r.Args) {
		return false
	}
	for i, m := range r.Args {
		if !m(args[i]) {
			return false
		}
	}
	for _, extra := range args[len(r.Args):] {
		if !r.Rest(extra) {
			return false
		}
	}
	return true
}
