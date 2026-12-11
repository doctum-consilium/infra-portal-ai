// Package deploy_test lit les manifestes de déploiement et prouve le
// garde-fou « droits minimaux » sans cluster.
package deploy_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
		out = append(out, decode(t, file, data)...)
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

// decode lit une suite de documents YAML.
func decode(t *testing.T, name string, data []byte) []object {
	t.Helper()
	var out []object
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var o object
		err := dec.Decode(&o)
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("%s : %v", name, err)
		}
		if o != nil {
			out = append(out, o)
		}
	}
}

// render construit une base ou un exemple avec kustomize, comme le ferait un
// déploiement. Sans kustomize sur le poste, le test est sauté ; la CI pose
// REQUIRE_KUSTOMIZE=1 pour qu'il n'y soit jamais sauté.
func render(t *testing.T, dir string) []object {
	t.Helper()
	bin, err := exec.LookPath("kustomize")
	if err != nil {
		if os.Getenv("REQUIRE_KUSTOMIZE") != "" {
			t.Fatal("kustomize est requis (./scripts/install-tools.sh DOSSIER kustomize)")
		}
		t.Skip("kustomize absent : ./scripts/install-tools.sh DOSSIER kustomize")
	}
	// kustomize ne parle à aucun cluster : il assemble des fichiers.
	out, err := exec.Command(bin, "build", dir).Output()
	if err != nil {
		t.Fatalf("kustomize build %s : %v", dir, err)
	}
	return decode(t, dir, out)
}

func kinds(objects []object, kind string) []object {
	var out []object
	for _, o := range objects {
		if o["kind"] == kind {
			out = append(out, o)
		}
	}
	return out
}

// quantity lit une quantité Kubernetes simple (50m, 1, 128Mi, 1Gi) : en
// millièmes pour le CPU, en octets pour le reste.
func quantity(t *testing.T, v any) int64 {
	t.Helper()
	s := fmt.Sprint(v)
	for suffix, factor := range map[string]int64{"Gi": 1 << 30, "Mi": 1 << 20, "Ki": 1 << 10, "k": 1000, "m": 1} {
		if number, ok := strings.CutSuffix(s, suffix); ok {
			n, err := strconv.ParseInt(number, 10, 64)
			if err != nil {
				t.Fatalf("quantité illisible : %q", s)
			}
			return n * factor
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		t.Fatalf("quantité illisible : %q", s)
	}
	return n * 1000 // un entier nu est un nombre de cœurs
}

// containers rend tous les conteneurs d'un pod, d'initialisation compris.
func containers(pod object) []object {
	var out []object
	for _, key := range []string{"initContainers", "containers", "ephemeralContainers"} {
		list, _ := pod[key].([]any)
		for _, c := range list {
			out = append(out, c.(object))
		}
	}
	return out
}

// checkBounded vérifie qu'un pod est borné et sans privilège, conteneur par conteneur.
func checkBounded(t *testing.T, pod object) {
	t.Helper()
	all := containers(pod)
	if len(all) == 0 {
		t.Fatal("aucun conteneur")
	}
	for _, c := range all {
		name := c["name"]
		resources, _ := c["resources"].(object)
		for _, side := range []string{"requests", "limits"} {
			values, _ := resources[side].(object)
			for _, resource := range []string{"cpu", "memory", "ephemeral-storage"} {
				if values[resource] == nil {
					t.Errorf("conteneur %v : %s.%s absent", name, side, resource)
				}
			}
		}
		sc, _ := c["securityContext"].(object)
		if sc["privileged"] == true || sc["allowPrivilegeEscalation"] != false || sc["readOnlyRootFilesystem"] != true {
			t.Errorf("conteneur %v : contexte de sécurité trop large : %v", name, sc)
		}
		caps, _ := sc["capabilities"].(object)
		if drop, _ := caps["drop"].([]any); len(drop) != 1 || drop[0] != "ALL" || caps["add"] != nil {
			t.Errorf("conteneur %v : toutes les capacités doivent être retirées, aucune ajoutée : %v", name, caps)
		}
		if image, _ := c["image"].(string); strings.HasSuffix(image, ":latest") || !strings.Contains(image, ":") {
			t.Errorf("conteneur %v : image sans version précise : %q", name, image)
		}
		for _, e := range c["env"].([]any) {
			switch e.(object)["name"] {
			case "TF_KUBECONFIG", "KUBECONFIG", "KUBE_CONFIG_PATH":
				t.Errorf("conteneur %v : variable %v interdite, le portail n'a pas d'accès au cluster", name, e.(object)["name"])
			}
		}
	}
	psc, _ := pod["securityContext"].(object)
	if psc["runAsNonRoot"] != true || psc["runAsUser"] == 0 || dig(t, psc, "seccompProfile", "type") != "RuntimeDefault" {
		t.Errorf("contexte de sécurité du pod trop large : %v", psc)
	}
	if pod["automountServiceAccountToken"] != false {
		t.Error("le jeton du compte de service ne doit pas être monté")
	}
	for _, flag := range []string{"hostNetwork", "hostPID", "hostIPC"} {
		if pod[flag] == true {
			t.Errorf("%s interdit", flag)
		}
	}
	for _, v := range pod["volumes"].([]any) {
		volume := v.(object)
		for _, forbidden := range []string{"secret", "projected", "hostPath"} {
			if _, has := volume[forbidden]; has {
				t.Errorf("volume %v : type %s interdit", volume["name"], forbidden)
			}
		}
		if empty, ok := volume["emptyDir"].(object); ok && empty["sizeLimit"] == nil {
			t.Errorf("volume %v : emptyDir sans sizeLimit", volume["name"])
		}
		if _, ok := volume["emptyDir"]; ok && volume["emptyDir"] == nil {
			t.Errorf("volume %v : emptyDir sans sizeLimit", volume["name"])
		}
	}
}

func env(container object) map[string]any {
	out := map[string]any{}
	for _, e := range container["env"].([]any) {
		out[e.(object)["name"].(string)] = e.(object)["value"]
	}
	return out
}

// La base elle-même est saine : limites sur chaque conteneur, aucun
// privilège, sondes distinctes.
func TestGuardrailBaseIsBoundedAndUnprivileged(t *testing.T) {
	for name, objects := range map[string][]object{"fichiers": load(t, "portal"), "kustomize": nil} {
		t.Run(name, func(t *testing.T) {
			if objects == nil {
				objects = render(t, "portal")
			}
			deployment := find(t, objects, "Deployment", "infra-portal")
			pod := dig(t, deployment, "spec", "template", "spec").(object)
			checkBounded(t, pod)
			container := pod["containers"].([]any)[0].(object)
			if dig(t, container, "livenessProbe", "httpGet", "path") != "/healthz" || dig(t, container, "readinessProbe", "httpGet", "path") != "/readyz" {
				t.Error("sondes attendues : /healthz (vivant) et /readyz (prêt)")
			}
			if dig(t, deployment, "spec", "replicas") != 1 || dig(t, deployment, "spec", "strategy", "type") != "Recreate" {
				t.Error("un seul réplica et la stratégie Recreate sont attendus")
			}
			for _, kind := range []string{"Role", "ClusterRole", "RoleBinding", "ClusterRoleBinding"} {
				if len(kinds(objects, kind)) != 0 {
					t.Errorf("aucun %s attendu", kind)
				}
			}
		})
	}
}

// Garde-fou « ne jamais saturer le cluster » : l'exemple de production, une
// fois construit par kustomize, borne le portail à tous les niveaux — le
// conteneur, le namespace, l'ordonnanceur et le réseau.
func TestGuardrailProductionExampleCannotSaturateTheCluster(t *testing.T) {
	objects := render(t, filepath.Join("overlays", "production-example"))

	// Aucun droit sur le cluster : ni rôle, ni liaison, donc aucun accès aux Secrets.
	for _, kind := range []string{"Role", "ClusterRole", "RoleBinding", "ClusterRoleBinding"} {
		if len(kinds(objects, kind)) != 0 {
			t.Errorf("aucun %s attendu", kind)
		}
	}
	if sa := find(t, objects, "ServiceAccount", "infra-portal"); sa["automountServiceAccountToken"] != false {
		t.Error("le ServiceAccount doit poser automountServiceAccountToken: false")
	}

	// Une seule charge de travail : le portail, en un exemplaire.
	for _, kind := range []string{"StatefulSet", "DaemonSet", "Job", "CronJob", "Pod", "HorizontalPodAutoscaler"} {
		if len(kinds(objects, kind)) != 0 {
			t.Errorf("aucun %s attendu", kind)
		}
	}
	if n := len(kinds(objects, "Deployment")); n != 1 {
		t.Fatalf("un seul Deployment attendu, obtenu %d", n)
	}
	deployment := find(t, objects, "Deployment", "infra-portal")
	if dig(t, deployment, "spec", "replicas") != 1 || dig(t, deployment, "spec", "strategy", "type") != "Recreate" {
		t.Error("un seul réplica et la stratégie Recreate sont attendus")
	}
	pod := dig(t, deployment, "spec", "template", "spec").(object)
	checkBounded(t, pod)
	container := pod["containers"].([]any)[0].(object)
	want := map[string]map[string]string{
		"requests": {"cpu": "50m", "memory": "128Mi", "ephemeral-storage": "64Mi"},
		"limits":   {"cpu": "500m", "memory": "512Mi", "ephemeral-storage": "1Gi"},
	}
	for side, values := range want {
		for resource, value := range values {
			if got := dig(t, container, "resources", side, resource); quantity(t, got) != quantity(t, value) {
				t.Errorf("%s.%s = %v, attendu %s", side, resource, got, value)
			}
		}
	}
	if image := container["image"].(string); !strings.HasPrefix(image, "registry.example.invalid/") {
		t.Errorf("l'exemple ne doit nommer aucun registre réel : %s", image)
	}

	// Ordonnancement : priorité basse dédiée, jamais de préemption, nœuds choisis.
	priority := find(t, objects, "PriorityClass", pod["priorityClassName"].(string))
	if value, _ := priority["value"].(int); value >= 0 || priority["preemptionPolicy"] != "Never" || priority["globalDefault"] == true {
		t.Errorf("priorité attendue : négative, sans préemption, pas par défaut : %v", priority)
	}
	if selector, _ := pod["nodeSelector"].(object); len(selector) == 0 {
		t.Error("nodeSelector attendu")
	}

	// Namespace : un quota qui laisse la place d'un pod, et pas de deux.
	quota := find(t, objects, "ResourceQuota", "infra-portal")
	hard := dig(t, quota, "spec", "hard").(object)
	for key, resource := range map[string][2]string{
		"limits.cpu": {"limits", "cpu"}, "limits.memory": {"limits", "memory"}, "limits.ephemeral-storage": {"limits", "ephemeral-storage"},
		"requests.cpu": {"requests", "cpu"}, "requests.memory": {"requests", "memory"},
	} {
		if hard[key] == nil {
			t.Errorf("quota : %s absent", key)
			continue
		}
		one := quantity(t, dig(t, container, "resources", resource[0], resource[1]))
		if q := quantity(t, hard[key]); q < one || q >= 2*one {
			t.Errorf("quota %s = %v : il doit contenir un pod (%d) et refuser le second", key, hard[key], one)
		}
	}
	if quantity(t, hard["pods"]) != 1000 || quantity(t, hard["services.loadbalancers"]) != 0 || quantity(t, hard["services.nodeports"]) != 0 {
		t.Errorf("quota attendu : 1 pod, aucun service exposé hors du cluster : %v", hard)
	}
	limits := find(t, objects, "LimitRange", "infra-portal")
	var containerRange object
	for _, item := range dig(t, limits, "spec", "limits").([]any) {
		if item.(object)["type"] == "Container" {
			containerRange = item.(object)
		}
	}
	for _, key := range []string{"default", "defaultRequest", "max"} {
		values, _ := containerRange[key].(object)
		if values["cpu"] == nil || values["memory"] == nil {
			t.Errorf("LimitRange : %s incomplet : %v", key, values)
		}
	}
	if quantity(t, dig(t, containerRange, "max", "memory")) > quantity(t, hard["limits.memory"]) {
		t.Error("LimitRange : le maximum par conteneur dépasse le quota")
	}

	// Stockage : /data sur un volume persistant de 1 Gi, /tmp borné.
	claim := find(t, objects, "PersistentVolumeClaim", "infra-portal-data")
	if quantity(t, dig(t, claim, "spec", "resources", "requests", "storage")) != 1<<30 {
		t.Error("PVC de 1Gi attendu")
	}
	mounted := map[string]string{}
	for _, m := range container["volumeMounts"].([]any) {
		mounted[m.(object)["name"].(string)] = m.(object)["mountPath"].(string)
	}
	writable := map[string]bool{}
	for _, v := range pod["volumes"].([]any) {
		volume := v.(object)
		name := volume["name"].(string)
		writable[mounted[name]] = true
		if name == "data" && dig(t, volume, "persistentVolumeClaim", "claimName") != "infra-portal-data" {
			t.Errorf("/data doit être le volume persistant : %v", volume)
		}
	}
	if len(writable) != 2 || !writable["/data"] || !writable["/tmp"] {
		t.Errorf("seuls /data et /tmp doivent être inscriptibles : %v", writable)
	}

	// Réseau : tout refusé, sauf l'entrée depuis le contrôleur d'ingress et le DNS.
	deny := find(t, objects, "NetworkPolicy", "default-deny")
	spec := deny["spec"].(object)
	if selector, _ := spec["podSelector"].(object); len(selector) != 0 || len(spec["policyTypes"].([]any)) != 2 || spec["ingress"] != nil || spec["egress"] != nil {
		t.Errorf("default-deny doit tout refuser, pour tous les pods : %v", spec)
	}
	policy := find(t, objects, "NetworkPolicy", "infra-portal")
	ingress := dig(t, policy, "spec", "ingress").([]any)
	if len(ingress) != 1 {
		t.Fatalf("une seule règle d'entrée attendue : %v", ingress)
	}
	from := ingress[0].(object)["from"].([]any)
	if len(from) != 1 || dig(t, from[0].(object), "namespaceSelector", "matchLabels", "kubernetes.io/metadata.name") != "ingress-nginx" || from[0].(object)["podSelector"] == nil {
		t.Errorf("entrée attendue : le contrôleur d'ingress seulement : %v", from)
	}
	egress := dig(t, policy, "spec", "egress").([]any)
	if len(egress) != 1 {
		t.Fatalf("une seule règle de sortie attendue : %v", egress)
	}
	to := egress[0].(object)["to"].([]any)
	if len(to) != 1 || dig(t, to[0].(object), "namespaceSelector", "matchLabels", "kubernetes.io/metadata.name") != "kube-system" {
		t.Errorf("sortie attendue : le DNS du cluster seulement : %v", to)
	}
	for _, p := range egress[0].(object)["ports"].([]any) {
		if p.(object)["port"] != 53 {
			t.Errorf("sortie hors DNS : %v", p)
		}
	}

	// Identité : l'ingress passe par oauth2-proxy, et le portail exige l'en-tête.
	entry := find(t, objects, "Ingress", "infra-portal")
	annotations := dig(t, entry, "metadata", "annotations").(object)
	if annotations["nginx.ingress.kubernetes.io/auth-url"] == nil || annotations["nginx.ingress.kubernetes.io/auth-response-headers"] != "X-Auth-Request-Email" {
		t.Errorf("annotations oauth2-proxy attendues : %v", annotations)
	}
	settings := env(container)
	if settings["TRUSTED_USER_HEADER"] != "X-Auth-Request-Email" || settings["REQUIRE_USER"] != "true" || settings["GOMEMLIMIT"] == nil {
		t.Errorf("réglages d'identité ou de mémoire absents : %v", settings)
	}
	for _, rule := range dig(t, entry, "spec", "rules").([]any) {
		if host := rule.(object)["host"].(string); !strings.HasSuffix(host, ".example.invalid") {
			t.Errorf("l'exemple ne doit nommer aucun domaine réel : %s", host)
		}
	}
}
