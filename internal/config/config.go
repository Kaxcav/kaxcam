package config

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Settings holds runtime and persisted kaxcam configuration.
// Track is kept in memory only and is never written to config.json.
type Settings struct {
	Camera    string         `json:"camera"`
	Facing    string         `json:"facing"`
	Width     int            `json:"width"`
	Height    int            `json:"height"`
	FPS       int            `json:"fps"`
	Bitrate   int            `json:"bitrate"`
	Codec     string         `json:"codec"`
	Fit       string         `json:"fit"`
	Rotate    int            `json:"rotate"`
	Mirror    bool           `json:"mirror"`
	Range     string         `json:"range"`
	OutWidth  int            `json:"outWidth"`
	OutHeight int            `json:"outHeight"`
	OutFPS    int            `json:"outFps"`
	AutoOpen  bool           `json:"autoOpen"`
	Track     map[string]any `json:"track"`
}

// DefaultSettings returns the canonical default settings.
func DefaultSettings() Settings {
	return Settings{
		Camera:    "",
		Facing:    "environment",
		Width:     1920,
		Height:    1080,
		FPS:       30,
		Bitrate:   0,
		Codec:     "auto",
		Fit:       "cover",
		Rotate:    0,
		Mirror:    false,
		Range:     "auto",
		OutWidth:  1920,
		OutHeight: 1080,
		OutFPS:    30,
		AutoOpen:  false,
		Track:     map[string]any{},
	}
}

// Clone returns a deep copy of Settings including the in-memory Track map.
func (s Settings) Clone() Settings {
	cp := s
	cp.Track = make(map[string]any, len(s.Track))
	for k, v := range s.Track {
		cp.Track[k] = v
	}
	return cp
}

// Patch validates and atomically applies a whitelisted partial update.
// Unknown fields or invalid values fail without modifying s.
func (s *Settings) Patch(raw map[string]json.RawMessage) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}

	next := s.Clone()
	var touched []string

	for k, v := range raw {
		if len(bytes.TrimSpace(v)) == 0 || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return nil, fmt.Errorf("config: null value for %q", k)
		}
		switch k {
		case "camera":
			if err := json.Unmarshal(v, &next.Camera); err != nil {
				return nil, fmt.Errorf("config: invalid %q: %w", k, err)
			}
			if next.Camera != s.Camera {
				touched = append(touched, k)
			}
		case "facing":
			if err := json.Unmarshal(v, &next.Facing); err != nil {
				return nil, fmt.Errorf("config: invalid %q: %w", k, err)
			}
			if next.Facing != s.Facing {
				touched = append(touched, k)
			}
		case "width":
			if err := json.Unmarshal(v, &next.Width); err != nil {
				return nil, fmt.Errorf("config: invalid %q: %w", k, err)
			}
			if next.Width != s.Width {
				touched = append(touched, k)
			}
		case "height":
			if err := json.Unmarshal(v, &next.Height); err != nil {
				return nil, fmt.Errorf("config: invalid %q: %w", k, err)
			}
			if next.Height != s.Height {
				touched = append(touched, k)
			}
		case "fps":
			if err := json.Unmarshal(v, &next.FPS); err != nil {
				return nil, fmt.Errorf("config: invalid %q: %w", k, err)
			}
			if next.FPS != s.FPS {
				touched = append(touched, k)
			}
		case "bitrate":
			if err := json.Unmarshal(v, &next.Bitrate); err != nil {
				return nil, fmt.Errorf("config: invalid %q: %w", k, err)
			}
			if next.Bitrate != s.Bitrate {
				touched = append(touched, k)
			}
		case "codec":
			if err := json.Unmarshal(v, &next.Codec); err != nil {
				return nil, fmt.Errorf("config: invalid %q: %w", k, err)
			}
			if next.Codec != s.Codec {
				touched = append(touched, k)
			}
		case "fit":
			if err := json.Unmarshal(v, &next.Fit); err != nil {
				return nil, fmt.Errorf("config: invalid %q: %w", k, err)
			}
			if next.Fit != s.Fit {
				touched = append(touched, k)
			}
		case "rotate":
			if err := json.Unmarshal(v, &next.Rotate); err != nil {
				return nil, fmt.Errorf("config: invalid %q: %w", k, err)
			}
			if next.Rotate != s.Rotate {
				touched = append(touched, k)
			}
		case "mirror":
			if err := json.Unmarshal(v, &next.Mirror); err != nil {
				return nil, fmt.Errorf("config: invalid %q: %w", k, err)
			}
			if next.Mirror != s.Mirror {
				touched = append(touched, k)
			}
		case "range":
			if err := json.Unmarshal(v, &next.Range); err != nil {
				return nil, fmt.Errorf("config: invalid %q: %w", k, err)
			}
			if next.Range != s.Range {
				touched = append(touched, k)
			}
		case "outWidth":
			if err := json.Unmarshal(v, &next.OutWidth); err != nil {
				return nil, fmt.Errorf("config: invalid %q: %w", k, err)
			}
			if next.OutWidth != s.OutWidth {
				touched = append(touched, k)
			}
		case "outHeight":
			if err := json.Unmarshal(v, &next.OutHeight); err != nil {
				return nil, fmt.Errorf("config: invalid %q: %w", k, err)
			}
			if next.OutHeight != s.OutHeight {
				touched = append(touched, k)
			}
		case "outFps":
			if err := json.Unmarshal(v, &next.OutFPS); err != nil {
				return nil, fmt.Errorf("config: invalid %q: %w", k, err)
			}
			if next.OutFPS != s.OutFPS {
				touched = append(touched, k)
			}
		case "autoOpen":
			if err := json.Unmarshal(v, &next.AutoOpen); err != nil {
				return nil, fmt.Errorf("config: invalid %q: %w", k, err)
			}
			if next.AutoOpen != s.AutoOpen {
				touched = append(touched, k)
			}
		default:
			return nil, fmt.Errorf("config: unknown field %q", k)
		}
	}

	if err := next.Validate(); err != nil {
		return nil, err
	}

	if next.Camera != s.Camera || next.Facing != s.Facing {
		next.Track = map[string]any{}
	}

	*s = next
	sort.Strings(touched)
	return touched, nil
}

// Validate checks all settings constraints.
func (s Settings) Validate() error {
	if s.Width < 320 || s.Width > 3840 || s.Width%2 != 0 {
		return fmt.Errorf("config: width %d must be even in [320, 3840]", s.Width)
	}
	if s.Height < 240 || s.Height > 2160 || s.Height%2 != 0 {
		return fmt.Errorf("config: height %d must be even in [240, 2160]", s.Height)
	}
	if !slices.Contains([]int{15, 24, 30, 60}, s.FPS) {
		return fmt.Errorf("config: fps %d must be one of 15, 24, 30, 60", s.FPS)
	}
	if s.Bitrate != 0 && (s.Bitrate < 500_000 || s.Bitrate > 40_000_000) {
		return fmt.Errorf("config: bitrate %d must be 0 or in [500000, 40000000]", s.Bitrate)
	}
	if !slices.Contains([]string{"auto", "h264", "vp9", "vp8"}, s.Codec) {
		return fmt.Errorf("config: invalid codec %q", s.Codec)
	}
	if !slices.Contains([]string{"environment", "user"}, s.Facing) {
		return fmt.Errorf("config: invalid facing %q", s.Facing)
	}
	if !slices.Contains([]string{"cover", "contain"}, s.Fit) {
		return fmt.Errorf("config: invalid fit %q", s.Fit)
	}
	if !slices.Contains([]int{0, 90, 180, 270}, s.Rotate) {
		return fmt.Errorf("config: invalid rotate %d", s.Rotate)
	}
	if !slices.Contains([]string{"auto", "full", "limited"}, s.Range) {
		return fmt.Errorf("config: invalid range %q", s.Range)
	}
	validOut := (s.OutWidth == 1280 && s.OutHeight == 720) || (s.OutWidth == 1920 && s.OutHeight == 1080)
	if !validOut {
		return fmt.Errorf("config: output size %dx%d must be 1280x720 or 1920x1080", s.OutWidth, s.OutHeight)
	}
	if !slices.Contains([]int{30, 60}, s.OutFPS) {
		return fmt.Errorf("config: outFps %d must be 30 or 60", s.OutFPS)
	}
	return nil
}

type persistedSettings struct {
	Camera    string `json:"camera"`
	Facing    string `json:"facing"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	FPS       int    `json:"fps"`
	Bitrate   int    `json:"bitrate"`
	Codec     string `json:"codec"`
	Fit       string `json:"fit"`
	Rotate    int    `json:"rotate"`
	Mirror    bool   `json:"mirror"`
	Range     string `json:"range"`
	OutWidth  int    `json:"outWidth"`
	OutHeight int    `json:"outHeight"`
	OutFPS    int    `json:"outFps"`
	AutoOpen  bool   `json:"autoOpen"`
}

type fileData struct {
	Token    string            `json:"token"`
	Settings persistedSettings `json:"settings"`
}

// Config wraps persisted settings and authentication token on disk.
type Config struct {
	Dir      string
	Token    string
	Settings Settings
}

// Dir resolves the configuration directory ($KAXCAM_CONFIG_DIR or ~/.config/kaxcam).
func Dir() (string, error) {
	if v := os.Getenv("KAXCAM_CONFIG_DIR"); v != "" {
		return v, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("config: user config dir: %w", err)
	}
	return filepath.Join(base, "kaxcam"), nil
}

// Load reads config.json from dir, creating the directory, token, and defaults on first run.
func Load(dir string) (*Config, error) {
	if dir == "" {
		var err error
		dir, err = Dir()
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("config: mkdir %s: %w", dir, err)
	}
	_ = os.Chmod(dir, 0o700)

	cfg := &Config{
		Dir:      dir,
		Settings: DefaultSettings(),
	}

	path := filepath.Join(dir, "config.json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		tok := strings.TrimSpace(os.Getenv("KAXCAM_TOKEN"))
		if tok == "" {
			tok, err = generateToken()
			if err != nil {
				return nil, err
			}
		}
		cfg.Token = tok
		if err := cfg.Save(); err != nil {
			return nil, err
		}
		return cfg, nil
	}
	if err != nil {
		return nil, fmt.Errorf("config: read %s: %w", path, err)
	}

	var fd fileData
	fd.Settings = toPersisted(cfg.Settings)
	if err := json.Unmarshal(raw, &fd); err != nil {
		return nil, fmt.Errorf("config: parse %s: %w", path, err)
	}

	cfg.Settings = fromPersisted(fd.Settings)
	if err := cfg.Settings.Validate(); err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}

	needSave := false
	if envTok := strings.TrimSpace(os.Getenv("KAXCAM_TOKEN")); envTok != "" {
		cfg.Token = envTok
	} else if fd.Token == "" {
		tok, err := generateToken()
		if err != nil {
			return nil, err
		}
		cfg.Token = tok
		needSave = true
	} else {
		cfg.Token = fd.Token
	}

	if needSave {
		if err := cfg.Save(); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

// Save atomically persists Token and Settings (excluding Track) to config.json with mode 0600.
func (c *Config) Save() error {
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return fmt.Errorf("config: mkdir %s: %w", c.Dir, err)
	}
	fd := fileData{
		Token:    c.Token,
		Settings: toPersisted(c.Settings),
	}
	data, err := json.MarshalIndent(fd, "", "  ")
	if err != nil {
		return fmt.Errorf("config: marshal: %w", err)
	}
	data = append(data, '\n')
	return WriteFileAtomic(filepath.Join(c.Dir, "config.json"), data, 0o600)
}

// WriteFileAtomic writes data to path atomically via a temporary file in the same directory.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod %s: %w", tmpPath, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", tmpPath, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename %s -> %s: %w", tmpPath, path, err)
	}
	cleanup = false
	return nil
}

func generateToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("config: generate token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func toPersisted(s Settings) persistedSettings {
	return persistedSettings{
		Camera:    s.Camera,
		Facing:    s.Facing,
		Width:     s.Width,
		Height:    s.Height,
		FPS:       s.FPS,
		Bitrate:   s.Bitrate,
		Codec:     s.Codec,
		Fit:       s.Fit,
		Rotate:    s.Rotate,
		Mirror:    s.Mirror,
		Range:     s.Range,
		OutWidth:  s.OutWidth,
		OutHeight: s.OutHeight,
		OutFPS:    s.OutFPS,
		AutoOpen:  s.AutoOpen,
	}
}

func fromPersisted(p persistedSettings) Settings {
	return Settings{
		Camera:    p.Camera,
		Facing:    p.Facing,
		Width:     p.Width,
		Height:    p.Height,
		FPS:       p.FPS,
		Bitrate:   p.Bitrate,
		Codec:     p.Codec,
		Fit:       p.Fit,
		Rotate:    p.Rotate,
		Mirror:    p.Mirror,
		Range:     p.Range,
		OutWidth:  p.OutWidth,
		OutHeight: p.OutHeight,
		OutFPS:    p.OutFPS,
		AutoOpen:  p.AutoOpen,
		Track:     map[string]any{},
	}
}
