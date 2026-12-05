package output

// GenerateStandby returns a procedural YUV420p frame (limited range: bg Y=24, U=V=128,
// foreground Y=200) displaying a centered camera glyph and the texts "KAXCAM" and
// "aguardando celular".
func GenerateStandby(w, h int) []byte {
	if w <= 0 || h <= 0 {
		return nil
	}
	ySize := w * h
	uvW := w / 2
	uvH := h / 2
	uvSize := uvW * uvH
	buf := make([]byte, ySize+2*uvSize)

	for i := 0; i < ySize; i++ {
		buf[i] = 24
	}
	for i := ySize; i < len(buf); i++ {
		buf[i] = 128
	}

	yPlane := buf[:ySize]

	// Integer scales proportional to canvas dimensions.
	titleScale := max(2, w/240)
	subScale := max(1, w/480)
	glyphScale := max(1, min(w, h)/360)

	// Centered camera glyph composed of axis-aligned rectangles.
	bodyW := 88 * glyphScale
	bodyH := 56 * glyphScale
	bumpW := 34 * glyphScale
	bumpH := 12 * glyphScale
	gap := 18 * glyphScale
	titleH := 7 * titleScale
	subH := 7 * subScale
	totalH := bumpH + bodyH + gap + titleH + gap/2 + subH

	topY := (h - totalH) / 2
	if topY < 8 {
		topY = 8
	}
	cx := w / 2

	// Camera top viewfinder bump.
	fillRectY(yPlane, w, h, cx-bumpW/2, topY, bumpW, bumpH, 200)
	// Camera body.
	bodyX := cx - bodyW/2
	bodyY := topY + bumpH
	fillRectY(yPlane, w, h, bodyX, bodyY, bodyW, bodyH, 200)

	// Dark lens recess + bright inner lens ring + small status indicator.
	outerR := 18 * glyphScale
	innerR := 12 * glyphScale
	centerDot := 5 * glyphScale
	lensCY := bodyY + bodyH/2
	fillRectY(yPlane, w, h, cx-outerR, lensCY-outerR, outerR*2, outerR*2, 24)
	fillRectY(yPlane, w, h, cx-innerR, lensCY-innerR, innerR*2, innerR*2, 200)
	fillRectY(yPlane, w, h, cx-centerDot, lensCY-centerDot, centerDot*2, centerDot*2, 24)

	dotSize := 5 * glyphScale
	fillRectY(yPlane, w, h, bodyX+bodyW-12*glyphScale, bodyY+7*glyphScale, dotSize, dotSize, 24)

	// Title and subtitle using the embedded 5x7 bitmap font.
	titleY := bodyY + bodyH + gap
	drawTextCenteredY(yPlane, w, h, "KAXCAM", cx, titleY, titleScale, 200)

	subY := titleY + titleH + max(6, gap/2)
	drawTextCenteredY(yPlane, w, h, "aguardando celular", cx, subY, subScale, 200)

	return buf
}

func fillRectY(yPlane []byte, w, h, rx, ry, rw, rh int, val byte) {
	x0 := max(0, rx)
	y0 := max(0, ry)
	x1 := min(w, rx+rw)
	y1 := min(h, ry+rh)
	for y := y0; y < y1; y++ {
		row := y * w
		for x := x0; x < x1; x++ {
			yPlane[row+x] = val
		}
	}
}

func drawTextCenteredY(yPlane []byte, w, h int, text string, cx, topY, scale int, val byte) {
	if len(text) == 0 || scale <= 0 {
		return
	}
	charStep := 6 * scale
	totalW := len(text)*charStep - scale
	startX := cx - totalW/2
	for i := 0; i < len(text); i++ {
		glyph := font5x7[text[i]]
		gx := startX + i*charStep
		for row := 0; row < 7; row++ {
			bits := glyph[row]
			if bits == 0 {
				continue
			}
			for col := 0; col < 5; col++ {
				if bits&(1<<uint(4-col)) != 0 {
					fillRectY(yPlane, w, h, gx+col*scale, topY+row*scale, scale, scale, val)
				}
			}
		}
	}
}

// 5x7 bitmap font (each row uses the lower 5 bits, MSB = left column).
var font5x7 = map[byte][7]byte{
	' ': {0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
	'A': {0x0E, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'C': {0x0E, 0x11, 0x10, 0x10, 0x10, 0x11, 0x0E},
	'K': {0x11, 0x12, 0x14, 0x18, 0x14, 0x12, 0x11},
	'M': {0x11, 0x1B, 0x15, 0x15, 0x11, 0x11, 0x11},
	'X': {0x11, 0x11, 0x0A, 0x04, 0x0A, 0x11, 0x11},
	'a': {0x00, 0x00, 0x0E, 0x01, 0x0F, 0x11, 0x0F},
	'c': {0x00, 0x00, 0x0E, 0x10, 0x10, 0x11, 0x0E},
	'd': {0x01, 0x01, 0x0D, 0x13, 0x11, 0x11, 0x0F},
	'e': {0x00, 0x00, 0x0E, 0x11, 0x1F, 0x10, 0x0E},
	'g': {0x00, 0x00, 0x0F, 0x11, 0x0F, 0x01, 0x0E},
	'l': {0x0C, 0x04, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'n': {0x00, 0x00, 0x16, 0x19, 0x11, 0x11, 0x11},
	'o': {0x00, 0x00, 0x0E, 0x11, 0x11, 0x11, 0x0E},
	'r': {0x00, 0x00, 0x16, 0x19, 0x10, 0x10, 0x10},
	'u': {0x00, 0x00, 0x11, 0x11, 0x11, 0x13, 0x0D},
}
