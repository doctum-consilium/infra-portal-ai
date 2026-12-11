// Package catalog charge le catalogue de modules validés et contrôle les
// paramètres d'une demande. C'est la liste blanche du portail : ce qui n'est
// pas décrit ici ne peut pas être demandé.
package catalog

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Kind dit comment un module est livré.
type Kind string

const (
	// KindTerraform : un module Terraform, planifié puis appliqué.
	KindTerraform Kind = "terraform"
	// KindManifests : des manifestes Kubernetes, écrits dans le dépôt GitOps.
	KindManifests Kind = "manifests"
)

// ParamType est le type d'un paramètre.
type ParamType string

const (
	TypeString  ParamType = "string"
	TypeInteger ParamType = "integer"
	TypeBool    ParamType = "bool"
)

// maxStringLength borne toute chaîne, même si le motif du module l'oublie.
const maxStringLength = 253

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)

// Param décrit un paramètre d'un module : son type et ses bornes.
type Param struct {
	Name        string    `yaml:"name" json:"name"`
	Title       string    `yaml:"title" json:"title"`
	Description string    `yaml:"description" json:"description,omitempty"`
	Type        ParamType `yaml:"type" json:"type"`
	Required    bool      `yaml:"required" json:"required"`
	Default     any       `yaml:"default" json:"default,omitempty"`
	Enum        []string  `yaml:"enum" json:"enum,omitempty"`
	Pattern     string    `yaml:"pattern" json:"pattern,omitempty"`
	Min         *int64    `yaml:"min" json:"min,omitempty"`
	Max         *int64    `yaml:"max" json:"max,omitempty"`

	re *regexp.Regexp
}

// Module est une entrée du catalogue.
type Module struct {
	Name            string   `yaml:"name" json:"name"`
	Title           string   `yaml:"title" json:"title"`
	Description     string   `yaml:"description" json:"description"`
	Version         string   `yaml:"version" json:"version"`
	Kind            Kind     `yaml:"kind" json:"kind"`
	RequiresCluster bool     `yaml:"requires_cluster" json:"requires_cluster"`
	Identity        []string `yaml:"identity" json:"identity"`
	AllowedKinds    []string `yaml:"allowed_kinds" json:"allowed_kinds,omitempty"`
	Params          []Param  `yaml:"params" json:"params"`

	// Dir est le dossier du module sur le disque.
	Dir string `yaml:"-" json:"-"`
}

// Catalog est l'ensemble des modules, dans l'ordre alphabétique.
type Catalog struct {
	modules map[string]*Module
	names   []string
}

// Load lit chaque sous-dossier de dir. Un module mal formé fait échouer tout
// le chargement : le portail ne démarre pas avec un catalogue douteux.
func Load(dir string) (*Catalog, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("lecture du catalogue : %w", err)
	}
	c := &Catalog{modules: map[string]*Module{}}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		m, err := loadModule(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("module %s : %w", e.Name(), err)
		}
		if m.Name != e.Name() {
			return nil, fmt.Errorf("module %s : le nom déclaré « %s » ne correspond pas au dossier", e.Name(), m.Name)
		}
		c.modules[m.Name] = m
		c.names = append(c.names, m.Name)
	}
	if len(c.names) == 0 {
		return nil, fmt.Errorf("catalogue vide : %s", dir)
	}
	sort.Strings(c.names)
	return c, nil
}

// Get rend un module par son nom.
func (c *Catalog) Get(name string) (*Module, bool) {
	m, ok := c.modules[name]
	return m, ok
}

// List rend tous les modules.
func (c *Catalog) List() []*Module {
	out := make([]*Module, 0, len(c.names))
	for _, n := range c.names {
		out = append(out, c.modules[n])
	}
	return out
}

func loadModule(dir string) (*Module, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "module.yaml")) // #nosec G304 -- dossier du catalogue
	if err != nil {
		return nil, err
	}
	var m Module
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("module.yaml : %w", err)
	}
	m.Dir = dir
	if err := m.check(); err != nil {
		return nil, err
	}
	switch m.Kind {
	case KindTerraform:
		if err := checkTerraformModule(&m); err != nil {
			return nil, err
		}
	case KindManifests:
		if err := checkManifestsModule(&m); err != nil {
			return nil, err
		}
	}
	return &m, nil
}

// check valide la description du module elle-même.
func (m *Module) check() error {
	if !nameRe.MatchString(m.Name) {
		return fmt.Errorf("nom de module invalide : %q", m.Name)
	}
	if m.Title == "" || m.Version == "" {
		return fmt.Errorf("titre et version obligatoires")
	}
	if m.Kind != KindTerraform && m.Kind != KindManifests {
		return fmt.Errorf("kind inconnu : %q", m.Kind)
	}
	if len(m.Params) == 0 {
		return fmt.Errorf("aucun paramètre déclaré")
	}
	seen := map[string]bool{}
	for i := range m.Params {
		p := &m.Params[i]
		if !nameRe.MatchString(p.Name) {
			return fmt.Errorf("nom de paramètre invalide : %q", p.Name)
		}
		if seen[p.Name] {
			return fmt.Errorf("paramètre en double : %s", p.Name)
		}
		seen[p.Name] = true
		if err := p.check(); err != nil {
			return fmt.Errorf("paramètre %s : %w", p.Name, err)
		}
	}
	if len(m.Identity) == 0 {
		return fmt.Errorf("identity obligatoire : les paramètres qui nomment l'instance")
	}
	for _, id := range m.Identity {
		p := m.param(id)
		if p == nil || p.Type != TypeString || !p.Required {
			return fmt.Errorf("identity %q : doit être un paramètre string obligatoire", id)
		}
	}
	return nil
}

func (p *Param) check() error {
	switch p.Type {
	case TypeString:
		// Une chaîne libre est une porte d'entrée : on exige un motif ou une liste.
		if p.Pattern == "" && len(p.Enum) == 0 {
			return fmt.Errorf("une chaîne doit avoir un motif (pattern) ou une liste (enum)")
		}
		if p.Pattern != "" {
			re, err := regexp.Compile(`^(?:` + p.Pattern + `)$`)
			if err != nil {
				return fmt.Errorf("motif invalide : %w", err)
			}
			p.re = re
		}
	case TypeInteger:
		if p.Min == nil || p.Max == nil {
			return fmt.Errorf("un entier doit avoir min et max")
		}
		if *p.Min > *p.Max {
			return fmt.Errorf("min supérieur à max")
		}
	case TypeBool:
	default:
		return fmt.Errorf("type inconnu : %q", p.Type)
	}
	if p.Default != nil {
		v, err := p.coerce(p.Default)
		if err != nil {
			return fmt.Errorf("valeur par défaut : %w", err)
		}
		p.Default = v
	}
	if p.Required && p.Default != nil {
		return fmt.Errorf("un paramètre obligatoire n'a pas de valeur par défaut")
	}
	if !p.Required && p.Default == nil {
		return fmt.Errorf("un paramètre facultatif doit avoir une valeur par défaut")
	}
	return nil
}

func (m *Module) param(name string) *Param {
	for i := range m.Params {
		if m.Params[i].Name == name {
			return &m.Params[i]
		}
	}
	return nil
}
