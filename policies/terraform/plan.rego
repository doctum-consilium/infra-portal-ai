# Politiques évaluées sur le plan Terraform en JSON (`terraform show -json`).
# `deny` : constat bloquant, l'approbation est interdite.
# `warn` : avertissement, montré à l'approbateur.
package terraform

import rego.v1

# Les seuls types de ressources qu'un plan du portail peut contenir.
allowed_types := {
	"kubernetes_namespace_v1",
	"kubernetes_resource_quota_v1",
	"kubernetes_limit_range_v1",
	"kubernetes_network_policy_v1",
	"terraform_data",
	"random_id",
}

# Dérogation explicite, posée par ALLOW_DESTROY=true côté serveur.
allow_destroy if data.portal.allow_destroy == true

managed contains rc if {
	some rc in input.resource_changes
	rc.mode == "managed"
}

destroyed contains rc.address if {
	some rc in managed
	"delete" in rc.change.actions
}

deny contains {"msg": msg, "rule": "no-destroy"} if {
	some address in destroyed
	not allow_destroy
	msg := sprintf("Le plan détruit %s. Le portail ne supprime rien sans dérogation.", [address])
}

warn contains {"msg": msg, "rule": "no-destroy"} if {
	some address in destroyed
	allow_destroy
	msg := sprintf("Le plan détruit %s. Dérogation ALLOW_DESTROY active : relisez deux fois.", [address])
}

deny contains {"msg": msg, "rule": "known-resource-types"} if {
	some rc in managed
	not rc.type in allowed_types
	msg := sprintf("%s : le type %s n'est pas dans la liste permise.", [rc.address, rc.type])
}

writes(rc) if "create" in rc.change.actions

writes(rc) if "update" in rc.change.actions

labels(rc) := object.get(rc.change.after.metadata[0], "labels", {})

deny contains {"msg": msg, "rule": "team-label"} if {
	some rc in managed
	startswith(rc.type, "kubernetes_")
	writes(rc)
	object.get(labels(rc), "team", "") == ""
	msg := sprintf("%s : l'étiquette « team » est obligatoire.", [rc.address])
}

deny contains {"msg": msg, "rule": "managed-by-label"} if {
	some rc in managed
	startswith(rc.type, "kubernetes_")
	writes(rc)
	object.get(labels(rc), "app.kubernetes.io/managed-by", "") != "infra-portal"
	msg := sprintf("%s : l'étiquette « app.kubernetes.io/managed-by: infra-portal » est obligatoire.", [rc.address])
}

deny contains {"msg": msg, "rule": "system-namespace"} if {
	some rc in managed
	rc.type == "kubernetes_namespace_v1"
	writes(rc)
	name := rc.change.after.metadata[0].name
	not startswith(name, "team-")
	msg := sprintf("%s : le namespace « %s » ne commence pas par « team- ».", [rc.address, name])
}

warn contains {"msg": msg, "rule": "large-quota"} if {
	some rc in managed
	rc.type == "kubernetes_resource_quota_v1"
	writes(rc)
	cpu := to_number(rc.change.after.spec[0].hard["limits.cpu"])
	cpu > 8
	msg := sprintf("%s : quota de %d CPU. Au-delà de 8, prévenez l'équipe plateforme.", [rc.address, cpu])
}
