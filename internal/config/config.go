// Package config lit les réglages du portail dans l'environnement.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

// Config rassemble tous les réglages. Chaque champ a une variable
// d'environnement ; la liste complète est dans le README.
type Config struct {
	ListenAddr string
	DataDir    string
	CatalogDir string
	PolicyDir  string
	// UIDir : dossier de l'interface construite, servi tel quel s'il est posé.
	UIDir string

	// DryRun : plan et analyse seulement. Ni apply, ni commit.
	DryRun bool
	// AllowDestroy : dérogation qui rend une destruction approuvable.
	AllowDestroy bool
	TokenTTL     time.Duration
	DefaultUser  string
	// TrustedUserHeader : en-tête dans lequel le proxy d'authentification
	// pose l'identité. Le portail lui fait confiance sans autre contrôle.
	TrustedUserHeader string
	// RequireUser : sans identité dans l'en-tête, l'API répond 401.
	RequireUser bool

	// LogLevel : debug, info, warn ou error.
	LogLevel string

	// Bornes de ressources.
	CommandTimeout time.Duration
	MaxQueue       int
	MaxBodyBytes   int64
	MaxRequests    int
	WorkdirTTL     time.Duration
	AuditMaxBytes  int64
	// RateLimitPerMinute : écritures par utilisateur et par minute. 0 : sans plafond.
	RateLimitPerMinute int
	// ShutdownGrace : temps laissé à la chaîne en cours après SIGTERM.
	ShutdownGrace time.Duration

	// TerraformCLIConfig : fichier de configuration CLI de Terraform. Dans
	// l'image, il n'autorise que le miroir local. Vide : mode en ligne.
	TerraformCLIConfig string
	// PluginCacheDir : cache des fournisseurs, partagé par toutes les demandes.
	PluginCacheDir string

	LLMMode    string
	LLMBaseURL string
	LLMModel   string
	LLMAPIKey  string

	// ClusterAccessFile : fichier d'accès au cluster, donné à Terraform seul.
	ClusterAccessFile string

	GitOpsRepoURL  string
	GitOpsBranch   string
	GitAuthorName  string
	GitAuthorEmail string

	ArgoServer    string
	ArgoApp       string
	ArgoToken     string
	ArgoPlaintext bool
	ArgoTimeout   int
}

// FromEnv lit l'environnement. Les chemins sont rendus absolus.
func FromEnv() (Config, error) {
	c := Config{
		ListenAddr:        env("LISTEN_ADDR", ":8080"),
		DataDir:           env("DATA_DIR", "data"),
		CatalogDir:        env("CATALOG_DIR", "catalog"),
		PolicyDir:         env("POLICY_DIR", "policies"),
		UIDir:             env("UI_DIR", ""),
		DefaultUser:       env("DEFAULT_USER", "anonyme"),
		TrustedUserHeader: env("TRUSTED_USER_HEADER", "X-Forwarded-User"),
		LogLevel:          env("LOG_LEVEL", "info"),
		// Variable vide : mode en ligne, Terraform télécharge depuis le registre.
		TerraformCLIConfig: os.Getenv("TF_CLI_CONFIG_FILE"),
		PluginCacheDir:     env("TF_PLUGIN_CACHE_DIR", ""),
		LLMMode:            env("LLM_MODE", "mock"),
		LLMBaseURL:         env("LLM_BASE_URL", "http://localhost:11434/v1"),
		LLMModel:           env("LLM_MODEL", "qwen2.5-coder:7b"),
		LLMAPIKey:          env("LLM_API_KEY", ""),
		ClusterAccessFile:  env("TF_KUBECONFIG", ""),
		GitOpsRepoURL:      env("GITOPS_REPO_URL", ""),
		GitOpsBranch:       env("GITOPS_BRANCH", "main"),
		GitAuthorName:      env("GIT_AUTHOR_NAME", "infra-portal"),
		GitAuthorEmail:     env("GIT_AUTHOR_EMAIL", "infra-portal@example.invalid"),
		ArgoServer:         env("ARGOCD_SERVER", ""),
		ArgoApp:            env("ARGOCD_APP", "portal-apps"),
		ArgoToken:          env("ARGOCD_AUTH_TOKEN", ""),
	}
	var err error
	if c.DryRun, err = boolEnv("DRY_RUN"); err != nil {
		return c, err
	}
	if c.AllowDestroy, err = boolEnv("ALLOW_DESTROY"); err != nil {
		return c, err
	}
	if c.ArgoPlaintext, err = boolEnv("ARGOCD_PLAINTEXT"); err != nil {
		return c, err
	}
	ttl, err := intEnv("CONFIRMATION_TTL_SECONDS", 900)
	if err != nil {
		return c, err
	}
	c.TokenTTL = time.Duration(ttl) * time.Second
	if c.ArgoTimeout, err = intEnv("ARGOCD_TIMEOUT_SECONDS", 180); err != nil {
		return c, err
	}
	if c.RequireUser, err = boolEnv("REQUIRE_USER"); err != nil {
		return c, err
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return c, fmt.Errorf("LOG_LEVEL : debug, info, warn ou error attendu")
	}
	if !headerRe.MatchString(c.TrustedUserHeader) {
		return c, fmt.Errorf("TRUSTED_USER_HEADER : nom d'en-tête HTTP attendu")
	}
	seconds := func(key string, fallback int, into *time.Duration) error {
		n, err := intEnv(key, fallback)
		*into = time.Duration(n) * time.Second
		return err
	}
	if err := seconds("COMMAND_TIMEOUT_SECONDS", 300, &c.CommandTimeout); err != nil {
		return c, err
	}
	if err := seconds("SHUTDOWN_GRACE_SECONDS", 25, &c.ShutdownGrace); err != nil {
		return c, err
	}
	if c.MaxQueue, err = intEnv("MAX_QUEUE", 4); err != nil {
		return c, err
	}
	if c.MaxRequests, err = intEnv("MAX_REQUESTS", 500); err != nil {
		return c, err
	}
	body, err := intEnv("MAX_BODY_BYTES", 64*1024)
	if err != nil {
		return c, err
	}
	c.MaxBodyBytes = int64(body)
	auditMax, err := intEnv("AUDIT_MAX_BYTES", 10<<20)
	if err != nil {
		return c, err
	}
	c.AuditMaxBytes = int64(auditMax)
	hours, err := intEnv("WORKDIR_TTL_HOURS", 24)
	if err != nil {
		return c, err
	}
	c.WorkdirTTL = time.Duration(hours) * time.Hour
	if c.RateLimitPerMinute, err = intEnvMin("RATE_LIMIT_PER_MINUTE", 60, 0); err != nil {
		return c, err
	}
	// Un dossier de travail purgé avant l'expiration du jeton rendrait une
	// demande en attente inapprouvable.
	if c.WorkdirTTL <= c.TokenTTL {
		return c, fmt.Errorf("WORKDIR_TTL_HOURS doit dépasser CONFIRMATION_TTL_SECONDS")
	}
	// argocd attend la synchronisation : le délai par commande doit le lui laisser.
	if c.ArgoServer != "" && c.CommandTimeout <= time.Duration(c.ArgoTimeout)*time.Second {
		return c, fmt.Errorf("COMMAND_TIMEOUT_SECONDS doit dépasser ARGOCD_TIMEOUT_SECONDS")
	}
	if c.LLMMode != "mock" && c.LLMMode != "live" {
		return c, fmt.Errorf("LLM_MODE : « mock » ou « live » attendu")
	}
	for _, p := range []*string{&c.DataDir, &c.CatalogDir, &c.PolicyDir, &c.UIDir, &c.ClusterAccessFile, &c.TerraformCLIConfig, &c.PluginCacheDir} {
		if *p == "" {
			continue
		}
		abs, err := filepath.Abs(*p)
		if err != nil {
			return c, err
		}
		*p = abs
	}
	if c.PluginCacheDir == "" {
		c.PluginCacheDir = filepath.Join(c.DataDir, "plugin-cache")
	}
	if c.TerraformCLIConfig != "" {
		if _, err := os.Stat(c.TerraformCLIConfig); err != nil {
			return c, fmt.Errorf("TF_CLI_CONFIG_FILE : fichier illisible (%s)", c.TerraformCLIConfig)
		}
	}
	return c, nil
}

var headerRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)

func env(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

// boolEnv lit un booléen ; absent ou vide, il vaut false.
func boolEnv(key string) (bool, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s : true ou false attendu", key)
	}
	return b, nil
}

func intEnv(key string, fallback int) (int, error) { return intEnvMin(key, fallback, 1) }

// intEnvMin lit un entier au moins égal à lowest.
func intEnvMin(key string, fallback, lowest int) (int, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lowest {
		if lowest <= 0 {
			return 0, fmt.Errorf("%s : entier positif ou nul attendu", key)
		}
		return 0, fmt.Errorf("%s : entier positif attendu", key)
	}
	return n, nil
}
