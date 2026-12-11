locals {
  namespace = "team-${var.team}"

  labels = {
    "team"                         = var.team
    "environment"                  = var.environment
    "app.kubernetes.io/managed-by" = "infra-portal"
  }
}

resource "kubernetes_namespace_v1" "this" {
  metadata {
    name   = local.namespace
    labels = local.labels
  }

  lifecycle {
    prevent_destroy = true
  }
}

# Plafond global du namespace : la somme des pods ne peut pas le dépasser.
resource "kubernetes_resource_quota_v1" "this" {
  metadata {
    name      = "team-quota"
    namespace = kubernetes_namespace_v1.this.metadata[0].name
    labels    = local.labels
  }

  spec {
    hard = {
      "limits.cpu"      = tostring(var.cpu_limit)
      "limits.memory"   = "${var.memory_limit_gi}Gi"
      "requests.cpu"    = tostring(var.cpu_limit)
      "requests.memory" = "${var.memory_limit_gi}Gi"
      "pods"            = tostring(var.max_pods)
    }
  }

  lifecycle {
    prevent_destroy = true
  }
}

# Valeurs par défaut : un conteneur sans limites en reçoit quand même.
resource "kubernetes_limit_range_v1" "this" {
  metadata {
    name      = "team-defaults"
    namespace = kubernetes_namespace_v1.this.metadata[0].name
    labels    = local.labels
  }

  spec {
    limit {
      type = "Container"

      default = {
        cpu    = "250m"
        memory = "256Mi"
      }

      default_request = {
        cpu    = "50m"
        memory = "64Mi"
      }
    }
  }

  lifecycle {
    prevent_destroy = true
  }
}

# Isolation réseau : seuls les pods du namespace peuvent se parler.
resource "kubernetes_network_policy_v1" "same_namespace_only" {
  metadata {
    name      = "same-namespace-only"
    namespace = kubernetes_namespace_v1.this.metadata[0].name
    labels    = local.labels
  }

  spec {
    pod_selector {}

    policy_types = ["Ingress"]

    ingress {
      from {
        pod_selector {}
      }
    }
  }

  lifecycle {
    prevent_destroy = true
  }
}
