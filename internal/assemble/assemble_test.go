package assemble

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"gopkg.in/yaml.v3"

	"github.com/doctum-consilium/infra-portal-ai/internal/catalog"
)

func module(t *testing.T, name string) *catalog.Module {
	t.Helper()
	c, err := catalog.Load(filepath.Join("..", "..", "catalog"))
	if err != nil {
		t.Fatal(err)
	}
	m, ok := c.Get(name)
	if !ok {
		t.Fatalf("module %s absent", name)
	}
	return m
}

// hostileValues : ce qu'un attaquant glisserait dans un paramètre. La
// validation les refuse en amont ; ces tests prouvent que, même si l'une
// d'elles passait, elle resterait une donnée.
var hostileValues = []string{
	`x"; rm -rf /`,
	`${file("/etc/passwd")}`,
	`%{ for x in [1] }boum%{ endfor }`,
	"x\"\n}\nresource \"null_resource\" \"pirate\" {\n  provisioner \"local-exec\" { command = \"id\" }\n}\nmodule \"y\" {\n  source = \"",
	"x\n---\napiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRoleBinding",
	`x' # commentaire`,
	"x: y\n  privileged: true",
	`{{ .team }}`,
}

// Garde-fou 1 — liste blanche : dans le HCL généré, une valeur hostile reste
// une chaîne. Elle n'ajoute ni bloc, ni attribut, ni interpolation.
func TestGuardrailHostileValueStaysALiteralInHCL(t *testing.T) {
	m := module(t, "service-record")
	for _, hostile := range hostileValues {
		params := map[string]any{"team": hostile, "service": hostile, "owner_email": hostile, "tier": hostile, "on_call": true, "retention_days": int64(30)}
		src, err := RootModule(m, params, "../../stacks/x/terraform.tfstate")
		if err != nil {
			t.Fatal(err)
		}
		file, diags := hclsyntax.ParseConfig(src, "main.tf", hcl.InitialPos)
		if diags.HasErrors() {
			t.Fatalf("le HCL généré ne se relit pas pour %q : %s", hostile, diags.Error())
		}
		body := file.Body.(*hclsyntax.Body)
		if len(body.Blocks) != 2 || body.Blocks[0].Type != "terraform" || body.Blocks[1].Type != "module" || len(body.Attributes) != 0 {
			t.Fatalf("structure inattendue pour %q :\n%s", hostile, src)
		}
		mod := body.Blocks[1].Body
		if len(mod.Blocks) != 0 || len(mod.Attributes) != len(params)+1 {
			t.Fatalf("le bloc module a changé de forme pour %q :\n%s", hostile, src)
		}
		for _, name := range []string{"team", "service", "owner_email", "tier"} {
			// Évaluée sans aucune variable ni fonction : une interpolation ferait échouer.
			v, diags := mod.Attributes[name].Expr.Value(nil)
			if diags.HasErrors() {
				t.Fatalf("%s n'est pas un littéral pour %q : %s", name, hostile, diags.Error())
			}
			if v.AsString() != hostile {
				t.Fatalf("%s : valeur altérée, %q au lieu de %q", name, v.AsString(), hostile)
			}
		}
		source, _ := mod.Attributes["source"].Expr.Value(nil)
		if source.AsString() != "./modules/service-record" {
			t.Fatalf("la source du module a changé : %q", source.AsString())
		}
	}
}

func TestRootModuleIsStableAndFormatted(t *testing.T) {
	m := module(t, "team-namespace")
	params := map[string]any{"team": "paiement", "environment": "dev", "cpu_limit": int64(4), "memory_limit_gi": int64(8), "max_pods": int64(20)}
	a, err := RootModule(m, params, "../../stacks/team-namespace/paiement/terraform.tfstate")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := RootModule(m, params, "../../stacks/team-namespace/paiement/terraform.tfstate")
	if string(a) != string(b) {
		t.Fatal("deux générations des mêmes paramètres diffèrent")
	}
	for _, want := range []string{`source          = "./modules/team-namespace"`, `cpu_limit       = 4`, `team            = "paiement"`, `backend "local"`} {
		if !strings.Contains(string(a), want) {
			t.Errorf("ligne absente : %s\n%s", want, a)
		}
	}
}

func TestRootModuleRefusesUnsupportedTypes(t *testing.T) {
	m := module(t, "service-record")
	if _, err := RootModule(m, map[string]any{"team": []string{"a"}}, "x"); err == nil {
		t.Fatal("une liste n'est pas un type permis")
	}
}

// Garde-fou 1 — liste blanche : dans le YAML rendu, une valeur hostile reste
// une chaîne. Elle n'ajoute ni champ ni second objet.
func TestGuardrailHostileValueStaysALiteralInYAML(t *testing.T) {
	m := module(t, "web-app")
	for _, hostile := range hostileValues {
		params := map[string]any{"team": "paiement", "name": hostile, "image": hostile, "port": int64(8080), "replicas": int64(2), "cpu_millis": int64(100), "memory_mi": int64(64)}
		files, err := RenderManifests(m, params)
		if err != nil {
			t.Fatalf("rendu refusé pour %q : %v", hostile, err)
		}
		var doc struct {
			Kind     string
			Metadata struct{ Name string }
			Spec     struct {
				Template struct {
					Spec struct {
						HostNetwork bool `yaml:"hostNetwork"`
						Containers  []struct {
							Image           string
							SecurityContext struct{ Privileged bool } `yaml:"securityContext"`
						}
					}
				}
			}
		}
		if err := yaml.Unmarshal([]byte(files["deployment.yaml"]), &doc); err != nil {
			t.Fatalf("YAML illisible pour %q : %v", hostile, err)
		}
		c := doc.Spec.Template.Spec.Containers
		if doc.Kind != "Deployment" || doc.Metadata.Name != hostile || len(c) != 1 || c[0].Image != hostile || c[0].SecurityContext.Privileged {
			t.Fatalf("le manifeste a changé de forme pour %q :\n%s", hostile, files["deployment.yaml"])
		}
	}
}

func TestRenderedWebAppIsHardened(t *testing.T) {
	m := module(t, "web-app")
	params, errs := m.Validate(map[string]any{"team": "paiement", "name": "vitrine", "image": "nginxinc/nginx-unprivileged:1.29-alpine"})
	if errs != nil {
		t.Fatal(errs)
	}
	files, err := RenderManifests(m, params)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("deux manifestes attendus, obtenu %d", len(files))
	}
	for _, want := range []string{`namespace: "team-paiement"`, "runAsNonRoot: true", "privileged: false", "allowPrivilegeEscalation: false", `cpu: "100m"`, "replicas: 2"} {
		if !strings.Contains(files["deployment.yaml"], want) {
			t.Errorf("absent du Deployment : %s", want)
		}
	}
}

func tempManifestsModule(t *testing.T, template string) *catalog.Module {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "templates"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "templates", "object.yaml.tmpl"), []byte(template), 0o600); err != nil {
		t.Fatal(err)
	}
	return &catalog.Module{Name: "demo", Kind: catalog.KindManifests, AllowedKinds: []string{"Deployment", "Service"}, Dir: dir}
}

// Garde-fou 1 — liste blanche : un gabarit ne peut pas produire un genre d'objet non déclaré.
func TestGuardrailRenderRefusesKindOutsideAllowedKinds(t *testing.T) {
	m := tempManifestsModule(t, "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRoleBinding\nmetadata:\n  name: {{ quote .name }}\n")
	if _, err := RenderManifests(m, map[string]any{"name": "x"}); err == nil || !strings.Contains(err.Error(), "hors de la liste permise") {
		t.Fatalf("attendu un refus de genre, obtenu %v", err)
	}
}

func TestRenderRefusesSeveralObjectsInOneFile(t *testing.T) {
	// Un gabarit qui oublierait `quote` laisserait passer un second objet : la relecture le voit.
	m := tempManifestsModule(t, "kind: Service\nmetadata:\n  name: {{ .name }}\n")
	_, err := RenderManifests(m, map[string]any{"name": "x\n---\nkind: Service\nmetadata:\n  name: y"})
	if err == nil || !strings.Contains(err.Error(), "un seul attendu") {
		t.Fatalf("attendu un refus pour deux objets, obtenu %v", err)
	}
}

func TestRenderFailsOnMissingParam(t *testing.T) {
	m := tempManifestsModule(t, "kind: Service\nmetadata:\n  name: {{ quote .absent }}\n")
	if _, err := RenderManifests(m, map[string]any{"name": "x"}); err == nil {
		t.Fatal("un paramètre absent doit faire échouer le rendu")
	}
}

func TestFingerprintDirFollowsCodeAndPlan(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	print := func() string {
		t.Helper()
		fp, err := FingerprintDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		return fp
	}
	write("main.tf", "a")
	write("modules/x/main.tf", "b")
	write("tfplan", "plan-1")
	base := print()

	write(".terraform/providers/cache", "ignoré")
	write("plan.json", "dérivé")
	if print() != base {
		t.Fatal("le cache .terraform et plan.json ne doivent pas compter")
	}
	write("tfplan", "plan-2")
	afterPlan := print()
	if afterPlan == base {
		t.Fatal("un plan différent doit changer l'empreinte")
	}
	write("modules/x/main.tf", "c")
	if print() == afterPlan {
		t.Fatal("un module modifié doit changer l'empreinte")
	}
}

func TestFingerprintFilesFollowsContentAndContext(t *testing.T) {
	files := map[string]string{"deployment.yaml": "a", "service.yaml": "b"}
	base := FingerprintFiles(files, "base=1")
	if FingerprintFiles(map[string]string{"service.yaml": "b", "deployment.yaml": "a"}, "base=1") != base {
		t.Fatal("l'ordre des fichiers ne doit pas compter")
	}
	if FingerprintFiles(files, "base=2") == base {
		t.Fatal("un autre commit de base doit changer l'empreinte")
	}
	if FingerprintFiles(map[string]string{"deployment.yaml": "a2", "service.yaml": "b"}, "base=1") == base {
		t.Fatal("un autre contenu doit changer l'empreinte")
	}
}
