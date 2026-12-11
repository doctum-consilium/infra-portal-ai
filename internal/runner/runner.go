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
	"syscall"
	"time"
)

// DefaultTimeout borne une commande quand aucun délai n'est réglé.
const DefaultTimeout = 5 * time.Minute

// maxOutput borne chaque flux de sortie gardé en mémoire. Au-delà, la suite
// est jetée : une commande bavarde ne peut pas remplir la mémoire du pod.
const maxOutput = 8 << 20

// ErrTimeout signale une commande tuée à l'échéance de son délai.
var ErrTimeout = errors.New("délai dépassé")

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
	// Truncated : une sortie a dépassé la borne et a été coupée.
	Truncated bool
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
	// Timeout borne chaque commande. Zéro : DefaultTimeout.
	Timeout time.Duration
}

// capped garde au plus max octets ; le reste est compté, puis jeté.
type capped struct {
	buf     bytes.Buffer
	max     int
	dropped bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room < len(p) {
		c.dropped = true
		if room > 0 {
			c.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return c.buf.Write(p)
}

// Run exécute le binaire directement (execve), jamais par `sh -c`. À
// l'échéance du délai, ou si le contexte est annulé, le processus et tous ses
// enfants sont tués : la commande tourne dans son propre groupe de processus.
func (e Exec) Run(ctx context.Context, cmd Command) (Result, error) {
	timeout := e.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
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
	// Un groupe de processus par commande : terraform lance ses fournisseurs,
	// git lance ssh. Tuer le groupe ne laisse aucun orphelin.
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	// Un enfant qui aurait gardé la sortie ouverte ne retient pas le portail.
	c.WaitDelay = 5 * time.Second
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
	stdout, stderr := &capped{max: maxOutput}, &capped{max: maxOutput}
	c.Stdout, c.Stderr = stdout, stderr

	start := time.Now()
	err = c.Run()
	res := Result{
		Stdout: stdout.buf.String(), Stderr: stderr.buf.String(), Duration: time.Since(start),
		Truncated: stdout.dropped || stderr.dropped,
	}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return res, nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.ExitCode = -1
		return res, fmt.Errorf("%s : %w (%s), processus tué", cmd.Bin, ErrTimeout, timeout)
	case ctx.Err() != nil:
		res.ExitCode = -1
		return res, fmt.Errorf("%s : annulée, processus tué", cmd.Bin)
	case errors.As(err, &exitErr):
		res.ExitCode = exitErr.ExitCode()
		return res, nil
	default:
		res.ExitCode = -1
		return res, err
	}
}
