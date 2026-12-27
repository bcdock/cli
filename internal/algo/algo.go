// Package algo carries the PowerShell steps that run an AL-Go for GitHub build
// on a BCDock environment. They are compiled into the CLI so that one version
// covers both, however the CLI was installed.
package algo

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed scripts/*
var scripts embed.FS

// Export writes the scripts into dir, creating it if needed and replacing
// files of the same name. It returns the names written.
func Export(dir string) ([]string, error) {
	entries, err := scripts.ReadDir("scripts")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create %s: %w", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		data, err := scripts.ReadFile("scripts/" + e.Name())
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, e.Name()), data, 0o644); err != nil {
			return nil, fmt.Errorf("write %s: %w", e.Name(), err)
		}
		names = append(names, e.Name())
	}
	return names, nil
}
