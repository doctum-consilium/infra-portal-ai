package api

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/doctum-consilium/infra-portal-ai/internal/portal"
)

// DefaultUserHeader : en-tête d'identité lu quand aucun n'est réglé.
const DefaultUserHeader = "X-Forwarded-User"

// userRe accepte un identifiant ou une adresse e-mail : les caractères d'une
// adresse (RFC 5322, forme simple), 254 au plus. Ni espace, ni guillemet, ni
// chevron, ni caractère de contrôle : l'identité finit dans le journal
// d'audit, l'historique et un message de commit.
var userRe = regexp.MustCompile(`^[A-Za-z0-9.!#$%&'*+/=?^_{|}~@-]{1,254}$`)

type actorKey struct{}

// seen est rempli par les routes /api pour la ligne de journal de la requête.
type seen struct{ user string }

// identify lit l'identité posée par le proxy d'authentification. Le portail
// ne fait pas d'authentification lui-même : il fait confiance à cet en-tête,
// donc rien d'autre que le proxy ne doit pouvoir le joindre (NetworkPolicy).
func (s *Server) identify(r *http.Request) (string, bool) {
	header := s.UserHeader
	if header == "" {
		header = DefaultUserHeader
	}
	if u := r.Header.Get(header); userRe.MatchString(u) {
		return u, true
	}
	return s.DefaultUser, false
}

// guard protège une route /api : identité exigée si REQUIRE_USER, puis débit
// par utilisateur pour les écritures.
func (s *Server) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, trusted := s.identify(r)
		if s.RequireUser && !trusted {
			s.Service.Rejected(portal.RejectNoUser)
			writeError(w, http.StatusUnauthorized, "identité absente : le portail attend l'en-tête d'identité posé par le proxy d'authentification")
			return
		}
		if info, ok := r.Context().Value(seenKey{}).(*seen); ok {
			info.user = user
		}
		if s.Limiter != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
			if wait, ok := s.Limiter.Allow(user); !ok {
				s.Service.Rejected(portal.RejectRateLimit)
				w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
				writeError(w, http.StatusTooManyRequests, "trop de demandes : attendez quelques secondes avant de réessayer")
				return
			}
		}
		next(w, r.WithContext(context.WithValue(r.Context(), actorKey{}, user)))
	}
}

// actor rend l'identité retenue par guard.
func (s *Server) actor(r *http.Request) string {
	if u, ok := r.Context().Value(actorKey{}).(string); ok {
		return u
	}
	return s.DefaultUser
}

// Limiter borne le débit par utilisateur : un seau de PerMinute jetons, qui
// se remplit en une minute. La table des utilisateurs est elle-même bornée.
type Limiter struct {
	PerMinute int
	Now       func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

// maxBuckets borne la mémoire du limiteur.
const maxBuckets = 4096

// NewLimiter construit un limiteur. perMinute nul ou négatif : nil, aucun plafond.
func NewLimiter(perMinute int) *Limiter {
	if perMinute <= 0 {
		return nil
	}
	return &Limiter{PerMinute: perMinute, Now: time.Now, buckets: map[string]*bucket{}}
}

// Allow consomme un jeton de user. Sinon, elle rend l'attente avant le prochain.
func (l *Limiter) Allow(user string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.Now()
	limit := float64(l.PerMinute)
	b, ok := l.buckets[user]
	if !ok {
		if len(l.buckets) >= maxBuckets {
			l.evict(now)
		}
		b = &bucket{tokens: limit, last: now}
		l.buckets[user] = b
	}
	b.tokens = math.Min(limit, b.tokens+now.Sub(b.last).Minutes()*limit)
	b.last = now
	if b.tokens < 1 {
		return time.Duration((1 - b.tokens) / limit * float64(time.Minute)), false
	}
	b.tokens--
	return 0, true
}

// evict oublie les utilisateurs dont le seau est de nouveau plein ; si tous
// sont actifs, la table repart de zéro plutôt que de grossir.
func (l *Limiter) evict(now time.Time) {
	for user, b := range l.buckets {
		if now.Sub(b.last) >= time.Minute {
			delete(l.buckets, user)
		}
	}
	if len(l.buckets) >= maxBuckets {
		l.buckets = map[string]*bucket{}
	}
}

// Readiness dit si le portail peut servir : catalogue chargé, outils
// présents, dossier de données inscriptible, et pas d'arrêt en cours.
type Readiness struct {
	Modules  int
	Tools    []string
	DataDir  string
	Stopping func() bool
}

// Problems rend la liste de ce qui manque ; vide, le portail est prêt.
func (r Readiness) Problems() []string {
	var problems []string
	if r.Stopping != nil && r.Stopping() {
		problems = append(problems, "arrêt en cours")
	}
	if r.Modules == 0 {
		problems = append(problems, "catalogue vide")
	}
	for _, tool := range r.Tools {
		if _, err := exec.LookPath(tool); err != nil {
			problems = append(problems, "outil absent : "+tool)
		}
	}
	probe, err := os.CreateTemp(r.DataDir, ".pret-*")
	if err != nil {
		return append(problems, "dossier de données non inscriptible")
	}
	_ = probe.Close()
	_ = os.Remove(probe.Name())
	return problems
}

type seenKey struct{}

// recorder retient le code de la réponse.
type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(p)
}

// accessLog écrit une ligne par requête : méthode, chemin, code, durée,
// utilisateur. Ni la chaîne de requête, ni les en-têtes, ni le corps n'y
// figurent : un jeton de confirmation ne peut donc pas s'y retrouver. Les
// sondes et /metrics sont au niveau « debug » pour ne pas noyer le reste.
func accessLog(logger *slog.Logger, next http.Handler) http.Handler {
	if logger == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		info := &seen{}
		rec := &recorder{ResponseWriter: w}
		next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), seenKey{}, info)))
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		level := slog.LevelInfo
		switch r.URL.Path {
		case "/healthz", "/readyz", "/metrics":
			level = slog.LevelDebug
		}
		logger.LogAttrs(r.Context(), level, "requete",
			slog.String("method", r.Method), slog.String("path", r.URL.Path), slog.Int("status", rec.status),
			slog.Int64("duration_ms", time.Since(start).Milliseconds()), slog.String("user", info.user))
	})
}
