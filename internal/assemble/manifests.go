package assemble

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"text/template"

	"gopkg.in/yaml.v3"

	"github.com/doctum-consilium/infra-portal-ai/internal/catalog"
)

// RenderManifests rend les gabarits d'un module de manifestes. Deux sûretés :
// les chaînes passent par `quote`, qui les encode en scalaire YAML, et le
// résultat est relu : un fichier = un seul objet, d'un genre permis.
func RenderManifests(m *catalog.Module, params map[string]any) (map[string]string, error) {
	paths, err := filepath.Glob(filepath.Join(m.Dir, "templates", "*.yaml.tmpl"))
	if err != nil {
		return nil, err
	}
	funcs := template.FuncMap{"quote": quote}
	out := map[string]string{}
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".tmpl")
		tpl, err := template.New(filepath.Base(path)).Funcs(funcs).Option("missingkey=error").ParseFiles(path)
		if err != nil {
			return nil, fmt.Errorf("gabarit %s : %w", name, err)
		}
		var buf bytes.Buffer
		if err := tpl.Execute(&buf, params); err != nil {
			return nil, fmt.Errorf("gabarit %s : %w", name, err)
		}
		if err := checkRendered(m, buf.Bytes()); err != nil {
			return nil, fmt.Errorf("manifeste %s : %w", name, err)
		}
		out[name] = buf.String()
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("module %s : aucun gabarit", m.Name)
	}
	return out, nil
}

// quote encode une valeur en chaîne JSON, qui est aussi un scalaire YAML
// valide : guillemets, retours à la ligne et « : » y sont échappés.
func quote(v any) (string, error) {
	b, err := json.Marshal(fmt.Sprint(v))
	return string(b), err
}

// checkRendered relit le YAML produit. Il doit contenir exactement un objet,
// et son genre doit figurer dans `allowed_kinds` du module.
func checkRendered(m *catalog.Module, data []byte) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	count := 0
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("YAML invalide : %w", err)
		}
		if doc == nil {
			continue
		}
		count++
		kind, _ := doc["kind"].(string)
		if !contains(m.AllowedKinds, kind) {
			return fmt.Errorf("genre %q hors de la liste permise (%s)", kind, strings.Join(m.AllowedKinds, ", "))
		}
	}
	if count != 1 {
		return fmt.Errorf("%d objets rendus, un seul attendu", count)
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
