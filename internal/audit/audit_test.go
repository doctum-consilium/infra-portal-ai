package audit

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Garde-fou 4 — audit : chaque action laisse une ligne JSON, dans le fichier et sur le flux.
func TestGuardrailEveryRecordIsOneJSONLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal", "audit.jsonl")
	var stream bytes.Buffer
	log, err := New(path, &stream)
	if err != nil {
		t.Fatal(err)
	}
	id1 := log.Record("lea", "demande.planifiee", "20261210-120000-abcdef", OK, map[string]any{"module": "team-namespace"})
	id2 := log.Record("lea", "demande.approbation", "20261210-120000-abcdef", Refused, map[string]any{"reason": "jeton expiré"})
	if id1 == "" || id1 == id2 {
		t.Fatal("chaque ligne doit avoir son identifiant")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("2 lignes attendues, obtenu %d", len(lines))
	}
	for _, line := range lines {
		var e Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("ligne non JSON : %s", line)
		}
		if e.ID == "" || e.Time.IsZero() || e.Actor != "lea" || e.Action == "" || e.Outcome == "" {
			t.Fatalf("ligne incomplète : %s", line)
		}
	}
	if stream.String() != string(data) {
		t.Fatal("le flux et le fichier doivent porter les mêmes lignes")
	}
}

func TestReadReturnsTheLastEntriesInOrder(t *testing.T) {
	log, err := New(filepath.Join(t.TempDir(), "audit.jsonl"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if entries, err := log.Read(10); err != nil || len(entries) != 0 {
		t.Fatalf("un journal absent doit se lire comme vide : %v", err)
	}
	for _, action := range []string{"a", "b", "c"} {
		log.Record("lea", action, "", OK, nil)
	}
	entries, err := log.Read(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Action != "b" || entries[1].Action != "c" {
		t.Fatalf("attendu b puis c, obtenu %+v", entries)
	}
}

// Borne de ressources — disque : le journal tourne. Il ne dépasse jamais deux
// fichiers de MaxBytes, et la lecture rend toujours les lignes les plus récentes.
func TestGuardrailAuditFileIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	log, err := New(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	log.MaxBytes = 2000
	for i := 0; i < 200; i++ {
		log.Record("lea", "demande.planifiee", "20261210-120000-abcdef", OK, map[string]any{"n": i})
	}
	for _, file := range []string{path, path + ".1"} {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatalf("%s : %v", filepath.Base(file), err)
		}
		if info.Size() > 2000 {
			t.Fatalf("%s pèse %d octets, plus que la borne", filepath.Base(file), info.Size())
		}
	}
	if matches, _ := filepath.Glob(path + "*"); len(matches) != 2 {
		t.Fatalf("deux fichiers attendus, obtenu %v", matches)
	}
	entries, err := log.Read(3)
	if err != nil || len(entries) == 0 {
		t.Fatalf("lecture : %v (%d lignes)", err, len(entries))
	}
	if last := entries[len(entries)-1].Detail["n"]; last != float64(199) {
		t.Fatalf("la dernière ligne doit être la plus récente, obtenu %v", last)
	}
}
