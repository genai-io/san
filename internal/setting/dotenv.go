package setting

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/joho/godotenv"
)

// LoadWorkingDirEnv applies cwd's .env into the process environment once cwd
// is trusted, overriding inherited values. SAN_TRUST_WORKSPACE is never read
// from .env so a trusted folder cannot grant workspace trust globally or to
// child San processes in other directories.
func LoadWorkingDirEnv(cwd string) {
	if !IsWorkspaceTrusted(cwd) {
		return
	}
	vars, err := godotenv.Read(filepath.Join(cwd, ".env"))
	if err != nil {
		return
	}
	for name, value := range vars {
		if strings.EqualFold(name, "SAN_TRUST_WORKSPACE") {
			continue
		}
		_ = os.Setenv(name, value)
	}
}
