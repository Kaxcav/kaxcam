//go:build windows

package main

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const (
	// CLSID_KaxcamVirtualCamera registered by kaxcam-vcam.dll.
	vcamInprocKeyPath = `SOFTWARE\Classes\CLSID\{D4A8C7E1-6B92-4F15-9A3D-8E2F1B5C09A4}\InprocServer32`
	hkeyLocalMachine  = uintptr(0x80000002)
	keyQueryValue     = 0x0001
	seeMaskNoClose    = 0x00000040
	swHide            = 0
	waitTimeoutMs     = 20000
)

var (
	modAdvapi32          = syscall.NewLazyDLL("advapi32.dll")
	procRegOpenKeyExW    = modAdvapi32.NewProc("RegOpenKeyExW")
	procRegQueryValueExW = modAdvapi32.NewProc("RegQueryValueExW")
	procRegCloseKey      = modAdvapi32.NewProc("RegCloseKey")

	modShell32          = syscall.NewLazyDLL("shell32.dll")
	procShellExecuteExW = modShell32.NewProc("ShellExecuteExW")

	modWinKernel32          = syscall.NewLazyDLL("kernel32.dll")
	procWaitForSingleObject = modWinKernel32.NewProc("WaitForSingleObject")
)

type shellExecuteInfoW struct {
	cbSize       uint32
	fMask        uint32
	hwnd         uintptr
	lpVerb       *uint16
	lpFile       *uint16
	lpParameters *uint16
	lpDirectory  *uint16
	nShow        int32
	hInstApp     uintptr
	lpIDList     uintptr
	lpClass      *uint16
	hkeyClass    uintptr
	dwHotKey     uint32
	hIcon        uintptr
	hProcess     syscall.Handle
}

func resolveBundledBinary(explicit, baseName string) string {
	if strings.TrimSpace(explicit) != "" {
		return explicit
	}
	exe, err := os.Executable()
	if err == nil {
		dir := filepath.Dir(exe)
		for _, candName := range []string{baseName + ".exe", baseName} {
			cand := filepath.Join(dir, candName)
			if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
				return cand
			}
		}
	}
	return baseName
}

func isVCamRegisteredAt(dllPath string) bool {
	subKey, err := syscall.UTF16PtrFromString(vcamInprocKeyPath)
	if err != nil {
		return false
	}
	var hKey uintptr
	r0, _, _ := procRegOpenKeyExW.Call(hkeyLocalMachine, uintptr(unsafe.Pointer(subKey)), 0, keyQueryValue, uintptr(unsafe.Pointer(&hKey)))
	if r0 != 0 || hKey == 0 {
		return false
	}
	defer procRegCloseKey.Call(hKey)

	var buf [520]uint16
	bufBytes := uint32(len(buf) * 2)
	r1, _, _ := procRegQueryValueExW.Call(
		hKey,
		0,
		0,
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufBytes)),
	)
	if r1 != 0 {
		return false
	}
	registeredPath := syscall.UTF16ToString(buf[:])
	return strings.EqualFold(filepath.Clean(registeredPath), filepath.Clean(dllPath))
}

func ensurePlatformCameraRegistered(deviceSpec string, logger *slog.Logger) {
	if deviceSpec != "auto" && deviceSpec != "vcam" && deviceSpec != "shm" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	dllPath := filepath.Join(filepath.Dir(exe), "kaxcam-vcam.dll")
	if info, statErr := os.Stat(dllPath); statErr != nil || info.IsDir() {
		return
	}
	if isVCamRegisteredAt(dllPath) {
		return
	}

	logger.Info("registrando câmera virtual DirectShow no Windows (UAC)", "dll", dllPath)
	verb, _ := syscall.UTF16PtrFromString("runas")
	file, _ := syscall.UTF16PtrFromString("regsvr32.exe")
	params, _ := syscall.UTF16PtrFromString(`/s "` + dllPath + `"`)
	dir, _ := syscall.UTF16PtrFromString(filepath.Dir(dllPath))

	sei := shellExecuteInfoW{
		cbSize:       uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		fMask:        seeMaskNoClose,
		lpVerb:       verb,
		lpFile:       file,
		lpParameters: params,
		lpDirectory:  dir,
		nShow:        swHide,
	}
	ok, _, callErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if ok == 0 {
		logger.Warn("não foi possível registrar kaxcam-vcam.dll automaticamente; execute instalar-camera.bat como Administrador", "err", callErr)
		return
	}
	if sei.hProcess != 0 {
		_, _, _ = procWaitForSingleObject.Call(uintptr(sei.hProcess), waitTimeoutMs)
		_ = syscall.CloseHandle(sei.hProcess)
	}
}

func openBrowserOnStartup(url string, disabled bool, logger *slog.Logger) {
	if disabled || strings.TrimSpace(url) == "" {
		return
	}
	cmd := exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", url)
	if err := cmd.Start(); err != nil {
		logger.Debug("não foi possível abrir navegador automaticamente", "err", err)
		return
	}
	go func() {
		_ = cmd.Wait()
	}()
}
