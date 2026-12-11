package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/doctum-consilium/infra-portal-ai/internal/model"
)

func TestFileStoreSavesGetsAndListsNewestFirst(t *testing.T) {
	var s Store
	s, err := NewFile(filepath.Join(t.TempDir(), "history"))
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for i, id := range []string{"20261210-120000-aaaaaa", "20261210-120001-bbbbbb", "20261210-120002-cccccc"} {
		r := &model.Request{ID: id, CreatedAt: base.Add(time.Duration(i) * time.Second), Module: "team-namespace", Status: model.StatusAwaiting, Params: map[string]any{"team": "paiement"}}
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Get("20261210-120001-bbbbbb")
	if err != nil || got.Params["team"] != "paiement" {
		t.Fatalf("relecture : %v %+v", err, got)
	}
	got.Status = model.StatusApplied
	if err := s.Save(got); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].ID != "20261210-120002-cccccc" || list[1].Status != model.StatusApplied {
		t.Fatalf("ordre ou contenu inattendu : %+v", list)
	}
}

func TestFileStoreRefusesIdentifiersThatAreNotRequestIDs(t *testing.T) {
	dir := t.TempDir()
	s, err := NewFile(filepath.Join(dir, "history"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.json"), []byte(`{"id":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"../secret", "", "20261210-120000-zzzzzz", "20261210-120000-aaaaaa/../../secret"} {
		if _, err := s.Get(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q : attendu ErrNotFound, obtenu %v", id, err)
		}
		if err := s.Save(&model.Request{ID: id}); err == nil {
			t.Errorf("%q : l'écriture aurait dû être refusée", id)
		}
	}
	if _, err := s.Get("20261210-120000-aaaaaa"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("une demande absente doit rendre ErrNotFound, obtenu %v", err)
	}
}

func TestIDsAreOrderedAndDeleteRemovesOneRequest(t *testing.T) {
	s, err := NewFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{"20261210-120002-cccccc", "20261210-120000-aaaaaa", "20261210-120001-bbbbbb"}
	for _, id := range ids {
		if err := s.Save(&model.Request{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.IDs()
	if err != nil || len(got) != 3 || got[0] != ids[1] || got[2] != ids[0] {
		t.Fatalf("ordre inattendu : %v %v", got, err)
	}
	if err := s.Delete(ids[1]); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ids[1]); err != nil {
		t.Fatalf("supprimer deux fois ne doit pas échouer : %v", err)
	}
	if _, err := s.Get(ids[1]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("la demande supprimée se lit encore : %v", err)
	}
	if err := s.Delete("../../etc/passwd"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("un identifiant invalide doit être refusé : %v", err)
	}
	created, ok := IDTime(ids[0])
	if !ok || created.Format(time.RFC3339) != "2026-12-10T12:00:02Z" {
		t.Fatalf("date relue : %v", created)
	}
}
