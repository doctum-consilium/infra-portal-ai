package catalog

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"
)

// Validate contrôle les paramètres d'une demande contre le schéma du module.
// Elle rend les paramètres normalisés (défauts posés, types sûrs) ou la liste
// des refus. Un paramètre non déclaré est un refus, jamais ignoré.
func (m *Module) Validate(raw map[string]any) (map[string]any, []string) {
	var errs []string
	out := map[string]any{}

	names := make([]string, 0, len(raw))
	for name := range raw {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if m.param(name) == nil {
			errs = append(errs, fmt.Sprintf("%s : paramètre inconnu pour le module %s", printable(name), m.Name))
		}
	}

	for i := range m.Params {
		p := &m.Params[i]
		v, given := raw[p.Name]
		if !given || v == nil {
			if p.Required {
				errs = append(errs, fmt.Sprintf("%s : obligatoire", p.Name))
				continue
			}
			out[p.Name] = p.Default
			continue
		}
		clean, err := p.coerce(v)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s : %v", p.Name, err))
			continue
		}
		out[p.Name] = clean
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return out, nil
}

// StackKey nomme l'instance visée par une demande : les valeurs des
// paramètres d'identité. Deux demandes de même clé modifient le même objet.
func (m *Module) StackKey(params map[string]any) string {
	parts := make([]string, 0, len(m.Identity))
	for _, id := range m.Identity {
		parts = append(parts, fmt.Sprint(params[id]))
	}
	return strings.Join(parts, "/")
}

// coerce vérifie une valeur et la rend dans un type Go sûr : string, int64 ou bool.
func (p *Param) coerce(v any) (any, error) {
	switch p.Type {
	case TypeString:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("une chaîne est attendue")
		}
		if len(s) > maxStringLength {
			return nil, fmt.Errorf("trop long (%d caractères au plus)", maxStringLength)
		}
		for _, r := range s {
			if unicode.IsControl(r) {
				return nil, fmt.Errorf("caractère de contrôle interdit")
			}
		}
		if len(p.Enum) > 0 {
			for _, e := range p.Enum {
				if s == e {
					return s, nil
				}
			}
			return nil, fmt.Errorf("valeur non permise (attendu : %s)", strings.Join(p.Enum, ", "))
		}
		if p.re == nil || !p.re.MatchString(s) {
			return nil, fmt.Errorf("format refusé (attendu : %s)", p.Pattern)
		}
		return s, nil
	case TypeInteger:
		n, err := toInt(v)
		if err != nil {
			return nil, err
		}
		if n < *p.Min || n > *p.Max {
			return nil, fmt.Errorf("hors bornes (%d à %d)", *p.Min, *p.Max)
		}
		return n, nil
	case TypeBool:
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("vrai ou faux attendu")
		}
		return b, nil
	}
	return nil, fmt.Errorf("type inconnu")
}

func toInt(v any) (int64, error) {
	switch n := v.(type) {
	case int:
		return int64(n), nil
	case int64:
		return n, nil
	case float64:
		// JSON ne connaît que les flottants : on n'accepte que les valeurs entières.
		if n != math.Trunc(n) || math.IsInf(n, 0) || math.IsNaN(n) || math.Abs(n) > 1<<53 {
			return 0, fmt.Errorf("un entier est attendu")
		}
		return int64(n), nil
	}
	return 0, fmt.Errorf("un entier est attendu")
}

// printable évite de renvoyer tel quel un nom de paramètre hostile.
func printable(s string) string {
	if len(s) > 40 {
		s = s[:40] + "…"
	}
	return fmt.Sprintf("%q", s)
}
