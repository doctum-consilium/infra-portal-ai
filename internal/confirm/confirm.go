// Package confirm porte la confirmation en deux temps.
//
// Le plan rend un jeton. L'approbation le rend au serveur. Le jeton est
// aléatoire, sert une fois, expire, et reste lié côté serveur à la demande et
// à l'empreinte exacte de ce qui a été montré. Si le code ou le plan change
// entre les deux temps, l'empreinte change et le jeton ne vaut plus rien.
package confirm

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

// Erreurs rendues par Consume. Leur texte est montré à l'utilisateur.
var (
	ErrUnknown     = errors.New("jeton inconnu ou déjà utilisé")
	ErrExpired     = errors.New("jeton expiré : relancez la demande pour obtenir un nouveau plan")
	ErrWrongTarget = errors.New("ce jeton a été émis pour une autre demande")
	ErrChanged     = errors.New("le code ou le plan a changé depuis l'émission du jeton : relancez la demande")
)

type pending struct {
	requestID   string
	fingerprint string
	expiresAt   time.Time
}

// Store garde les jetons en mémoire. Seule leur empreinte SHA-256 est
// conservée : une copie de la mémoire ne donne pas de jeton utilisable.
type Store struct {
	mu      sync.Mutex
	ttl     time.Duration
	now     func() time.Time
	pending map[string]pending
}

// NewStore crée un magasin de jetons. now sert aux tests ; nil = horloge réelle.
func NewStore(ttl time.Duration, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{ttl: ttl, now: now, pending: map[string]pending{}}
}

// Issue émet un jeton pour une demande et l'empreinte de son plan.
func (s *Store) Issue(requestID, fingerprint string) (token string, expiresAt time.Time, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	token = base64.RawURLEncoding.EncodeToString(raw)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purge()
	// Un nouveau plan pour la même demande périme l'ancien jeton.
	for k, p := range s.pending {
		if p.requestID == requestID {
			delete(s.pending, k)
		}
	}
	expiresAt = s.now().Add(s.ttl)
	s.pending[hash(token)] = pending{requestID: requestID, fingerprint: fingerprint, expiresAt: expiresAt}
	return token, expiresAt, nil
}

// Consume vérifie et détruit le jeton. Il est retiré avant tout contrôle :
// même un essai raté le brûle, il n'est jamais rejouable.
func (s *Store) Consume(token, requestID, fingerprint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := hash(token)
	p, ok := s.pending[key]
	if !ok {
		return ErrUnknown
	}
	delete(s.pending, key)
	if s.now().After(p.expiresAt) {
		return ErrExpired
	}
	if p.requestID != requestID {
		return ErrWrongTarget
	}
	if subtle.ConstantTimeCompare([]byte(p.fingerprint), []byte(fingerprint)) != 1 {
		return ErrChanged
	}
	return nil
}

// Revoke retire les jetons d'une demande (rejet, par exemple).
func (s *Store) Revoke(requestID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, p := range s.pending {
		if p.requestID == requestID {
			delete(s.pending, k)
		}
	}
}

// Len compte les jetons encore valides.
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purge()
	return len(s.pending)
}

func (s *Store) purge() {
	now := s.now()
	for k, p := range s.pending {
		if now.After(p.expiresAt) {
			delete(s.pending, k)
		}
	}
}

func hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
