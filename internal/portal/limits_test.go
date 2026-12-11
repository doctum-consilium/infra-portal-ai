package portal

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/doctum-consilium/infra-portal-ai/internal/model"
	"github.com/doctum-consilium/infra-portal-ai/internal/runner"
)

func withQueue(n int) kitOption       { return func(_ *kit, o *Options) { o.MaxQueue = n } }
func withMaxRequests(n int) kitOption { return func(_ *kit, o *Options) { o.MaxRequests = n } }
func withRegistry(r *prometheus.Registry) kitOption {
	return func(_ *kit, o *Options) { o.Registry = r }
}

// hold retient la première commande `terraform plan` jusqu'à release, et
// compte le plus grand nombre de chaînes vues en même temps.
type hold struct {
	mu       sync.Mutex
	running  int
	peak     int
	entered  chan struct{}
	release  chan struct{}
	holdOnce sync.Once
}

func newHold(k *kit) *hold {
	h := &hold{entered: make(chan struct{}), release: make(chan struct{})}
	k.onRun = func(ctx context.Context, cmd runner.Command) error {
		if cmd.Bin != "terraform" || cmd.Args[0] != "plan" {
			return nil
		}
		h.mu.Lock()
		h.running++
		if h.running > h.peak {
			h.peak = h.running
		}
		h.mu.Unlock()
		defer func() { h.mu.Lock(); h.running--; h.mu.Unlock() }()
		first := false
		h.holdOnce.Do(func() { first = true })
		if !first {
			return nil
		}
		close(h.entered)
		select {
		case <-h.release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return h
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("jamais atteint : %s", what)
}

// Borne de ressources — une seule chaîne à la fois, file bornée : pendant
// qu'un plan tourne, MAX_QUEUE demandes attendent, la suivante reçoit 429,
// et jamais deux `terraform plan` ne tournent ensemble.
func TestGuardrailOneChainAtATimeAndBoundedQueue(t *testing.T) {
	registry := prometheus.NewRegistry()
	k := newKit(t, withQueue(2), withRegistry(registry))
	h := newHold(k)
	ctx := context.Background()

	results := make(chan error, 3)
	submit := func(service string) {
		_, err := k.svc.Submit(ctx, "lea", Submission{Module: "service-record", Params: merge(recordParams, map[string]any{"service": service})})
		results <- err
	}
	go submit("premier")
	<-h.entered
	go submit("deuxieme")
	go submit("troisieme")
	waitFor(t, "deux demandes en file", func() bool { return k.svc.gate.depth() == 2 })

	_, err := k.svc.Submit(ctx, "lea", Submission{Module: "service-record", Params: recordParams})
	wantStatus(t, err, http.StatusTooManyRequests)
	if !strings.Contains(err.Error(), "occupé") {
		t.Fatalf("message peu clair : %v", err)
	}
	// Les autres actions passent par la même file : elles sont refusées aussi.
	_, err = k.svc.Approve(ctx, "marc", "20261210-120000-abcdef", "jeton")
	wantStatus(t, err, http.StatusTooManyRequests)
	var m dto.Metric
	if err := k.svc.rejections.WithLabelValues(RejectQueueFull).Write(&m); err != nil {
		t.Fatal(err)
	}
	if got := m.GetCounter().GetValue(); got != 2 {
		t.Fatalf("2 refus comptés attendus, obtenu %v", got)
	}
	if k.count("terraform plan") != 1 {
		t.Fatalf("un seul plan doit avoir démarré, obtenu %d", k.count("terraform plan"))
	}

	close(h.release)
	for i := 0; i < 3; i++ {
		if err := <-results; err != nil {
			t.Fatalf("une demande en file a échoué : %v", err)
		}
	}
	if h.peak != 1 {
		t.Fatalf("%d plans ont tourné en même temps", h.peak)
	}
	if k.count("terraform plan") != 3 || k.svc.gate.depth() != 0 || k.svc.gate.busy() != 0 {
		t.Fatalf("file non vidée : %d plans, %d en attente", k.count("terraform plan"), k.svc.gate.depth())
	}
	// Les mesures utiles sont exposées.
	names := map[string]bool{}
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		names[f.GetName()] = true
	}
	for _, want := range []string{"infra_portal_chain_duration_seconds", "infra_portal_queue_depth", "infra_portal_chain_running", "infra_portal_rejections_total", "infra_portal_queue_capacity"} {
		if !names[want] {
			t.Errorf("mesure absente : %s", want)
		}
	}
}

// Une demande dont le demandeur est parti quitte la file sans rien lancer.
func TestQueuedRequestLeavesWhenItsCallerIsGone(t *testing.T) {
	k := newKit(t)
	h := newHold(k)
	go func() {
		_, _ = k.svc.Submit(context.Background(), "lea", Submission{Module: "service-record", Params: recordParams})
	}()
	<-h.entered
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := k.svc.Submit(ctx, "lea", Submission{Module: "service-record", Params: recordParams})
		done <- err
	}()
	waitFor(t, "une demande en file", func() bool { return k.svc.gate.depth() == 1 })
	cancel()
	wantStatus(t, <-done, http.StatusServiceUnavailable)
	close(h.release)
	if err := k.svc.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if k.count("terraform plan") != 1 {
		t.Fatal("la demande abandonnée a tout de même lancé un plan")
	}
}

// Arrêt propre : à l'annonce de l'arrêt, la chaîne en cours se termine, et
// celles qui attendaient dans la file sont refusées sans rien lancer.
func TestCloseLetsTheRunningChainFinishAndRefusesTheQueue(t *testing.T) {
	k := newKit(t)
	h := newHold(k)
	ctx := context.Background()
	running, queued := make(chan error, 1), make(chan error, 1)
	var first *Planned
	go func() {
		var err error
		first, err = k.svc.Submit(ctx, "lea", Submission{Module: "service-record", Params: recordParams})
		running <- err
	}()
	<-h.entered
	go func() {
		_, err := k.svc.Submit(ctx, "lea", Submission{Module: "service-record", Params: recordParams})
		queued <- err
	}()
	waitFor(t, "une demande en file", func() bool { return k.svc.gate.depth() == 1 })
	k.svc.Close()
	close(h.release)
	if err := <-running; err != nil || first.Request.Status != model.StatusAwaiting {
		t.Fatalf("la chaîne en cours doit se terminer normalement : %v", err)
	}
	wantStatus(t, <-queued, http.StatusServiceUnavailable)
	if k.count("terraform plan") != 1 {
		t.Fatal("une demande de la file a démarré après l'annonce de l'arrêt")
	}
	if err := k.svc.Drain(ctx); err != nil {
		t.Fatal(err)
	}
}

// Arrêt propre : une livraison en cours survit au départ du navigateur, mais
// l'arrêt forcé du portail l'annule ; la demande est alors enregistrée en
// échec, jamais laissée « en attente ».
func TestDeliveryIgnoresClientDisconnectButStopsOnForcedShutdown(t *testing.T) {
	base, forceStop := context.WithCancel(context.Background())
	k := newKit(t, func(_ *kit, o *Options) { o.BaseContext = base })
	p := k.submit("service-record", recordParams)

	applying := make(chan struct{})
	k.onRun = func(ctx context.Context, cmd runner.Command) error {
		if cmd.Bin != "terraform" || cmd.Args[0] != "apply" {
			return nil
		}
		close(applying)
		<-ctx.Done()
		return errors.New("terraform : annulée, processus tué")
	}
	client, hangUp := context.WithCancel(context.Background())
	type result struct {
		req *model.Request
		err error
	}
	done := make(chan result, 1)
	go func() {
		req, err := k.svc.Approve(client, "marc", p.Request.ID, p.Token)
		done <- result{req, err}
	}()
	<-applying
	hangUp()
	select {
	case <-done:
		t.Fatal("la livraison s'est arrêtée parce que le navigateur est parti")
	case <-time.After(100 * time.Millisecond):
	}

	drain, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := k.svc.Drain(drain); err == nil {
		t.Fatal("Drain doit attendre la chaîne en cours")
	}
	forceStop()
	r := <-done
	if r.err != nil || r.req.Status != model.StatusApplyFailed {
		t.Fatalf("attendu un échec de livraison enregistré, obtenu %v %+v", r.err, r.req)
	}
	stored, err := k.svc.Get(p.Request.ID)
	if err != nil || stored.Status != model.StatusApplyFailed {
		t.Fatalf("l'échec n'est pas dans l'historique : %v", err)
	}
	if err := k.svc.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Après l'arrêt, plus aucune chaîne n'est acceptée.
	_, err = k.svc.Submit(context.Background(), "lea", Submission{Module: "service-record", Params: recordParams})
	wantStatus(t, err, http.StatusServiceUnavailable)
}

func workdirs(t *testing.T, k *kit) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(k.dataDir, "requests"))
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

// Borne de ressources — disque : l'historique est plafonné. Les demandes les
// plus anciennes partent avec leur dossier de travail ; les deux dernières
// livraisons d'un objet restent, car le retour arrière en a besoin.
func TestGuardrailHistoryIsCappedAndKeepsWhatRollbackNeeds(t *testing.T) {
	k := newKit(t, withMaxRequests(4))
	first := k.submit("service-record", recordParams)
	k.approve(first)
	k.planJSON = planUpdate
	second := k.submit("service-record", merge(recordParams, map[string]any{"tier": "critical"}))
	k.approve(second)
	for i := 0; i < 8; i++ {
		k.submit("service-record", merge(recordParams, map[string]any{"service": fmt.Sprintf("bruit-%d", i)}))
	}
	// Les jetons des demandes de bruit expirent : elles ne sont plus protégées.
	k.clock = k.clock.Add(time.Hour)
	k.submit("service-record", merge(recordParams, map[string]any{"service": "derniere"}))

	all, err := k.svc.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 4 {
		t.Fatalf("4 demandes gardées attendues, obtenu %d", len(all))
	}
	kept := map[string]bool{}
	for _, r := range all {
		kept[r.ID] = true
	}
	if !kept[first.Request.ID] || !kept[second.Request.ID] {
		t.Fatal("les deux dernières livraisons de l'objet doivent rester")
	}
	if got := workdirs(t, k); got != 4 {
		t.Fatalf("les dossiers de travail des demandes purgées doivent partir : %d restent", got)
	}
	if _, err := k.svc.Rollback(context.Background(), "marc", second.Request.ID); err != nil {
		t.Fatalf("le retour arrière doit rester possible après la purge : %v", err)
	}
	if !strings.Contains(k.auditText(), `"action":"purge"`) {
		t.Fatal("la purge doit laisser une ligne d'audit")
	}
}

// Borne de ressources — disque : un dossier de travail plus vieux que
// WORKDIR_TTL est supprimé ; la demande, elle, reste dans l'historique.
func TestGuardrailOldWorkdirsArePurged(t *testing.T) {
	k := newKit(t, func(_ *kit, o *Options) { o.WorkdirTTL = 2 * time.Hour })
	old := k.submit("service-record", recordParams)
	stranger := filepath.Join(k.dataDir, "requests", "pas-une-demande")
	if err := os.MkdirAll(stranger, 0o750); err != nil {
		t.Fatal(err)
	}
	k.clock = k.clock.Add(time.Hour)
	recent := k.submit("service-record", merge(recordParams, map[string]any{"service": "recent"}))
	k.clock = k.clock.Add(90 * time.Minute)
	if err := k.svc.Housekeep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(k.svc.workdir(old.Request.ID)); !os.IsNotExist(err) {
		t.Fatal("le dossier de travail ancien doit être supprimé")
	}
	if _, err := os.Stat(k.svc.workdir(recent.Request.ID)); err != nil {
		t.Fatal("le dossier de travail récent doit rester")
	}
	if _, err := os.Stat(stranger); err != nil {
		t.Fatal("un dossier qui n'est pas une demande ne doit pas être touché")
	}
	if _, err := k.svc.Get(old.Request.ID); err != nil {
		t.Fatal("la demande doit rester dans l'historique")
	}
	// Approuver une demande dont le dossier est parti est refusé, sans rien lancer.
	_, err := k.svc.Approve(context.Background(), "marc", old.Request.ID, old.Token)
	wantStatus(t, err, http.StatusConflict)
	if k.count("terraform apply") != 0 {
		t.Fatal("rien ne doit être appliqué")
	}
}

// Borne de ressources — disque : le cache des fournisseurs est partagé. Toutes
// les demandes reçoivent le même TF_PLUGIN_CACHE_DIR, et la configuration CLI
// qui interdit le téléchargement est transmise à Terraform seul.
func TestTerraformSharesOnePluginCacheAndGetsTheOfflineConfig(t *testing.T) {
	k := newKit(t, withGitOps, func(k *kit, o *Options) { o.TerraformCLIConfig = "/app/terraform/offline.tfrc" })
	k.submit("service-record", recordParams)
	k.submit("service-record", merge(recordParams, map[string]any{"service": "autre"}))
	k.submit("web-app", webParams)
	k.mu.Lock()
	defer k.mu.Unlock()
	want := filepath.Join(k.dataDir, "plugin-cache")
	seen := 0
	for i, line := range k.lines {
		if strings.HasPrefix(line, "terraform ") {
			seen++
			if k.envs[i]["TF_PLUGIN_CACHE_DIR"] != want || k.envs[i]["TF_CLI_CONFIG_FILE"] != "/app/terraform/offline.tfrc" {
				t.Errorf("%s : environnement inattendu %v", line, k.envs[i])
			}
			continue
		}
		if _, has := k.envs[i]["TF_CLI_CONFIG_FILE"]; has {
			t.Errorf("%s ne doit pas recevoir la configuration de Terraform", line)
		}
	}
	if seen < 12 {
		t.Fatalf("commandes terraform attendues, obtenu %d", seen)
	}
}
