package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	idx := -1
	for i, a := range os.Args {
		if a == "--" {
			idx = i
			break
		}
	}
	if idx < 0 {
		os.Exit(99)
	}
	os.Args = append([]string{os.Args[0]}, os.Args[idx+1:]...)
	main()
}

func TestCLIMissingFFmpegExit2(t *testing.T) {
	var stdout, stderr bytes.Buffer
	sigCh := make(chan os.Signal)
	code := run([]string{"--ffmpeg", filepath.Join(t.TempDir(), "missing-ffmpeg")}, sigCh, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (stderr: %s)", code, stderr.String())
	}
}

func TestCLIVersionAndInvalidArgs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	sigCh := make(chan os.Signal)
	if code := run([]string{"--version"}, sigCh, &stdout, &stderr); code != 0 || strings.TrimSpace(stdout.String()) == "" {
		t.Fatalf("--version code=%d out=%q", code, stdout.String())
	}
	if code := run([]string{"--hwaccel", "bogus"}, sigCh, &stdout, &stderr); code != 1 {
		t.Fatalf("invalid hwaccel code = %d, want 1", code)
	}
}

func TestCLIStartupEndpointsAndSIGTERM(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed in test environment")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	cfgDir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$", "--",
		"--device", "none",
		"--no-lan",
		"--port", fmt.Sprintf("%d", port),
	)
	cmd.Env = append(os.Environ(),
		"GO_WANT_HELPER_PROCESS=1",
		"KAXCAM_CONFIG_DIR="+cfgDir,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper daemon: %v", err)
	}
	defer func() {
		if cmd.Process != nil && cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
	}()

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	localBase := fmt.Sprintf("http://localhost:%d", port)

	// Wait for /healthz to come up.
	deadline := time.Now().Add(5 * time.Second)
	var healthBody []byte
	for time.Now().Before(deadline) {
		resp, err := http.Get(base + "/healthz")
		if err == nil {
			healthBody, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(healthBody) == 0 {
		t.Fatalf("/healthz did not respond; stderr:\n%s", stderr.String())
	}
	var health map[string]any
	if err := json.Unmarshal(healthBody, &health); err != nil {
		t.Fatalf("/healthz invalid JSON %q: %v", healthBody, err)
	}

	// Host: evil.com on /preview.jpg must return 401.
	reqEvil, _ := http.NewRequest(http.MethodGet, base+"/preview.jpg", nil)
	reqEvil.Host = "evil.com"
	rEvil, err := http.DefaultClient.Do(reqEvil)
	if err != nil {
		t.Fatal(err)
	}
	rEvil.Body.Close()
	if rEvil.StatusCode != http.StatusUnauthorized {
		t.Fatalf("Host: evil.com status = %d, want 401", rEvil.StatusCode)
	}

	// /preview.jpg from localhost must return a 960x540 standby JPEG.
	rJPG, err := http.Get(localBase + "/preview.jpg")
	if err != nil {
		t.Fatal(err)
	}
	jpgBytes, _ := io.ReadAll(rJPG.Body)
	rJPG.Body.Close()
	if rJPG.StatusCode != http.StatusOK {
		t.Fatalf("GET /preview.jpg status = %d", rJPG.StatusCode)
	}
	img, err := jpeg.Decode(bytes.NewReader(jpgBytes))
	if err != nil {
		t.Fatalf("jpeg.Decode: %v", err)
	}
	if img.Bounds().Dx() != 960 || img.Bounds().Dy() != 540 {
		t.Fatalf("standby JPEG dimensions = %v, want 960x540", img.Bounds())
	}

	if runtime.GOOS == "windows" {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		return
	}

	// Send SIGTERM and verify exit 0 in < 2s.
	t0 := time.Now()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal SIGTERM: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("Wait after SIGTERM: %v (stderr:\n%s)", err, stderr.String())
	}
	if elapsed := time.Since(t0); elapsed >= 2*time.Second {
		t.Fatalf("shutdown took %v, want < 2s", elapsed)
	}
}
