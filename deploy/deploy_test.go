// Package deploy_test lit les manifestes de déploiement et prouve le
// garde-fou « droits minimaux » sans cluster.
package deploy_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type object map[string]any

func load(t *testing.T, dir string) []object {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("aucun manifeste dans %s", dir)
	}
	var out []object
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		dec := yaml.NewDecoder(bytes.NewReader(data))
		for {
			var o object
			err := dec.Decode(&o)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("%s : %v", file, err)
			}
			if o != nil {
				out = append(out, o)
			}
		}
	}
	return out
}

func find(t *testing.T, objects []object, kind, name string) object {
	t.Helper()
	for _, o := range objects {
		meta, _ := o["metadata"].(object)
		if o["kind"] == kind && meta["name"] == name {
			return o
		}
	}
	t.Fatalf("%s/%s introuvable", kind, name)
	return nil
}

func dig(t *testing.T, o object, path ...string) any {
	t.Helper()
	var current any = o
	for _, key := range path {
		m, ok := current.(object)
		if !ok {
			t.Fatalf("chemin %v : %q n'est pas un objet", path, key)
		}
		current = m[key]
	}
	return current
}

// Garde-fou 2 — droits minimaux : déployé dans k3s, le portail n'a aucun
// droit sur le cluster. Aucun rôle ne lui est lié, son jeton de compte de
// service n'est pas monté : il ne peut pas lire un Secret.
func TestGuardrailPortalServiceAccountCannotReadSecrets(t *testing.T) {
	objects := load(t, "portal")
	for _, o := range objects {
		switch o["kind"] {
		case "Role", "ClusterRole", "RoleBinding", "ClusterRoleBinding":
			t.Errorf("le déploiement du portail ne doit contenir aucun %s", o["kind"])
		}
	}
	sa := find(t, objects, "ServiceAccount", "infra-portal")
	if sa["automountServiceAccountToken"] != false {
		t.Error("le ServiceAccount doit poser automountServiceAccountToken: false")
	}
	deployment := find(t, objects, "Deployment", "infra-portal")
	pod := dig(t, deployment, "spec", "template", "spec").(object)
	if pod["serviceAccountName"] != "infra-portal" || pod["automountServiceAccountToken"] != false {
		t.Error("le pod doit utiliser le compte du portail sans monter son jeton")
	}
	for _, v := range pod["volumes"].([]any) {
		volume := v.(object)
		for _, forbidden := range []string{"secret", "projected", "hostPath"} {
			if _, has := volume[forbidden]; has {
				t.Errorf("volume %v : type %s interdit", volume["name"], forbidden)
			}
		}
	}
	container := pod["containers"].([]any)[0].(object)
	for _, e := range container["env"].([]any) {
		name := e.(object)["name"].(string)
		// Aucun accès au cluster n'est configuré : la voie Terraform + cluster est fermée.
		if name == "TF_KUBECONFIG" || name == "KUBECONFIG" || name == "KUBE_CONFIG_PATH" {
			t.Errorf("variable %s interdite dans le déploiement GitOps", name)
		}
	}
}

func TestPortalPodIsHardened(t *testing.T) {
	objects := load(t, "portal")
	deployment := find(t, objects, "Deployment", "infra-portal")
	pod := dig(t, deployment, "spec", "template", "spec").(object)
	if dig(t, pod, "securityContext", "runAsNonRoot") != true {
		t.Error("runAsNonRoot attendu")
	}
	container := pod["containers"].([]any)[0].(object)
	sc := container["securityContext"].(object)
	if sc["privileged"] != false || sc["allowPrivilegeEscalation"] != false || sc["readOnlyRootFilesystem"] != true {
		t.Errorf("contexte de sécurité trop large : %v", sc)
	}
	if strings.HasSuffix(container["image"].(string), ":latest") {
		t.Error("image en :latest")
	}
	policy := find(t, objects, "NetworkPolicy", "infra-portal")
	for _, rule := range dig(t, policy, "spec", "egress").([]any) {
		for _, p := range rule.(object)["ports"].([]any) {
			if port := p.(object)["port"]; port == 6443 {
				t.Error("la sortie vers l'API Kubernetes (6443) ne doit pas être ouverte")
			}
		}
	}
}

// Garde-fou 2 — droits minimaux : le compte ArgoCD du portail ne sait que
// lire et synchroniser les applications de son projet.
func TestGuardrailArgoAccountCanOnlySyncItsProject(t *testing.T) {
	objects := load(t, "argocd")
	rbac := find(t, objects, "ConfigMap", "argocd-rbac-cm")
	data := rbac["data"].(object)
	if data["policy.default"] != "" {
		t.Errorf("aucun rôle par défaut attendu, obtenu %q", data["policy.default"])
	}
	allowed := map[string]bool{"get": true, "sync": true}
	policies, groups := 0, 0
	for _, line := range strings.Split(strings.TrimSpace(data["policy.csv"].(string)), "\n") {
		fields := strings.Split(line, ",")
		for i := range fields {
			fields[i] = strings.TrimSpace(fields[i])
		}
		switch fields[0] {
		case "p":
			policies++
			if len(fields) != 6 || fields[1] != "role:portal-sync" || fields[2] != "applications" || !allowed[fields[3]] || fields[4] != "portal/*" || fields[5] != "allow" {
				t.Errorf("règle trop large : %s", line)
			}
		case "g":
			groups++
			if len(fields) != 3 || fields[1] != "portal" || fields[2] != "role:portal-sync" {
				t.Errorf("rattachement inattendu : %s", line)
			}
		default:
			t.Errorf("ligne inattendue : %s", line)
		}
	}
	if policies != 2 || groups != 1 {
		t.Errorf("attendu 2 règles et 1 rattachement, obtenu %d et %d", policies, groups)
	}
	cm := find(t, objects, "ConfigMap", "argocd-cm")
	if account := cm["data"].(object)["accounts.portal"]; account != "apiKey" {
		t.Errorf("le compte portal ne doit avoir qu'un jeton d'API, pas de connexion : %v", account)
	}
}

// Garde-fou 2 — droits minimaux : ArgoCD lui-même ne déploie pour le portail
// que des Deployments et des Services, dans les namespaces d'équipe.
func TestGuardrailAppProjectIsClosed(t *testing.T) {
	objects := load(t, "argocd")
	project := find(t, objects, "AppProject", "portal")
	spec := project["spec"].(object)

	if repos := spec["sourceRepos"].([]any); len(repos) != 1 || repos[0] == "*" {
		t.Errorf("un seul dépôt source attendu : %v", repos)
	}
	destinations := spec["destinations"].([]any)
	if len(destinations) != 1 || destinations[0].(object)["namespace"] != "team-*" {
		t.Errorf("destination attendue : les namespaces team-* seulement, obtenu %v", destinations)
	}
	if cluster := spec["clusterResourceWhitelist"].([]any); len(cluster) != 0 {
		t.Errorf("aucune ressource de portée cluster attendue : %v", cluster)
	}
	kinds := map[string]bool{}
	for _, entry := range spec["namespaceResourceWhitelist"].([]any) {
		kinds[entry.(object)["kind"].(string)] = true
	}
	if len(kinds) != 2 || !kinds["Deployment"] || !kinds["Service"] {
		t.Errorf("seuls Deployment et Service attendus : %v", kinds)
	}

	app := find(t, objects, "Application", "portal-apps")
	if dig(t, app, "spec", "project") != "portal" {
		t.Error("l'application doit appartenir au projet portal")
	}
	if _, automated := app["spec"].(object)["syncPolicy"]; automated {
		t.Error("pas de synchronisation automatique : c'est l'approbation qui déclenche")
	}
	if dig(t, app, "spec", "source", "repoURL") != spec["sourceRepos"].([]any)[0] {
		t.Error("le dépôt de l'application doit être celui du projet")
	}
}
