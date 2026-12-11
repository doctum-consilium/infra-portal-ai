package portal

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/doctum-consilium/infra-portal-ai/internal/model"
)

const webPath = "apps/web-app/paiement/vitrine"

// Voie GitOps de bout en bout, sur un vrai dépôt Git : rien n'est écrit avant
// l'approbation, puis un commit est poussé et ArgoCD est sollicité.
func TestGitOpsCommitsOnlyAfterApprovalThenSyncs(t *testing.T) {
	k := newKit(t, withGitOps)
	before := k.remoteHead()

	p := k.submit("web-app", webParams)
	r := p.Request
	if r.Status != model.StatusAwaiting || p.Token == "" || r.Summary.Add != 2 || r.BaseCommit != before {
		t.Fatalf("attendu deux fichiers à ajouter, en attente : %+v", r)
	}
	if !strings.Contains(r.Diff, "+++ b/"+webPath+"/deployment.yaml") || !strings.Contains(r.Diff, `+  namespace: "team-paiement"`) {
		t.Fatalf("diff inattendu :\n%s", r.Diff)
	}
	if k.remoteHead() != before || k.count("argocd") != 0 {
		t.Fatal("le dépôt ou ArgoCD a été touché avant l'approbation")
	}

	k.approve(p)
	stored, _ := k.svc.Get(r.ID)
	if stored.Commit == "" || stored.Commit != k.remoteHead() || stored.Commit == before {
		t.Fatalf("le commit enregistré doit être la tête du dépôt distant : %q", stored.Commit)
	}
	files := k.remoteFiles()
	if !strings.Contains(files, webPath+"/deployment.yaml") || !strings.Contains(files, webPath+"/service.yaml") {
		t.Fatalf("manifestes absents du dépôt :\n%s", files)
	}
	message := k.gitSetup("", "--git-dir", k.remote, "log", "-1", "--format=%an|%s|%b", "main")
	if !strings.HasPrefix(message, "infra-portal|feat(web-app): livre paiement/vitrine (demande "+r.ID+")|") || !strings.Contains(message, "approuvé par marc") {
		t.Fatalf("message de commit inattendu : %s", message)
	}
	if k.count("argocd app sync portal-apps --prune") != 1 || k.count("argocd app wait portal-apps") != 1 {
		t.Fatalf("une synchronisation ArgoCD attendue : %v", k.commands())
	}
	if !strings.Contains(stored.Sync, "synchronisé") {
		t.Fatalf("issue de synchronisation : %q", stored.Sync)
	}
}

// Garde-fou 2 — droits minimaux : en voie GitOps, le portail ne lance que git,
// conftest et argocd. Jamais kubectl, jamais terraform. Le jeton ArgoCD passe
// par l'environnement, pas par les arguments.
func TestGuardrailGitOpsRouteNeverTouchesTheCluster(t *testing.T) {
	k := newKit(t, withGitOps)
	p := k.submit("web-app", webParams)
	k.approve(p)
	rb, err := k.svc.Rollback(ctx, "lea", p.Request.ID)
	if err != nil {
		t.Fatal(err)
	}
	k.approve(rb)

	k.mu.Lock()
	defer k.mu.Unlock()
	for i, line := range k.lines {
		bin := strings.SplitN(line, " ", 2)[0]
		if bin != "git" && bin != "conftest" && bin != "argocd" {
			t.Errorf("commande hors voie GitOps : %s", line)
		}
		if strings.Contains(line, argoSecret) {
			t.Errorf("le jeton ArgoCD est passé en argument : %s", line)
		}
		if _, has := k.envs[i]["KUBE_CONFIG_PATH"]; has {
			t.Errorf("un accès au cluster a été transmis à : %s", line)
		}
		if bin == "argocd" && k.envs[i]["ARGOCD_AUTH_TOKEN"] != argoSecret {
			t.Errorf("argocd doit recevoir son jeton par l'environnement : %s", line)
		}
		if bin != "argocd" && k.envs[i]["ARGOCD_AUTH_TOKEN"] != "" {
			t.Errorf("le jeton ArgoCD a été donné à : %s", line)
		}
	}
}

// Garde-fou 3 — confirmation : si le dépôt GitOps a bougé depuis le diff, le jeton ne vaut plus.
func TestGuardrailGitOpsTokenIsVoidWhenTheRepositoryMoved(t *testing.T) {
	k := newKit(t, withGitOps)
	p := k.submit("web-app", webParams)

	// Quelqu'un d'autre pousse un commit entre le plan et l'approbation.
	other := filepath.Join(t.TempDir(), "autre")
	k.gitSetup("", "clone", "--quiet", k.remote, other)
	if err := os.WriteFile(filepath.Join(other, "AUTRE.md"), []byte("changement concurrent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	k.gitSetup(other, "add", "AUTRE.md")
	k.gitSetup(other, "commit", "--quiet", "-m", "chore: changement concurrent")
	k.gitSetup(other, "push", "--quiet", "origin", "HEAD:main")
	moved := k.remoteHead()

	_, err := k.svc.Approve(ctx, "marc", p.Request.ID, p.Token)
	wantStatus(t, err, http.StatusForbidden)
	if !strings.Contains(err.Error(), "a changé") {
		t.Fatalf("message inattendu : %v", err)
	}
	if k.remoteHead() != moved || k.count("argocd") != 0 {
		t.Fatal("un commit a été poussé avec un jeton périmé")
	}
}

// Garde-fou 5 — retour arrière GitOps : un `git revert` (jamais de réécriture
// d'historique), montré d'abord, confirmé par son propre jeton, puis synchronisé.
func TestGuardrailGitOpsRollbackIsARevertWithItsOwnConfirmation(t *testing.T) {
	k := newKit(t, withGitOps)
	p := k.submit("web-app", webParams)
	k.approve(p)
	delivered := k.remoteHead()

	rb, err := k.svc.Rollback(ctx, "lea", p.Request.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := rb.Request
	if r.Status != model.StatusAwaiting || rb.Token == "" || !r.Destructive || r.Summary.Destroy != 2 {
		t.Fatalf("le retour arrière doit être destructif et attendre : %+v", r)
	}
	if !strings.Contains(r.Diff, "deleted file mode") || !strings.Contains(r.Diff, webPath+"/deployment.yaml") {
		t.Fatalf("diff du retour arrière inattendu :\n%s", r.Diff)
	}
	if k.remoteHead() != delivered {
		t.Fatal("le dépôt a bougé avant la confirmation du retour arrière")
	}
	_, err = k.svc.Approve(ctx, "marc", r.ID, p.Token)
	wantStatus(t, err, http.StatusForbidden) // le jeton de la livraison ne vaut pas pour l'annuler

	rb, err = k.svc.Rollback(ctx, "lea", p.Request.ID)
	if err != nil {
		t.Fatal(err)
	}
	k.approve(rb)
	if strings.Contains(k.remoteFiles(), webPath) {
		t.Fatalf("les manifestes devraient avoir disparu :\n%s", k.remoteFiles())
	}
	log := k.gitSetup("", "--git-dir", k.remote, "log", "--format=%s", "main")
	lines := strings.Split(log, "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "Revert ") {
		t.Fatalf("attendu 3 commits dont un revert en tête, l'historique n'est pas réécrit :\n%s", log)
	}
	if k.count("argocd app sync") != 2 {
		t.Fatal("le retour arrière doit être synchronisé")
	}
	if k.count("git -C "+filepath.Join(k.dataDir, "gitops")+" push --quiet origin HEAD:main") != 2 {
		t.Fatalf("deux push simples attendus : %v", k.commands())
	}
}

func TestGitOpsUpdateShowsADiffAndSecondSubmitWithoutChangeIsANoOp(t *testing.T) {
	k := newKit(t, withGitOps)
	k.approve(k.submit("web-app", webParams))

	same := k.submit("web-app", webParams)
	if same.Request.Status != model.StatusNoChange || same.Token != "" {
		t.Fatalf("attendu « sans changement » : %s", same.Request.Status)
	}
	update := k.submit("web-app", merge(webParams, map[string]any{"replicas": float64(3)}))
	if update.Request.Summary.Change != 1 || !strings.Contains(update.Request.Diff, "-  replicas: 2") || !strings.Contains(update.Request.Diff, "+  replicas: 3") {
		t.Fatalf("diff de mise à jour inattendu :\n%s", update.Request.Diff)
	}
}

func TestGitOpsBlockingPolicyForbidsTheCommit(t *testing.T) {
	k := newKit(t, withGitOps)
	before := k.remoteHead()
	k.conftestCode = 1
	k.conftestOut = `[{"filename":"deployment.yaml","failures":[{"msg":"image sans version","metadata":{"rule":"no-latest-image"}}]}]`
	p := k.submit("web-app", merge(webParams, map[string]any{"image": "nginx:latest"}))
	if p.Request.Status != model.StatusBlocked || p.Token != "" {
		t.Fatalf("attendu une demande bloquée : %s", p.Request.Status)
	}
	if k.remoteHead() != before {
		t.Fatal("le dépôt a bougé malgré le constat bloquant")
	}
}

func TestSyncFailureIsRecordedButTheCommitStays(t *testing.T) {
	k := newKit(t, withGitOps)
	p := k.submit("web-app", webParams)
	k.argoCode = 20
	req, err := k.svc.Approve(ctx, "marc", p.Request.ID, p.Token)
	if err != nil || req.Status != model.StatusApplyFailed || req.Commit == "" {
		t.Fatalf("attendu un échec de synchronisation avec commit gardé : %v %+v", err, req)
	}
}

func TestWithoutArgoTheCommitIsPushedAndSyncIsLeftToArgo(t *testing.T) {
	k := newKit(t, withGitOps, func(_ *kit, o *Options) { o.Argo.Server = "" })
	p := k.submit("web-app", webParams)
	k.approve(p)
	stored, _ := k.svc.Get(p.Request.ID)
	if stored.Commit != k.remoteHead() || k.count("argocd") != 0 || !strings.Contains(stored.Sync, "non configuré") {
		t.Fatalf("attendu un commit sans synchronisation : %+v", stored)
	}
}
