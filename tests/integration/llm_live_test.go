//go:build live

// Test facultatif contre un vrai modèle, par une API compatible OpenAI.
// Il n'est pas lancé en CI : il demande un modèle joignable.
//
//	LLM_BASE_URL=http://localhost:11434/v1 LLM_MODEL=qwen3:14b \
//	  go test -tags live -count=1 -v -run TestLiveModel ./tests/integration/
package integration

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/doctum-consilium/infra-portal-ai/internal/catalog"
	"github.com/doctum-consilium/infra-portal-ai/internal/llm"
)

// Un vrai modèle doit rendre, pour chaque phrase, le bon module et des
// paramètres que le schéma accepte. S'il ajoute du texte ou du code, la
// lecture stricte refuse sa réponse : le test échoue alors, et c'est voulu.
func TestLiveModelProposesValidModuleAndParams(t *testing.T) {
	base, model := os.Getenv("LLM_BASE_URL"), os.Getenv("LLM_MODEL")
	if base == "" || model == "" {
		t.Skip("LLM_BASE_URL et LLM_MODEL ne sont pas posés")
	}
	cat, err := catalog.Load(filepath.Join("..", "..", "catalog"))
	if err != nil {
		t.Fatal(err)
	}
	client := &llm.OpenAI{BaseURL: base, Model: model, APIKey: os.Getenv("LLM_API_KEY"), Client: &http.Client{Timeout: 5 * time.Minute}}
	cases := map[string]string{
		"Crée un namespace pour l'équipe paiement avec 4 CPU et 8 Go de mémoire":                                                "team-namespace",
		"Déploie l'application vitrine de l'équipe paiement avec l'image nginxinc/nginx-unprivileged:1.29-alpine en 3 réplicas": "web-app",
		"Enregistre le service api de l'équipe paiement dans l'inventaire, criticité critical, propriétaire lea@example.com":    "service-record",
	}
	for text, want := range cases {
		proposal, err := client.Interpret(context.Background(), text, cat)
		if err != nil {
			t.Errorf("%q : %v", text, err)
			continue
		}
		t.Logf("%q -> %s %v", text, proposal.Module, proposal.Params)
		if proposal.Module != want {
			t.Errorf("%q : module %q, attendu %q", text, proposal.Module, want)
			continue
		}
		m, _ := cat.Get(proposal.Module)
		if _, errs := m.Validate(proposal.Params); errs != nil {
			t.Errorf("%q : paramètres refusés par le schéma : %v", text, errs)
		}
	}
}
