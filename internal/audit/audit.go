// Package audit écrit le journal d'audit : une ligne JSON par action, dans
// un fichier et sur la sortie d'erreur.
package audit

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Issues possibles d'une action.
const (
	OK      = "ok"
	Refused = "refuse"
	Error   = "erreur"
	DryRun  = "dry_run"
)

// Entry est une ligne du journal.
type Entry struct {
	ID        string         `json:"id"`
	Time      time.Time      `json:"ts"`
	Actor     string         `json:"actor"`
	Action    string         `json:"action"`
	RequestID string         `json:"request_id,omitempty"`
	Outcome   string         `json:"outcome"`
	Detail    map[string]any `json:"detail,omitempty"`
}

// Log est le journal. Il n'a ni suppression ni modification : on ajoute.
type Log struct {
	mu     sync.Mutex
	path   string
	stream io.Writer
	now    func() time.Time
}

// New ouvre le journal. stream reçoit une copie de chaque ligne (nil : rien).
func New(path string, stream io.Writer) (*Log, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	return &Log{path: path, stream: stream, now: time.Now}, nil
}

// Record ajoute une ligne et rend son identifiant.
func (l *Log) Record(actor, action, requestID, outcome string, detail map[string]any) string {
	id := make([]byte, 6)
	_, _ = rand.Read(id)
	e := Entry{
		ID: hex.EncodeToString(id), Time: l.now().UTC(), Actor: actor, Action: action,
		RequestID: requestID, Outcome: outcome, Detail: detail,
	}
	line, err := json.Marshal(e)
	if err != nil {
		line = []byte(`{"action":"audit","outcome":"erreur"}`)
	}
	line = append(line, '\n')
	l.mu.Lock()
	defer l.mu.Unlock()
	if f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = f.Write(line)
		_ = f.Close()
	}
	if l.stream != nil {
		_, _ = l.stream.Write(line)
	}
	return e.ID
}

// Read rend les dernières lignes, de la plus ancienne à la plus récente.
func (l *Log) Read(limit int) ([]Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.Open(l.path) // #nosec G304 -- chemin fixé au démarrage
	if os.IsNotExist(err) {
		return []Entry{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	entries := []Entry{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			entries = append(entries, e)
		}
	}
	if limit > 0 && len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	return entries, sc.Err()
}
