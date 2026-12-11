// Package model porte les types partagés : la demande et ce qui s'y attache.
package model

import "time"

// Status est l'état d'une demande.
type Status string

const (
	// StatusRefused : la demande ne respecte pas le schéma du module.
	StatusRefused Status = "refusee"
	// StatusFailed : une étape technique a échoué (fmt, validate, plan…).
	StatusFailed Status = "echec"
	// StatusBlocked : un constat bloquant interdit l'approbation.
	StatusBlocked Status = "bloquee"
	// StatusNoChange : le plan ne change rien.
	StatusNoChange Status = "sans_changement"
	// StatusDryRun : mode dry-run, la demande s'arrête après l'analyse.
	StatusDryRun Status = "dry_run"
	// StatusAwaiting : planifiée, en attente d'une approbation humaine.
	StatusAwaiting Status = "attente_approbation"
	// StatusRejected : un humain a dit non.
	StatusRejected Status = "rejetee"
	// StatusApplied : approuvée et livrée.
	StatusApplied Status = "appliquee"
	// StatusApplyFailed : approuvée, mais la livraison a échoué.
	StatusApplyFailed Status = "echec_application"
)

// Sévérités des constats.
const (
	SeverityBlocking = "bloquant"
	SeverityWarning  = "avertissement"
)

// Step est une étape de la chaîne (fmt, init, validate, plan, analyse…).
type Step struct {
	Name       string `json:"name"`
	OK         bool   `json:"ok"`
	Output     string `json:"output,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}

// Finding est un constat d'analyse.
type Finding struct {
	Source   string `json:"source"`
	Rule     string `json:"rule"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Resource string `json:"resource,omitempty"`
}

// PlanSummary compte les ressources ou fichiers touchés.
type PlanSummary struct {
	Add     int `json:"add"`
	Change  int `json:"change"`
	Destroy int `json:"destroy"`
}

// Decision garde qui a tranché, et quand.
type Decision struct {
	By     string    `json:"by"`
	At     time.Time `json:"at"`
	Action string    `json:"action"`
}

// Request est une demande d'infrastructure et tout son historique.
type Request struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Requester string    `json:"requester"`
	// Source : « formulaire » ou « texte_libre ».
	Source string `json:"source"`
	// Prompt : le texte libre d'origine, s'il y en a un.
	Prompt string `json:"prompt,omitempty"`

	Module        string         `json:"module"`
	ModuleVersion string         `json:"module_version,omitempty"`
	Kind          string         `json:"kind,omitempty"`
	Params        map[string]any `json:"params"`
	StackKey      string         `json:"stack_key,omitempty"`

	Status Status   `json:"status"`
	Errors []string `json:"errors,omitempty"`

	Steps []Step `json:"steps,omitempty"`
	// Code : le code assemblé, par nom de fichier.
	Code     map[string]string `json:"code,omitempty"`
	Diff     string            `json:"diff,omitempty"`
	Summary  PlanSummary       `json:"summary"`
	Findings []Finding         `json:"findings"`
	// Blocking : vrai si un constat bloquant interdit l'approbation.
	Blocking bool `json:"blocking"`
	// Destructive : vrai si la livraison supprime quelque chose.
	Destructive bool `json:"destructive"`

	// Fingerprint : empreinte de ce qui sera livré, liée au jeton.
	Fingerprint string `json:"fingerprint,omitempty"`
	// BaseCommit : commit du dépôt GitOps sur lequel le diff a été calculé.
	BaseCommit     string     `json:"base_commit,omitempty"`
	TokenExpiresAt *time.Time `json:"token_expires_at,omitempty"`

	// RollbackOf : identifiant de la demande que celle-ci annule.
	RollbackOf string `json:"rollback_of,omitempty"`
	// RolledBackBy : identifiant de la demande qui a annulé celle-ci.
	RolledBackBy string `json:"rolled_back_by,omitempty"`

	Decision    *Decision `json:"decision,omitempty"`
	Commit      string    `json:"commit,omitempty"`
	Sync        string    `json:"sync,omitempty"`
	ApplyOutput string    `json:"apply_output,omitempty"`
}
