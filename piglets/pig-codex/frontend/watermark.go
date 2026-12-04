package frontend

import (
	"math"
	"strings"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
)

// brailleBit maps (subX in 0..1, subY in 0..3) to the Unicode braille dot bitmask.
var brailleBit = [4][2]rune{
	{0x01, 0x08},
	{0x02, 0x10},
	{0x04, 0x20},
	{0x40, 0x80},
}

// bayer4 is a 4x4 ordered dithering threshold matrix normalized in [0, 1).
var bayer4 = [4][4]float64{
	{0.0 / 16.0, 8.0 / 16.0, 2.0 / 16.0, 10.0 / 16.0},
	{12.0 / 16.0, 4.0 / 16.0, 14.0 / 16.0, 6.0 / 16.0},
	{3.0 / 16.0, 11.0 / 16.0, 1.0 / 16.0, 9.0 / 16.0},
	{15.0 / 16.0, 7.0 / 16.0, 13.0 / 16.0, 5.0 / 16.0},
}

// renderWatermarkLines renders a centered braille stipple PiG symbol watermark
// of size stageW x stageH cells. Uses frame.Mark when present and non-empty,
// falling back to a crisp built-in 48x48 PiG head silhouette with subtle halftone shading.
func (s *codexSession) renderWatermarkLines(stageW, stageH int) []string {
	if stageW < 8 || stageH < 4 {
		return nil
	}
	dotW := stageW * 2
	dotH := stageH * 4

	var sample func(u, v float64) float64
	if s.mark != nil && s.mark.Width > 0 && s.mark.Height > 0 && len(s.mark.Pixels) > 0 {
		grid := buildMarkIntensityGrid(s.mark)
		mw, mh := s.mark.Width, s.mark.Height
		// Aspect-preserving ~4x4 dot-per-pixel fit inside (dotW x dotH) so 16x14 marks render crisp without stretching.
		scaleX := float64(dotW) / float64(mw)
		scaleY := float64(dotH) / float64(mh)
		scale := min(scaleX, scaleY)
		if scale > 4.0 {
			scale = 4.0
		}
		drawW := float64(mw) * scale
		drawH := float64(mh) * scale
		offX := (float64(dotW) - drawW) / 2.0
		offY := (float64(dotH) - drawH) / 2.0
		sample = func(u, v float64) float64 {
			px := u*float64(dotW) - offX
			py := v*float64(dotH) - offY
			if px < 0 || px >= drawW || py < 0 || py >= drawH {
				return 0
			}
			fx := (px / drawW) * float64(mw-1)
			fy := (py / drawH) * float64(mh-1)
			x0 := int(math.Floor(fx))
			y0 := int(math.Floor(fy))
			x1 := min(mw-1, x0+1)
			y1 := min(mh-1, y0+1)
			tx := fx - float64(x0)
			ty := fy - float64(y0)
			v00 := grid[y0*mw+x0]
			v10 := grid[y0*mw+x1]
			v01 := grid[y1*mw+x0]
			v11 := grid[y1*mw+x1]
			top := v00*(1-tx) + v10*tx
			bot := v01*(1-tx) + v11*tx
			return top*(1-ty) + bot*ty
		}
	} else {
		sample = sampleBuiltinPigHead
	}

	lines := make([]string, stageH)
	for cellY := range stageH {
		var row strings.Builder
		row.Grow(stageW * 3)
		hasInk := false
		for cellX := range stageW {
			var mask rune
			for sy := range 4 {
				py := cellY*4 + sy
				v := (float64(py) + 0.5) / float64(dotH)
				for sx := range 2 {
					px := cellX*2 + sx
					u := (float64(px) + 0.5) / float64(dotW)
					density := sample(u, v)
					if density > 0.06 {
						thresh := bayer4[py&3][px&3]
						// Map density into crisp stipple: strong edges solid, interior halftoned.
						if density >= 0.88 || density > thresh*0.92+0.05 {
							mask |= brailleBit[sy][sx]
						}
					}
				}
			}
			if mask != 0 {
				hasInk = true
				row.WriteRune(0x2800 + mask)
			} else {
				row.WriteByte(' ')
			}
		}
		if hasInk {
			lines[cellY] = s.style(fgWatermark, row.String())
		} else {
			lines[cellY] = ""
		}
	}
	return lines
}

func buildMarkIntensityGrid(m *fe.Mark) []float64 {
	grid := make([]float64, m.Width*m.Height)
	for _, p := range m.Pixels {
		if p.X < 0 || p.X >= m.Width || p.Y < 0 || p.Y >= m.Height {
			continue
		}
		lum := hexLuminance(p.Color)
		// Substitute near-black outlines (e.g. #18151D) with a soft visible key/shadow tone
		// so the pig head outline reads clearly on dark terminals at ~18% slate blend.
		intensity := 0.42 + 0.54*lum
		if lum < 0.16 {
			intensity = 0.72
		}
		grid[p.Y*m.Width+p.X] = intensity
	}
	return grid
}

func hexLuminance(hex string) float64 {
	h := strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(h) != 6 {
		return 0.7
	}
	r := parseHexByte(h[0], h[1])
	g := parseHexByte(h[2], h[3])
	b := parseHexByte(h[4], h[5])
	return (0.299*float64(r) + 0.587*float64(g) + 0.114*float64(b)) / 255.0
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

// sampleBuiltinPigHead evaluates a clean, symmetric PiG head silhouette in normalized
// coordinates u, v in [0, 1] with rounded head, floppy/perky ears, oval snout, nostrils,
// and eyes, returning a stipple density in [0, 1].
func sampleBuiltinPigHead(u, v float64) float64 {
	// Center at (0.5, 0.54) with slight aspect balance.
	dx := (u - 0.50) * 2.0
	dy := (v - 0.54) * 2.0

	// Main rounded head ellipse.
	headR := (dx*dx)/(0.72*0.72) + (dy*dy)/(0.66*0.66)
	inHead := headR <= 1.0

	// Left and right ears (tilted ovals near upper corners).
	inEar := false
	for _, sign := range []float64{-1, 1} {
		ex := dx - sign*0.54
		ey := dy + 0.54
		// Rotate ear outward by ~28 deg.
		cosA, sinA := 0.88, 0.47*sign
		rx := ex*cosA - ey*sinA
		ry := ex*sinA + ey*cosA
		if (rx*rx)/(0.24*0.24)+(ry*ry)/(0.32*0.32) <= 1.0 {
			inEar = true
		}
	}

	if !inHead && !inEar {
		return 0
	}

	// Base subtle halftone density with gentle radial shading (brighter rim, softer center).
	density := 0.44
	if inHead {
		if headR > 0.80 {
			density = 0.82 // crisp outer rim
		} else {
			density = 0.36 + 0.24*math.Sqrt(headR)
		}
	}
	if inEar && !inHead {
		density = 0.62
	}

	// Snout oval (centered slightly below middle).
	snoutDx := dx
	snoutDy := dy - 0.14
	snoutR := (snoutDx*snoutDx)/(0.34*0.34) + (snoutDy*snoutDy)/(0.23*0.23)
	if snoutR <= 1.0 {
		if snoutR > 0.72 {
			density = 0.90 // crisp snout ring
		} else {
			density = 0.52
		}
		// Two vertical oval nostrils carved out cleanly.
		for _, sign := range []float64{-1, 1} {
			nx := snoutDx - sign*0.12
			ny := snoutDy
			if (nx*nx)/(0.055*0.055)+(ny*ny)/(0.105*0.105) <= 1.0 {
				return 0.0
			}
		}
	}

	// Two eyes above the snout carved out cleanly.
	for _, sign := range []float64{-1, 1} {
		ex := dx - sign*0.27
		ey := dy + 0.18
		if (ex*ex)/(0.07*0.07)+(ey*ey)/(0.08*0.08) <= 1.0 {
			return 0.0
		}
	}

	return density
}

// watermarkStageRect returns the stage dimensions and placement inside mainBudget rows,
// returning ok=false if the viewport is too small.
func watermarkStageRect(cols, rows, headerRows, mainBudget int) (stageW, stageH, topRow, leftCol int, ok bool) {
	stageW = min(cols-4, 40)
	if stageW < 12 {
		return 0, 0, 0, 0, false
	}
	stageH = stageW * 16 / 40
	if stageH < 10 {
		stageH = 10
	}
	if stageH > 18 {
		stageH = 18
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
