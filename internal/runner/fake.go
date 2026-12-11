package runner

import (
	"context"
	"strings"
	"sync"
)

// Fake est un Runner simulé pour les tests : il note chaque commande et rend
// ce que Handler décide. Sans Handler, toute commande réussit sans sortie.
type Fake struct {
	mu      sync.Mutex
	Calls   []Command
	Handler func(cmd Command) (Result, error)
}

// Run enregistre l'appel.
func (f *Fake) Run(_ context.Context, cmd Command) (Result, error) {
	f.mu.Lock()
	f.Calls = append(f.Calls, cmd)
	h := f.Handler
	f.mu.Unlock()
	if h == nil {
		return Result{}, nil
	}
	return h(cmd)
}

// Lines rend les commandes vues, une par ligne : « terraform plan -input=false … ».
func (f *Fake) Lines() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.Calls))
	for _, c := range f.Calls {
		out = append(out, c.Bin+" "+strings.Join(c.Args, " "))
	}
	return out
}

// Count compte les commandes dont la ligne commence par prefix.
func (f *Fake) Count(prefix string) int {
	n := 0
	for _, l := range f.Lines() {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}
