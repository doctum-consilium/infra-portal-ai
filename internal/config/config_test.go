package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// clear retire du test toute variable du portail héritée du poste.
func clear(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"LISTEN_ADDR", "DATA_DIR", "TRUSTED_USER_HEADER", "REQUIRE_USER", "TF_CLI_CONFIG_FILE", "TF_PLUGIN_CACHE_DIR",
		"COMMAND_TIMEOUT_SECONDS", "SHUTDOWN_GRACE_SECONDS", "MAX_QUEUE", "MAX_REQUESTS", "MAX_BODY_BYTES", "AUDIT_MAX_BYTES",
		"WORKDIR_TTL_HOURS", "RATE_LIMIT_PER_MINUTE", "CONFIRMATION_TTL_SECONDS", "ARGOCD_SERVER", "ARGOCD_TIMEOUT_SECONDS",
		"LLM_MODE", "LOG_LEVEL", "DRY_RUN", "ALLOW_DESTROY", "ARGOCD_PLAINTEXT",
	} {
		t.Setenv(key, "")
	}
	t.Setenv("DATA_DIR", t.TempDir())
}

// Les défauts gardent le comportement du démonstrateur : même en-tête
// d'identité, identité facultative, Terraform en ligne.
func TestDefaultsKeepTheDemoBehaviourAndBoundEverything(t *testing.T) {
	clear(t)
	c, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.TrustedUserHeader != "X-Forwarded-User" || c.RequireUser || c.TerraformCLIConfig != "" {
		t.Errorf("défauts d'identité ou de Terraform inattendus : %+v", c)
	}
	if c.CommandTimeout != 5*time.Minute || c.MaxQueue != 4 || c.MaxBodyBytes != 65536 || c.MaxRequests != 500 ||
		c.WorkdirTTL != 24*time.Hour || c.AuditMaxBytes != 10<<20 || c.RateLimitPerMinute != 60 || c.ShutdownGrace != 25*time.Second {
		t.Errorf("bornes par défaut inattendues : %+v", c)
	}
	if c.PluginCacheDir != filepath.Join(c.DataDir, "plugin-cache") {
		t.Errorf("cache des fournisseurs : %s", c.PluginCacheDir)
	}
}

func TestProductionSettingsAreRead(t *testing.T) {
	clear(t)
	rc := filepath.Join(t.TempDir(), "offline.tfrc")
	if err := os.WriteFile(rc, []byte("# vide\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"TRUSTED_USER_HEADER": "X-Auth-Request-Email", "REQUIRE_USER": "true", "TF_CLI_CONFIG_FILE": rc,
		"COMMAND_TIMEOUT_SECONDS": "120", "MAX_QUEUE": "2", "MAX_BODY_BYTES": "4096", "MAX_REQUESTS": "50",
		"WORKDIR_TTL_HOURS": "2", "RATE_LIMIT_PER_MINUTE": "0", "SHUTDOWN_GRACE_SECONDS": "10", "AUDIT_MAX_BYTES": "1000",
	} {
		t.Setenv(key, value)
	}
	c, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.TrustedUserHeader != "X-Auth-Request-Email" || !c.RequireUser || c.TerraformCLIConfig != rc ||
		c.CommandTimeout != 2*time.Minute || c.MaxQueue != 2 || c.MaxBodyBytes != 4096 || c.MaxRequests != 50 ||
		c.WorkdirTTL != 2*time.Hour || c.RateLimitPerMinute != 0 || c.ShutdownGrace != 10*time.Second || c.AuditMaxBytes != 1000 {
		t.Errorf("réglages mal lus : %+v", c)
	}
}

func TestIncoherentSettingsStopTheStart(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"MAX_QUEUE":               {"MAX_QUEUE": "0"},
		"COMMAND_TIMEOUT_SECONDS": {"COMMAND_TIMEOUT_SECONDS": "-5"},
		"RATE_LIMIT_PER_MINUTE":   {"RATE_LIMIT_PER_MINUTE": "-1"},
		"MAX_BODY_BYTES":          {"MAX_BODY_BYTES": "beaucoup"},
		"REQUIRE_USER":            {"REQUIRE_USER": "peut-être"},
		"LOG_LEVEL":               {"LOG_LEVEL": "bavard"},
		"TRUSTED_USER_HEADER":     {"TRUSTED_USER_HEADER": "X Bad:Header"},
		"TF_CLI_CONFIG_FILE":      {"TF_CLI_CONFIG_FILE": "/chemin/absent.tfrc"},
		// Le dossier de travail partirait avant l'expiration du jeton.
		"WORKDIR_TTL_HOURS": {"WORKDIR_TTL_HOURS": "1", "CONFIRMATION_TTL_SECONDS": "7200"},
		// argocd serait tué avant la fin de son attente.
		"ARGOCD_TIMEOUT_SECONDS": {"ARGOCD_SERVER": "argocd.example:443", "COMMAND_TIMEOUT_SECONDS": "60", "ARGOCD_TIMEOUT_SECONDS": "180"},
	} {
		t.Run(name, func(t *testing.T) {
			clear(t)
			for key, value := range env {
				t.Setenv(key, value)
			}
			if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("attendu une erreur qui nomme %s, obtenu %v", name, err)
			}
		})
	}
}
