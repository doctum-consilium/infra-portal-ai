package terraform_test

import data.terraform
import rego.v1

labels := {"team": "paiement", "app.kubernetes.io/managed-by": "infra-portal"}

namespace(name, lbls, actions) := {
	"address": "module.this.kubernetes_namespace_v1.this",
	"mode": "managed",
	"type": "kubernetes_namespace_v1",
	"change": {"actions": actions, "after": {"metadata": [{"name": name, "labels": lbls}]}},
}

quota(cpu) := {
	"address": "module.this.kubernetes_resource_quota_v1.this",
	"mode": "managed",
	"type": "kubernetes_resource_quota_v1",
	"change": {
		"actions": ["create"],
		"after": {"metadata": [{"name": "team-quota", "labels": labels}], "spec": [{"hard": {"limits.cpu": cpu}}]},
	},
}

rules(results) := {r.rule | some r in results}

test_clean_plan_passes if {
	plan := {"resource_changes": [namespace("team-paiement", labels, ["create"]), quota("4")]}
	count(terraform.deny) == 0 with input as plan
	count(terraform.warn) == 0 with input as plan
}

test_delete_is_denied if {
	plan := {"resource_changes": [namespace("team-paiement", labels, ["delete"])]}
	"no-destroy" in rules(terraform.deny) with input as plan
}

test_replace_is_denied if {
	plan := {"resource_changes": [namespace("team-paiement", labels, ["delete", "create"])]}
	"no-destroy" in rules(terraform.deny) with input as plan
}

test_delete_with_waiver_is_only_a_warning if {
	plan := {"resource_changes": [namespace("team-paiement", labels, ["delete"])]}
	count(terraform.deny) == 0 with input as plan with data.portal.allow_destroy as true
	"no-destroy" in rules(terraform.warn) with input as plan with data.portal.allow_destroy as true
}

test_waiver_must_be_exactly_true if {
	plan := {"resource_changes": [namespace("team-paiement", labels, ["delete"])]}
	"no-destroy" in rules(terraform.deny) with input as plan with data.portal.allow_destroy as "true"
}

test_unknown_resource_type_is_denied if {
	plan := {"resource_changes": [{
		"address": "module.this.kubernetes_cluster_role_binding_v1.admin",
		"mode": "managed",
		"type": "kubernetes_cluster_role_binding_v1",
		"change": {"actions": ["create"], "after": {"metadata": [{"name": "admin", "labels": labels}]}},
	}]}
	"known-resource-types" in rules(terraform.deny) with input as plan
}

test_missing_team_label_is_denied if {
	plan := {"resource_changes": [namespace("team-paiement", {"app.kubernetes.io/managed-by": "infra-portal"}, ["create"])]}
	"team-label" in rules(terraform.deny) with input as plan
}

test_missing_managed_by_label_is_denied if {
	plan := {"resource_changes": [namespace("team-paiement", {"team": "paiement"}, ["create"])]}
	"managed-by-label" in rules(terraform.deny) with input as plan
}

test_system_namespace_is_denied if {
	plan := {"resource_changes": [namespace("kube-system", labels, ["create"])]}
	"system-namespace" in rules(terraform.deny) with input as plan
}

test_large_quota_is_a_warning if {
	plan := {"resource_changes": [quota("16")]}
	count(terraform.deny) == 0 with input as plan
	"large-quota" in rules(terraform.warn) with input as plan
}

test_no_op_is_ignored if {
	plan := {"resource_changes": [namespace("team-paiement", {}, ["no-op"])]}
	count(terraform.deny) == 0 with input as plan
}

test_data_sources_are_ignored if {
	plan := {"resource_changes": [{
		"address": "data.kubernetes_namespace_v1.x",
		"mode": "data",
		"type": "kubernetes_all_namespaces",
		"change": {"actions": ["read"]},
	}]}
	count(terraform.deny) == 0 with input as plan
}
