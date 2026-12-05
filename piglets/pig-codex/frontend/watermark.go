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

// canonicalPigMascot is PiG's exact 16x14 pixel-art mascot head (from coding/piglogin/art.go):
//
//	'.' = transparent background
//	'O' = outer dark border (crisp 1px silhouette frame)
//	'P' = body
//	'p' = highlight above eyes
//	'e' = inner ears
//	'W' = eye whites (brightest)
//	'K' = pupils & nostrils (0-dot negative-space cutouts so the face reads unmistakably!)
//	's' = snout
//	'b' = cheek blush
var canonicalPigMascot = [14]string{
	"................",
	"...OOOO..OOOO...",
	"...OeeO..OeeO...",
	"..OeePPPPPPeeO..",
	".OPPPpPPPPpPPPO.",
	".OPPWWPPPPWWPPO.",
	".OPPWKPPPPKWPPO.",
	".OPbbPssssPbbPO.",
	".OPPPsKssKsPPPO.",
	".OPPPPssssPPPPO.",
	".OPPPPPPPPPPPPO.",
	"..OPPPPPPPPPPO..",
	"...OOOOOOOOOO...",
	"................",
}

// pigFeature classifies each pixel of the 16x14 PiG mascot (or custom Frame.Mark)
// into crisp braille dot-rendering roles so the exact PiG face stays unmistakable
// at Codex's subtle watermark opacity.
type pigFeature uint8

const (
	featEmpty     pigFeature = iota // transparent or negative-space cutout (0 dots)
	featOutline                     // dark outer border 'O' (subtle crisp frame)
	featBody                        // main head 'P'
	featEar                         // inner ear 'e'
	featSnout                       // snout 's' (slightly raised & distinct tone)
	featBlush                       // cheek blush 'b'
	featHighlight                   // brow highlight 'p'
	featEyeWhite                    // eye white 'W' (brightest accent)
)

type pigGrid struct {
	width, height int
	cells         []pigFeature
}

func (g *pigGrid) at(x, y int) pigFeature {
	if x < 0 || y < 0 || x >= g.width || y >= g.height {
		return featEmpty
	}
	return g.cells[y*g.width+x]
}

// buildCanonicalPigGrid constructs the 16x14 grid from PiG's canonical sprite.
func buildCanonicalPigGrid() pigGrid {
	g := pigGrid{
		width:  16,
		height: 14,
		cells:  make([]pigFeature, 16*14),
	}
	for y, row := range canonicalPigMascot {
		for x := 0; x < len(row) && x < 16; x++ {
			var f pigFeature
			switch row[x] {
			case 'O':
				f = featOutline
			case 'P':
				f = featBody
			case 'e':
				f = featEar
			case 's':
				f = featSnout
			case 'b':
				f = featBlush
			case 'p':
				f = featHighlight
			case 'W':
				f = featEyeWhite
			case 'K', '.':
				// Pupils and nostrils ('K') are true 0-dot negative-space cutouts!
				f = featEmpty
			}
			g.cells[y*16+x] = f
		}
	}
	return g
}

// buildMarkPigGrid converts a runtime Frame.Mark (which carries the user's active
// /sprite pixel grid) into pigFeature classifications while preserving negative-space
// pupils/nostrils and crisp silhouette contrast.
func (s *codexSession) activePigGridLocked() pigGrid {
	if s.mark == nil || s.mark.Width != 16 || s.mark.Height != 14 || len(s.mark.Pixels) == 0 {
		return buildCanonicalPigGrid()
	}
	// Check whether the active Frame.Mark matches the canonical 16x14 pig head silhouette;
	// if so, classify using canonical features for maximum crispness, while also honoring
	// any custom /sprite dark cutouts (pupils/nostrils/visors) and bright eye whites.
	g := pigGrid{
		width:  s.mark.Width,
		height: s.mark.Height,
		cells:  make([]pigFeature, s.mark.Width*s.mark.Height),
	}
	// First record pixel occupancy and luminance.
	present := make([]bool, g.width*g.height)
	luma := make([]float64, g.width*g.height)
	for _, px := range s.mark.Pixels {
		if px.X < 0 || px.Y < 0 || px.X >= g.width || px.Y >= g.height {
			continue
		}
		idx := px.Y*g.width + px.X
		present[idx] = true
		if c, ok := parseHexRGB(px.Color); ok {
			luma[idx] = (0.2126*float64(c.r) + 0.7152*float64(c.g) + 0.0722*float64(c.b)) / 255.0
		} else {
			luma[idx] = 0.5
		}
	}
	isBoundary := func(x, y int) bool {
		for _, d := range [4][2]int{{-1, 0}, {1, 0}, {0, -1}, {0, 1}} {
			nx, ny := x+d[0], y+d[1]
			if nx < 0 || ny < 0 || nx >= g.width || ny >= g.height || !present[ny*g.width+nx] {
				return true
			}
		}
		return false
	}
	for y := 0; y < g.height; y++ {
		for x := 0; x < g.width; x++ {
			idx := y*g.width + x
			if !present[idx] {
				continue
			}
			lum := luma[idx]
			switch {
			case lum < 0.16 && !isBoundary(x, y):
				// Interior dark pixels (pupils, nostrils, mouth) -> 0-dot negative space!
				g.cells[idx] = featEmpty
			case lum < 0.16:
				// Outer dark pixel border -> subtle outline frame
				g.cells[idx] = featOutline
			case lum > 0.88:
				// Eye whites / bright highlights
				g.cells[idx] = featEyeWhite
			default:
				// Use canonical feature hint when coordinates match canonical snout/blush/ears/highlight.
				switch canonicalPigMascot[y][x] {
				case 's':
					g.cells[idx] = featSnout
				case 'b':
					g.cells[idx] = featBlush
				case 'e':
					g.cells[idx] = featEar
				case 'p':
					g.cells[idx] = featHighlight
				default:
					g.cells[idx] = featBody
				}
			}
		}
	}
	return g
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

func clampRange(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// shadePigFeature computes subtle Codex-grade per-cell studio shading for a canonical
// PiG sprite feature at normalized head coordinates (u, v) in [0, 1]^2.
// Distinct luminance tiers keep the exact PiG pixel-art eyes, snout, blush, ears,
// and outer silhouette immediately recognizable at subtle watermark opacity.
func shadePigFeature(feat pigFeature, u, v float64, termBg rgbColor, isDark bool) rgbColor {
	// Subtle dome normal over the head for soft directional studio lighting (top-left key).
	qnX := clampRange((u-0.5)*1.7, -0.92, 0.92)
	qnY := clampRange((v-0.5)*1.7, -0.92, 0.92)
	r2 := min(0.90, qnX*qnX+qnY*qnY)
	nz := math.Sqrt(max(0.10, 1.0-r2))
	nx, ny, nz := normalizeVec3(qnX*0.65, qnY*0.65, nz)

	ndotl := max(0.0, nx*keyLightX+ny*keyLightY+nz*keyLightZ)
	fill := max(0.0, nx*fillLightX+ny*fillLightY+nz*fillLightZ)
	rim := math.Pow(clamp01(1.0-nz), 2.0)

	// Base studio tone from Codex's lighting palette.
	c := blendRGB(studioShadow, studioFill, clamp01(0.30+0.60*fill))
	c = blendRGB(c, studioKey, clamp01(ndotl*0.80))
	c = blendRGB(c, studioRim, clamp01(rim*0.40))

	// Feature-specific opacity & tint multipliers so PiG's iconic pixel-art features
	// (bright eye whites, darker snout & outer border, soft blush/ears) pop cleanly
	// while keeping the overall mark at Codex's subtle watermark brightness.
	var alpha float64
	switch feat {
	case featEyeWhite:
		c = blendRGB(c, studioHighlight, 0.72)
		alpha = 0.34
	case featHighlight:
		c = blendRGB(c, studioHighlight, 0.35)
		alpha = 0.25
	case featBlush:
		c = blendRGB(c, studioRim, 0.45)
		alpha = 0.24
	case featBody:
		alpha = 0.21
	case featEar:
		alpha = 0.19
	case featSnout:
		// Distinct slightly recessed/darker tone than body so the 4x3 pixel snout block reads clearly.
		c = blendRGB(studioShadow, studioFill, 0.45)
		alpha = 0.15
	case featOutline:
		// Crisp subtle outer silhouette frame.
		c = studioShadow
		alpha = 0.10
	default:
		return termBg
	}

	if isDark {
		return blendRGB(termBg, c, alpha)
	}
	lightTone := rgbColor{
		r: clampByte(255 - float64(c.r)*0.72),
		g: clampByte(255 - float64(c.g)*0.68),
		b: clampByte(255 - float64(c.b)*0.56),
	}
	return blendRGB(termBg, lightTone, alpha*0.92)
}

// renderWatermarkLines renders PiG's canonical 16x14 pixel-art head (or active Frame.Mark)
// at exact integer 4x4 braille subpixels per sprite pixel (stageW=32 cells, stageH=14 rows),
// with 0-dot negative-space pupils & nostrils and subtle Codex studio per-cell RGB shading.
func (s *codexSession) renderWatermarkLines(stageW, stageH int) []string {
	if stageW < 16 || stageH < 7 {
		return nil
	}
	grid := s.activePigGridLocked()
	pal := s.paletteLocked()
	termBg := pal.termBg
	isDark := pal.isDark

	// Choose clean integer subpixel scale so every pixel of the 16x14 sprite maps
	// crisply without blurry resampling or aspect distortion:
	//   - Full size (stageW>=32, stageH>=14): 4x4 braille dots per sprite pixel -> 32x14 cells!
	//   - Compact size (stageW>=16, stageH>=7): 2x2 braille dots per sprite pixel -> 16x7 cells!
	subPerPx := 4
	if stageW < grid.width*2 || stageH < grid.height {
		subPerPx = 2
	}
	usedW := (grid.width * subPerPx) / 2
	usedH := (grid.height * subPerPx) / 4
	if usedW > stageW {
		usedW = stageW
	}
	if usedH > stageH {
		usedH = stageH
	}
	padLeft := (stageW - usedW) / 2
	padTop := (stageH - usedH) / 2

	lines := make([]string, stageH)
	for cellY := 0; cellY < usedH; cellY++ {
		var row strings.Builder
		row.Grow(stageW * 20)
		if padLeft > 0 {
			row.WriteString(strings.Repeat(" ", padLeft))
		}
		hasInk := false
		var lastColor rgbColor
		hasColor := false

		for cellX := 0; cellX < usedW; cellX++ {
			var mask rune
			bestFeat := featEmpty

			for sy := range 4 {
				dotY := cellY*4 + sy
				py := dotY / subPerPx
				ly := dotY % subPerPx
				for sx := range 2 {
					dotX := cellX*2 + sx
					px := dotX / subPerPx
					lx := dotX % subPerPx
					feat := grid.at(px, py)
					if feat == featEmpty {
						continue
					}
					// Subtle 1-subpixel crisp separation around the snout block so the
					// iconic PiG snout boundary reads razor-sharp even in monochrome.
					if subPerPx == 4 && feat == featSnout {
						if ly == 0 && grid.at(px, py-1) != featSnout && grid.at(px, py-1) != featEmpty {
							continue
						}
					}
					// Subtle 1-subpixel separation on the dark outer border 'O' so the
					// pixelated PiG silhouette stays delicate like a watermark, not a heavy slab.
					if subPerPx == 4 && feat == featOutline {
						if (lx+ly)%2 == 1 {
							continue
						}
					}
					mask |= brailleBit[sy][sx]
					if feat > bestFeat {
						bestFeat = feat
					}
				}
			}

			if mask != 0 {
				hasInk = true
				if !s.noColor {
					u := (float64(cellX) + 0.5) / float64(usedW)
					v := (float64(cellY) + 0.5) / float64(usedH)
					cellRGB := shadePigFeature(bestFeat, u, v, termBg, isDark)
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
			lines[padTop+cellY] = row.String()
		}
	}
	return lines
}

// watermarkStageRect returns the stage dimensions and placement inside mainBudget rows,
// returning ok=false if the viewport is too small.
func watermarkStageRect(cols, rows, headerRows, mainBudget int) (stageW, stageH, topRow, leftCol int, ok bool) {
	availableRows := mainBudget - headerRows
	switch {
	case cols >= 38 && availableRows >= 16:
		// Exact 16x14 PiG pixel grid at 4x4 braille subpixels per pixel (32x14 cells).
		stageW, stageH = 32, 14
	case cols >= 22 && availableRows >= 9:
		// Compact exact 16x14 PiG pixel grid at 2x2 braille subpixels per pixel (16x7 cells).
		stageW, stageH = 16, 7
	default:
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
