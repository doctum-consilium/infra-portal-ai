# Identifiant stable du service : tiré une fois, jamais remplacé.
resource "random_id" "service" {
  byte_length = 4

  lifecycle {
    prevent_destroy = true
  }
}

# La fiche elle-même. `terraform_data` garde ses données dans l'état Terraform
# et se met à jour sur place : changer la criticité ne détruit rien.
resource "terraform_data" "record" {
  input = {
    id             = "svc-${var.team}-${var.service}-${random_id.service.hex}"
    team           = var.team
    service        = var.service
    tier           = var.tier
    owner_email    = var.owner_email
    on_call        = var.on_call
    retention_days = var.retention_days
  }

  lifecycle {
    prevent_destroy = true
  }
}
