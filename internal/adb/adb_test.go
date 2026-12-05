package adb

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func installFakeADB(t *testing.T, scriptBody string) (logFile string, stateDir string) {
	t.Helper()
	dir := t.TempDir()
	logFile = filepath.Join(dir, "adb.log")
	stateDir = filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	adbPath := filepath.Join(dir, "adb")
	script := "#!/bin/sh\n" +
		"echo \"$*\" >> \"" + logFile + "\"\n" +
		scriptBody
	if err := os.WriteFile(adbPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_ADB_STATE", stateDir)
	return logFile, stateDir
}

func readLogLines(t *testing.T, logFile string) []string {
	t.Helper()
	b, err := os.ReadFile(logFile)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	raw := strings.TrimSpace(string(b))
	if raw == "" {
		return nil
	}
	return strings.Split(raw, "\n")
}

func TestParseDevicesStates(t *testing.T) {
	_, stateDir := installFakeADB(t, `
if [ "$1" = "devices" ]; then
  cat "$FAKE_ADB_STATE/devices.txt"
  exit 0
fi
if [ "$3" = "reverse" ]; then
  exit 0
fi
if [ "$3" = "shell" ] && [ "$4" = "getprop" ]; then
  echo "Pixel 8"
  exit 0
fi
`)

	devicesOut := strings.Join([]string{
		"List of devices attached",
		"* daemon not running; starting now at tcp:5037",
		"SER123\tdevice",
		"UNAUTH1\tunauthorized",
		"OFF1\toffline",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(stateDir, "devices.txt"), []byte(devicesOut), 0o644); err != nil {
		t.Fatal(err)
	}

	m := New(Options{Port: 8787})
	m.PollOnce(context.Background())

	st := m.State()
	if !st.Found {
		t.Fatal("expected Found=true")
	}
	if len(st.Devices) != 3 {
		t.Fatalf("devices = %+v, want 3", st.Devices)
	}
	if st.Devices[0].Serial != "SER123" || st.Devices[0].State != "device" || !st.Devices[0].Reversed || st.Devices[0].Model != "Pixel 8" {
		t.Fatalf("device 0 = %+v", st.Devices[0])
	}
	if st.Devices[1].Serial != "UNAUTH1" || st.Devices[1].State != "unauthorized" || st.Devices[1].Reversed {
		t.Fatalf("device 1 = %+v", st.Devices[1])
	}
	if st.Devices[2].Serial != "OFF1" || st.Devices[2].State != "offline" || st.Devices[2].Reversed {
		t.Fatalf("device 2 = %+v", st.Devices[2])
	}
}

func TestReverseCalledOncePerConnectionAndModelCached(t *testing.T) {
	logFile, stateDir := installFakeADB(t, `
if [ "$1" = "devices" ]; then
  cat "$FAKE_ADB_STATE/devices.txt"
  exit 0
fi
if [ "$3" = "reverse" ]; then
  exit 0
fi
if [ "$3" = "shell" ] && [ "$4" = "getprop" ]; then
  echo "Galaxy S24"
  exit 0
fi
if [ "$3" = "shell" ] && [ "$4" = "am" ]; then
  echo "Starting: Intent"
  exit 0
fi
`)

	devFile := filepath.Join(stateDir, "devices.txt")
	if err := os.WriteFile(devFile, []byte("List of devices attached\nDEV01\tdevice\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var autoOpen atomic.Bool
	autoOpen.Store(true)
	m := New(Options{
		Port:     18787,
		AutoOpen: autoOpen.Load,
	})

	// Poll 1: transition into device -> reverse + getprop + am start once.
	m.PollOnce(context.Background())
	// Poll 2: still connected -> NO extra reverse, getprop, or am start.
	m.PollOnce(context.Background())

	lines := readLogLines(t, logFile)
	countSub := func(sub string) int {
		n := 0
		for _, l := range lines {
			if strings.Contains(l, sub) {
				n++
			}
		}
		return n
	}
	if got := countSub("-s DEV01 reverse tcp:18787 tcp:18787"); got != 1 {
		t.Fatalf("reverse count = %d, want 1 (logs: %v)", got, lines)
	}
	if got := countSub("-s DEV01 shell getprop ro.product.model"); got != 1 {
		t.Fatalf("getprop count = %d, want 1", got)
	}
	if got := countSub("-s DEV01 shell am start"); got != 1 {
		t.Fatalf("am start count = %d, want 1", got)
	}

	// Disconnect then reconnect -> reverse and autoOpen run again, model stays cached.
	if err := os.WriteFile(devFile, []byte("List of devices attached\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.PollOnce(context.Background())
	if err := os.WriteFile(devFile, []byte("List of devices attached\nDEV01\tdevice\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.PollOnce(context.Background())

	lines = readLogLines(t, logFile)
	if got := countSub("-s DEV01 reverse tcp:18787 tcp:18787"); got != 2 {
		t.Fatalf("reverse count after reconnect = %d, want 2", got)
	}
	if got := countSub("-s DEV01 shell getprop ro.product.model"); got != 1 {
		t.Fatalf("getprop count after reconnect = %d, want 1 (cached)", got)
	}
}

func TestInvalidSerialRejectedBeforeExec(t *testing.T) {
	logFile, stateDir := installFakeADB(t, `
if [ "$1" = "devices" ]; then
  cat "$FAKE_ADB_STATE/devices.txt"
  exit 0
fi
exit 0
`)

	badDevices := "List of devices attached\n;rm\tdevice\n../evil\tdevice\n"
	if err := os.WriteFile(filepath.Join(stateDir, "devices.txt"), []byte(badDevices), 0o644); err != nil {
		t.Fatal(err)
	}

	m := New(Options{Port: 8787})
	m.PollOnce(context.Background())

	for _, bad := range []string{"", "; rm -rf /", "bad serial", "../evil", "a/b"} {
		if err := m.Open(bad); err == nil {
			t.Fatalf("Open(%q) unexpectedly succeeded", bad)
		}
	}

	lines := readLogLines(t, logFile)
	for _, l := range lines {
		if strings.HasPrefix(l, "-s ") {
			t.Fatalf("invalid serial triggered exec: %q", l)
		}
	}
	if devs := m.State().Devices; len(devs) != 0 {
		t.Fatalf("expected invalid serials filtered out, got %+v", devs)
	}
}

func TestOpenFallbackWithoutChrome(t *testing.T) {
	logFile, _ := installFakeADB(t, `
case "$*" in
  *"-p com.android.chrome"*)
    echo "Error: Activity class {com.android.chrome/...} does not exist."
    exit 0
    ;;
  *)
    echo "Starting: Intent { act=android.intent.action.VIEW }"
    exit 0
    ;;
esac
`)

	m := New(Options{Port: 8787})
	if err := m.Open("ABC123"); err != nil {
		t.Fatalf("Open fallback failed: %v", err)
	}

	lines := readLogLines(t, logFile)
	if len(lines) != 2 {
		t.Fatalf("expected 2 adb calls, got %d: %v", len(lines), lines)
	}
	if !strings.Contains(lines[0], "-p com.android.chrome") {
		t.Fatalf("first call missing -p com.android.chrome: %q", lines[0])
	}
	if strings.Contains(lines[1], "-p com.android.chrome") {
		t.Fatalf("second fallback call should not contain -p com.android.chrome: %q", lines[1])
	}
	if !strings.Contains(lines[1], "http://localhost:8787/cam") {
		t.Fatalf("second call missing URL: %q", lines[1])
	}
}

func TestADBNotFoundNoPolling(t *testing.T) {
	m := New(Options{
		ADBPath:      filepath.Join(t.TempDir(), "nonexistent-adb"),
		PollInterval: 10 * time.Millisecond,
	})
	st := m.State()
	if st.Found || len(st.Devices) != 0 {
		t.Fatalf("expected Found=false and empty devices, got %+v", st)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.Start(ctx)
	time.Sleep(30 * time.Millisecond)
	m.Stop()
}
