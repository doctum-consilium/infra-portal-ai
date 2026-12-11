variable "team" {
  description = "Nom court de l'équipe."
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,20}$", var.team))
    error_message = "Le nom d'équipe doit être en minuscules, chiffres et tirets."
  }
}

variable "environment" {
  description = "Environnement : dev, staging ou prod."
  type        = string
  default     = "dev"

  validation {
    condition     = contains(["dev", "staging", "prod"], var.environment)
    error_message = "Environnement inconnu."
  }
}

variable "cpu_limit" {
  description = "Quota CPU du namespace, en cœurs."
  type        = number
  default     = 2

  validation {
    condition     = var.cpu_limit >= 1 && var.cpu_limit <= 16 && floor(var.cpu_limit) == var.cpu_limit
    error_message = "Le quota CPU doit être un entier entre 1 et 16."
  }
}

variable "memory_limit_gi" {
  description = "Quota mémoire du namespace, en Gi."
  type        = number
  default     = 4

  validation {
    condition     = var.memory_limit_gi >= 1 && var.memory_limit_gi <= 64 && floor(var.memory_limit_gi) == var.memory_limit_gi
    error_message = "Le quota mémoire doit être un entier entre 1 et 64."
  }
}

variable "max_pods" {
  description = "Nombre maximal de pods."
  type        = number
  default     = 20

  validation {
    condition     = var.max_pods >= 1 && var.max_pods <= 100 && floor(var.max_pods) == var.max_pods
    error_message = "Le nombre de pods doit être un entier entre 1 et 100."
  }
}
