# Politiques évaluées sur chaque manifeste rendu, avant tout commit GitOps.
# `deny` : constat bloquant. `warn` : avertissement.
package kubernetes

import rego.v1

allowed_kinds := {"Deployment", "Service"}

name := input.metadata.name

deny contains {"msg": msg, "rule": "allowed-kinds"} if {
	not input.kind in allowed_kinds
	msg := sprintf("Le genre %v n'est pas permis par la voie GitOps du portail.", [input.kind])
}

deny contains {"msg": msg, "rule": "team-namespace"} if {
	not startswith(object.get(input.metadata, "namespace", ""), "team-")
	msg := sprintf("%s/%s : le namespace doit commencer par « team- ».", [input.kind, name])
}

deny contains {"msg": msg, "rule": "team-label"} if {
	object.get(object.get(input.metadata, "labels", {}), "team", "") == ""
	msg := sprintf("%s/%s : l'étiquette « team » est obligatoire.", [input.kind, name])
}

pod_spec := input.spec.template.spec if input.kind == "Deployment"

containers contains c if {
	some c in pod_spec.containers
}

containers contains c if {
	some c in object.get(pod_spec, "initContainers", [])
}

deny contains {"msg": msg, "rule": "no-privileged"} if {
	some c in containers
	c.securityContext.privileged == true
	msg := sprintf("Deployment/%s : le conteneur « %s » est privilégié.", [name, c.name])
}

deny contains {"msg": msg, "rule": "no-privilege-escalation"} if {
	some c in containers
	object.get(object.get(c, "securityContext", {}), "allowPrivilegeEscalation", true) != false
	msg := sprintf("Deployment/%s : le conteneur « %s » doit poser allowPrivilegeEscalation: false.", [name, c.name])
}

# Une image sans version, ou en `latest`, change sans prévenir.
unpinned(image) if endswith(image, ":latest")

unpinned(image) if {
	not contains(image, "@sha256:")
	parts := split(image, "/")
	not contains(parts[count(parts) - 1], ":")
}

deny contains {"msg": msg, "rule": "no-latest-image"} if {
	some c in containers
	unpinned(c.image)
	msg := sprintf("Deployment/%s : l'image « %s » n'a pas de version précise (« latest » ou sans étiquette).", [name, c.image])
}

deny contains {"msg": msg, "rule": "resource-limits"} if {
	some c in containers
	some resource in ["cpu", "memory"]
	object.get(object.get(object.get(c, "resources", {}), "limits", {}), resource, "") == ""
	msg := sprintf("Deployment/%s : le conteneur « %s » n'a pas de limite %s.", [name, c.name, resource])
}

deny contains {"msg": msg, "rule": "no-host-access"} if {
	some field in ["hostNetwork", "hostPID", "hostIPC"]
	pod_spec[field] == true
	msg := sprintf("Deployment/%s : %s est interdit.", [name, field])
}

deny contains {"msg": msg, "rule": "run-as-non-root"} if {
	input.kind == "Deployment"
	object.get(object.get(pod_spec, "securityContext", {}), "runAsNonRoot", false) != true
	msg := sprintf("Deployment/%s : runAsNonRoot: true est obligatoire.", [name])
}

deny contains {"msg": msg, "rule": "internal-service"} if {
	input.kind == "Service"
	object.get(input.spec, "type", "ClusterIP") != "ClusterIP"
	msg := sprintf("Service/%s : seul le type ClusterIP est permis.", [name])
}

warn contains {"msg": msg, "rule": "single-replica"} if {
	input.kind == "Deployment"
	object.get(input.spec, "replicas", 1) < 2
	msg := sprintf("Deployment/%s : un seul réplica, donc une coupure à chaque mise à jour du nœud.", [name])
}
