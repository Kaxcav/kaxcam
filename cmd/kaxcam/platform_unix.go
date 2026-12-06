//go:build !windows

package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

func resolveBundledBinary(name, fallback string) string {
	if name != "" {
		return name
	}
	exe, err := os.Executable()
	if err == nil {
		cand := filepath.Join(filepath.Dir(exe), fallback)
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return cand
		}
	}
	if strings.TrimSpace(fallback) != "" {
		return fallback
	}
	return name
}

func ensurePlatformCameraRegistered(_ string, _ *slog.Logger) {}

func openBrowserOnStartup(_ string, _ bool, _ *slog.Logger) {}
