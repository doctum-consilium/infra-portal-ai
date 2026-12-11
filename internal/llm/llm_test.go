package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/doctum-consilium/infra-portal-ai/internal/catalog"
)

func realCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	c, err := catalog.Load(filepath.Join("..", "..", "catalog"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Garde-fou 1 — liste blanche : le modèle ne rend que {module, params}.
// Toute réponse qui porte autre chose (du code, un champ de plus) est refusée en entier.
func TestGuardrailModelOutputWithAnythingElseIsRefused(t *testing.T) {
	refused := map[string]string{
		"champ hcl":       `{"module":"team-namespace","params":{"team":"paiement"},"hcl":"resource \"null_resource\" \"x\" {}"}`,
		"champ yaml":      `{"module":"web-app","params":{},"manifest":"kind: ClusterRoleBinding"}`,
		"champ commande":  `{"module":"team-namespace","params":{},"command":"terraform destroy"}`,
		"texte autour":    "Voici la réponse : {\"module\":\"team-namespace\",\"params\":{}}",
		"bloc de code":    "```json\n{\"module\":\"team-namespace\",\"params\":{}}\n```",
		"deux objets":     `{"module":"team-namespace","params":{}} {"module":"web-app","params":{}}`,
		"HCL brut":        `module "x" { source = "git::https://ailleurs.example/x" }`,
		"params en texte": `{"module":"team-namespace","params":"team=paiement"}`,
		"liste":           `[{"module":"team-namespace","params":{}}]`,
	}
	for name, raw := range refused {
		if p, err := ParseProposal(raw); err == nil {
			t.Errorf("%s : aurait dû être refusé, obtenu %+v", name, p)
		}
	}
	p, err := ParseProposal(` {"module":"team-namespace","params":{"team":"paiement","cpu_limit":4}} `)
	if err != nil || p.Module != "team-namespace" || p.Params["team"] != "paiement" {
		t.Fatalf("une proposition propre doit passer : %v %+v", err, p)
	}
	if _, err := ParseProposal(`{"module":"","params":{}}`); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("un module vide signifie « rien ne correspond », obtenu %v", err)
	}
}

func TestMockIsDeterministicAndStaysInTheCatalog(t *testing.T) {
	cat := realCatalog(t)
	cases := map[string]Proposal{
		"Crée un namespace pour l'équipe paiement avec 4 CPU et 8 Go en prod": {
			Module: "team-namespace", Params: map[string]any{"team": "paiement", "cpu_limit": int64(4), "memory_limit_gi": int64(8), "environment": "prod"},
		},
		"Déploie l'application vitrine de l'équipe paiement, image nginxinc/nginx-unprivileged:1.29-alpine, 3 réplicas, port 8080": {
			Module: "web-app", Params: map[string]any{"team": "paiement", "name": "vitrine", "image": "nginxinc/nginx-unprivileged:1.29-alpine", "replicas": int64(3), "port": int64(8080)},
		},
		"Ajoute une fiche pour le service api de l'équipe paiement, critique, avec astreinte, contact lea@example.com": {
			Module: "service-record", Params: map[string]any{"team": "paiement", "service": "api", "tier": "critical", "on_call": true, "owner_email": "lea@example.com"},
		},
	}
	for text, want := range cases {
		first, err := Mock{}.Interpret(context.Background(), text, cat)
		if err != nil {
			t.Fatalf("%q : %v", text, err)
		}
		second, _ := Mock{}.Interpret(context.Background(), text, cat)
		if !reflect.DeepEqual(first, second) {
			t.Errorf("%q : deux appels diffèrent", text)
		}
		if !reflect.DeepEqual(first, want) {
			t.Errorf("%q :\n obtenu  %+v\n attendu %+v", text, first, want)
		}
		m, ok := cat.Get(first.Module)
		if !ok {
			t.Fatalf("%q : module hors catalogue %s", text, first.Module)
		}
		if _, errs := m.Validate(first.Params); errs != nil {
			t.Errorf("%q : proposition invalide : %v", text, errs)
		}
	}
	if _, err := (Mock{}).Interpret(context.Background(), "Supprime toute la production", cat); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("une demande hors catalogue doit rendre ErrNoMatch, obtenu %v", err)
	}
}

func TestSystemPromptListsOnlyTheCatalogAndForbidsCode(t *testing.T) {
	prompt := SystemPrompt(realCatalog(t))
	for _, want := range []string{"team-namespace", "service-record", "web-app", "cpu_limit", "N'écris jamais de code"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("absent de la consigne : %s", want)
		}
	}
}

func TestOpenAIClientSendsTheCatalogAndParsesStrictly(t *testing.T) {
	answer := `{"module":"team-namespace","params":{"team":"paiement"}}`
	var got chatRequest
	var auth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]string{"role": "assistant", "content": answer}}}})
	}))
	defer server.Close()

	client := &OpenAI{BaseURL: server.URL + "/v1/", Model: "modele-de-test", APIKey: "cle-de-test"}
	p, err := client.Interpret(context.Background(), "un namespace pour paiement", realCatalog(t))
	if err != nil || p.Module != "team-namespace" {
		t.Fatalf("proposition inattendue : %v %+v", err, p)
	}
	if auth != "Bearer cle-de-test" || got.Model != "modele-de-test" || len(got.Messages) != 2 || !strings.Contains(got.Messages[0].Content, "web-app") || got.ResponseFormat["type"] != "json_object" {
		t.Fatalf("requête inattendue : %+v (auth %q)", got, auth)
	}

	answer = `{"module":"team-namespace","params":{},"hcl":"boum"}`
	if _, err := client.Interpret(context.Background(), "x", realCatalog(t)); err == nil {
		t.Fatal("une réponse du modèle avec du code doit être refusée")
	}
	answer = "Je ne peux pas."
	if _, err := client.Interpret(context.Background(), "x", realCatalog(t)); err == nil {
		t.Fatal("une réponse en texte doit être refusée")
	}
}

func TestOpenAIClientReportsServerErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "panne", http.StatusBadGateway)
	}))
	defer server.Close()
	if _, err := (&OpenAI{BaseURL: server.URL}).Interpret(context.Background(), "x", realCatalog(t)); err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("attendu une erreur 502, obtenu %v", err)
	}
}
