variable "team" {
  description = "Équipe propriétaire."
  type        = string
}

variable "service" {
  description = "Nom court du service."
  type        = string
}

variable "tier" {
  description = "Criticité : critical, standard ou low."
  type        = string
  default     = "standard"

  validation {
    condition     = contains(["critical", "standard", "low"], var.tier)
    error_message = "Criticité inconnue."
  }
}

variable "owner_email" {
  description = "Courriel du propriétaire."
  type        = string
}

variable "on_call" {
  description = "Astreinte hors heures ouvrées."
  type        = bool
  default     = false
}

variable "retention_days" {
  description = "Rétention des journaux, en jours."
  type        = number
  default     = 30

  validation {
    condition     = var.retention_days >= 7 && var.retention_days <= 365
    error_message = "La rétention doit être entre 7 et 365 jours."
  }
}
