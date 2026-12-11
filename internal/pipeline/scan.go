package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/doctum-consilium/infra-portal-ai/internal/model"
	"github.com/doctum-consilium/infra-portal-ai/internal/runner"
)

// Scanner lance les analyseurs.
type Scanner struct {
	Runner runner.Runner
	// PolicyDir contient un sous-dossier de politiques Rego par voie :
	// `terraform` et `kubernetes`.
	PolicyDir string
	// AllowDestroy est la dérogation : une destruction devient un
	// avertissement au lieu d'un constat bloquant.
	AllowDestroy bool
}

type tfsecReport struct {
	Results []struct {
		RuleID      string `json:"rule_id"`
		LongID      string `json:"long_id"`
		Severity    string `json:"severity"`
		Description string `json:"description"`
		Resource    string `json:"resource"`
	} `json:"results"`
}

// Tfsec analyse le code Terraform du dossier. Les sévérités CRITICAL et HIGH
// sont bloquantes, les autres sont des avertissements.
func (s *Scanner) Tfsec(ctx context.Context, dir string) (model.Step, []model.Finding) {
	res, err := s.Runner.Run(ctx, runner.Command{
		Bin: "tfsec", Dir: dir,
		Args: []string{".", "--format", "json", "--no-color", "--soft-fail", "--no-module-downloads"},
	})
	step := model.Step{Name: "tfsec", DurationMS: res.Duration.Milliseconds()}
	if err != nil {
		step.Output = err.Error()
		return step, nil
	}
	if res.ExitCode != 0 {
		step.Output = strings.TrimSpace(res.Stdout + "\n" + res.Stderr)
		return step, nil
	}
	findings, err := ParseTfsec([]byte(res.Stdout))
	if err != nil {
		step.Output = err.Error()
		return step, nil
	}
	step.OK = true
	return step, findings
}

// ParseTfsec lit le rapport JSON de tfsec.
func ParseTfsec(report []byte) ([]model.Finding, error) {
	var r tfsecReport
	if err := json.Unmarshal(report, &r); err != nil {
		return nil, fmt.Errorf("rapport tfsec illisible : %w", err)
	}
	var out []model.Finding
	for _, x := range r.Results {
		sev := model.SeverityWarning
		if x.Severity == "CRITICAL" || x.Severity == "HIGH" {
			sev = model.SeverityBlocking
		}
		rule := x.LongID
		if rule == "" {
			rule = x.RuleID
		}
		out = append(out, model.Finding{Source: "tfsec", Rule: rule, Severity: sev, Message: x.Description, Resource: x.Resource})
	}
	return out, nil
}

type conftestReport []struct {
	Filename string           `json:"filename"`
	Failures []conftestResult `json:"failures"`
	Warnings []conftestResult `json:"warnings"`
}

type conftestResult struct {
	Msg      string         `json:"msg"`
	Metadata map[string]any `json:"metadata"`
}

// Conftest évalue les politiques d'une voie (`terraform` ou `kubernetes`) sur
// des fichiers du dossier de travail. Une règle `deny` est bloquante, une
// règle `warn` est un avertissement.
func (s *Scanner) Conftest(ctx context.Context, dir, namespace string, files ...string) (model.Step, []model.Finding) {
	step := model.Step{Name: "politiques OPA (" + namespace + ")"}
	dataFile := filepath.Join(dir, "policy-data.json")
	data, _ := json.Marshal(map[string]any{"portal": map[string]any{"allow_destroy": s.AllowDestroy}})
	if err := os.WriteFile(dataFile, data, 0o600); err != nil {
		step.Output = err.Error()
		return step, nil
	}
	args := []string{"test", "--no-color", "--output", "json", "--policy", filepath.Join(s.PolicyDir, namespace), "--namespace", namespace, "--data", dataFile}
	sort.Strings(files)
	for _, f := range files {
		args = append(args, filepath.Join(dir, f))
	}
	res, err := s.Runner.Run(ctx, runner.Command{Bin: "conftest", Dir: dir, Args: args})
	step.DurationMS = res.Duration.Milliseconds()
	if err != nil {
		step.Output = err.Error()
		return step, nil
	}
	// conftest sort avec 1 quand une règle `deny` répond : ce n'est pas une panne.
	if res.ExitCode != 0 && res.ExitCode != 1 {
		step.Output = strings.TrimSpace(res.Stdout + "\n" + res.Stderr)
		return step, nil
	}
	findings, err := ParseConftest([]byte(res.Stdout))
	if err != nil {
		step.Output = strings.TrimSpace(err.Error() + "\n" + res.Stderr)
		return step, nil
	}
	step.OK = true
	return step, findings
}

// ParseConftest lit le rapport JSON de conftest.
func ParseConftest(report []byte) ([]model.Finding, error) {
	var r conftestReport
	if err := json.Unmarshal(report, &r); err != nil {
		return nil, fmt.Errorf("rapport conftest illisible : %w", err)
	}
	var out []model.Finding
	add := func(file, severity string, results []conftestResult) {
		for _, x := range results {
			rule, _ := x.Metadata["rule"].(string)
			out = append(out, model.Finding{Source: "conftest", Rule: rule, Severity: severity, Message: x.Msg, Resource: filepath.Base(file)})
		}
	}
	for _, f := range r {
		add(f.Filename, model.SeverityBlocking, f.Failures)
		add(f.Filename, model.SeverityWarning, f.Warnings)
	}
	return out, nil
}

// HasBlocking dit si un constat interdit l'approbation.
func HasBlocking(findings []model.Finding) bool {
	for _, f := range findings {
		if f.Severity == model.SeverityBlocking {
			return true
		}
	}
	return false
}
