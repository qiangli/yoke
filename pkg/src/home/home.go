package home

import (
	"os"
	"path/filepath"
	"strings"
)

func Home() string {
	if h := strings.TrimSpace(os.Getenv("BASHY_HOME")); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".bashy"
	}
	return filepath.Join(home, ".bashy")
}
