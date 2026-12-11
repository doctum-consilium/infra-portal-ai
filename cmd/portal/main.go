// Commande portal : le serveur du portail d'infrastructure.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/doctum-consilium/infra-portal-ai/internal/api"
	"github.com/doctum-consilium/infra-portal-ai/internal/audit"
	"github.com/doctum-consilium/infra-portal-ai/internal/catalog"
	"github.com/doctum-consilium/infra-portal-ai/internal/config"
	"github.com/doctum-consilium/infra-portal-ai/internal/confirm"
	"github.com/doctum-consilium/infra-portal-ai/internal/gitops"
	"github.com/doctum-consilium/infra-portal-ai/internal/llm"
	"github.com/doctum-consilium/infra-portal-ai/internal/portal"
	"github.com/doctum-consilium/infra-portal-ai/internal/runner"
	"github.com/doctum-consilium/infra-portal-ai/internal/store"
	"github.com/doctum-consilium/infra-portal-ai/internal/version"
)

func main() {
	// Journaux en JSON sur la sortie standard, dès la première ligne.
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("arrêt", "err", err.Error())
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)

	cat, err := catalog.Load(cfg.CatalogDir)
	if err != nil {
		return err
	}
	for _, dir := range []string{filepath.Join(cfg.DataDir, "requests"), filepath.Join(cfg.DataDir, "stacks"), cfg.PluginCacheDir} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
	}
	history, err := store.NewFile(filepath.Join(cfg.DataDir, "history"))
	if err != nil {
		return err
	}
	// Le journal d'audit va dans son fichier (borné) et, en copie, sur la
	// sortie standard avec les autres journaux.
	journal, err := audit.New(filepath.Join(cfg.DataDir, "audit.jsonl"), os.Stdout)
	if err != nil {
		return err
	}
	journal.MaxBytes = cfg.AuditMaxBytes

	build := version.Get()
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	commands := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "infra_portal_commands_total", Help: "Commandes externes, par binaire et issue.",
	}, []string{"bin", "outcome"})
	timeouts := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "infra_portal_command_timeouts_total", Help: "Commandes externes tuées à l'échéance de leur délai, par binaire.",
	}, []string{"bin"})
	buildInfo := prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "infra_portal_build_info", Help: "Vaut 1 ; les étiquettes portent la version du binaire.",
	}, []string{"version", "commit"})
	buildInfo.WithLabelValues(build.Version, build.Commit).Set(1)
	registry.MustRegister(commands, timeouts, buildInfo)

	cloneDir := filepath.Join(cfg.DataDir, "gitops")
	guarded := &runner.Guarded{
		Allow: runner.NewAllowlist(runner.Paths{
			DataDir: cfg.DataDir, PolicyDir: cfg.PolicyDir, CloneDir: cloneDir,
			GitRepoURL: cfg.GitOpsRepoURL, GitBranch: cfg.GitOpsBranch,
			ArgoApp: cfg.ArgoApp, ArgoServer: cfg.ArgoServer,
		}),
		Next: runner.Exec{Timeout: cfg.CommandTimeout},
		// Chaque commande externe laisse une ligne d'audit. Les arguments ne
		// contiennent jamais de secret : les jetons passent par l'environnement.
		Observe: func(ctx context.Context, cmd runner.Command, res runner.Result, err error) {
			outcome := audit.OK
			switch {
			case errors.Is(err, runner.ErrRefused):
				outcome = audit.Refused
			case err != nil || res.ExitCode != 0:
				outcome = audit.Error
			}
			if errors.Is(err, runner.ErrTimeout) {
				timeouts.WithLabelValues(cmd.Bin).Inc()
			}
			commands.WithLabelValues(cmd.Bin, outcome).Inc()
			journal.Record("portail", "commande", runner.RequestID(ctx), outcome, map[string]any{
				"bin": cmd.Bin, "args": cmd.Args, "exit_code": res.ExitCode, "duration_ms": res.Duration.Milliseconds(),
			})
		},
	}

	var repo *gitops.Repo
	var argo *gitops.Argo
	tools := []string{"terraform", "tfsec", "conftest"}
	if cfg.GitOpsRepoURL != "" {
		repo = &gitops.Repo{
			Runner: guarded, URL: cfg.GitOpsRepoURL, Branch: cfg.GitOpsBranch, CloneDir: cloneDir,
			AuthorName: cfg.GitAuthorName, AuthorEmail: cfg.GitAuthorEmail,
		}
		argo = &gitops.Argo{
			Runner: guarded, App: cfg.ArgoApp, Server: cfg.ArgoServer, Token: cfg.ArgoToken,
			Plaintext: cfg.ArgoPlaintext, TimeoutSeconds: cfg.ArgoTimeout, Dir: cfg.DataDir,
		}
		tools = append(tools, "git")
		if argo.Enabled() {
			tools = append(tools, "argocd")
		}
	}

	var interpreter llm.Interpreter = llm.Mock{}
	if cfg.LLMMode == "live" {
		interpreter = &llm.OpenAI{BaseURL: cfg.LLMBaseURL, Model: cfg.LLMModel, APIKey: cfg.LLMAPIKey}
	}

	// base est annulé à l'arrêt forcé : il interrompt une livraison en cours.
	base, forceStop := context.WithCancel(context.Background())
	defer forceStop()
	service := portal.New(portal.Options{
		Catalog: cat, Store: history, Audit: journal, Tokens: confirm.NewStore(cfg.TokenTTL, nil),
		Runner: guarded, LLM: interpreter, DataDir: cfg.DataDir, PolicyDir: cfg.PolicyDir,
		ClusterAccessFile: cfg.ClusterAccessFile, Repo: repo, Argo: argo,
		PluginCacheDir: cfg.PluginCacheDir, TerraformCLIConfig: cfg.TerraformCLIConfig,
		MaxQueue: cfg.MaxQueue, MaxRequests: cfg.MaxRequests, WorkdirTTL: cfg.WorkdirTTL, BaseContext: base,
		DryRun: cfg.DryRun, AllowDestroy: cfg.AllowDestroy, Registry: registry,
	})
	var stopping atomic.Bool
	ready := api.Readiness{Modules: len(cat.List()), Tools: tools, DataDir: cfg.DataDir, Stopping: stopping.Load}
	server := &api.Server{
		Service: service, Audit: journal, UIDir: cfg.UIDir, DefaultUser: cfg.DefaultUser,
		UserHeader: cfg.TrustedUserHeader, RequireUser: cfg.RequireUser, MaxBody: cfg.MaxBodyBytes,
		Limiter: api.NewLimiter(cfg.RateLimitPerMinute), Ready: ready.Problems, Logger: logger,
		Metrics: promhttp.HandlerFor(registry, promhttp.HandlerOpts{}),
		Info: api.Info{
			DryRun: cfg.DryRun, LLMMode: cfg.LLMMode, GitOps: repo != nil, ArgoCD: argo.Enabled(),
			Cluster: cfg.ClusterAccessFile != "", AllowDestroy: cfg.AllowDestroy, TokenTTL: int(cfg.TokenTTL.Seconds()),
			RequireUser: cfg.RequireUser,
		},
	}

	httpServer := &http.Server{
		Addr: cfg.ListenAddr, Handler: server.Handler(),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
		MaxHeaderBytes: 64 * 1024,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Purge au démarrage, puis toutes les heures : le dossier de données
	// reste borné même si personne ne demande rien.
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			if err := service.Housekeep(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("purge en échec", "err", err.Error())
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()

	slog.Info("portail démarré", "adresse", cfg.ListenAddr, "version", build.Version, "commit", build.Commit,
		"modules", len(cat.List()), "dry_run", cfg.DryRun, "llm", cfg.LLMMode, "gitops", repo != nil, "argocd", argo.Enabled(),
		"terraform_hors_ligne", cfg.TerraformCLIConfig != "", "identite_exigee", cfg.RequireUser, "en_tete_identite", cfg.TrustedUserHeader,
		"file_max", cfg.MaxQueue, "delai_commande_s", int(cfg.CommandTimeout.Seconds()))
	failed := make(chan error, 1)
	go func() { failed <- httpServer.ListenAndServe() }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}

	// Arrêt propre. La sonde /readyz passe à 503, plus aucune chaîne ne
	// démarre, et celle qui tourne a ShutdownGrace pour finir. Passé ce
	// délai, elle est annulée : ses processus sont tués, la demande est
	// enregistrée en échec.
	stopping.Store(true)
	service.Close()
	slog.Info("arrêt demandé", "delai_s", int(cfg.ShutdownGrace.Seconds()))
	grace, cancel := context.WithTimeout(context.Background(), cfg.ShutdownGrace)
	defer cancel()
	forced := false
	if err := httpServer.Shutdown(grace); err != nil {
		forced = true
		forceStop()
		_ = httpServer.Close()
	}
	drain, cancelDrain := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelDrain()
	if err := service.Drain(drain); err != nil {
		slog.Warn("la chaîne en cours ne s'est pas arrêtée à temps")
	}
	slog.Info("portail arrêté", "chaine_annulee", forced)
	return nil
}
