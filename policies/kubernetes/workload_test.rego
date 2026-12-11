package kubernetes_test

import data.kubernetes
import rego.v1

container := {
	"name": "app",
	"image": "nginxinc/nginx-unprivileged:1.29-alpine",
	"securityContext": {"privileged": false, "allowPrivilegeEscalation": false},
	"resources": {"limits": {"cpu": "100m", "memory": "64Mi"}},
}

deployment(c, replicas) := {
	"apiVersion": "apps/v1",
	"kind": "Deployment",
	"metadata": {"name": "vitrine", "namespace": "team-paiement", "labels": {"team": "paiement"}},
	"spec": {
		"replicas": replicas,
		"template": {"spec": {"securityContext": {"runAsNonRoot": true}, "containers": [c]}},
	},
}

service(type) := {
	"apiVersion": "v1",
	"kind": "Service",
	"metadata": {"name": "vitrine", "namespace": "team-paiement", "labels": {"team": "paiement"}},
	"spec": {"type": type},
}

rules(results) := {r.rule | some r in results}

test_hardened_deployment_passes if {
	count(kubernetes.deny) == 0 with input as deployment(container, 2)
	count(kubernetes.warn) == 0 with input as deployment(container, 2)
}

test_cluster_ip_service_passes if {
	count(kubernetes.deny) == 0 with input as service("ClusterIP")
}

test_privileged_container_is_denied if {
	c := object.union(container, {"securityContext": {"privileged": true, "allowPrivilegeEscalation": false}})
	"no-privileged" in rules(kubernetes.deny) with input as deployment(c, 2)
}

test_privilege_escalation_must_be_disabled if {
	c := object.union(object.remove(container, ["securityContext"]), {"securityContext": {"privileged": false}})
	"no-privilege-escalation" in rules(kubernetes.deny) with input as deployment(c, 2)
}

test_latest_image_is_denied if {
	c := object.union(container, {"image": "nginx:latest"})
	"no-latest-image" in rules(kubernetes.deny) with input as deployment(c, 2)
}

test_image_without_tag_is_denied if {
	c := object.union(container, {"image": "registry.example.com:5000/nginx"})
	"no-latest-image" in rules(kubernetes.deny) with input as deployment(c, 2)
}

test_image_with_digest_passes if {
	c := object.union(container, {"image": "nginx@sha256:0000000000000000000000000000000000000000000000000000000000000000"})
	not "no-latest-image" in rules(kubernetes.deny) with input as deployment(c, 2)
}

test_missing_limits_are_denied if {
	c := object.remove(container, ["resources"])
	"resource-limits" in rules(kubernetes.deny) with input as deployment(c, 2)
}

test_init_containers_are_checked_too if {
	bad := object.union(container, {"name": "init", "image": "busybox:latest"})
	d := object.union(deployment(container, 2), {"spec": {"template": {"spec": {"initContainers": [bad]}}}})
	"no-latest-image" in rules(kubernetes.deny) with input as d
}

test_host_network_is_denied if {
	d := object.union(deployment(container, 2), {"spec": {"template": {"spec": {"hostNetwork": true}}}})
	"no-host-access" in rules(kubernetes.deny) with input as d
}

test_root_is_denied if {
	d := object.union(deployment(container, 2), {"spec": {"template": {"spec": {"securityContext": {"runAsNonRoot": false}}}}})
	"run-as-non-root" in rules(kubernetes.deny) with input as d
}

test_missing_team_label_is_denied if {
	d := object.union(deployment(container, 2), {"metadata": {"labels": {"team": ""}}})
	"team-label" in rules(kubernetes.deny) with input as d
}

test_namespace_outside_teams_is_denied if {
	d := object.union(deployment(container, 2), {"metadata": {"namespace": "kube-system"}})
	"team-namespace" in rules(kubernetes.deny) with input as d
}

test_other_kinds_are_denied if {
	crb := {"kind": "ClusterRoleBinding", "metadata": {"name": "admin"}}
	"allowed-kinds" in rules(kubernetes.deny) with input as crb
}

test_load_balancer_service_is_denied if {
	"internal-service" in rules(kubernetes.deny) with input as service("LoadBalancer")
}

test_single_replica_is_a_warning if {
	count(kubernetes.deny) == 0 with input as deployment(container, 1)
	"single-replica" in rules(kubernetes.warn) with input as deployment(container, 1)
}
