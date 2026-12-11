// Package llm traduit un texte libre en une proposition {module, paramètres}.
//
// C'est tout ce que le modèle a le droit de produire. Sa réponse est lue
// comme du JSON strict à deux champs. Tout autre champ (du HCL, du YAML, une
// commande) fait refuser la réponse entière. La proposition passe ensuite
// par la même validation de schéma qu'un formulaire.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/doctum-consilium/infra-portal-ai/internal/catalog"
)

// Proposal est la seule forme de sortie acceptée du modèle.
type Proposal struct {
	Module string         `json:"module"`
	Params map[string]any `json:"params"`
}

// Interpreter traduit un texte libre en proposition.
type Interpreter interface {
	Interpret(ctx context.Context, text string, cat *catalog.Catalog) (Proposal, error)
}

// ErrNoMatch : le modèle n'a trouvé aucun module du catalogue pour la demande.
var ErrNoMatch = errors.New("aucun module du catalogue ne correspond à cette demande")

// ParseProposal lit la réponse du modèle. Elle doit être un objet JSON avec
// exactement « module » et « params ». Rien d'autre n'est toléré.
func ParseProposal(raw string) (Proposal, error) {
	raw = strings.TrimSpace(raw)
	var p Proposal
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Proposal{}, fmt.Errorf("réponse du modèle refusée : un objet JSON {module, params} est attendu")
	}
	if dec.More() {
		return Proposal{}, fmt.Errorf("réponse du modèle refusée : texte en trop après l'objet JSON")
	}
	if p.Module == "" {
		return Proposal{}, ErrNoMatch
	}
	if p.Params == nil {
		p.Params = map[string]any{}
	}
	return p, nil
}

// SystemPrompt décrit le catalogue au modèle et lui impose le format.
func SystemPrompt(cat *catalog.Catalog) string {
	var b strings.Builder
	b.WriteString("Tu traduis une demande d'infrastructure en un choix de module.\n")
	b.WriteString("Réponds par un seul objet JSON : {\"module\": \"<nom>\", \"params\": {…}}.\n")
	b.WriteString("N'écris jamais de code, de HCL, de YAML ni de commande. N'ajoute aucun autre champ.\n")
	b.WriteString("N'utilise que les modules et paramètres ci-dessous. Si rien ne correspond, réponds {\"module\": \"\", \"params\": {}}.\n\n")
	for _, m := range cat.List() {
		schema, _ := json.Marshal(m.Params)
		fmt.Fprintf(&b, "Module %s — %s\nParamètres : %s\n\n", m.Name, m.Description, schema)
	}
	return b.String()
}

// OpenAI appelle une API compatible OpenAI (LiteLLM, Ollama, vLLM, API externe).
type OpenAI struct {
	BaseURL string
	Model   string
	APIKey  string
	Client  *http.Client
}

type chatRequest struct {
	Model          string            `json:"model"`
	Messages       []chatMessage     `json:"messages"`
	Temperature    float64           `json:"temperature"`
	ResponseFormat map[string]string `json:"response_format"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatResponse struct {
	Choices []struct {
		Message chatMessage `json:"message"`
	} `json:"choices"`
}

// Interpret envoie le texte au modèle et lit sa proposition.
func (o *OpenAI) Interpret(ctx context.Context, text string, cat *catalog.Catalog) (Proposal, error) {
	body, _ := json.Marshal(chatRequest{
		Model: o.Model,
		Messages: []chatMessage{
			{Role: "system", Content: SystemPrompt(cat)},
			{Role: "user", Content: text},
		},
		ResponseFormat: map[string]string{"type": "json_object"},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(o.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Proposal{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if o.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+o.APIKey)
	}
	client := o.Client
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return Proposal{}, fmt.Errorf("appel du modèle : %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Proposal{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return Proposal{}, fmt.Errorf("le modèle a répondu %d", resp.StatusCode)
	}
	var cr chatResponse
	if err := json.Unmarshal(data, &cr); err != nil || len(cr.Choices) == 0 {
		return Proposal{}, fmt.Errorf("réponse du modèle illisible")
	}
	return ParseProposal(cr.Choices[0].Message.Content)
}
