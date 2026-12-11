package api

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/doctum-consilium/infra-portal-ai/internal/audit"
	"github.com/doctum-consilium/infra-portal-ai/internal/model"
	"github.com/doctum-consilium/infra-portal-ai/internal/portal"
	"github.com/doctum-consilium/infra-portal-ai/internal/version"
)

// do envoie une requête avec les en-têtes donnés et rend le code, les
// en-têtes de réponse et le corps.
func do(t *testing.T, ts *httptest.Server, method, path, body string, headers map[string]string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(raw)
}

func behindProxy(s *Server) {
	s.UserHeader = "X-Auth-Request-Email"
	s.RequireUser = true
}

// Identité : derrière le proxy d'authentification, l'en-tête de confiance est
// réglable, une adresse e-mail est une identité, et sans elle l'API répond
// 401. L'identité se retrouve dans l'historique et dans le journal d'audit.
func TestGuardrailIdentityComesFromTheTrustedHeaderOnly(t *testing.T) {
	ts, tools := newServer(t, behindProxy)
	email := "lea.martin+infra@example.com"

	for _, headers := range []map[string]string{
		nil,
		{"X-Forwarded-User": "lea"},            // l'ancien en-tête n'est plus de confiance
		{"X-Auth-Request-Email": "lea martin"}, // une valeur invalide ne vaut pas identité
		{"X-Auth-Request-Email": "<lea@example.com>"},
	} {
		for _, route := range []string{"GET /api/catalog", "GET /api/requests", "POST /api/requests", "GET /api/audit", "GET /api/info", "GET /api/me"} {
			method, path, _ := strings.Cut(route, " ")
			if code, _, body := do(t, ts, method, path, validRequest, headers); code != http.StatusUnauthorized || !strings.Contains(body, "identité absente") {
				t.Errorf("%s avec %v : attendu 401, obtenu %d %s", route, headers, code, body)
			}
		}
	}
	if len(tools.lines) != 0 {
		t.Fatal("une requête sans identité a lancé une commande")
	}
	// Les sondes, la version et les mesures ne demandent pas d'identité : le
	// kubelet et Prometheus ne passent pas par le proxy.
	for _, path := range []string{"/healthz", "/readyz", "/version", "/metrics"} {
		if code, _, _ := do(t, ts, "GET", path, "", nil); code != http.StatusOK {
			t.Errorf("%s : attendu 200 sans identité, obtenu %d", path, code)
		}
	}

	who := map[string]string{"X-Auth-Request-Email": email, "X-Forwarded-User": "usurpateur"}
	code, _, body := do(t, ts, "POST", "/api/requests", validRequest, who)
	var planned portal.Planned
	if err := json.Unmarshal([]byte(body), &planned); err != nil || code != http.StatusCreated {
		t.Fatalf("création : %d %s", code, body)
	}
	if planned.Request.Requester != email {
		t.Fatalf("demandeur %q, attendu %q", planned.Request.Requester, email)
	}
	approver := "marc@example.com"
	code, _, body = do(t, ts, "POST", "/api/requests/"+planned.Request.ID+"/approve", `{"token":"`+planned.Token+`"}`, map[string]string{"X-Auth-Request-Email": approver})
	var applied model.Request
	if err := json.Unmarshal([]byte(body), &applied); err != nil || code != http.StatusOK || applied.Decision == nil || applied.Decision.By != approver {
		t.Fatalf("approbation : %d %s", code, body)
	}

	_, _, body = do(t, ts, "GET", "/api/audit?limit=200", "", who)
	var entries []audit.Entry
	if err := json.Unmarshal([]byte(body), &entries); err != nil {
		t.Fatal(err)
	}
	actors := map[string]string{}
	for _, e := range entries {
		actors[e.Action] = e.Actor
	}
	if actors["demande.planifiee"] != email || actors["demande.livree"] != approver {
		t.Fatalf("identités absentes du journal d'audit : %v", actors)
	}
	_, _, body = do(t, ts, "GET", "/api/me", "", who)
	if !strings.Contains(body, email) || !strings.Contains(body, `"authenticated":true`) {
		t.Fatalf("/api/me : %s", body)
	}
}

// Borne de ressources — taille du corps : au-delà de MAX_BODY_BYTES, 413, et
// rien n'est lancé.
func TestGuardrailBodyLargerThanTheLimitIsRefused(t *testing.T) {
	ts, tools := newServer(t, func(s *Server) { s.MaxBody = 2048 })
	big := `{"module":"service-record","prompt":"` + strings.Repeat("a", 4096) + `"}`
	for _, path := range []string{"/api/requests", "/api/interpret", "/api/requests/20261210-120000-abcdef/approve"} {
		if code, _, body := do(t, ts, "POST", path, big, nil); code != http.StatusRequestEntityTooLarge || !strings.Contains(body, "2048") {
			t.Errorf("%s : attendu 413, obtenu %d %s", path, code, body)
		}
	}
	if code, _, _ := do(t, ts, "POST", "/api/requests", validRequest, nil); code != http.StatusCreated {
		t.Fatalf("une demande normale doit passer : %d", code)
	}
	_, _, metrics := do(t, ts, "GET", "/metrics", "", nil)
	if !strings.Contains(metrics, `infra_portal_rejections_total{reason="corps_trop_gros"} 3`) {
		t.Fatal("les refus doivent être comptés")
	}
	if n := len(tools.lines); n == 0 || n > 10 {
		t.Fatalf("seule la demande normale doit avoir lancé des commandes : %d", n)
	}
	// Sans réglage, la borne par défaut s'applique.
	ts, _ = newServer(t)
	huge := `{"module":"service-record","prompt":"` + strings.Repeat("a", DefaultMaxBody) + `"}`
	if code, _, _ := do(t, ts, "POST", "/api/requests", huge, nil); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("borne par défaut : attendu 413, obtenu %d", code)
	}
}

// Borne de ressources — débit : chaque utilisateur a son seau. Les écritures
// au-delà reçoivent 429 et un Retry-After ; les lectures ne sont pas comptées.
func TestGuardrailRateLimitIsPerUser(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	limiter := NewLimiter(3)
	limiter.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	ts, _ := newServer(t, func(s *Server) { s.Limiter = limiter })
	lea := map[string]string{"X-Forwarded-User": "lea"}
	post := func(headers map[string]string) (int, http.Header) {
		code, h, _ := do(t, ts, "POST", "/api/requests", `{"module":"inconnu"}`, headers)
		return code, h
	}
	for i := 0; i < 3; i++ {
		if code, _ := post(lea); code != http.StatusCreated {
			t.Fatalf("écriture %d : %d", i+1, code)
		}
	}
	code, headers := post(lea)
	if code != http.StatusTooManyRequests || headers.Get("Retry-After") != "20" {
		t.Fatalf("attendu 429 et Retry-After 20, obtenu %d %q", code, headers.Get("Retry-After"))
	}
	if code, _ := post(map[string]string{"X-Forwarded-User": "marc"}); code != http.StatusCreated {
		t.Fatalf("un autre utilisateur ne doit pas être freiné : %d", code)
	}
	for i := 0; i < 10; i++ {
		if code, _, _ := do(t, ts, "GET", "/api/requests", "", lea); code != http.StatusOK {
			t.Fatalf("les lectures ne sont pas plafonnées : %d", code)
		}
	}
	mu.Lock()
	now = now.Add(20 * time.Second)
	mu.Unlock()
	if code, _ := post(lea); code != http.StatusCreated {
		t.Fatalf("après l'attente annoncée, l'écriture doit passer : %d", code)
	}
	_, _, metrics := do(t, ts, "GET", "/metrics", "", nil)
	if !strings.Contains(metrics, `infra_portal_rejections_total{reason="debit"} 1`) {
		t.Fatal("le refus doit être compté")
	}
}

func TestLimiterKeepsABoundedTable(t *testing.T) {
	if NewLimiter(0) != nil {
		t.Fatal("un débit nul désactive le limiteur")
	}
	l := NewLimiter(1)
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	l.Now = func() time.Time { return now }
	for i := 0; i < 3*maxBuckets; i++ {
		l.Allow("utilisateur-" + string(rune('a'+i%26)) + "-" + time.Duration(i).String())
		now = now.Add(time.Millisecond)
	}
	if len(l.buckets) > maxBuckets {
		t.Fatalf("la table a grossi jusqu'à %d entrées", len(l.buckets))
	}
}

// Exploitation — journaux : une ligne JSON par requête, avec méthode, chemin,
// code, durée et utilisateur. Jamais de jeton, jamais de chaîne de requête.
func TestGuardrailAccessLogIsOneJSONLinePerRequestAndNeverAToken(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	logger := slog.New(slog.NewJSONHandler(&lockedWriter{w: &buf, mu: &mu}, nil))
	ts, _ := newServer(t, func(s *Server) { s.Logger = logger })

	var planned portal.Planned
	call(t, ts, "POST", "/api/requests", validRequest, &planned)
	call(t, ts, "POST", "/api/requests/"+planned.Request.ID+"/approve", `{"token":"`+planned.Token+`"}`, nil)
	call(t, ts, "GET", "/api/audit?limit=5&jeton=valeur-sensible", "", nil)
	call(t, ts, "GET", "/healthz", "", nil)

	mu.Lock()
	out := buf.String()
	mu.Unlock()
	if strings.Contains(out, planned.Token) || strings.Contains(out, "valeur-sensible") {
		t.Fatal("un jeton ou une chaîne de requête figure dans les journaux")
	}
	type line struct {
		Msg      string `json:"msg"`
		Method   string `json:"method"`
		Path     string `json:"path"`
		Status   int    `json:"status"`
		Duration *int64 `json:"duration_ms"`
		User     string `json:"user"`
	}
	var lines []line
	for _, raw := range strings.Split(strings.TrimSpace(out), "\n") {
		var l line
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			t.Fatalf("ligne non JSON : %s", raw)
		}
		lines = append(lines, l)
	}
	// /healthz est au niveau debug : trois lignes seulement.
	if len(lines) != 3 {
		t.Fatalf("3 lignes attendues, obtenu %d :\n%s", len(lines), out)
	}
	want := []line{
		{Method: "POST", Path: "/api/requests", Status: 201, User: "lea"},
		{Method: "POST", Path: "/api/requests/" + planned.Request.ID + "/approve", Status: 200, User: "lea"},
		{Method: "GET", Path: "/api/audit", Status: 200, User: "lea"},
	}
	for i, l := range lines {
		if l.Msg != "requete" || l.Method != want[i].Method || l.Path != want[i].Path || l.Status != want[i].Status || l.User != want[i].User || l.Duration == nil {
			t.Errorf("ligne %d inattendue : %+v", i, l)
		}
	}
}

type lockedWriter struct {
	w  io.Writer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// Exploitation — sondes : /healthz dit « vivant », /readyz dit « prêt ».
func TestReadyzIsDistinctFromHealthz(t *testing.T) {
	var problems []string
	ts, _ := newServer(t, func(s *Server) { s.Ready = func() []string { return problems } })
	if code, _, _ := do(t, ts, "GET", "/readyz", "", nil); code != http.StatusOK {
		t.Fatalf("prêt attendu : %d", code)
	}
	problems = []string{"outil absent : terraform"}
	code, _, body := do(t, ts, "GET", "/readyz", "", nil)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "outil absent : terraform") {
		t.Fatalf("attendu 503 et la raison, obtenu %d %s", code, body)
	}
	if code, _, _ := do(t, ts, "GET", "/healthz", "", nil); code != http.StatusOK {
		t.Fatalf("pas prêt ne veut pas dire mort : /healthz a rendu %d", code)
	}
}

func TestReadinessChecksCatalogToolsDataDirAndShutdown(t *testing.T) {
	data := t.TempDir()
	ready := Readiness{Modules: 3, Tools: []string{"git"}, DataDir: data}
	if problems := ready.Problems(); len(problems) != 0 {
		t.Fatalf("prêt attendu : %v", problems)
	}
	if left, _ := os.ReadDir(data); len(left) != 0 {
		t.Fatal("la sonde doit effacer son fichier témoin")
	}
	stopping := true
	bad := Readiness{Modules: 0, Tools: []string{"git", "outil-qui-n-existe-pas"}, DataDir: filepath.Join(data, "absent"), Stopping: func() bool { return stopping }}
	got := strings.Join(bad.Problems(), " | ")
	for _, want := range []string{"arrêt en cours", "catalogue vide", "outil absent : outil-qui-n-existe-pas", "dossier de données non inscriptible"} {
		if !strings.Contains(got, want) {
			t.Errorf("problème attendu %q dans %q", want, got)
		}
	}
	if strings.Contains(got, "outil absent : git") {
		t.Error("git est présent")
	}
	if os.Getuid() != 0 {
		locked := filepath.Join(data, "lecture-seule")
		if err := os.Mkdir(locked, 0o500); err != nil {
			t.Fatal(err)
		}
		if problems := (Readiness{Modules: 1, DataDir: locked}).Problems(); len(problems) != 1 {
			t.Fatalf("un dossier en lecture seule doit être signalé : %v", problems)
		}
	}
}

func TestVersionEndpointReportsTheBuild(t *testing.T) {
	old := version.Get()
	version.Version, version.Commit, version.Date = "1.2.3", "abc1234", "2026-12-11T10:00:00Z"
	t.Cleanup(func() { version.Version, version.Commit, version.Date = old.Version, old.Commit, old.Date })
	ts, _ := newServer(t)
	var got version.Info
	if call(t, ts, "GET", "/version", "", &got) != 200 || got.Version != "1.2.3" || got.Commit != "abc1234" || got.Date != "2026-12-11T10:00:00Z" {
		t.Fatalf("/version inattendu : %+v", got)
	}
}

// Modules indisponibles : sans accès au cluster ni dépôt GitOps, le catalogue
// le dit (available: false, reason) et la demande est refusée avec la même
// raison, sans qu'aucune commande parte.
func TestCatalogSaysWhyAModuleIsUnavailableAndTheRequestIsRefused(t *testing.T) {
	ts, tools := newServer(t)
	_, _, body := do(t, ts, "GET", "/api/catalog", "", nil)
	var modules []struct {
		Name      string `json:"name"`
		Available *bool  `json:"available"`
		Reason    string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(body), &modules); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"service-record": "", "team-namespace": "TF_KUBECONFIG", "web-app": "GITOPS_REPO_URL"}
	for _, m := range modules {
		hint, known := want[m.Name]
		if !known || m.Available == nil {
			t.Fatalf("module inattendu : %+v", m)
		}
		if *m.Available != (hint == "") || !strings.Contains(m.Reason, hint) || (hint == "" && m.Reason != "") {
			t.Errorf("%s : available=%v reason=%q", m.Name, *m.Available, m.Reason)
		}
	}
	for module, params := range map[string]string{
		"team-namespace": `{"team":"paiement"}`,
		"web-app":        `{"team":"paiement","name":"vitrine","image":"nginxinc/nginx-unprivileged:1.29-alpine"}`,
	} {
		var planned portal.Planned
		code := call(t, ts, "POST", "/api/requests", `{"module":"`+module+`","params":`+params+`}`, &planned)
		if code != http.StatusCreated || planned.Request.Status != model.StatusRefused || planned.Token != "" {
			t.Fatalf("%s : attendu une demande refusée, obtenu %d %s", module, code, planned.Request.Status)
		}
		if len(planned.Request.Errors) != 1 || !strings.Contains(planned.Request.Errors[0], want[module]) {
			t.Errorf("%s : message peu clair : %v", module, planned.Request.Errors)
		}
	}
	if len(tools.lines) != 0 {
		t.Fatal("un module indisponible ne doit lancer aucune commande")
	}
}
