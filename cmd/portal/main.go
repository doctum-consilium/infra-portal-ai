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
)

func main() {
	if err := run(); err != nil {
		slog.Error("arrêt", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	cat, err := catalog.Load(cfg.CatalogDir)
	if err != nil {
		return err
	}
	for _, dir := range []string{"requests", "stacks", "plugin-cache"} {
		if err := os.MkdirAll(filepath.Join(cfg.DataDir, dir), 0o750); err != nil {
			return err
		}
	}
	history, err := store.NewFile(filepath.Join(cfg.DataDir, "history"))
	if err != nil {
		return err
	}
	journal, err := audit.New(filepath.Join(cfg.DataDir, "audit.jsonl"), os.Stderr)
	if err != nil {
		return err
	}

	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	commands := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "infra_portal_commands_total", Help: "Commandes externes, par binaire et issue.",
	}, []string{"bin", "outcome"})
	registry.MustRegister(commands)

	cloneDir := filepath.Join(cfg.DataDir, "gitops")
	guarded := &runner.Guarded{
		Allow: runner.NewAllowlist(runner.Paths{
			DataDir: cfg.DataDir, PolicyDir: cfg.PolicyDir, CloneDir: cloneDir,
			GitRepoURL: cfg.GitOpsRepoURL, GitBranch: cfg.GitOpsBranch,
			ArgoApp: cfg.ArgoApp, ArgoServer: cfg.ArgoServer,
		}),
		Next: runner.Exec{Timeout: 5 * time.Minute},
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
			commands.WithLabelValues(cmd.Bin, outcome).Inc()
			journal.Record("portail", "commande", runner.RequestID(ctx), outcome, map[string]any{
				"bin": cmd.Bin, "args": cmd.Args, "exit_code": res.ExitCode, "duration_ms": res.Duration.Milliseconds(),
			})
		},
	}

	var repo *gitops.Repo
	var argo *gitops.Argo
	if cfg.GitOpsRepoURL != "" {
		repo = &gitops.Repo{
			Runner: guarded, URL: cfg.GitOpsRepoURL, Branch: cfg.GitOpsBranch, CloneDir: cloneDir,
			AuthorName: cfg.GitAuthorName, AuthorEmail: cfg.GitAuthorEmail,
		}
		argo = &gitops.Argo{
			Runner: guarded, App: cfg.ArgoApp, Server: cfg.ArgoServer, Token: cfg.ArgoToken,
			Plaintext: cfg.ArgoPlaintext, TimeoutSeconds: cfg.ArgoTimeout, Dir: cfg.DataDir,
		}
	}

	var interpreter llm.Interpreter = llm.Mock{}
	if cfg.LLMMode == "live" {
		interpreter = &llm.OpenAI{BaseURL: cfg.LLMBaseURL, Model: cfg.LLMModel, APIKey: cfg.LLMAPIKey}
	}

	service := portal.New(portal.Options{
		Catalog: cat, Store: history, Audit: journal, Tokens: confirm.NewStore(cfg.TokenTTL, nil),
		Runner: guarded, LLM: interpreter, DataDir: cfg.DataDir, PolicyDir: cfg.PolicyDir,
		ClusterAccessFile: cfg.ClusterAccessFile, Repo: repo, Argo: argo,
		DryRun: cfg.DryRun, AllowDestroy: cfg.AllowDestroy, Registry: registry,
	})
	server := &api.Server{
		Service: service, Audit: journal, UIDir: cfg.UIDir, DefaultUser: cfg.DefaultUser,
		Metrics: promhttp.HandlerFor(registry, promhttp.HandlerOpts{}),
		Info: api.Info{
			DryRun: cfg.DryRun, LLMMode: cfg.LLMMode, GitOps: repo != nil, ArgoCD: argo.Enabled(),
			Cluster: cfg.ClusterAccessFile != "", AllowDestroy: cfg.AllowDestroy, TokenTTL: int(cfg.TokenTTL.Seconds()),
		},
	}

	httpServer := &http.Server{
		Addr: cfg.ListenAddr, Handler: server.Handler(),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdown)
	}()
	slog.Info("portail démarré", "adresse", cfg.ListenAddr, "modules", len(cat.List()),
		"dry_run", cfg.DryRun, "llm", cfg.LLMMode, "gitops", repo != nil, "argocd", argo.Enabled())
	if err := httpServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
