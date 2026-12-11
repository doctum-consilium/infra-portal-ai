package catalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func realCatalog(t *testing.T) *Catalog {
	t.Helper()
	c, err := Load(filepath.Join("..", "..", "catalog"))
	if err != nil {
		t.Fatalf("le catalogue du dépôt doit se charger : %v", err)
	}
	return c
}

func TestRealCatalogHasTwoTerraformModulesAndOneManifestsModule(t *testing.T) {
	kinds := map[Kind]int{}
	for _, m := range realCatalog(t).List() {
		kinds[m.Kind]++
	}
	if kinds[KindTerraform] < 2 || kinds[KindManifests] < 1 {
		t.Fatalf("attendu au moins 2 modules terraform et 1 module de manifestes, obtenu %v", kinds)
	}
}

func TestValidateAppliesDefaultsAndSafeTypes(t *testing.T) {
	m, _ := realCatalog(t).Get("team-namespace")
	params, errs := m.Validate(map[string]any{"team": "paiement", "cpu_limit": float64(4)})
	if errs != nil {
		t.Fatalf("refus inattendu : %v", errs)
	}
	if params["cpu_limit"] != int64(4) || params["memory_limit_gi"] != int64(4) || params["environment"] != "dev" {
		t.Fatalf("défauts ou types inattendus : %#v", params)
	}
	if got := m.StackKey(params); got != "paiement" {
		t.Fatalf("clé d'instance : %q", got)
	}
}

// Garde-fou 1 — liste blanche : un paramètre non déclaré est refusé, jamais ignoré.
func TestGuardrailUndeclaredParamIsRefused(t *testing.T) {
	m, _ := realCatalog(t).Get("team-namespace")
	_, errs := m.Validate(map[string]any{"team": "paiement", "cluster_admin": true})
	if len(errs) != 1 || !strings.Contains(errs[0], "paramètre inconnu") {
		t.Fatalf("attendu un refus pour paramètre inconnu, obtenu %v", errs)
	}
}

// Garde-fou 1 — liste blanche : hors bornes, mauvais type ou valeur hors liste = refus.
func TestGuardrailOutOfBoundsOrWrongTypeIsRefused(t *testing.T) {
	m, _ := realCatalog(t).Get("team-namespace")
	cases := map[string]map[string]any{
		"au-dessus du maximum": {"team": "paiement", "cpu_limit": float64(17)},
		"sous le minimum":      {"team": "paiement", "cpu_limit": float64(0)},
		"nombre à virgule":     {"team": "paiement", "cpu_limit": 2.5},
		"chaîne pour entier":   {"team": "paiement", "cpu_limit": "4"},
		"hors énumération":     {"team": "paiement", "environment": "preprod"},
		"obligatoire absent":   {"cpu_limit": float64(2)},
		"entier pour chaîne":   {"team": float64(12)},
		"objet pour chaîne":    {"team": map[string]any{"x": "y"}},
		"liste pour chaîne":    {"team": []any{"a"}},
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if params, errs := m.Validate(raw); errs == nil {
				t.Fatalf("la demande aurait dû être refusée, obtenu %#v", params)
			}
		})
	}
}

// Garde-fou 1 — liste blanche : aucune valeur hostile ne passe la validation.
func TestGuardrailInjectionInParamIsRefused(t *testing.T) {
	hostile := []string{
		`paiement"; rm -rf /`,
		`${file("/etc/passwd")}`,
		`%{ for x in [] }`,
		`paiement"` + "\n" + `resource "null_resource" "x" {}`,
		"paiement\nkind: ClusterRoleBinding",
		"paiement\r\n---",
		`$(id)`,
		"`id`",
		`paiement' OR '1'='1`,
		`../../etc`,
		"paiement\x00",
		"paiement x",
		`paiement"`,
		`{{ .team }}`,
		strings.Repeat("a", 300),
	}
	for _, m := range realCatalog(t).List() {
		for _, p := range m.Params {
			if p.Type != TypeString {
				continue
			}
			for _, value := range hostile {
				raw := validParams(m)
				raw[p.Name] = value
				if params, errs := m.Validate(raw); errs == nil {
					t.Errorf("%s.%s a accepté %q : %#v", m.Name, p.Name, value, params)
				}
			}
		}
	}
}

// validParams rend une demande valide pour un module, à modifier dans les tests.
func validParams(m *Module) map[string]any {
	samples := map[string]any{
		"team": "paiement", "service": "api", "name": "vitrine", "owner_email": "lea@example.com",
		"image": "nginxinc/nginx-unprivileged:1.29-alpine",
	}
	out := map[string]any{}
	for _, p := range m.Params {
		if v, ok := samples[p.Name]; ok {
			out[p.Name] = v
		}
	}
	return out
}

func TestSampleParamsAreValidForEveryModule(t *testing.T) {
	for _, m := range realCatalog(t).List() {
		if _, errs := m.Validate(validParams(m)); errs != nil {
			t.Errorf("%s : %v", m.Name, errs)
		}
	}
}

// writeModule crée un module jetable sur le disque.
func writeModule(t *testing.T, moduleYAML string, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "demo")
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "module.yaml"), []byte(moduleYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

const demoYAML = `
name: demo
title: Démo
description: Module de test.
version: 0.0.1
kind: terraform
identity: [team]
params:
  - name: team
    title: Équipe
    type: string
    required: true
    pattern: "[a-z]{2,10}"
`

const demoVariables = `variable "team" { type = string }` + "\n"

// Garde-fou — tout module Terraform protège ses ressources contre la destruction.
func TestGuardrailCatalogRefusesResourceWithoutPreventDestroy(t *testing.T) {
	resource := func(lifecycle string) string {
		return "resource \"terraform_data\" \"x\" {\n" + lifecycle + "}\n"
	}
	cases := map[string]string{
		"sans lifecycle":          resource(""),
		"prevent_destroy à faux":  resource("  lifecycle {\n    prevent_destroy = false\n  }\n"),
		"lifecycle sans le champ": resource("  lifecycle {\n    ignore_changes = all\n  }\n"),
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			root := writeModule(t, demoYAML, map[string]string{"terraform/main.tf": demoVariables + src})
			if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "prevent_destroy") {
				t.Fatalf("le chargement aurait dû échouer sur prevent_destroy, obtenu %v", err)
			}
		})
	}
	ok := resource("  lifecycle {\n    prevent_destroy = true\n  }\n")
	root := writeModule(t, demoYAML, map[string]string{"terraform/main.tf": demoVariables + ok})
	if _, err := Load(root); err != nil {
		t.Fatalf("un module protégé doit se charger : %v", err)
	}
}

func TestEveryResourceOfTheRealCatalogIsProtected(t *testing.T) {
	// Load a déjà vérifié chaque ressource : on vérifie ici qu'il y en a.
	for _, m := range realCatalog(t).List() {
		if m.Kind != KindTerraform {
			continue
		}
		files, _ := filepath.Glob(filepath.Join(m.Dir, "terraform", "*.tf"))
		resources := 0
		for _, f := range files {
			src, _ := os.ReadFile(f)
			resources += strings.Count(string(src), "\nresource \"")
			if n := strings.Count(string(src), "prevent_destroy = true"); n != strings.Count(string(src), "\nresource \"") {
				t.Errorf("%s : %d ressources mais %d prevent_destroy", f, strings.Count(string(src), "\nresource \""), n)
			}
		}
		if resources == 0 {
			t.Errorf("%s : aucune ressource trouvée", m.Name)
		}
	}
}

func TestCatalogRefusesFreeStringParam(t *testing.T) {
	yaml := strings.Replace(demoYAML, `    pattern: "[a-z]{2,10}"`+"\n", "", 1)
	root := writeModule(t, yaml, map[string]string{"terraform/main.tf": demoVariables})
	if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "motif") {
		t.Fatalf("une chaîne sans motif ni liste doit être refusée, obtenu %v", err)
	}
}

func TestCatalogRefusesVariablesThatDoNotMatchParams(t *testing.T) {
	extra := demoVariables + `variable "raw_hcl" { type = string }` + "\n"
	root := writeModule(t, demoYAML, map[string]string{"terraform/main.tf": extra})
	if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "raw_hcl") {
		t.Fatalf("une variable non déclarée doit faire échouer le chargement, obtenu %v", err)
	}
}

func TestCatalogRefusesProviderConfiguredInModule(t *testing.T) {
	src := demoVariables + `provider "kubernetes" { host = "https://ailleurs.example" }` + "\n"
	root := writeModule(t, demoYAML, map[string]string{"terraform/main.tf": src})
	if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "provider") {
		t.Fatalf("un provider configuré dans un module doit être refusé, obtenu %v", err)
	}
}

func TestCatalogRefusesUnknownFieldInModuleYAML(t *testing.T) {
	root := writeModule(t, demoYAML+"exec: rm -rf /\n", map[string]string{"terraform/main.tf": demoVariables})
	if _, err := Load(root); err == nil {
		t.Fatal("un champ inconnu dans module.yaml doit être refusé")
	}
}
