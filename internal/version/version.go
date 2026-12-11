// Package version porte l'identité du binaire. Les trois valeurs sont
// injectées à la construction :
//
//	go build -ldflags "-X …/internal/version.Version=1.2.3 -X …/internal/version.Commit=abc -X …/internal/version.Date=2026-12-11T10:00:00Z"
package version

// Valeurs d'un binaire construit sans -ldflags (poste de développement).
var (
	Version = "dev"
	Commit  = "inconnu"
	Date    = "inconnue"
)

// Info est ce que /version rend.
type Info struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Date    string `json:"date"`
}

// Get rend l'identité du binaire.
func Get() Info { return Info{Version: Version, Commit: Commit, Date: Date} }
