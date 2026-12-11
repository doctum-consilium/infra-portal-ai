// Package api expose le portail en HTTP : JSON sous /api, sonde /healthz,
// mesures Prometheus sous /metrics, et l'interface web si elle est fournie.
package api

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/doctum-consilium/infra-portal-ai/internal/audit"
	"github.com/doctum-consilium/infra-portal-ai/internal/portal"
)

// maxBody borne toute requête : une demande tient en quelques centaines d'octets.
const maxBody = 64 * 1024

// Info décrit le portail à l'interface.
type Info struct {
	DryRun       bool   `json:"dry_run"`
	LLMMode      string `json:"llm_mode"`
	GitOps       bool   `json:"gitops"`
	ArgoCD       bool   `json:"argocd"`
	Cluster      bool   `json:"cluster"`
	AllowDestroy bool   `json:"allow_destroy"`
	TokenTTL     int    `json:"token_ttl_seconds"`
}

// Server porte les routes.
type Server struct {
	Service *portal.Service
	Audit   *audit.Log
	Info    Info
	// Metrics : le gestionnaire Prometheus.
	Metrics http.Handler
	// UIDir : dossier de l'interface construite. Vide : pas d'interface servie.
	UIDir string
	// DefaultUser : nom utilisé quand aucun en-tête d'identité n'est présent.
	DefaultUser string
}

var userRe = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)

// Handler construit le routeur.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	if s.Metrics != nil {
		mux.Handle("GET /metrics", s.Metrics)
	}
	mux.HandleFunc("GET /api/info", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.Info)
	})
	mux.HandleFunc("GET /api/catalog", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.Service.Catalog())
	})
	mux.HandleFunc("POST /api/interpret", s.interpret)
	mux.HandleFunc("GET /api/requests", s.list)
	mux.HandleFunc("POST /api/requests", s.submit)
	mux.HandleFunc("GET /api/requests/{id}", s.get)
	mux.HandleFunc("POST /api/requests/{id}/approve", s.approve)
	mux.HandleFunc("POST /api/requests/{id}/reject", s.reject)
	mux.HandleFunc("POST /api/requests/{id}/rollback", s.rollback)
	mux.HandleFunc("GET /api/audit", s.audit)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "route inconnue")
	})
	if s.UIDir != "" {
		mux.Handle("/", spa(os.DirFS(s.UIDir)))
	}
	return secure(mux)
}

// actor lit l'identité posée par le proxy d'authentification. Le portail ne
// fait pas d'authentification lui-même (voir les limites du README).
func (s *Server) actor(r *http.Request) string {
	if u := r.Header.Get("X-Forwarded-User"); userRe.MatchString(u) {
		return u
	}
	return s.DefaultUser
}

func (s *Server) interpret(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text string `json:"text"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	out, err := s.Service.Interpret(r.Context(), s.actor(r), body.Text)
	respond(w, http.StatusOK, out, err)
}

func (s *Server) submit(w http.ResponseWriter, r *http.Request) {
	var sub portal.Submission
	if !readJSON(w, r, &sub) {
		return
	}
	out, err := s.Service.Submit(r.Context(), s.actor(r), sub)
	respond(w, http.StatusCreated, out, err)
}

func (s *Server) list(w http.ResponseWriter, _ *http.Request) {
	out, err := s.Service.List()
	respond(w, http.StatusOK, out, err)
}

func (s *Server) get(w http.ResponseWriter, r *http.Request) {
	out, err := s.Service.Get(r.PathValue("id"))
	respond(w, http.StatusOK, out, err)
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token string `json:"token"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	out, err := s.Service.Approve(r.Context(), s.actor(r), r.PathValue("id"), body.Token)
	respond(w, http.StatusOK, out, err)
}

func (s *Server) reject(w http.ResponseWriter, r *http.Request) {
	out, err := s.Service.Reject(r.Context(), s.actor(r), r.PathValue("id"))
	respond(w, http.StatusOK, out, err)
}

func (s *Server) rollback(w http.ResponseWriter, r *http.Request) {
	out, err := s.Service.Rollback(r.Context(), s.actor(r), r.PathValue("id"))
	respond(w, http.StatusCreated, out, err)
}

func (s *Server) audit(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	out, err := s.Audit.Read(limit)
	respond(w, http.StatusOK, out, err)
}

// readJSON lit un corps JSON borné et refuse tout champ inconnu.
func readJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		writeError(w, http.StatusBadRequest, "corps JSON invalide ou champ inconnu")
		return false
	}
	return true
}

func respond(w http.ResponseWriter, status int, body any, err error) {
	var perr *portal.Error
	switch {
	case err == nil:
		writeJSON(w, status, body)
	case errors.As(err, &perr):
		writeError(w, perr.Status, perr.Message)
	default:
		slog.Error("erreur interne", "err", err)
		writeError(w, http.StatusInternalServerError, "erreur interne")
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

// secure pose les en-têtes de sécurité de base.
func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// spa sert l'interface : un fichier s'il existe, sinon index.html.
func spa(ui fs.FS) http.Handler {
	files := http.FileServerFS(ui)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		if path == "" {
			path = "index.html"
		}
		if _, err := fs.Stat(ui, path); err != nil {
			http.ServeFileFS(w, r, ui, "index.html")
			return
		}
		files.ServeHTTP(w, r)
	})
}
