package lending

import (
	"fmt"
	"strings"

	"github.com/Cameron356/librarry/internal/config"
)

// ACSMFileName builds the standard "<Title> - <Author>.acsm" filename.
func ACSMFileName(title, author string) string {
	t := strings.TrimSpace(config.SafeFilename(title))
	a := strings.TrimSpace(config.SafeFilename(author))
	if t == "" || t == "Unknown" {
		t = "book"
	}
	if a == "" || a == "Unknown" {
		a = "Unknown Author"
	}
	name := fmt.Sprintf("%s - %s.acsm", t, a)
	return strings.ReplaceAll(name, "/", "_")
}
