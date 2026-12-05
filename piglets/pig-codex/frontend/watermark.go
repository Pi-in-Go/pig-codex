package frontend

import (
	"fmt"
	"math"
	"strings"
)

// brailleBit maps (subX in 0..1, subY in 0..3) to the Unicode braille dot bitmask.
var brailleBit = [4][2]rune{
	{0x01, 0x08},
	{0x02, 0x10},
	{0x04, 0x20},
	{0x40, 0x80},
}

// rgbColor represents an 8-bit sRGB color.
type rgbColor struct {
	r, g, b uint8
}

func (c rgbColor) fgSGR() string {
	return fmt.Sprintf("\x1b[38;2;%d;%d;%dm", c.r, c.g, c.b)
}

func (c rgbColor) bgSGR() string {
	return fmt.Sprintf("\x1b[48;2;%d;%d;%dm", c.r, c.g, c.b)
}

func blendRGB(base, overlay rgbColor, alpha float64) rgbColor {
	if alpha <= 0 {
		return base
	}
	if alpha >= 1 {
		return overlay
	}
	inv := 1.0 - alpha
	return rgbColor{
		r: clampByte(math.Round(float64(base.r)*inv + float64(overlay.r)*alpha)),
		g: clampByte(math.Round(float64(base.g)*inv + float64(overlay.g)*alpha)),
		b: clampByte(math.Round(float64(base.b)*inv + float64(overlay.b)*alpha)),
	}
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v)
}

func parseHexRGB(hex string) (rgbColor, bool) {
	h := strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(h) != 6 {
		return rgbColor{}, false
	}
	for i := range 6 {
		c := h[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return rgbColor{}, false
		}
	}
	return rgbColor{
		r: uint8(parseHexByte(h[0], h[1])),
		g: uint8(parseHexByte(h[2], h[3])),
		b: uint8(parseHexByte(h[4], h[5])),
	}, true
}

func parseHexByte(hi, lo byte) int {
	return hexNibble(hi)*16 + hexNibble(lo)
}

func hexNibble(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	default:
		return 0
	}
}

// studioPalette matches Codex's empty_state_animation/lighting.rs studio tones.
var (
	studioShadow    = rgbColor{52, 71, 105}
	studioFill      = rgbColor{76, 118, 159}
	studioKey       = rgbColor{210, 221, 235}
	studioRim       = rgbColor{91, 196, 216}
	studioHighlight = rgbColor{255, 244, 218}

	// Normalized top-left studio key light direction (-0.45, -0.55, 0.70).
	keyLightX, keyLightY, keyLightZ = normalizeVec3(-0.45, -0.55, 0.70)
	// Soft bottom-right fill light.
	fillLightX, fillLightY, fillLightZ = normalizeVec3(0.50, 0.45, 0.74)
	// Half-vector for subtle specular highlight toward viewer (0, 0, 1).
	specHalfX, specHalfY, specHalfZ = normalizeVec3(-0.45, -0.55, 1.70)
)

func normalizeVec3(x, y, z float64) (float64, float64, float64) {
	l := math.Sqrt(x*x + y*y + z*z)
	if l < 1e-9 {
		return 0, 0, 1
	}
	return x / l, y / l, z / l
}

// pigSample holds analytical SDF hit + 3D surface normal for a subpixel dot.
type pigSample struct {
	hit        bool
	nx, ny, nz float64
	isSnout    bool
}

// sdEllipseApprox computes a smooth signed distance approximation to an ellipse
// centered at (0,0) with semi-axes (rx, ry). Negative inside, positive outside.
func sdEllipseApprox(x, y, rx, ry float64) float64 {
	nx := x / rx
	ny := y / ry
	k0 := math.Sqrt(nx*nx + ny*ny)
	if k0 < 1e-9 {
		return -min(rx, ry)
	}
	gx := x / (rx * rx)
	gy := y / (ry * ry)
	k1 := math.Sqrt(gx*gx + gy*gy)
	if k1 < 1e-9 {
		return -min(rx, ry)
	}
	return k0 * (k0 - 1.0) / k1
}

// sdRoundedEar evaluates a sculpted rounded triangular/floppy pig ear SDF
// in local coordinates centered on the ear.
func sdRoundedEar(x, y float64) float64 {
	// Taper top narrower than base for an authentic perky/rounded pig ear silhouette.
	t := clamp01((y + 0.34) / 0.68)
	rx := 0.14 + 0.12*t
	ry := 0.31
	return sdEllipseApprox(x, y, rx, ry)
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// samplePigEmblem evaluates the studio-grade 3D SDF PiG head emblem at
// normalized coordinates u, v in [0, 1] with aspect-balanced domain [-1, 1]^2.
// Clean negative-space cutouts (eyes, 2-subpixel snout groove, nostrils, inner-ear hollows)
// return hit=false (0 dots) so the silhouette reads crisp at braille subpixel resolution.
func samplePigEmblem(u, v, dotStep float64) pigSample {
	// Map [0,1]^2 to centered coordinates.
	x := (u - 0.50) * 2.0
	y := (v - 0.53) * 2.0

	// 1. Raised 3D oval snout in lower-center (evaluated first for priority + groove cutout).
	snoutCx, snoutCy := 0.0, 0.19
	snoutRx, snoutRy := 0.35, 0.24
	sx := x - snoutCx
	sy := y - snoutCy
	dSnout := sdEllipseApprox(sx, sy, snoutRx, snoutRy)

	// 2-subpixel negative-space groove separating raised snout from cheeks/face.
	grooveW := max(0.055, dotStep*2.1)
	if dSnout > 0 && dSnout < grooveW {
		return pigSample{hit: false}
	}

	if dSnout <= 0 {
		// Two crisp vertical-oval negative-space nostrils (0 dots).
		for _, sign := range []float64{-1.0, 1.0} {
			nx := sx - sign*0.125
			ny := sy - 0.005
			if sdEllipseApprox(nx, ny, 0.056, 0.102) <= 0 {
				return pigSample{hit: false}
			}
		}
		// Domed 3D normal on the raised snout.
		qnX := sx / snoutRx
		qnY := sy / snoutRy
		r2 := min(0.94, qnX*qnX+qnY*qnY)
		nz := math.Sqrt(max(0.06, 1.0-r2))
		nx, ny, nz := normalizeVec3(qnX*0.85, qnY*0.85, nz)
		return pigSample{hit: true, nx: nx, ny: ny, nz: nz, isSnout: true}
	}

	// 2. Sculpted rounded pig ears on top-left & top-right with negative-space inner-ear hollows.
	earHit := false
	var earNx, earNy, earNz float64
	for _, sign := range []float64{-1.0, 1.0} {
		// Mirror x to symmetric ear frame.
		ex := x - sign*0.50
		ey := y + 0.52
		// Tilt ears outward by ~30 degrees.
		const cosA = 0.8660254
		sinA := 0.50 * sign
		rx := ex*cosA - ey*sinA
		ry := ex*sinA + ey*cosA

		dEar := sdRoundedEar(rx, ry)
		if dEar <= 0 {
			// Inner-ear negative-space hollow cutout (clean 0-dot cavity).
			dInner := sdRoundedEar((rx-sign*0.015)*1.58, (ry-0.02)*1.62)
			if dInner <= 0 {
				return pigSample{hit: false}
			}
			// Smooth curved ear dome normal.
			qnX := clampRange(rx/0.24, -0.95, 0.95)
			qnY := clampRange(ry/0.31, -0.95, 0.95)
			r2 := min(0.92, qnX*qnX+qnY*qnY)
			nz := math.Sqrt(max(0.08, 1.0-r2))
			// Rotate normal back into world space.
			wnx := qnX*cosA + qnY*sinA
			wny := -qnX*sinA + qnY*cosA
			earNx, earNy, earNz = normalizeVec3(wnx*0.75, wny*0.75, nz)
			earHit = true
			break
		}
	}

	// 3. Chubby rounded pig head silhouette (wider lower cheeks via subtle y-modulated rx).
	cheekFactor := 1.0 + 0.08*clampRange(y+0.15, -0.6, 0.7)
	headRx := 0.71 * cheekFactor
	headRy := 0.65
	dHead := sdEllipseApprox(x, y, headRx, headRy)

	if dHead <= 0 {
		// Crisp negative-space eyes (two vertical ovals above the snout, 0 dots).
		for _, sign := range []float64{-1.0, 1.0} {
			ex := x - sign*0.265
			ey := y + 0.165
			if sdEllipseApprox(ex, ey, 0.068, 0.095) <= 0 {
				return pigSample{hit: false}
			}
		}
		// Smooth 3D dome normal for the head.
		qnX := clampRange(x/headRx, -0.96, 0.96)
		qnY := clampRange(y/headRy, -0.96, 0.96)
		r2 := min(0.94, qnX*qnX+qnY*qnY)
		nz := math.Sqrt(max(0.06, 1.0-r2))
		nx, ny, nz := normalizeVec3(qnX*0.78, qnY*0.78, nz)
		return pigSample{hit: true, nx: nx, ny: ny, nz: nz}
	}

	if earHit {
		return pigSample{hit: true, nx: earNx, ny: earNy, nz: earNz}
	}
	return pigSample{hit: false}
}

func clampRange(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// shadeStudioSurface computes Codex-style directional studio lighting for a surface normal
// and blends it into the terminal background color (dark or light theme).
func shadeStudioSurface(nx, ny, nz float64, isSnout bool, termBg rgbColor, isDark bool) rgbColor {
	ndotl := max(0.0, nx*keyLightX+ny*keyLightY+nz*keyLightZ)
	fill := max(0.0, nx*fillLightX+ny*fillLightY+nz*fillLightZ)
	rim := math.Pow(clamp01(1.0-nz), 2.0)
	spec := math.Pow(max(0.0, nx*specHalfX+ny*specHalfY+nz*specHalfZ), 14.0)

	// Layer studio tones: shadow -> fill -> key -> rim -> specular highlight.
	c := blendRGB(studioShadow, studioFill, clamp01(0.30+0.65*fill))
	keyMix := clamp01(ndotl*0.92 + boolBonus(isSnout, 0.12))
	c = blendRGB(c, studioKey, keyMix)
	c = blendRGB(c, studioRim, clamp01(rim*0.58))
	c = blendRGB(c, studioHighlight, clamp01(spec*0.48))

	if isDark {
		// Subtle 0.22 opacity blend over dark terminal bg (matches Codex rosette visibility).
		return blendRGB(termBg, c, 0.22)
	}
	// On light terminals, invert luminance subtly into cool slate-blue at ~18% blend toward bg.
	lightTone := rgbColor{
		r: clampByte(255 - float64(c.r)*0.72),
		g: clampByte(255 - float64(c.g)*0.68),
		b: clampByte(255 - float64(c.b)*0.56),
	}
	return blendRGB(termBg, lightTone, 0.20)
}

func boolBonus(cond bool, v float64) float64 {
	if cond {
		return v
	}
	return 0
}

// renderWatermarkLines renders the studio-grade 3D-shaded analytical SDF PiG head emblem
// at full braille subpixel resolution (stageW*2 x stageH*4) with per-cell directional RGB lighting.
func (s *codexSession) renderWatermarkLines(stageW, stageH int) []string {
	if stageW < 8 || stageH < 4 {
		return nil
	}
	dotW := stageW * 2
	dotH := stageH * 4
	dotStep := 2.0 / float64(min(dotW, dotH))

	pal := s.paletteLocked()
	termBg := pal.termBg
	isDark := pal.isDark

	lines := make([]string, stageH)
	for cellY := range stageH {
		var row strings.Builder
		row.Grow(stageW * 20)
		hasInk := false
		var lastColor rgbColor
		hasColor := false

		for cellX := range stageW {
			var mask rune
			var sumNx, sumNy, sumNz float64
			litCount := 0
			snoutCount := 0

			for sy := range 4 {
				py := cellY*4 + sy
				v := (float64(py) + 0.5) / float64(dotH)
				for sx := range 2 {
					px := cellX*2 + sx
					u := (float64(px) + 0.5) / float64(dotW)
					samp := samplePigEmblem(u, v, dotStep)
					if samp.hit {
						mask |= brailleBit[sy][sx]
						sumNx += samp.nx
						sumNy += samp.ny
						sumNz += samp.nz
						litCount++
						if samp.isSnout {
							snoutCount++
						}
					}
				}
			}

			if mask != 0 {
				hasInk = true
				if !s.noColor {
					nx, ny, nz := normalizeVec3(sumNx, sumNy, sumNz)
					cellRGB := shadeStudioSurface(nx, ny, nz, snoutCount*2 >= litCount, termBg, isDark)
					if !hasColor || cellRGB != lastColor {
						row.WriteString(cellRGB.fgSGR())
						lastColor = cellRGB
						hasColor = true
					}
				}
				row.WriteRune(0x2800 + mask)
			} else {
				row.WriteByte(' ')
			}
		}

		if hasInk {
			if hasColor && !s.noColor {
				row.WriteString(ansiReset)
			}
			lines[cellY] = row.String()
		} else {
			lines[cellY] = ""
		}
	}
	return lines
}

// watermarkStageRect returns the stage dimensions and placement inside mainBudget rows,
// returning ok=false if the viewport is too small.
func watermarkStageRect(cols, rows, headerRows, mainBudget int) (stageW, stageH, topRow, leftCol int, ok bool) {
	stageW = min(cols-4, 34)
	if stageW < 12 {
		return 0, 0, 0, 0, false
	}
	stageH = stageW * 16 / 34
	if stageH < 10 {
		stageH = 10
	}
	if stageH > 16 {
		stageH = 16
	}
	availableRows := mainBudget - headerRows
	if availableRows < stageH+2 {
		return 0, 0, 0, 0, false
	}
	// Center against full screen, clamped inside [headerRows+1, mainBudget-stageH-1].
	topRow = (rows - stageH) / 2
	minTop := headerRows + 1
	maxTop := mainBudget - stageH - 1
	if topRow < minTop {
		topRow = minTop
	}
	if topRow > maxTop {
		topRow = maxTop
	}
	leftCol = (cols - stageW) / 2
	if leftCol < 0 {
		leftCol = 0
	}
	return stageW, stageH, topRow, leftCol, true
}
