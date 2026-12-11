package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/doctum-consilium/infra-portal-ai/internal/model"
	"github.com/doctum-consilium/infra-portal-ai/internal/runner"
)

const planJSONSample = `{"resource_changes":[
 {"address":"a","change":{"actions":["create"]}},
 {"address":"b","change":{"actions":["update"]}},
 {"address":"c","change":{"actions":["delete","create"]}},
 {"address":"d","change":{"actions":["no-op"]}}]}`

func TestSummarizeCountsCreateUpdateAndDelete(t *testing.T) {
	s, err := Summarize([]byte(planJSONSample))
	if err != nil {
		t.Fatal(err)
	}
	if s != (model.PlanSummary{Add: 2, Change: 1, Destroy: 1}) {
		t.Fatalf("résumé inattendu : %+v", s)
	}
	if _, err := Summarize([]byte("pas du JSON")); err == nil {
		t.Fatal("un plan illisible doit rendre une erreur")
	}
}

func TestParseTfsecMapsSeverities(t *testing.T) {
	report := `{"results":[
	 {"rule_id":"AVD-1","long_id":"kubernetes-network-no-public-ingress","severity":"HIGH","description":"Ingress public","resource":"x.y"},
	 {"rule_id":"AVD-2","long_id":"general-secrets","severity":"CRITICAL","description":"Secret en clair","resource":"x.z"},
	 {"rule_id":"AVD-3","severity":"LOW","description":"Détail","resource":"x.w"}]}`
	findings, err := ParseTfsec([]byte(report))
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 3 || findings[0].Severity != model.SeverityBlocking || findings[1].Severity != model.SeverityBlocking || findings[2].Severity != model.SeverityWarning {
		t.Fatalf("sévérités inattendues : %+v", findings)
	}
	if findings[2].Rule != "AVD-3" || !HasBlocking(findings) {
		t.Fatalf("règle ou blocage inattendu : %+v", findings)
	}
	if none, err := ParseTfsec([]byte(`{"results":null}`)); err != nil || len(none) != 0 || HasBlocking(none) {
		t.Fatalf("un rapport vide doit donner zéro constat : %v", err)
	}
}

func TestParseConftestSeparatesDenyAndWarn(t *testing.T) {
	report := `[{"filename":"/data/requests/x/plan.json","namespace":"terraform","successes":3,
	 "failures":[{"msg":"Le plan détruit a.","metadata":{"rule":"no-destroy"}}],
	 "warnings":[{"msg":"Quota large.","metadata":{"rule":"large-quota"}}]}]`
	findings, err := ParseConftest([]byte(report))
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 2 || findings[0].Rule != "no-destroy" || findings[0].Severity != model.SeverityBlocking || findings[1].Severity != model.SeverityWarning || findings[0].Resource != "plan.json" {
		t.Fatalf("constats inattendus : %+v", findings)
	}
}

func TestPlanStopsAtTheFirstFailingStep(t *testing.T) {
	fake := &runner.Fake{Handler: func(cmd runner.Command) (runner.Result, error) {
		if cmd.Args[0] == "validate" {
			return runner.Result{ExitCode: 1, Stderr: "Error: Unsupported argument"}, nil
		}
		return runner.Result{}, nil
	}}
	tf := &Terraform{Runner: fake}
	res := tf.Plan(context.Background(), t.TempDir())
	if res.OK || len(res.Steps) != 3 {
		t.Fatalf("la chaîne aurait dû s'arrêter à validate : %+v", res.Steps)
	}
	last := res.Steps[2]
	if last.OK || !strings.Contains(last.Output, "Unsupported argument") {
		t.Fatalf("l'erreur de validate doit être gardée : %+v", last)
	}
	if fake.Count("terraform plan") != 0 {
		t.Fatal("plan ne doit pas être lancé après un validate en échec")
	}
}

func TestPlanRunsTheSixCommandsInOrderAndNeverApplies(t *testing.T) {
	fake := &runner.Fake{Handler: func(cmd runner.Command) (runner.Result, error) {
		if cmd.Args[0] == "show" && cmd.Args[1] == "-json" {
			return runner.Result{Stdout: planJSONSample}, nil
		}
		return runner.Result{Stdout: "ok"}, nil
	}}
	dir := t.TempDir()
	tf := &Terraform{Runner: fake, PluginCacheDir: "/cache", ClusterAccessFile: "/acces/cluster.yaml"}
	res := tf.Plan(context.Background(), dir)
	if !res.OK {
		t.Fatalf("plan en échec : %+v", res.Steps)
	}
	want := []string{"terraform fmt -check", "terraform init", "terraform validate", "terraform plan", "terraform show -json", "terraform show -no-color"}
	lines := fake.Lines()
	if len(lines) != len(want) {
		t.Fatalf("commandes inattendues : %v", lines)
	}
	for i, prefix := range want {
		if !strings.HasPrefix(lines[i], prefix) {
			t.Errorf("commande %d : %q ne commence pas par %q", i, lines[i], prefix)
		}
	}
	if fake.Calls[3].Env["KUBE_CONFIG_PATH"] != "/acces/cluster.yaml" || fake.Calls[3].Env["TF_PLUGIN_CACHE_DIR"] != "/cache" {
		t.Fatalf("environnement inattendu : %v", fake.Calls[3].Env)
	}
	if _, err := os.Stat(filepath.Join(dir, "plan.json")); err != nil {
		t.Fatal("plan.json doit être écrit pour conftest")
	}
}

func TestConftestTreatsExitCodeOneAsFindingsAndTwoAsFailure(t *testing.T) {
	dir := t.TempDir()
	code := 1
	fake := &runner.Fake{Handler: func(runner.Command) (runner.Result, error) {
		return runner.Result{ExitCode: code, Stdout: `[{"filename":"plan.json","failures":[{"msg":"non","metadata":{"rule":"r"}}]}]`}, nil
	}}
	s := &Scanner{Runner: fake, PolicyDir: "/policies", AllowDestroy: true}
	step, findings := s.Conftest(context.Background(), dir, "terraform", "plan.json")
	if !step.OK || len(findings) != 1 {
		t.Fatalf("code 1 = constats, pas une panne : %+v %+v", step, findings)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "policy-data.json"))
	if string(data) != `{"portal":{"allow_destroy":true}}` {
		t.Fatalf("données de politique inattendues : %s", data)
	}
	code = 2
	if step, _ := s.Conftest(context.Background(), dir, "terraform", "plan.json"); step.OK {
		t.Fatal("un code 2 est une panne de conftest")
	}
}

func TestTfsecFailureIsReportedAsAFailedStep(t *testing.T) {
	fake := &runner.Fake{Handler: func(runner.Command) (runner.Result, error) {
		return runner.Result{Stdout: "pas du JSON"}, nil
	}}
	if step, _ := (&Scanner{Runner: fake}).Tfsec(context.Background(), t.TempDir()); step.OK {
		t.Fatal("un rapport illisible doit faire échouer l'étape")
	}
}
