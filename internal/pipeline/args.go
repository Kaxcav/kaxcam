package pipeline

import "fmt"

// StreamCfg describes the incoming encoded video stream from the phone.
type StreamCfg struct {
	Codec string // h264 | vp8 | vp9
	W, H  int
	FPS   int
}

// Transform describes server-side video filter adjustments.
type Transform struct {
	Fit    string // cover | contain
	Rotate int    // 0 | 90 | 180 | 270
	Mirror bool
	Range  string // auto | full | limited
}

// Canvas describes the fixed output frame dimensions written to v4l2.
type Canvas struct {
	W, H int
}

// BuildArgs constructs the exact ffmpeg command-line arguments.
// Invariants:
//   - never includes -fflags nobuffer
//   - places -probesize 32 -analyzeduration 0 before -i
//   - places -threads 1 on the output side (after -i)
func BuildArgs(s StreamCfg, t Transform, c Canvas, hwaccel string) []string {
	args := []string{
		"-hide_banner",
		"-loglevel", "warning",
		"-nostdin",
	}

	if hwaccel != "" && hwaccel != "none" {
		args = append(args, "-hwaccel", hwaccel)
	}

	inFmt := "ivf"
	if s.Codec == "h264" {
		inFmt = "h264"
	}

	args = append(args,
		"-flags", "low_delay",
		"-probesize", "32",
		"-analyzeduration", "0",
		"-thread_type", "slice",
		"-f", inFmt,
		"-i", "pipe:0",
		"-vf", buildFilter(t, c),
		"-fps_mode", "passthrough",
		"-threads", "1",
		"-f", "rawvideo",
		"pipe:1",
	)
	return args
}

func buildFilter(t Transform, c Canvas) string {
	var rot string
	switch t.Rotate {
	case 90:
		rot = "transpose=1,"
	case 180:
		rot = "hflip,vflip,"
	case 270:
		rot = "transpose=2,"
	}

	var mir string
	if t.Mirror {
		mir = "hflip,"
	}

	var rng string
	switch t.Range {
	case "full":
		rng = ":in_range=pc"
	case "limited":
		rng = ":in_range=tv"
	}

	if t.Fit == "contain" {
		return fmt.Sprintf(
			"%s%sscale=%d:%d:force_original_aspect_ratio=decrease:flags=lanczos%s:out_range=tv:out_color_matrix=bt709,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:black,format=yuv420p",
			rot, mir, c.W, c.H, rng, c.W, c.H,
		)
	}

	return fmt.Sprintf(
		"%s%scrop='trunc(min(iw,ih*%d/%d)/2)*2':'trunc(min(ih,iw*%d/%d)/2)*2',scale=%d:%d:flags=lanczos%s:out_range=tv:out_color_matrix=bt709,format=yuv420p",
		rot, mir, c.W, c.H, c.H, c.W, c.W, c.H, rng,
	)
}
