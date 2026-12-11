package confirm

import (
	"errors"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newStore() (*Store, *clock) {
	c := &clock{t: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	return NewStore(5*time.Minute, c.now), c
}

func TestValidTokenIsAccepted(t *testing.T) {
	s, _ := newStore()
	token, expires, err := s.Issue("req-1", "empreinte-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(token) < 40 {
		t.Fatalf("jeton trop court : %d caractères", len(token))
	}
	if expires.Sub(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)) != 5*time.Minute {
		t.Fatalf("échéance inattendue : %s", expires)
	}
	if err := s.Consume(token, "req-1", "empreinte-1"); err != nil {
		t.Fatalf("un jeton valide doit passer : %v", err)
	}
}

// Garde-fou 3 — confirmation : un jeton ne sert qu'une fois.
func TestGuardrailTokenIsSingleUse(t *testing.T) {
	s, _ := newStore()
	token, _, _ := s.Issue("req-1", "empreinte-1")
	if err := s.Consume(token, "req-1", "empreinte-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Consume(token, "req-1", "empreinte-1"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("le second usage doit être refusé, obtenu %v", err)
	}
}

// Garde-fou 3 — confirmation : un jeton expire.
func TestGuardrailExpiredTokenIsRefused(t *testing.T) {
	s, c := newStore()
	token, _, _ := s.Issue("req-1", "empreinte-1")
	c.t = c.t.Add(5*time.Minute + time.Second)
	if err := s.Consume(token, "req-1", "empreinte-1"); !errors.Is(err, ErrExpired) {
		t.Fatalf("attendu ErrExpired, obtenu %v", err)
	}
	if s.Len() != 0 {
		t.Fatal("un jeton expiré ne doit pas rester en mémoire")
	}
}

// Garde-fou 3 — confirmation : le jeton est lié à l'empreinte exacte du plan.
func TestGuardrailTokenIsBoundToTheFingerprint(t *testing.T) {
	s, _ := newStore()
	token, _, _ := s.Issue("req-1", "empreinte-1")
	if err := s.Consume(token, "req-1", "empreinte-2"); !errors.Is(err, ErrChanged) {
		t.Fatalf("attendu ErrChanged, obtenu %v", err)
	}
	// L'essai raté a brûlé le jeton : même la bonne empreinte ne passe plus.
	if err := s.Consume(token, "req-1", "empreinte-1"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("le jeton aurait dû être brûlé, obtenu %v", err)
	}
}

// Garde-fou 3 — confirmation : le jeton d'une demande n'en approuve pas une autre.
func TestGuardrailTokenIsBoundToTheRequest(t *testing.T) {
	s, _ := newStore()
	token, _, _ := s.Issue("req-1", "empreinte-1")
	if err := s.Consume(token, "req-2", "empreinte-1"); !errors.Is(err, ErrWrongTarget) {
		t.Fatalf("attendu ErrWrongTarget, obtenu %v", err)
	}
}

func TestUnknownAndEmptyTokensAreRefused(t *testing.T) {
	s, _ := newStore()
	_, _, _ = s.Issue("req-1", "empreinte-1")
	for _, token := range []string{"", "x", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"} {
		if err := s.Consume(token, "req-1", "empreinte-1"); !errors.Is(err, ErrUnknown) {
			t.Errorf("%q : attendu ErrUnknown, obtenu %v", token, err)
		}
	}
	if s.Len() != 1 {
		t.Fatal("un essai avec un faux jeton ne doit pas brûler le vrai")
	}
}

func TestNewPlanInvalidatesThePreviousToken(t *testing.T) {
	s, _ := newStore()
	old, _, _ := s.Issue("req-1", "empreinte-1")
	fresh, _, _ := s.Issue("req-1", "empreinte-2")
	if err := s.Consume(old, "req-1", "empreinte-1"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("l'ancien jeton doit être périmé, obtenu %v", err)
	}
	if err := s.Consume(fresh, "req-1", "empreinte-2"); err != nil {
		t.Fatal(err)
	}
}

func TestRevokeRemovesTheToken(t *testing.T) {
	s, _ := newStore()
	token, _, _ := s.Issue("req-1", "empreinte-1")
	s.Revoke("req-1")
	if err := s.Consume(token, "req-1", "empreinte-1"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("attendu ErrUnknown, obtenu %v", err)
	}
}

func TestTokensAreRandomAndNeverStoredInClear(t *testing.T) {
	s, _ := newStore()
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		token, _, _ := s.Issue("req-"+string(rune('a'+i%26))+string(rune('a'+i/26)), "e")
		if seen[token] {
			t.Fatal("deux jetons identiques")
		}
		seen[token] = true
		if _, clear := s.pending[token]; clear {
			t.Fatal("le jeton est stocké en clair")
		}
	}
}
