package main

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/joho/godotenv"

	"github.com/genai-io/san/internal/setting"
)

// loadWorkingDirEnv gives the launch directory's .env precedence once eligible.
// SAN_TRUST_WORKSPACE is never read from .env so a directory file cannot grant
// workspace trust to itself.
func loadWorkingDirEnv() {
	cwd, err := os.Getwd()
	if err != nil || setting.WorkingDirEnvNeedsTrust(cwd) {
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
