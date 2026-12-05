package adb

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultPollInterval = 2 * time.Second
	defaultCmdTimeout   = 3 * time.Second
	chromePkg           = "com.android.chrome"
	appIDExtra          = "dev.kaxcav.kaxcam"
)

var validSerialRe = regexp.MustCompile(`^[A-Za-z0-9._:\-]+$`)

// IsValidSerial checks that an adb device serial matches ^[A-Za-z0-9._:\-]+$.
func IsValidSerial(serial string) bool {
	return validSerialRe.MatchString(serial)
}

// FindADB locates the adb binary via explicit path, PATH, or ~/Android/Sdk/platform-tools/adb.
func FindADB(explicit string) (string, bool) {
	if explicit != "" {
		if p, err := exec.LookPath(explicit); err == nil {
			return p, true
		}
		return "", false
	}
	if p, err := exec.LookPath("adb"); err == nil {
		return p, true
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cand := filepath.Join(home, "Android", "Sdk", "platform-tools", "adb")
		if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return cand, true
		}
	}
	return "", false
}

// Device describes an Android device reported by adb devices.
type Device struct {
	Serial   string `json:"serial"`
	Model    string `json:"model"`
	State    string `json:"state"`
	Reversed bool   `json:"reversed"`
}

// State holds adb availability and the current device list.
type State struct {
	Found   bool     `json:"found"`
	Devices []Device `json:"devices"`
}

// Options configures an adb Monitor.
type Options struct {
	ADBPath      string
	Port         int
	PollInterval time.Duration
	CmdTimeout   time.Duration
	AutoOpen     func() bool
	OnChange     func()
	Logger       *slog.Logger
}

// Monitor polls adb devices, applies adb reverse once per connection, and can open /cam on the phone.
type Monitor struct {
	path         string
	found        bool
	port         int
	pollInterval time.Duration
	cmdTimeout   time.Duration
	autoOpen     func() bool
	onChange     func()
	logger       *slog.Logger

	mu         sync.Mutex
	devices    []Device
	prevState  map[string]string
	modelCache map[string]string
	reversed   map[string]bool

	lifeMu  sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	started bool
}

// New initializes a Monitor and locates adb. If adb is not found, Start does not poll.
func New(opts Options) *Monitor {
	if opts.Port <= 0 {
		opts.Port = 8787
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = defaultPollInterval
	}
	if opts.CmdTimeout <= 0 {
		opts.CmdTimeout = defaultCmdTimeout
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}

	path, found := FindADB(opts.ADBPath)
	return &Monitor{
		path:         path,
		found:        found,
		port:         opts.Port,
		pollInterval: opts.PollInterval,
		cmdTimeout:   opts.CmdTimeout,
		autoOpen:     opts.AutoOpen,
		onChange:     opts.OnChange,
		logger:       opts.Logger,
		devices:      []Device{},
		prevState:    make(map[string]string),
		modelCache:   make(map[string]string),
		reversed:     make(map[string]bool),
	}
}

// Start begins periodic adb polling if adb was found.
func (m *Monitor) Start(ctx context.Context) {
	if !m.found {
		return
	}
	m.lifeMu.Lock()
	if m.started {
		m.lifeMu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	m.cancel = cancel
	m.done = done
	m.started = true
	m.lifeMu.Unlock()

	go func() {
		defer close(done)
		m.PollOnce(runCtx)
		ticker := time.NewTicker(m.pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				m.PollOnce(runCtx)
			}
		}
	}()
}

// Stop terminates background polling and waits for completion.
func (m *Monitor) Stop() {
	m.lifeMu.Lock()
	cancel := m.cancel
	done := m.done
	m.started = false
	m.cancel = nil
	m.done = nil
	m.lifeMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// State returns a thread-safe snapshot of adb status and devices.
func (m *Monitor) State() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	devs := slices.Clone(m.devices)
	if devs == nil {
		devs = []Device{}
	}
	return State{
		Found:   m.found,
		Devices: devs,
	}
}

// PollOnce queries adb devices once, handles transitions into "device", and updates State.
func (m *Monitor) PollOnce(ctx context.Context) {
	if !m.found {
		return
	}
	out, err := m.runADB(ctx, "devices")
	if err != nil {
		m.logger.Debug("adb: devices failed", "err", err)
		return
	}
	parsed := parseDevicesOutput(out)

	m.mu.Lock()
	prevDevices := m.devices
	prevStates := m.prevState
	models := make(map[string]string, len(m.modelCache))
	for k, v := range m.modelCache {
		models[k] = v
	}
	revMap := make(map[string]bool, len(m.reversed))
	for k, v := range m.reversed {
		revMap[k] = v
	}
	m.mu.Unlock()

	present := make(map[string]string, len(parsed))
	for _, d := range parsed {
		present[d.Serial] = d.State
	}
	for s := range revMap {
		if present[s] != "device" {
			delete(revMap, s)
		}
	}

	var toOpen []string
	nextDevices := make([]Device, 0, len(parsed))
	for _, d := range parsed {
		if d.State == "device" && prevStates[d.Serial] != "device" {
			tcpSpec := "tcp:" + strconv.Itoa(m.port)
			if _, revErr := m.runADB(ctx, "-s", d.Serial, "reverse", tcpSpec, tcpSpec); revErr != nil {
				m.logger.Warn("adb: reverse failed", "serial", d.Serial, "err", revErr)
			} else {
				revMap[d.Serial] = true
			}

			if models[d.Serial] == "" {
				if modelOut, propErr := m.runADB(ctx, "-s", d.Serial, "shell", "getprop", "ro.product.model"); propErr == nil {
					models[d.Serial] = strings.TrimSpace(modelOut)
				}
			}

			if m.autoOpen != nil && m.autoOpen() {
				toOpen = append(toOpen, d.Serial)
			}
		}

		nextDevices = append(nextDevices, Device{
			Serial:   d.Serial,
			Model:    models[d.Serial],
			State:    d.State,
			Reversed: d.State == "device" && revMap[d.Serial],
		})
	}

	changed := !slices.Equal(prevDevices, nextDevices)

	m.mu.Lock()
	m.devices = nextDevices
	m.prevState = present
	for k, v := range models {
		m.modelCache[k] = v
	}
	m.reversed = revMap
	m.mu.Unlock()

	for _, serial := range toOpen {
		if err := m.openCtx(ctx, serial); err != nil {
			m.logger.Warn("adb: autoOpen failed", "serial", serial, "err", err)
		}
	}

	if changed && m.onChange != nil {
		m.onChange()
	}
}

// Open launches http://localhost:<port>/cam on the given Android device.
func (m *Monitor) Open(serial string) error {
	return m.openCtx(context.Background(), serial)
}

func (m *Monitor) openCtx(ctx context.Context, serial string) error {
	if !m.found {
		return errors.New("adb: executável não encontrado")
	}
	if !IsValidSerial(serial) {
		return fmt.Errorf("adb: serial inválido %q", serial)
	}

	camURL := fmt.Sprintf("http://localhost:%d/cam", m.port)
	out, err := m.runADB(ctx,
		"-s", serial, "shell", "am", "start",
		"-a", "android.intent.action.VIEW",
		"-d", camURL,
		"-p", chromePkg,
		"-e", "com.android.browser.application_id", appIDExtra,
	)
	if err == nil && !strings.Contains(out, "Error") {
		return nil
	}

	out2, err2 := m.runADB(ctx,
		"-s", serial, "shell", "am", "start",
		"-a", "android.intent.action.VIEW",
		"-d", camURL,
		"-e", "com.android.browser.application_id", appIDExtra,
	)
	if err2 != nil {
		return fmt.Errorf("adb: am start fallback: %w (%s)", err2, strings.TrimSpace(out2))
	}
	if strings.Contains(out2, "Error") {
		return fmt.Errorf("adb: am start fallback: %s", strings.TrimSpace(out2))
	}
	return nil
}

func (m *Monitor) runADB(ctx context.Context, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, m.cmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, m.path, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func parseDevicesOutput(out string) []Device {
	var res []Device
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "List of devices attached") || strings.HasPrefix(line, "*") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		serial := fields[0]
		state := fields[1]
		if !IsValidSerial(serial) {
			continue
		}
		res = append(res, Device{
			Serial: serial,
			State:  state,
		})
	}
	return res
}
