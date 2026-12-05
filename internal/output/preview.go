package output

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
)

var (
	yLUT [256]byte
	cLUT [256]byte
)

func init() {
	for i := 0; i < 256; i++ {
		y := (i - 16) * 255 / 219
		yLUT[i] = clampByte(y)

		c := (i-128)*255/224 + 128
		cLUT[i] = clampByte(c)
	}
}

func clampByte(v int) byte {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return byte(v)
}

// encodePreviewJPEG subsamples a limited-range YUV420p frame by 2 in both dimensions
// (e.g. 1920x1080 -> 960x540), expands limited->full range via LUT, and encodes JPEG at quality 70.
func encodePreviewJPEG(yuv []byte, w, h int) ([]byte, error) {
	if w < 4 || h < 4 || w%2 != 0 || h%2 != 0 {
		return nil, fmt.Errorf("output: invalid preview dimensions %dx%d", w, h)
	}
	want := w * h * 3 / 2
	if len(yuv) < want {
		return nil, fmt.Errorf("output: short yuv buffer %d < %d", len(yuv), want)
	}

	pw := (w / 2) &^ 1
	ph := (h / 2) &^ 1

	img := image.NewYCbCr(image.Rect(0, 0, pw, ph), image.YCbCrSubsampleRatio420)

	ySrc := yuv[:w*h]
	uOff := w * h
	uvW := w / 2
	uvH := h / 2
	uSrc := yuv[uOff : uOff+uvW*uvH]
	vSrc := yuv[uOff+uvW*uvH : uOff+2*uvW*uvH]

	for py := 0; py < ph; py++ {
		sy := py * 2
		srcRow := sy * w
		dstRow := py * img.YStride
		for px := 0; px < pw; px++ {
			img.Y[dstRow+px] = yLUT[ySrc[srcRow+px*2]]
		}
	}

	cw := pw / 2
	ch := ph / 2
	for cy := 0; cy < ch; cy++ {
		sy := cy * 2
		srcRow := sy * uvW
		dstRow := cy * img.CStride
		for cx := 0; cx < cw; cx++ {
			sx := cx * 2
			img.Cb[dstRow+cx] = cLUT[uSrc[srcRow+sx]]
			img.Cr[dstRow+cx] = cLUT[vSrc[srcRow+sx]]
		}
	}

	var buf bytes.Buffer
	buf.Grow(pw * ph / 8)
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 70}); err != nil {
		return nil, fmt.Errorf("output: jpeg encode: %w", err)
	}
	return buf.Bytes(), nil
}
