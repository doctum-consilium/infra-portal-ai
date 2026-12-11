// Package assemble fabrique le code livré : la racine Terraform qui appelle
// un module du catalogue, ou les manifestes Kubernetes rendus par gabarit.
// Les valeurs sont toujours encodées par une bibliothèque, jamais collées
// dans du texte.
package assemble

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"

	"github.com/doctum-consilium/infra-portal-ai/internal/catalog"
)

// RootModule écrit le `main.tf` racine : un backend local et un seul bloc
// `module`. hclwrite encode chaque valeur comme un littéral HCL : une valeur
// hostile reste une chaîne, elle ne devient jamais du code.
func RootModule(m *catalog.Module, params map[string]any, statePath string) ([]byte, error) {
	f := hclwrite.NewEmptyFile()
	root := f.Body()

	tf := root.AppendNewBlock("terraform", nil)
	backend := tf.Body().AppendNewBlock("backend", []string{"local"})
	backend.Body().SetAttributeValue("path", cty.StringVal(statePath))
	root.AppendNewline()

	mod := root.AppendNewBlock("module", []string{"this"})
	mod.Body().SetAttributeValue("source", cty.StringVal("./modules/"+m.Name))
	names := make([]string, 0, len(params))
	for name := range params {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		v, err := toCty(params[name])
		if err != nil {
			return nil, fmt.Errorf("paramètre %s : %w", name, err)
		}
		mod.Body().SetAttributeValue(name, v)
	}
	return hclwrite.Format(f.Bytes()), nil
}

func toCty(v any) (cty.Value, error) {
	switch x := v.(type) {
	case string:
		return cty.StringVal(x), nil
	case int64:
		return cty.NumberIntVal(x), nil
	case int:
		return cty.NumberIntVal(int64(x)), nil
	case bool:
		return cty.BoolVal(x), nil
	}
	return cty.NilVal, fmt.Errorf("type non pris en charge : %T", v)
}

// WriteTerraformWorkdir prépare le dossier de travail d'une demande : la
// racine générée, une copie du module et le verrou des providers.
func WriteTerraformWorkdir(dir string, m *catalog.Module, params map[string]any, statePath string) error {
	mainTF, err := RootModule(m, params, statePath)
	if err != nil {
		return err
	}
	dst := filepath.Join(dir, "modules", m.Name)
	if err := os.MkdirAll(dst, 0o750); err != nil {
		return err
	}
	src := filepath.Join(m.Dir, "terraform")
	files, err := filepath.Glob(filepath.Join(src, "*.tf"))
	if err != nil {
		return err
	}
	for _, file := range files {
		if err := copyFile(file, filepath.Join(dst, filepath.Base(file))); err != nil {
			return err
		}
	}
	lock := filepath.Join(src, ".terraform.lock.hcl")
	if _, err := os.Stat(lock); err == nil {
		if err := copyFile(lock, filepath.Join(dir, ".terraform.lock.hcl")); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(dir, "main.tf"), mainTF, 0o600)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src) // #nosec G304 -- chemin issu du catalogue, pas de l'utilisateur
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// FingerprintDir rend l'empreinte SHA-256 de tout ce qui sera appliqué : le
// code assemblé, le module, le verrou des providers et le plan enregistré.
// Le cache `.terraform` et les sorties dérivées en sont exclus.
func FingerprintDir(dir string) (string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			if rel == ".terraform" {
				return filepath.SkipDir
			}
			return nil
		}
		if derived[rel] {
			return nil
		}
		files = append(files, rel)
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	h := sha256.New()
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(dir, rel)) // #nosec G304 -- fichiers du dossier de travail
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256(data)
		_, _ = fmt.Fprintf(h, "%s %s\n", hex.EncodeToString(sum[:]), rel)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// derived : fichiers produits à partir du plan, qui ne sont pas appliqués.
var derived = map[string]bool{"plan.json": true, "policy-data.json": true}

// FingerprintFiles rend l'empreinte d'un jeu de fichiers en mémoire et d'un
// contexte (par exemple le commit courant du dépôt GitOps).
func FingerprintFiles(files map[string]string, context ...string) string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		sum := sha256.Sum256([]byte(files[name]))
		_, _ = fmt.Fprintf(h, "%s %s\n", hex.EncodeToString(sum[:]), name)
	}
	_, _ = fmt.Fprintf(h, "contexte %s\n", strings.Join(context, "\x00"))
	return hex.EncodeToString(h.Sum(nil))
}
