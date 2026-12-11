package llm

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	"github.com/doctum-consilium/infra-portal-ai/internal/catalog"
)

// Mock est un faux modèle déterministe : il choisit le module par mots-clés
// et lit les paramètres par expressions régulières. Il ne raisonne pas. Il
// sert aux tests et à la démo sans GPU ni clé d'API.
type Mock struct{}

var (
	teamRe     = regexp.MustCompile(`(?i)(?:équipe|equipe|team)\s+([a-z][a-z0-9-]{1,20})`)
	cpuRe      = regexp.MustCompile(`(?i)(\d+)\s*(?:cpu|cœurs|coeurs|vcpu)`)
	memRe      = regexp.MustCompile(`(?i)(\d+)\s*(?:gi|go|gb)\b`)
	podsRe     = regexp.MustCompile(`(?i)(\d+)\s*pods`)
	replicasRe = regexp.MustCompile(`(?i)(\d+)\s*(?:réplicas|replicas|instances|exemplaires)`)
	imageRe    = regexp.MustCompile(`(?i)image\s+([a-z0-9][a-z0-9._/-]*(?::[A-Za-z0-9._-]+)?)`)
	portRe     = regexp.MustCompile(`(?i)port\s+(\d{2,5})`)
	appNameRe  = regexp.MustCompile(`(?i)(?:application|appli|app|service)\s+([a-z][a-z0-9-]{1,30})`)
	emailRe    = regexp.MustCompile(`[a-z0-9._-]+@[a-z0-9-]+(?:\.[a-z0-9-]+)+`)
	envRe      = regexp.MustCompile(`(?i)\b(dev|staging|prod)\b`)
	tierRe     = regexp.MustCompile(`(?i)\b(critical|critique|standard|low)\b`)
)

// Interpret applique les règles. La proposition rendue n'est pas validée
// ici : c'est le portail qui la confronte au schéma.
func (Mock) Interpret(_ context.Context, text string, _ *catalog.Catalog) (Proposal, error) {
	lower := strings.ToLower(text)
	params := map[string]any{}
	if m := teamRe.FindStringSubmatch(text); m != nil {
		params["team"] = strings.ToLower(m[1])
	}

	switch {
	case containsAny(lower, "namespace", "espace de noms", "espace d'équipe"):
		setInt(params, "cpu_limit", cpuRe, text)
		setInt(params, "memory_limit_gi", memRe, text)
		setInt(params, "max_pods", podsRe, text)
		if m := envRe.FindStringSubmatch(text); m != nil {
			params["environment"] = strings.ToLower(m[1])
		}
		return Proposal{Module: "team-namespace", Params: params}, nil

	case containsAny(lower, "fiche", "inventaire", "enregistre le service", "astreinte"):
		if name := firstName(text); name != "" {
			params["service"] = name
		}
		if m := emailRe.FindString(lower); m != "" {
			params["owner_email"] = m
		}
		if m := tierRe.FindStringSubmatch(text); m != nil {
			tier := strings.ToLower(m[1])
			if tier == "critique" {
				tier = "critical"
			}
			params["tier"] = tier
		}
		if strings.Contains(lower, "astreinte") && !strings.Contains(lower, "sans astreinte") {
			params["on_call"] = true
		}
		return Proposal{Module: "service-record", Params: params}, nil

	case containsAny(lower, "déploie", "deploie", "application", "appli ", "image"):
		if name := firstName(text); name != "" {
			params["name"] = name
		}
		if m := imageRe.FindStringSubmatch(text); m != nil {
			params["image"] = m[1]
		}
		setInt(params, "replicas", replicasRe, text)
		setInt(params, "port", portRe, text)
		return Proposal{Module: "web-app", Params: params}, nil
	}
	return Proposal{}, ErrNoMatch
}

// stopWords : mots qui suivent souvent « application » sans être un nom.
var stopWords = map[string]bool{"de": true, "du": true, "des": true, "pour": true, "web": true, "le": true, "la": true, "avec": true, "dans": true}

func firstName(text string) string {
	for _, m := range appNameRe.FindAllStringSubmatch(text, -1) {
		if name := strings.ToLower(m[1]); !stopWords[name] {
			return name
		}
	}
	return ""
}

func setInt(params map[string]any, name string, re *regexp.Regexp, text string) {
	if m := re.FindStringSubmatch(text); m != nil {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			params[name] = n
		}
	}
}

func containsAny(s string, words ...string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}
