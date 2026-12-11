// Commande gitserve : outil de démo. Elle sert des dépôts Git nus en HTTP,
// en lecture seule, pour qu'ArgoCD dans k3d puisse lire le dépôt GitOps créé
// sur l'hôte. Elle délègue à `git http-backend`, le serveur HTTP officiel de
// Git. L'écriture (git push en HTTP) reste fermée : c'est le réglage par
// défaut de git http-backend pour un client anonyme.
//
// Ce n'est pas un composant du portail. En production, le dépôt GitOps vit
// sur une forge (GitHub, GitLab, Gitea).
package main

import (
	"flag"
	"log/slog"
	"net/http"
	"net/http/cgi" // #nosec G504 -- la faille Httpoxy est corrigée depuis Go 1.6.3
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func main() {
	root := flag.String("root", "", "dossier qui contient les dépôts nus (ex. gitops.git)")
	addr := flag.String("addr", ":18083", "adresse d'écoute")
	flag.Parse()
	if *root == "" {
		slog.Error("-root est obligatoire")
		os.Exit(2)
	}
	abs, err := filepath.Abs(*root)
	if err != nil {
		slog.Error("chemin invalide", "err", err)
		os.Exit(2)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		slog.Error("git introuvable", "err", err)
		os.Exit(1)
	}
	backend := &cgi.Handler{
		Path: git,
		Args: []string{"http-backend"},
		Env: []string{
			"GIT_PROJECT_ROOT=" + abs,
			"GIT_HTTP_EXPORT_ALL=1",
			"GIT_CONFIG_GLOBAL=" + os.DevNull,
			"GIT_CONFIG_NOSYSTEM=1",
		},
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Lecture seule, quoi que dise la configuration du dépôt.
		if r.URL.Query().Get("service") == "git-receive-pack" || filepath.Base(r.URL.Path) == "git-receive-pack" {
			http.Error(w, "lecture seule", http.StatusForbidden)
			return
		}
		backend.ServeHTTP(w, r)
	})
	server := &http.Server{Addr: *addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	slog.Info("dépôts servis en lecture seule", "racine", abs, "adresse", *addr)
	if err := server.ListenAndServe(); err != nil {
		slog.Error("arrêt", "err", err)
		os.Exit(1)
	}
}
