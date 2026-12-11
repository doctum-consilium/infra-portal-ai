// Package pipeline enchaîne les étapes techniques d'une demande : les
// commandes Terraform, puis les analyseurs (tfsec, conftest).
package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/doctum-consilium/infra-portal-ai/internal/model"
	"github.com/doctum-consilium/infra-portal-ai/internal/runner"
)

// Terraform lance les commandes Terraform d'une demande.
type Terraform struct {
	Runner runner.Runner
	// PluginCacheDir évite de retélécharger les providers à chaque demande.
	PluginCacheDir string
	// ClusterAccessFile : fichier d'accès au cluster pour les modules qui en
	// ont besoin. Il n'est transmis qu'à Terraform, par l'environnement.
	ClusterAccessFile string
	// CLIConfigFile : configuration CLI de Terraform (TF_CLI_CONFIG_FILE).
	// Dans l'image, elle interdit tout téléchargement : seuls les
	// fournisseurs du miroir local sont installables.
	CLIConfigFile string
}

// PlanResult est ce que la planification produit.
type PlanResult struct {
	Steps    []model.Step
	OK       bool
	PlanText string
	PlanJSON string
	Summary  model.PlanSummary
}

func (t *Terraform) env() map[string]string {
	env := map[string]string{"TF_IN_AUTOMATION": "1", "CHECKPOINT_DISABLE": "1"}
	if t.PluginCacheDir != "" {
		env["TF_PLUGIN_CACHE_DIR"] = t.PluginCacheDir
	}
	if t.CLIConfigFile != "" {
		env["TF_CLI_CONFIG_FILE"] = t.CLIConfigFile
	}
	if t.ClusterAccessFile != "" {
		env["KUBE_CONFIG_PATH"] = t.ClusterAccessFile
	}
	return env
}

func (t *Terraform) step(ctx context.Context, dir, name string, args ...string) (model.Step, runner.Result) {
	res, err := t.Runner.Run(ctx, runner.Command{Bin: "terraform", Args: args, Dir: dir, Env: t.env()})
	step := model.Step{Name: name, DurationMS: res.Duration.Milliseconds()}
	switch {
	case err != nil:
		step.Output = err.Error()
	case res.ExitCode != 0:
		step.Output = strings.TrimSpace(res.Stdout + "\n" + res.Stderr)
	default:
		step.OK = true
	}
	return step, res
}

// Plan lance fmt, init, validate, plan, puis relit le plan en JSON et en
// clair. La chaîne s'arrête à la première étape en échec.
func (t *Terraform) Plan(ctx context.Context, dir string) PlanResult {
	var out PlanResult
	run := func(name string, args ...string) (runner.Result, bool) {
		step, res := t.step(ctx, dir, name, args...)
		out.Steps = append(out.Steps, step)
		return res, step.OK
	}
	if _, ok := run("terraform fmt", "fmt", "-check", "-diff", "-no-color"); !ok {
		return out
	}
	if _, ok := run("terraform init", "init", "-input=false", "-no-color", "-lockfile=readonly"); !ok {
		return out
	}
	if _, ok := run("terraform validate", "validate", "-no-color"); !ok {
		return out
	}
	if _, ok := run("terraform plan", "plan", "-input=false", "-no-color", "-lock-timeout=30s", "-out=tfplan"); !ok {
		return out
	}
	jsonRes, ok := run("plan en JSON", "show", "-json", "tfplan")
	if !ok {
		return out
	}
	textRes, ok := run("plan lisible", "show", "-no-color", "tfplan")
	if !ok {
		return out
	}
	summary, err := Summarize([]byte(jsonRes.Stdout))
	if err != nil {
		out.Steps = append(out.Steps, model.Step{Name: "lecture du plan", Output: err.Error()})
		return out
	}
	if err := os.WriteFile(filepath.Join(dir, "plan.json"), []byte(jsonRes.Stdout), 0o600); err != nil {
		out.Steps = append(out.Steps, model.Step{Name: "écriture du plan", Output: err.Error()})
		return out
	}
	out.PlanJSON, out.PlanText, out.Summary, out.OK = jsonRes.Stdout, strings.TrimSpace(textRes.Stdout), summary, true
	return out
}

// Apply applique le plan enregistré dans dir, et lui seul. Terraform refuse
// de lui-même un plan périmé (état modifié depuis la planification).
func (t *Terraform) Apply(ctx context.Context, dir string) (string, error) {
	step, res := t.step(ctx, dir, "terraform apply", "apply", "-input=false", "-no-color", "-lock-timeout=30s", "tfplan")
	output := strings.TrimSpace(res.Stdout + "\n" + res.Stderr)
	if !step.OK {
		if output == "" {
			output = step.Output
		}
		return output, fmt.Errorf("terraform apply a échoué")
	}
	return output, nil
}

type planJSON struct {
	ResourceChanges []struct {
		Address string `json:"address"`
		Change  struct {
			Actions []string `json:"actions"`
		} `json:"change"`
	} `json:"resource_changes"`
}

// Summarize compte les créations, modifications et destructions d'un plan JSON.
// Un remplacement compte pour une création et une destruction.
func Summarize(plan []byte) (model.PlanSummary, error) {
	var p planJSON
	if err := json.Unmarshal(plan, &p); err != nil {
		return model.PlanSummary{}, fmt.Errorf("plan JSON illisible : %w", err)
	}
	var s model.PlanSummary
	for _, rc := range p.ResourceChanges {
		for _, a := range rc.Change.Actions {
			switch a {
			case "create":
				s.Add++
			case "update":
				s.Change++
			case "delete":
				s.Destroy++
			}
		}
	}
	return s, nil
}
