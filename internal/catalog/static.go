package catalog

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// checkTerraformModule lit le code Terraform du module sans l'exécuter.
// Deux règles : chaque ressource porte `prevent_destroy = true`, et les
// variables du module sont exactement les paramètres déclarés.
func checkTerraformModule(m *Module) error {
	dir := filepath.Join(m.Dir, "terraform")
	files, err := filepath.Glob(filepath.Join(dir, "*.tf"))
	if err != nil || len(files) == 0 {
		return fmt.Errorf("aucun fichier .tf dans %s", dir)
	}
	variables := map[string]bool{}
	for _, file := range files {
		src, err := os.ReadFile(file) // #nosec G304 -- fichiers du catalogue
		if err != nil {
			return err
		}
		parsed, diags := hclsyntax.ParseConfig(src, filepath.Base(file), hcl.InitialPos)
		if diags.HasErrors() {
			return fmt.Errorf("%s : %s", filepath.Base(file), diags.Error())
		}
		body := parsed.Body.(*hclsyntax.Body)
		for _, block := range body.Blocks {
			switch block.Type {
			case "variable":
				variables[block.Labels[0]] = true
			case "resource":
				if !hasPreventDestroy(block) {
					return fmt.Errorf("ressource %s sans « lifecycle { prevent_destroy = true } »", strings.Join(block.Labels, "."))
				}
			case "provider":
				return fmt.Errorf("un module du catalogue ne configure pas de provider (%s)", block.Labels[0])
			}
		}
	}
	var missing []string
	for _, p := range m.Params {
		if !variables[p.Name] {
			missing = append(missing, "variable absente : "+p.Name)
		}
		delete(variables, p.Name)
	}
	for v := range variables {
		missing = append(missing, "variable non déclarée dans module.yaml : "+v)
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("variables et paramètres ne correspondent pas : %s", strings.Join(missing, " ; "))
	}
	return nil
}

func hasPreventDestroy(resource *hclsyntax.Block) bool {
	for _, b := range resource.Body.Blocks {
		if b.Type != "lifecycle" {
			continue
		}
		attr, ok := b.Body.Attributes["prevent_destroy"]
		if !ok {
			return false
		}
		v, diags := attr.Expr.Value(nil)
		return !diags.HasErrors() && v.IsKnown() && v.Type() == cty.Bool && v.True()
	}
	return false
}

func checkManifestsModule(m *Module) error {
	files, err := filepath.Glob(filepath.Join(m.Dir, "templates", "*.yaml.tmpl"))
	if err != nil || len(files) == 0 {
		return fmt.Errorf("aucun gabarit dans %s/templates", m.Dir)
	}
	if len(m.AllowedKinds) == 0 {
		return fmt.Errorf("allowed_kinds obligatoire pour un module de manifestes")
	}
	return nil
}
