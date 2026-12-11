//go:build integration

package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/doctum-consilium/infra-portal-ai/internal/model"
	"github.com/doctum-consilium/infra-portal-ai/internal/portal"
)

// providerMirror construit, une fois, le miroir local des fournisseurs du
// catalogue, avec le script que l'image utilise.
func providerMirror(t *testing.T, root string) string {
	t.Helper()
	base, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "infra-portal-ai", "mirror")
	if _, err := os.Stat(filepath.Join(dir, "registry.terraform.io", "hashicorp", "random")); err == nil {
		return dir
	}
	scratch := filepath.Join(base, "infra-portal-ai", "tmp")
	if err := os.MkdirAll(scratch, 0o750); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(root, "scripts", "mirror-providers.sh"), filepath.Join(root, "catalog"), dir)
	cmd.Env = append(os.Environ(), "TMPDIR="+scratch)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("construction du miroir : %v\n%s", err, out)
	}
	return dir
}

// offlineConfig écrit une configuration CLI identique à celle de l'image
// (image/offline.tfrc), mais qui pointe vers mirror.
func offlineConfig(t *testing.T, root, mirror string) string {
	t.Helper()
	shipped, err := os.ReadFile(filepath.Join(root, "image", "offline.tfrc"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(shipped), `"/app/terraform/providers"`) || !strings.Contains(string(shipped), "direct {\n    exclude = [\"*/*/*\"]") {
		t.Fatal("image/offline.tfrc ne ferme plus la voie directe pour tous les fournisseurs")
	}
	path := filepath.Join(t.TempDir(), "offline.tfrc")
	content := strings.Replace(string(shipped), "/app/terraform/providers", mirror, 1)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Aucun téléchargement à l'exécution : avec la configuration de l'image,
// Terraform installe le fournisseur depuis le miroir local, par un lien, et
// la chaîne complète passe avec un cache vide.
func TestRealOfflineMirrorServesPlanAndApplyWithoutTheRegistry(t *testing.T) {
	var mirror string
	r := newRigWith(t, false, false, func(o *portal.Options) {
		root, _ := filepath.Abs(filepath.Join("..", ".."))
		mirror = providerMirror(t, root)
		o.TerraformCLIConfig = offlineConfig(t, root, mirror)
		o.PluginCacheDir = filepath.Join(t.TempDir(), "cache-vide")
		if err := os.MkdirAll(o.PluginCacheDir, 0o750); err != nil {
			t.Fatal(err)
		}
	})
	p := r.submit("service-record", map[string]any{"team": "paiement", "service": "api", "owner_email": "lea@example.com"})
	r.mustAwait(p)
	if applied := r.approve(p); applied.Status != model.StatusApplied {
		t.Fatalf("apply hors ligne : %s %v", applied.Status, applied.Errors)
	}
	// Le fournisseur du dossier de travail est un lien qui finit dans le miroir.
	pattern := filepath.Join(r.dataDir, "requests", p.Request.ID, ".terraform", "providers", "registry.terraform.io", "hashicorp", "random", "*", "linux_amd64")
	matches, _ := filepath.Glob(pattern)
	if len(matches) != 1 {
		t.Fatalf("fournisseur introuvable dans le dossier de travail : %v", matches)
	}
	target, err := filepath.EvalSymlinks(matches[0])
	if err != nil || !strings.HasPrefix(target, mirror) {
		t.Fatalf("le fournisseur ne vient pas du miroir : %s (%v)", target, err)
	}
	// Ni le dossier de travail ni le cache ne portent de copie du binaire.
	for _, dir := range []string{filepath.Join(r.dataDir, "requests"), filepath.Dir(matches[0])} {
		var size int64
		_ = filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
			if err == nil && info.Mode().IsRegular() {
				size += info.Size()
			}
			return nil
		})
		if size > 1<<20 {
			t.Errorf("%s pèse %d octets : une copie du fournisseur y a été faite", dir, size)
		}
	}
}

// La voie directe est fermée : si le fournisseur manque au miroir, `terraform
// init` échoue tout de suite. Il n'essaie pas le registre public.
func TestRealOfflineConfigNeverFallsBackToTheRegistry(t *testing.T) {
	r := newRigWith(t, false, false, func(o *portal.Options) {
		root, _ := filepath.Abs(filepath.Join("..", ".."))
		empty := filepath.Join(t.TempDir(), "miroir-vide")
		if err := os.MkdirAll(empty, 0o750); err != nil {
			t.Fatal(err)
		}
		o.TerraformCLIConfig = offlineConfig(t, root, empty)
		o.PluginCacheDir = filepath.Join(t.TempDir(), "cache-vide")
		if err := os.MkdirAll(o.PluginCacheDir, 0o750); err != nil {
			t.Fatal(err)
		}
	})
	started := time.Now()
	p := r.submit("service-record", map[string]any{"team": "paiement", "service": "api", "owner_email": "lea@example.com"})
	if p.Request.Status != model.StatusFailed || p.Token != "" {
		t.Fatalf("attendu un échec technique, obtenu %s", p.Request.Status)
	}
	last := p.Request.Steps[len(p.Request.Steps)-1]
	if last.Name != "terraform init" || last.OK || !strings.Contains(last.Output, "hashicorp/random") {
		t.Fatalf("étape en échec inattendue : %+v", last)
	}
	if strings.Contains(last.Output, "registry.terraform.io/v1") || time.Since(started) > 30*time.Second {
		t.Fatalf("terraform semble avoir essayé le registre : %s", last.Output)
	}
}

// Arrêt propre : le vrai binaire, à SIGTERM, s'arrête avec le code 0 et le
// dit dans ses journaux, en JSON sur la sortie standard.
func TestRealPortalStopsCleanlyOnSigterm(t *testing.T) {
	root, _ := filepath.Abs(filepath.Join("..", ".."))
	bin := filepath.Join(t.TempDir(), "portal")
	if out, err := exec.Command("go", "build", "-o", bin, filepath.Join(root, "cmd", "portal")).CombinedOutput(); err != nil {
		t.Fatalf("build : %v\n%s", err, out)
	}
	logs, err := os.Create(filepath.Join(t.TempDir(), "portal.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	cmd := exec.Command(bin)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "LISTEN_ADDR=127.0.0.1:0", "DATA_DIR=" + t.TempDir(),
		"CATALOG_DIR=" + filepath.Join(root, "catalog"), "POLICY_DIR=" + filepath.Join(root, "policies"),
	}
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	read := func() string { data, _ := os.ReadFile(logs.Name()); return string(data) }
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(read(), `"msg":"portail démarré"`) {
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("le portail n'a pas démarré :\n%s", read())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("code de sortie non nul après SIGTERM : %v\n%s", err, read())
		}
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("le portail ne s'est pas arrêté après SIGTERM")
	}
	out := read()
	for _, want := range []string{`"msg":"arrêt demandé"`, `"msg":"portail arrêté"`, `"chaine_annulee":false`} {
		if !strings.Contains(out, want) {
			t.Errorf("ligne absente des journaux : %s\n%s", want, out)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if !strings.HasPrefix(line, "{") || !strings.HasSuffix(line, "}") {
			t.Errorf("ligne de journal hors JSON : %s", line)
		}
	}
}
