package portal

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/doctum-consilium/infra-portal-ai/internal/audit"
	"github.com/doctum-consilium/infra-portal-ai/internal/model"
	"github.com/doctum-consilium/infra-portal-ai/internal/store"
)

// Valeurs retenues quand une borne n'est pas réglée.
const (
	DefaultMaxQueue    = 4
	DefaultMaxRequests = 500
	DefaultWorkdirTTL  = 24 * time.Hour
)

// Motifs de refus comptés par infra_portal_rejections_total.
const (
	RejectQueueFull = "file_pleine"
	RejectRateLimit = "debit"
	RejectBodySize  = "corps_trop_gros"
	RejectNoUser    = "identite_absente"
	RejectStopping  = "arret_en_cours"
)

var errQueueFull = errors.New("file d'attente pleine")

// gate laisse passer une seule chaîne à la fois. Les suivantes attendent,
// jusqu'à max ; au-delà, elles sont refusées tout de suite. Le portail ne
// lance donc jamais deux terraform en même temps, et la mémoire qu'il lui
// faut ne dépend pas du nombre de demandeurs.
type gate struct {
	slot    chan struct{}
	mu      sync.Mutex
	waiting int
	max     int
}

func newGate(maxWaiting int) *gate {
	return &gate{slot: make(chan struct{}, 1), max: maxWaiting}
}

// enter prend la place, ou attend son tour. Elle rend errQueueFull si la file
// est pleine, et l'erreur du contexte si le demandeur est parti.
func (g *gate) enter(ctx context.Context) error {
	select {
	case g.slot <- struct{}{}:
		return nil
	default:
	}
	g.mu.Lock()
	if g.waiting >= g.max {
		g.mu.Unlock()
		return errQueueFull
	}
	g.waiting++
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.waiting--
		g.mu.Unlock()
	}()
	select {
	case g.slot <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *gate) leave() { <-g.slot }

func (g *gate) depth() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.waiting
}

func (g *gate) busy() int { return len(g.slot) }

// enter fait entrer une action dans la chaîne unique, et traduit un refus en
// erreur HTTP : 429 si la file est pleine, 503 si le demandeur est parti ou
// si le portail s'arrête.
func (s *Service) enter(ctx context.Context) error {
	if s.stopping() {
		s.Rejected(RejectStopping)
		return fail(http.StatusServiceUnavailable, "le portail s'arrête : réessayez dans un instant")
	}
	err := s.gate.enter(ctx)
	switch {
	case err == nil:
		// L'arrêt a pu être demandé pendant l'attente : la chaîne en cours
		// se termine, celles de la file ne démarrent pas.
		if s.stopping() {
			s.gate.leave()
			s.Rejected(RejectStopping)
			return fail(http.StatusServiceUnavailable, "le portail s'arrête : réessayez dans un instant")
		}
		return nil
	case errors.Is(err, errQueueFull):
		s.Rejected(RejectQueueFull)
		return fail(http.StatusTooManyRequests, "le portail est occupé : %d demandes attendent déjà leur tour. Réessayez dans un instant", s.opt.MaxQueue)
	default:
		return fail(http.StatusServiceUnavailable, "demande abandonnée avant son tour")
	}
}

// Close annonce l'arrêt : la chaîne en cours continue, plus aucune ne démarre.
func (s *Service) Close() { s.closed.Store(true) }

func (s *Service) stopping() bool { return s.closed.Load() || s.opt.BaseContext.Err() != nil }

// Rejected compte un refus dû à une borne de ressources.
func (s *Service) Rejected(reason string) { s.rejections.WithLabelValues(reason).Inc() }

// Drain attend la fin de la chaîne en cours, au plus jusqu'à l'échéance du
// contexte. Elle sert à l'arrêt propre : après elle, plus rien ne tourne.
func (s *Service) Drain(ctx context.Context) error {
	select {
	case s.gate.slot <- struct{}{}:
		s.gate.leave()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// deliveryContext rend le contexte d'une livraison. Un apply ne s'arrête pas
// parce que le navigateur a fermé la connexion : seuls le délai par commande
// et l'arrêt forcé du portail (BaseContext) l'interrompent.
func (s *Service) deliveryContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(s.opt.BaseContext, cancel)
	return ctx, func() { stop(); cancel() }
}

// Housekeep borne le dossier de données. Elle supprime les dossiers de
// travail plus vieux que WorkdirTTL, puis les demandes les plus anciennes
// au-delà de MaxRequests. Elle attend son tour dans la chaîne unique.
func (s *Service) Housekeep(ctx context.Context) error {
	select {
	case s.gate.slot <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer s.gate.leave()
	return s.housekeep()
}

// housekeep suppose la place déjà prise.
func (s *Service) housekeep() error {
	now := s.opt.Now().UTC()
	workdirs, err := os.ReadDir(filepath.Join(s.opt.DataDir, "requests"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	removedDirs := 0
	for _, entry := range workdirs {
		created, ok := store.IDTime(entry.Name())
		// Un dossier au nom inattendu n'est pas au portail : il n'y touche pas.
		if !ok || now.Sub(created) <= s.opt.WorkdirTTL {
			continue
		}
		if err := os.RemoveAll(s.workdir(entry.Name())); err != nil {
			return err
		}
		removedDirs++
	}

	ids, err := s.opt.Store.IDs()
	if err != nil {
		return err
	}
	removed := 0
	if excess := len(ids) - s.opt.MaxRequests; excess > 0 {
		all, err := s.opt.Store.List()
		if err != nil {
			return err
		}
		keep := protected(all, now)
		sort.SliceStable(all, func(i, j int) bool { return all[i].CreatedAt.Before(all[j].CreatedAt) })
		for _, r := range all {
			if removed == excess {
				break
			}
			if keep[r.ID] {
				continue
			}
			if err := s.opt.Store.Delete(r.ID); err != nil {
				return err
			}
			if err := os.RemoveAll(s.workdir(r.ID)); err != nil {
				return err
			}
			removed++
		}
	}
	if removedDirs+removed > 0 {
		s.purged.WithLabelValues("dossier_de_travail").Add(float64(removedDirs))
		s.purged.WithLabelValues("demande").Add(float64(removed))
		s.opt.Audit.Record("portail", "purge", "", audit.OK, map[string]any{"workdirs": removedDirs, "requests": removed})
	}
	return nil
}

// protected rend les demandes que la purge ne supprime jamais : celles qui
// attendent encore une approbation, et les deux dernières livraisons de
// chaque objet, dont le retour arrière a besoin.
func protected(all []*model.Request, now time.Time) map[string]bool {
	keep := map[string]bool{}
	applied := map[string][]*model.Request{}
	for _, r := range all {
		if r.Status == model.StatusAwaiting && r.TokenExpiresAt != nil && r.TokenExpiresAt.After(now) {
			keep[r.ID] = true
		}
		if r.Status == model.StatusApplied && r.Decision != nil {
			key := r.Module + "\x00" + r.StackKey
			applied[key] = append(applied[key], r)
		}
	}
	for _, list := range applied {
		sort.SliceStable(list, func(i, j int) bool { return list[i].Decision.At.After(list[j].Decision.At) })
		for i := 0; i < len(list) && i < 2; i++ {
			keep[list[i].ID] = true
		}
	}
	return keep
}
