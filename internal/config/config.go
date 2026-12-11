// Package config lit les réglages du portail dans l'environnement.
package config

import (
	"fmt"
	"os"
	"path/filepath"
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
		LLMMode:           env("LLM_MODE", "mock"),
		LLMBaseURL:        env("LLM_BASE_URL", "http://localhost:11434/v1"),
		LLMModel:          env("LLM_MODEL", "qwen2.5-coder:7b"),
		LLMAPIKey:         env("LLM_API_KEY", ""),
		ClusterAccessFile: env("TF_KUBECONFIG", ""),
		GitOpsRepoURL:     env("GITOPS_REPO_URL", ""),
		GitOpsBranch:      env("GITOPS_BRANCH", "main"),
		GitAuthorName:     env("GIT_AUTHOR_NAME", "infra-portal"),
		GitAuthorEmail:    env("GIT_AUTHOR_EMAIL", "infra-portal@example.invalid"),
		ArgoServer:        env("ARGOCD_SERVER", ""),
		ArgoApp:           env("ARGOCD_APP", "portal-apps"),
		ArgoToken:         env("ARGOCD_AUTH_TOKEN", ""),
	}
	var err error
	if c.DryRun, err = boolEnv("DRY_RUN", false); err != nil {
		return c, err
	}
	if c.AllowDestroy, err = boolEnv("ALLOW_DESTROY", false); err != nil {
		return c, err
	}
	if c.ArgoPlaintext, err = boolEnv("ARGOCD_PLAINTEXT", false); err != nil {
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
	if c.LLMMode != "mock" && c.LLMMode != "live" {
		return c, fmt.Errorf("LLM_MODE : « mock » ou « live » attendu")
	}
	for _, p := range []*string{&c.DataDir, &c.CatalogDir, &c.PolicyDir, &c.UIDir, &c.ClusterAccessFile} {
		if *p == "" {
			continue
		}
		abs, err := filepath.Abs(*p)
		if err != nil {
			return c, err
		}
		*p = abs
	}
	return c, nil
}

func env(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

func boolEnv(key string, fallback bool) (bool, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return fallback, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s : true ou false attendu", key)
	}
	return b, nil
}

func intEnv(key string, fallback int) (int, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s : entier positif attendu", key)
	}
	return n, nil
}
