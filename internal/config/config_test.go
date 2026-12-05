package config

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDirEnvOverride(t *testing.T) {
	want := filepath.Join(t.TempDir(), "custom-kaxcam")
	t.Setenv("KAXCAM_CONFIG_DIR", want)
	got, err := Dir()
	if err != nil {
		t.Fatalf("Dir(): %v", err)
	}
	if got != want {
		t.Fatalf("Dir() = %q, want %q", got, want)
	}
}

func TestLoadCreatePermissionsAndToken(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cfg")
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	rawTok, err := base64.RawURLEncoding.DecodeString(cfg.Token)
	if err != nil {
		t.Fatalf("decode token: %v", err)
	}
	if len(rawTok) != 32 {
		t.Fatalf("token decoded len = %d, want 32", len(rawTok))
	}

	if !reflect.DeepEqual(cfg.Settings, DefaultSettings()) {
		t.Fatalf("settings = %+v, want defaults %+v", cfg.Settings, DefaultSettings())
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("dir perm = %o, want 0700", perm)
	}

	filePath := filepath.Join(dir, "config.json")
	fileInfo, err := os.Stat(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fileInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("file perm = %o, want 0600", perm)
	}

	// Track must never be written to config.json
	cfg.Settings.Track["zoom"] = 2.5
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	rawBytes, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawBytes), "zoom") || strings.Contains(string(rawBytes), `"track"`) {
		t.Fatalf("config.json unexpectedly contains track: %s", rawBytes)
	}

	// Reload keeps same token and empty Track
	cfg2, err := Load(dir)
	if err != nil {
		t.Fatalf("Load 2: %v", err)
	}
	if cfg2.Token != cfg.Token {
		t.Fatalf("reloaded token = %q, want %q", cfg2.Token, cfg.Token)
	}
	if len(cfg2.Settings.Track) != 0 {
		t.Fatalf("reloaded Track = %v, want empty", cfg2.Settings.Track)
	}
}

func TestSettingsPatchValidationAndAtomicity(t *testing.T) {
	s := DefaultSettings()
	s.Track["torch"] = true

	// Valid patch
	changed, err := s.Patch(map[string]json.RawMessage{
		"rotate":    json.RawMessage(`90`),
		"mirror":    json.RawMessage(`true`),
		"fit":       json.RawMessage(`"contain"`),
		"range":     json.RawMessage(`"full"`),
		"outWidth":  json.RawMessage(`1280`),
		"outHeight": json.RawMessage(`720`),
		"outFps":    json.RawMessage(`60`),
		"bitrate":   json.RawMessage(`8000000`),
		"codec":     json.RawMessage(`"vp9"`),
		"autoOpen":  json.RawMessage(`true`),
	})
	if err != nil {
		t.Fatalf("valid Patch failed: %v", err)
	}
	if len(changed) != 10 {
		t.Fatalf("changed = %v (len %d), want 10 fields", changed, len(changed))
	}
	if s.Track["torch"] != true {
		t.Fatalf("Track should survive non-camera patch")
	}

	// Snapshot before invalid patches
	before := s.Clone()

	invalidPatches := []struct {
		name string
		raw  map[string]json.RawMessage
	}{
		{"unknown field", map[string]json.RawMessage{"rotate": json.RawMessage(`180`), "bogus": json.RawMessage(`1`)}},
		{"null value", map[string]json.RawMessage{"codec": json.RawMessage(`null`)}},
		{"odd width", map[string]json.RawMessage{"width": json.RawMessage(`1281`)}},
		{"width out of range", map[string]json.RawMessage{"width": json.RawMessage(`300`)}},
		{"odd height", map[string]json.RawMessage{"height": json.RawMessage(`721`)}},
		{"invalid fps", map[string]json.RawMessage{"fps": json.RawMessage(`45`)}},
		{"low bitrate", map[string]json.RawMessage{"bitrate": json.RawMessage(`1000`)}},
		{"high bitrate", map[string]json.RawMessage{"bitrate": json.RawMessage(`50000000`)}},
		{"invalid codec", map[string]json.RawMessage{"codec": json.RawMessage(`"av1"`)}},
		{"invalid facing", map[string]json.RawMessage{"facing": json.RawMessage(`"rear"`)}},
		{"invalid fit", map[string]json.RawMessage{"fit": json.RawMessage(`"stretch"`)}},
		{"invalid rotate", map[string]json.RawMessage{"rotate": json.RawMessage(`45`)}},
		{"invalid range", map[string]json.RawMessage{"range": json.RawMessage(`"pc"`)}},
		{"mismatched outWidth/outHeight", map[string]json.RawMessage{"outWidth": json.RawMessage(`1920`)}},
		{"invalid outFps", map[string]json.RawMessage{"outFps": json.RawMessage(`24`)}},
		{"track not patchable", map[string]json.RawMessage{"track": json.RawMessage(`{}`)}},
	}

	for _, tc := range invalidPatches {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.Patch(tc.raw); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if !reflect.DeepEqual(s, before) {
				t.Fatalf("settings mutated on invalid patch %s: got %+v, want %+v", tc.name, s, before)
			}
		})
	}

	// Changing camera or facing clears Track
	if _, err := s.Patch(map[string]json.RawMessage{"facing": json.RawMessage(`"user"`)}); err != nil {
		t.Fatalf("facing patch: %v", err)
	}
	if len(s.Track) != 0 {
		t.Fatalf("Track not cleared after facing change: %v", s.Track)
	}

	s.Track["zoom"] = 1.5
	if _, err := s.Patch(map[string]json.RawMessage{"camera": json.RawMessage(`"cam-1"`)}); err != nil {
		t.Fatalf("camera patch: %v", err)
	}
	if len(s.Track) != 0 {
		t.Fatalf("Track not cleared after camera change: %v", s.Track)
	}
}
