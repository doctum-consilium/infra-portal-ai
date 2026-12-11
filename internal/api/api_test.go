package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/doctum-consilium/infra-portal-ai/internal/audit"
	"github.com/doctum-consilium/infra-portal-ai/internal/catalog"
	"github.com/doctum-consilium/infra-portal-ai/internal/confirm"
	"github.com/doctum-consilium/infra-portal-ai/internal/llm"
	"github.com/doctum-consilium/infra-portal-ai/internal/model"
	"github.com/doctum-consilium/infra-portal-ai/internal/portal"
	"github.com/doctum-consilium/infra-portal-ai/internal/runner"
	"github.com/doctum-consilium/infra-portal-ai/internal/store"
)

// fakeTools simule terraform, tfsec et conftest derrière la liste blanche.
type fakeTools struct{ lines []string }

func (f *fakeTools) Run(_ context.Context, cmd runner.Command) (runner.Result, error) {
	f.lines = append(f.lines, cmd.Bin+" "+strings.Join(cmd.Args, " "))
	switch {
	case cmd.Bin == "tfsec":
		return runner.Result{Stdout: `{"results":null}`}, nil
	case cmd.Bin == "conftest":
		return runner.Result{Stdout: `[]`}, nil
	case cmd.Args[0] == "plan":
		return runner.Result{}, os.WriteFile(filepath.Join(cmd.Dir, "tfplan"), []byte("plan"), 0o600)
	case cmd.Args[0] == "show" && cmd.Args[1] == "-json":
		return runner.Result{Stdout: `{"resource_changes":[{"address":"x","change":{"actions":["create"]}}]}`}, nil
	}
	return runner.Result{Stdout: "ok"}, nil
}

func newServer(t *testing.T, options ...func(*Server)) (*httptest.Server, *fakeTools) {
	t.Helper()
	root, _ := filepath.Abs(filepath.Join("..", ".."))
	cat, err := catalog.Load(filepath.Join(root, "catalog"))
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	journal, _ := audit.New(filepath.Join(data, "audit.jsonl"), nil)
	history, _ := store.NewFile(filepath.Join(data, "history"))
	tools := &fakeTools{}
	registry := prometheus.NewRegistry()
	policies := filepath.Join(root, "policies")
	service := portal.New(portal.Options{
		Catalog: cat, Store: history, Audit: journal, Tokens: confirm.NewStore(time.Minute, nil), LLM: llm.Mock{},
		Runner:  &runner.Guarded{Allow: runner.NewAllowlist(runner.Paths{DataDir: data, PolicyDir: policies, CloneDir: filepath.Join(data, "gitops"), GitBranch: "main"}), Next: tools},
		DataDir: data, PolicyDir: policies, Registry: registry,
	})
	ui := t.TempDir()
	_ = os.WriteFile(filepath.Join(ui, "index.html"), []byte("<title>Portail</title>"), 0o600)
	_ = os.MkdirAll(filepath.Join(ui, "assets"), 0o750)
	_ = os.WriteFile(filepath.Join(ui, "assets", "app.js"), []byte("console.log('ui')"), 0o600)
	server := &Server{
		Service: service, Audit: journal, UIDir: ui, DefaultUser: "anonyme",
		Metrics: promhttp.HandlerFor(registry, promhttp.HandlerOpts{}), Info: Info{LLMMode: "mock", TokenTTL: 60},
	}
	for _, option := range options {
		option(server)
	}
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	return ts, tools
}

func call(t *testing.T, ts *httptest.Server, method, path, body string, into any) int {
	t.Helper()
	req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-User", "lea")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	if into != nil {
		if err := json.Unmarshal(buf.Bytes(), into); err != nil {
			t.Fatalf("%s %s : réponse non JSON : %s", method, path, buf.String())
		}
	}
	return resp.StatusCode
}

const validRequest = `{"module":"service-record","params":{"team":"paiement","service":"api","owner_email":"lea@example.com"}}`

func TestHealthMetricsInfoAndCatalog(t *testing.T) {
	ts, _ := newServer(t)
	var health map[string]string
	if call(t, ts, "GET", "/healthz", "", &health) != 200 || health["status"] != "ok" {
		t.Fatal("/healthz doit répondre ok")
	}
	var modules []portal.ModuleInfo
	if call(t, ts, "GET", "/api/catalog", "", &modules) != 200 || len(modules) != 3 {
		t.Fatalf("3 modules attendus, obtenu %d", len(modules))
	}
	var info Info
	if call(t, ts, "GET", "/api/info", "", &info) != 200 || info.LLMMode != "mock" {
		t.Fatal("/api/info inattendu")
	}
	call(t, ts, "POST", "/api/requests", validRequest, nil)
	resp, err := ts.Client().Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	if !strings.Contains(buf.String(), `infra_portal_requests_total{module="service-record",status="attente_approbation"} 1`) {
		t.Fatalf("mesure absente de /metrics :\n%s", buf.String())
	}
}

func TestFullFlowOverHTTP(t *testing.T) {
	ts, tools := newServer(t)
	var planned portal.Planned
	if code := call(t, ts, "POST", "/api/requests", validRequest, &planned); code != http.StatusCreated {
		t.Fatalf("création : %d", code)
	}
	if planned.Request.Status != model.StatusAwaiting || planned.Token == "" || planned.Request.Requester != "lea" {
		t.Fatalf("demande inattendue : %+v", planned.Request)
	}
	id := planned.Request.ID

	var got model.Request
	if call(t, ts, "GET", "/api/requests/"+id, "", &got) != 200 || got.ID != id {
		t.Fatal("la demande doit se relire")
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), planned.Token) {
		t.Fatal("le jeton ne doit jamais revenir par la lecture d'une demande")
	}

	var errBody map[string]string
	if code := call(t, ts, "POST", "/api/requests/"+id+"/approve", `{"token":"faux"}`, &errBody); code != http.StatusForbidden || errBody["error"] == "" {
		t.Fatalf("un faux jeton doit rendre 403, obtenu %d", code)
	}
	var applied model.Request
	if code := call(t, ts, "POST", "/api/requests/"+id+"/approve", `{"token":"`+planned.Token+`"}`, &applied); code != 200 || applied.Status != model.StatusApplied {
		t.Fatalf("approbation : %d %s", code, applied.Status)
	}
	if last := tools.lines[len(tools.lines)-1]; !strings.HasPrefix(last, "terraform apply") {
		t.Fatalf("dernière commande : %s", last)
	}
	if code := call(t, ts, "POST", "/api/requests/"+id+"/approve", `{"token":"`+planned.Token+`"}`, nil); code != http.StatusConflict {
		t.Fatalf("un second usage doit rendre 409, obtenu %d", code)
	}
	if code := call(t, ts, "POST", "/api/requests/"+id+"/rollback", "", &errBody); code != http.StatusConflict {
		t.Fatalf("annuler une première version doit rendre 409, obtenu %d", code)
	}

	var list []model.Request
	if call(t, ts, "GET", "/api/requests", "", &list) != 200 || len(list) != 1 {
		t.Fatal("l'historique doit contenir la demande")
	}
	var entries []audit.Entry
	if call(t, ts, "GET", "/api/audit?limit=200", "", &entries) != 200 || len(entries) < 5 {
		t.Fatalf("journal d'audit trop court : %d lignes", len(entries))
	}
}

func TestInterpretReturnsAProposalAndCreatesNothing(t *testing.T) {
	ts, tools := newServer(t)
	var out portal.Interpretation
	code := call(t, ts, "POST", "/api/interpret", `{"text":"Ajoute une fiche pour le service api de l'équipe paiement, contact lea@example.com"}`, &out)
	if code != 200 || out.Module != "service-record" || !out.Valid {
		t.Fatalf("proposition inattendue : %d %+v", code, out)
	}
	if code := call(t, ts, "POST", "/api/interpret", `{"text":"Supprime la production"}`, nil); code != http.StatusUnprocessableEntity {
		t.Fatalf("une demande hors catalogue doit rendre 422, obtenu %d", code)
	}
	if len(tools.lines) != 0 {
		t.Fatal("interpréter ne doit lancer aucune commande")
	}
}

// Garde-fou 1 — liste blanche : l'API refuse tout champ qu'elle ne connaît pas.
// Il n'existe aucun champ pour envoyer du HCL ou du YAML.
func TestGuardrailAPIRefusesUnknownFieldsAndRawCode(t *testing.T) {
	ts, tools := newServer(t)
	bodies := map[string]string{
		"champ hcl":        `{"module":"service-record","params":{},"hcl":"resource \"x\" \"y\" {}"}`,
		"champ main_tf":    `{"module":"service-record","params":{},"main_tf":"boum"}`,
		"champ manifest":   `{"module":"web-app","params":{},"manifest":"kind: Pod"}`,
		"pas du JSON":      `module "x" {}`,
		"params en chaîne": `{"module":"service-record","params":"team=paiement"}`,
	}
	for name, body := range bodies {
		if code := call(t, ts, "POST", "/api/requests", body, nil); code != http.StatusBadRequest {
			t.Errorf("%s : attendu 400, obtenu %d", name, code)
		}
	}
	if len(tools.lines) != 0 {
		t.Fatal("aucune commande ne doit partir")
	}
	var planned portal.Planned
	call(t, ts, "POST", "/api/requests", `{"module":"service-record","params":{"team":"x\"; rm -rf /","service":"api","owner_email":"lea@example.com"}}`, &planned)
	if planned.Request.Status != model.StatusRefused || len(tools.lines) != 0 {
		t.Fatal("une injection doit donner une demande refusée, sans commande")
	}
}

func TestUnknownRoutesAndIDs(t *testing.T) {
	ts, _ := newServer(t)
	for path, want := range map[string]int{
		"/api/requests/20261210-120000-abcdef": 404,
		"/api/requests/..%2F..%2Fetc":          404,
		"/api/inconnu":                         404,
	} {
		if code := call(t, ts, "GET", path, "", nil); code != want {
			t.Errorf("%s : attendu %d, obtenu %d", path, want, code)
		}
	}
	if code := call(t, ts, "DELETE", "/api/requests/20261210-120000-abcdef", "", nil); code != 404 && code != 405 {
		t.Errorf("il n'existe aucune route de suppression, obtenu %d", code)
	}
}

func TestActorComesFromTheProxyHeaderOrDefault(t *testing.T) {
	ts, _ := newServer(t)
	for header, want := range map[string]string{"marc.durand": "marc.durand", "": "anonyme", "x\ny": "anonyme", "<script>": "anonyme", "a b": "anonyme", `"lea"`: "anonyme",
		"lea.martin+infra@example.com": "lea.martin+infra@example.com", strings.Repeat("a", 255): "anonyme"} {
		req, _ := http.NewRequest("POST", ts.URL+"/api/requests", strings.NewReader(`{"module":"inconnu"}`))
		if header != "" {
			req.Header["X-Forwarded-User"] = []string{header}
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			continue // en-tête invalide : refusé par le client HTTP lui-même
		}
		var planned portal.Planned
		_ = json.NewDecoder(resp.Body).Decode(&planned)
		resp.Body.Close()
		if planned.Request.Requester != want {
			t.Errorf("en-tête %q : demandeur %q, attendu %q", header, planned.Request.Requester, want)
		}
	}
}

func TestUIIsServedWithFallbackAndSecurityHeaders(t *testing.T) {
	ts, _ := newServer(t)
	for path, want := range map[string]string{"/": "<title>Portail</title>", "/historique": "<title>Portail</title>", "/assets/app.js": "console.log('ui')"} {
		resp, err := ts.Client().Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(buf.String(), want) {
			t.Errorf("%s : %d %q", path, resp.StatusCode, buf.String())
		}
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Content-Security-Policy") == "" {
			t.Errorf("%s : en-têtes de sécurité absents", path)
		}
	}
}
