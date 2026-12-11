// Package runner est le seul endroit du portail qui lance un programme
// externe. Toute commande passe par une liste blanche de binaires et
// d'arguments. Aucun shell n'est jamais invoqué.
package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"time"
)

// Command décrit un appel : un binaire, ses arguments, un dossier de travail.
type Command struct {
	Bin  string
	Args []string
	Dir  string
	Env  map[string]string
}

// Result est l'issue d'un appel. Un code de sortie non nul n'est pas une
// erreur Go : c'est à l'appelant de le lire.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
	Duration time.Duration
}

// Runner lance une commande.
type Runner interface {
	Run(ctx context.Context, cmd Command) (Result, error)
}

// Observer reçoit chaque commande, refusée ou exécutée. Il sert au journal d'audit.
type Observer func(ctx context.Context, cmd Command, res Result, err error)

type requestKey struct{}

// WithRequestID attache l'identifiant de la demande au contexte, pour que le
// journal d'audit relie chaque commande à sa demande.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestKey{}, id)
}

// RequestID relit l'identifiant posé par WithRequestID.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestKey{}).(string)
	return id
}

// Guarded place la liste blanche devant un Runner. Les tests y branchent un
// faux Runner : les refus sont donc prouvés sans rien exécuter.
type Guarded struct {
	Allow   *Allowlist
	Next    Runner
	Observe Observer
}

// ErrRefused signale une commande hors liste blanche.
var ErrRefused = errors.New("commande refusée par la liste blanche")

// Run vérifie la commande, puis la confie au Runner suivant.
func (g *Guarded) Run(ctx context.Context, cmd Command) (Result, error) {
	if err := g.Allow.Check(cmd); err != nil {
		err = fmt.Errorf("%w : %s", ErrRefused, err.Error())
		if g.Observe != nil {
			g.Observe(ctx, cmd, Result{ExitCode: -1}, err)
		}
		return Result{ExitCode: -1}, err
	}
	res, err := g.Next.Run(ctx, cmd)
	if g.Observe != nil {
		g.Observe(ctx, cmd, res, err)
	}
	return res, err
}

// Exec lance réellement les programmes, sans shell, avec un environnement réduit.
type Exec struct {
	// Timeout borne chaque commande.
	Timeout time.Duration
}

// Run exécute le binaire directement (execve), jamais par `sh -c`.
func (e Exec) Run(ctx context.Context, cmd Command) (Result, error) {
	timeout := e.Timeout
	if timeout == 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	path, err := exec.LookPath(cmd.Bin)
	if err != nil {
		return Result{ExitCode: -1}, fmt.Errorf("binaire introuvable : %s", cmd.Bin)
	}
	// #nosec G204 -- binaire et arguments ont passé la liste blanche (Guarded), sans shell.
	c := exec.CommandContext(ctx, path, cmd.Args...)
	c.Dir = cmd.Dir
	// Environnement minimal : le processus ne voit pas les secrets du portail.
	c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "LANG=C.UTF-8"}
	keys := make([]string, 0, len(cmd.Env))
	for k := range cmd.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		c.Env = append(c.Env, k+"="+cmd.Env[k])
	}
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr

	start := time.Now()
	err = c.Run()
	res := Result{Stdout: stdout.String(), Stderr: stderr.String(), Duration: time.Since(start)}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return res, nil
	case ctx.Err() != nil:
		res.ExitCode = -1
		return res, fmt.Errorf("%s : délai dépassé (%s)", cmd.Bin, timeout)
	case errors.As(err, &exitErr):
		res.ExitCode = exitErr.ExitCode()
		return res, nil
	default:
		res.ExitCode = -1
		return res, err
	}
}
