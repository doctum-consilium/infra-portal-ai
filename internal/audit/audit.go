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

// DefaultMaxBytes : taille du fichier au-delà de laquelle il tourne.
const DefaultMaxBytes = 10 << 20

// Log est le journal. Il n'a ni suppression ni modification : on ajoute.
// Le fichier est borné : arrivé à MaxBytes, il devient <fichier>.1 (qui
// remplace le précédent) et un fichier neuf commence. Le disque porte donc
// au plus deux fois MaxBytes ; la copie envoyée sur stream, elle, est
// complète, et c'est elle que le cluster collecte.
type Log struct {
	mu     sync.Mutex
	path   string
	stream io.Writer
	now    func() time.Time
	// MaxBytes : zéro ou moins, DefaultMaxBytes.
	MaxBytes int64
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
	l.rotate(int64(len(line)))
	if f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = f.Write(line)
		_ = f.Close()
	}
	if l.stream != nil {
		_, _ = l.stream.Write(line)
	}
	return e.ID
}

// rotate fait tourner le fichier si la prochaine ligne le ferait déborder.
func (l *Log) rotate(next int64) {
	limit := l.MaxBytes
	if limit <= 0 {
		limit = DefaultMaxBytes
	}
	if info, err := os.Stat(l.path); err == nil && info.Size() > 0 && info.Size()+next > limit {
		_ = os.Rename(l.path, l.path+".1")
	}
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
		// Seule la fin est demandée : la lecture ne garde pas tout le fichier.
		if limit > 0 && len(entries) >= 2*limit {
			entries = append(entries[:0], entries[len(entries)-limit:]...)
		}
	}
	if limit > 0 && len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	return entries, sc.Err()
}
