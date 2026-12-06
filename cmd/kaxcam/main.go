package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Kaxcav/kaxcam/internal/adb"
	"github.com/Kaxcav/kaxcam/internal/config"
	"github.com/Kaxcav/kaxcam/internal/hub"
	"github.com/Kaxcav/kaxcam/internal/output"
	"github.com/Kaxcav/kaxcam/internal/pipeline"
	"github.com/Kaxcav/kaxcam/internal/server"
	"github.com/Kaxcav/kaxcam/internal/tlscert"
	"github.com/Kaxcav/kaxcam/internal/v4l2"
	"github.com/Kaxcav/kaxcam/web"
)

const (
	defaultCloudRelayBase = "https://kaxcam-production.up.railway.app"
)

var version = "0.2.0"

func main() {
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	code := run(os.Args[1:], sigCh, os.Stdout, os.Stderr)
	signal.Stop(sigCh)
	os.Exit(code)
}

func run(args []string, sigCh <-chan os.Signal, stdout, stderr io.Writer) int {
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	fsFlags := flag.NewFlagSet("kaxcam", flag.ContinueOnError)
	fsFlags.SetOutput(stderr)

	defaultPort := 8787
	if envPort, err := strconv.Atoi(strings.TrimSpace(os.Getenv("PORT"))); err == nil && envPort > 0 && envPort <= 65535 {
		defaultPort = envPort
	}
	defaultHost := strings.TrimSpace(os.Getenv("KAXCAM_HTTP_HOST"))
	if defaultHost == "" {
		defaultHost = "127.0.0.1"
	}
	defaultPull := strings.TrimSpace(os.Getenv("KAXCAM_PULL_URL"))
	defaultCloudURL := strings.TrimSpace(os.Getenv("KAXCAM_CLOUD_URL"))
	if defaultCloudURL == "" {
		defaultCloudURL = defaultCloudRelayBase
	}
	defaultNoCloud := os.Getenv("KAXCAM_NO_CLOUD") == "1"
	defaultNoOpen := os.Getenv("KAXCAM_NO_OPEN") == "1"

	var (
		deviceFlag     = fsFlags.String("device", "auto", "dispositivo de saída: auto, /dev/videoN, file:PATH ou none")
		sizeFlag       = fsFlags.String("size", "", "resolução de saída WxH (ex: 1920x1080)")
		fpsFlag        = fsFlags.Int("fps", 0, "fps de saída (30 ou 60)")
		httpHostFlag   = fsFlags.String("http-host", defaultHost, "endereço de escuta HTTP (padrão 127.0.0.1; 0.0.0.0 em container)")
		portFlag       = fsFlags.Int("port", defaultPort, "porta HTTP local (127.0.0.1)")
		tlsPortFlag    = fsFlags.Int("tls-port", 8788, "porta HTTPS na LAN (0.0.0.0)")
		noLanFlag      = fsFlags.Bool("no-lan", false, "desabilita listener HTTPS na LAN")
		pullFlag       = fsFlags.String("pull", defaultPull, "URL de um relay remoto (ex: https://app.up.railway.app#k=TOKEN) para puxar o stream")
		cloudURLFlag   = fsFlags.String("cloud-url", defaultCloudURL, "URL base para sala isolada automática na nuvem")
		cloudRelayFlag = fsFlags.String("cloud-relay", "", "alias para --cloud-url")
		noCloudFlag    = fsFlags.Bool("no-cloud", defaultNoCloud, "desabilita sala automática na nuvem")
		noOpenFlag     = fsFlags.Bool("no-open", defaultNoOpen, "não abre o navegador automaticamente no Windows")
		hwaccelFlag    = fsFlags.String("hwaccel", "none", "aceleração de decode: none, vaapi ou cuda")
		ffmpegFlag     = fsFlags.String("ffmpeg", "", "caminho do binário ffmpeg")
		adbFlag        = fsFlags.String("adb", "", "caminho do binário adb")
		verFlag        = fsFlags.Bool("version", false, "imprime a versão e sai")
	)

	if err := fsFlags.Parse(args); err != nil {
		return 1
	}

	if *verFlag {
		_, _ = fmt.Fprintln(stdout, version)
		return 0
	}

	switch *hwaccelFlag {
	case "none", "vaapi", "cuda":
	default:
		logger.Error("hwaccel inválido (use none, vaapi ou cuda)", "hwaccel", *hwaccelFlag)
		return 1
	}

	if *portFlag <= 0 || *portFlag > 65535 {
		logger.Error("porta HTTP inválida", "port", *portFlag)
		return 1
	}
	if !*noLanFlag && (*tlsPortFlag <= 0 || *tlsPortFlag > 65535) {
		logger.Error("porta HTTPS inválida", "tlsPort", *tlsPortFlag)
		return 1
	}

	ffmpegCmd := resolveBundledBinary(*ffmpegFlag, "ffmpeg")
	ffmpegPath, err := exec.LookPath(ffmpegCmd)
	if err != nil {
		logger.Error("ffmpeg não encontrado no PATH; instale o ffmpeg (ex: sudo ./scripts/setup.sh)", "ffmpeg", ffmpegCmd, "err", err)
		return 2
	}

	cfg, err := config.Load("")
	if err != nil {
		logger.Error("falha ao carregar configuração", "err", err)
		return 1
	}

	// CLI overrides apply only to the current run and are not persisted.
	runtimeSettings := cfg.Settings.Clone()
	if *sizeFlag != "" {
		w, h, err := parseSize(*sizeFlag)
		if err != nil {
			logger.Error("tamanho inválido em --size", "size", *sizeFlag, "err", err)
			return 1
		}
		runtimeSettings.OutWidth = w
		runtimeSettings.OutHeight = h
	}
	if *fpsFlag != 0 {
		runtimeSettings.OutFPS = *fpsFlag
	}
	if err := runtimeSettings.Validate(); err != nil {
		logger.Error("configuração de saída inválida", "err", err)
		return 1
	}
	cfg.Settings = runtimeSettings

	ensurePlatformCameraRegistered(*deviceFlag, logger)

	sink, sinkInfo, initErr, err := openConfiguredSink(*deviceFlag, runtimeSettings.OutWidth, runtimeSettings.OutHeight, runtimeSettings.OutFPS, logger)
	if err != nil {
		logger.Error("falha ao abrir dispositivo de saída", "device", *deviceFlag, "err", err)
		return 1
	}

	var h *hub.Hub
	var pullBridge *hub.PullBridge
	out := output.New(output.Options{
		Device:       sinkInfo.Device,
		Label:        sinkInfo.Label,
		W:            runtimeSettings.OutWidth,
		H:            runtimeSettings.OutHeight,
		FPS:          runtimeSettings.OutFPS,
		Sink:         sink,
		InitialError: initErr,
		OnStateChange: func() {
			if h != nil {
				h.NotifyChange()
			}
		},
		Logger: logger,
	})

	pipe := pipeline.New(pipeline.Options{
		FFmpegPath: ffmpegPath,
		HWAccel:    *hwaccelFlag,
		Canvas:     pipeline.Canvas{W: runtimeSettings.OutWidth, H: runtimeSettings.OutHeight},
		Transform: pipeline.Transform{
			Fit:    runtimeSettings.Fit,
			Rotate: runtimeSettings.Rotate,
			Mirror: runtimeSettings.Mirror,
			Range:  runtimeSettings.Range,
		},
		OnFrame: out.Push,
		RequestKey: func() {
			if h != nil {
				h.RequestKey()
			}
			if pullBridge != nil {
				pullBridge.RequestKey()
			}
		},
		ClockOffset: func() (float64, bool) {
			if h != nil {
				return h.ClockOffset()
			}
			return 0, false
		},
		Logger: logger,
	})

	cloudBase := strings.TrimSpace(*cloudURLFlag)
	if strings.TrimSpace(*cloudRelayFlag) != "" {
		cloudBase = strings.TrimSpace(*cloudRelayFlag)
	}
	effectivePull := strings.TrimSpace(*pullFlag)
	if effectivePull == "" && !*noCloudFlag && !*noLanFlag && *deviceFlag != "none" && cloudBase != "" {
		effectivePull = hub.BuildCloudRoomRelayURL(cloudBase, cfg.Token)
	}
	if effectivePull != "" {
		pb, err := hub.NewPullBridge(effectivePull, cfg.Token, pipe, logger)
		if err != nil {
			logger.Error("URL inválida em --pull", "err", err)
			_ = pipe.Close()
			_ = out.Close()
			return 1
		}
		pullBridge = pb
	}

	usbURL := fmt.Sprintf("http://localhost:%d/cam", *portFlag)
	var lanURLs []string
	var tlsAddr string
	var tlsCertPtr *tls.Certificate

	if pubCamURL := resolvePublicCamURL(cfg.Token); pubCamURL != "" {
		lanURLs = append(lanURLs, pubCamURL)
	} else if pullBridge != nil && pullBridge.CamURL() != "" {
		lanURLs = append(lanURLs, pullBridge.CamURL())
	}

	if !*noLanFlag {
		cert, err := tlscert.LoadOrCreate(cfg.Dir)
		if err != nil {
			logger.Error("falha ao carregar/gerar certificado TLS", "err", err)
			_ = pipe.Close()
			_ = out.Close()
			return 1
		}
		tlsCertPtr = &cert
		tlsAddr = fmt.Sprintf("0.0.0.0:%d", *tlsPortFlag)
		lanURLs = append(lanURLs, buildLANURLs(*tlsPortFlag, cfg.Token)...)
	}

	h = hub.New(hub.Options{
		Config:   cfg,
		Pipeline: pipe,
		Output:   out,
		Version:  version,
		URLs: hub.URLs{
			USB: usbURL,
			LAN: lanURLs,
		},
		Logger: logger,
	})

	adbMon := adb.New(adb.Options{
		ADBPath: resolveBundledBinary(*adbFlag, "adb"),
		Port:    *portFlag,
		AutoOpen: func() bool {
			return h.StateSnapshot().Settings.AutoOpen
		},
		OnChange: h.NotifyChange,
		Logger:   logger,
	})
	h.SetADB(adbAdapter{m: adbMon})
	if pullBridge != nil {
		h.SetPullBridge(pullBridge)
	}
	adbMon.Start(context.Background())

	distFS, err := fs.Sub(web.Dist, "dist")
	if err != nil {
		logger.Error("falha ao abrir assets embutidos", "err", err)
		_ = h.Close()
		_ = pipe.Close()
		_ = out.Close()
		return 1
	}

	srv := server.New(server.Options{
		Hub:      h,
		Preview:  out,
		Token:    cfg.Token,
		Dist:     distFS,
		HTTPAddr: net.JoinHostPort(*httpHostFlag, strconv.Itoa(*portFlag)),
		TLSAddr:  tlsAddr,
		TLSCert:  tlsCertPtr,
		Logger:   logger,
	})

	if err := srv.Start(); err != nil {
		logger.Error("falha ao iniciar servidor", "err", err)
		adbMon.Stop()
		_ = h.Close()
		_ = pipe.Close()
		_ = out.Close()
		return 1
	}

	pullCtx, cancelPull := context.WithCancel(context.Background())
	var pullDone chan struct{}
	if pullBridge != nil {
		pullDone = make(chan struct{})
		go func() {
			defer close(pullDone)
			pullBridge.Run(pullCtx)
		}()
	}

	logger.Info("kaxcam iniciado",
		"version", version,
		"http", "http://"+srv.HTTPAddr(),
		"usb", usbURL,
		"lan", lanURLs,
		"device", sinkInfo.Device,
	)

	openBrowserOnStartup(fmt.Sprintf("http://localhost:%d", *portFlag), *noOpenFlag || *noLanFlag, logger)

	<-sigCh
	logger.Info("encerrando kaxcam")

	cancelPull()
	if pullDone != nil {
		<-pullDone
	}
	adbMon.Stop()
	shutCtx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
	_ = pipe.Close()
	_ = out.Close()
	return 0
}

func openConfiguredSink(spec string, w, h, fps int, logger *slog.Logger) (v4l2.Sink, v4l2.Info, string, error) {
	sink, info, err := v4l2.OpenSink(spec, w, h, fps, v4l2.DefaultLabel)
	if err == nil {
		return sink, info, "", nil
	}
	if spec == "auto" {
		msg := fmt.Sprintf("%v (rode: sudo ./scripts/setup.sh)", err)
		if errors.Is(err, v4l2.ErrNoDevice) {
			msg = "nenhum dispositivo v4l2loopback encontrado; rode: sudo ./scripts/setup.sh"
		}
		logger.Warn("sem dispositivo v4l2; iniciando em modo sem saída (preview ativo)", "err", msg)
		return v4l2.NullSink{}, v4l2.Info{Device: "none"}, msg, nil
	}
	return nil, v4l2.Info{}, "", err
}

func parseSize(s string) (int, int, error) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(s)), "x")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("esperado LARGURAxALTURA, recebido %q", s)
	}
	w, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, err
	}
	h, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, err
	}
	return w, h, nil
}

func resolvePublicCamURL(token string) string {
	base := strings.TrimSpace(os.Getenv("KAXCAM_PUBLIC_URL"))
	if base == "" {
		if dom := strings.TrimSpace(os.Getenv("RAILWAY_PUBLIC_DOMAIN")); dom != "" {
			base = "https://" + dom
		}
	}
	base = strings.TrimRight(base, "/")
	if base == "" {
		return ""
	}
	if token == "" {
		return base + "/cam"
	}
	return fmt.Sprintf("%s/cam#k=%s", base, token)
}

func buildLANURLs(tlsPort int, token string) []string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return []string{}
	}
	seen := make(map[string]bool)
	urls := make([]string, 0)
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil || ip.IsLoopback() || ip.IsMulticast() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() {
			continue
		}
		v4 := ip.To4()
		if v4 == nil {
			continue
		}
		s := v4.String()
		if seen[s] {
			continue
		}
		seen[s] = true
		urls = append(urls, fmt.Sprintf("https://%s:%d/cam#k=%s", s, tlsPort, token))
	}
	return urls
}

type adbAdapter struct {
	m *adb.Monitor
}

func (a adbAdapter) State() hub.ADBState {
	st := a.m.State()
	devs := make([]hub.ADBDevice, len(st.Devices))
	for i, d := range st.Devices {
		devs[i] = hub.ADBDevice{
			Serial:   d.Serial,
			Model:    d.Model,
			State:    d.State,
			Reversed: d.Reversed,
		}
	}
	return hub.ADBState{
		Found:   st.Found,
		Devices: devs,
	}
}

func (a adbAdapter) Open(serial string) error {
	return a.m.Open(serial)
}
