// Package store garde l'historique des demandes. Le portail ne connaît que
// l'interface Store ; l'implémentation fournie écrit un fichier JSON par
// demande, sans service externe.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/doctum-consilium/infra-portal-ai/internal/model"
)

// ErrNotFound : aucune demande de cet identifiant.
var ErrNotFound = errors.New("demande introuvable")

// Store est le contrat de stockage de l'historique.
type Store interface {
	Save(r *model.Request) error
	Get(id string) (*model.Request, error)
	// List rend les demandes, de la plus récente à la plus ancienne.
	List() ([]*model.Request, error)
	// IDs rend les identifiants, du plus ancien au plus récent, sans lire les demandes.
	IDs() ([]string, error)
	// Delete supprime une demande. Une demande absente n'est pas une erreur.
	Delete(id string) error
}

var idRe = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9a-f]{6}$`)

// ValidID dit si id a la forme d'un identifiant de demande.
func ValidID(id string) bool { return idRe.MatchString(id) }

// IDTime relit la date de création inscrite dans un identifiant.
func IDTime(id string) (time.Time, bool) {
	if !ValidID(id) {
		return time.Time{}, false
	}
	t, err := time.Parse("20060102-150405", id[:15])
	return t, err == nil
}

// File range chaque demande dans <dir>/<id>.json.
type File struct {
	mu  sync.RWMutex
	dir string
}

// NewFile ouvre (et crée au besoin) le dossier d'historique.
func NewFile(dir string) (*File, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	return &File{dir: dir}, nil
}

// Save écrit la demande de façon atomique : fichier temporaire puis renommage.
func (f *File) Save(r *model.Request) error {
	if !ValidID(r.ID) {
		return fmt.Errorf("identifiant invalide : %q", r.ID)
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	tmp := filepath.Join(f.dir, r.ID+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(f.dir, r.ID+".json"))
}

// Get lit une demande.
func (f *File) Get(id string) (*model.Request, error) {
	if !ValidID(id) {
		return nil, ErrNotFound
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.read(filepath.Join(f.dir, id+".json"))
}

// List lit toutes les demandes et les trie par date de création.
func (f *File) List() ([]*model.Request, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	paths, err := filepath.Glob(filepath.Join(f.dir, "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Sort(sort.Reverse(sort.StringSlice(paths)))
	out := make([]*model.Request, 0, len(paths))
	for _, p := range paths {
		r, err := f.read(p)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// IDs liste les noms de fichiers : l'identifiant commence par la date, donc
// l'ordre alphabétique est l'ordre d'arrivée.
func (f *File) IDs() ([]string, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".json"); ok && ValidID(id) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// Delete supprime le fichier d'une demande.
func (f *File) Delete(id string) error {
	if !ValidID(id) {
		return ErrNotFound
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := os.Remove(filepath.Join(f.dir, id+".json")); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (f *File) read(path string) (*model.Request, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- chemin construit depuis un identifiant validé
	if os.IsNotExist(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var r model.Request
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("%s : %w", filepath.Base(path), err)
	}
	return &r, nil
}
