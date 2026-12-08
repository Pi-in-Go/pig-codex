package frontend

import (
	"fmt"
	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

var (
	ansiReset     = "\x1b[0m"
	ansiBold      = "\x1b[1m"
	ansiDim       = "\x1b[2m"
	ansiItalic    = "\x1b[3m"
	ansiReverse   = "\x1b[7m"
	ansiStrikeDim = "\x1b[9;2m"

	// Default dark-theme SGR tokens (used as fallback when Frame.Theme is absent).
	fgBorder             = "\x1b[38;5;240m"
	fgMuted              = "\x1b[38;2;150;158;166m"
	fgSubtle             = "\x1b[38;5;250m"
	fgPrimary            = "\x1b[38;5;255m"
	fgAccent             = "\x1b[38;2;99;168;248m"  // Codex #63A8F8 blue
	fgSuccess            = "\x1b[38;5;42m"          // emerald green
	fgWarning            = "\x1b[38;2;196;167;103m" // warm amber
	fgError              = "\x1b[38;5;203m"         // soft coral red
	fgPlan               = "\x1b[38;2;214;138;224m" // magenta for Plan mode
	fgWatermark          = "\x1b[38;2;48;54;60m"    // subtle dim slate (~18% on dark terminal)
	fgDiffAdd            = "\x1b[38;5;42m"
	fgDiffDel            = "\x1b[38;5;203m"
	fgDiffHunk           = "\x1b[38;5;75m"
	bgComposer           = "\x1b[48;2;30;34;38m" // flat 12% white tint band
	bgDrawer             = "\x1b[48;2;26;30;34m" // flat shaded drawer band
	bgUserRow            = "\x1b[48;5;236m"
	bgCodeRow            = "\x1b[48;5;235m"
	bgDiffAddDark        = "\x1b[48;2;33;58;43m"    // #213A2B
	bgDiffDelDark        = "\x1b[48;2;74;34;29m"    // #4A221D
	bgDiffAddLight       = "\x1b[48;2;218;251;225m" // #DAFBE1
	bgDiffDelLight       = "\x1b[48;2;255;235;233m" // #FFEBE9
	defaultSpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

	// Matches CSI SGR sequences (\x1b[...m).
	sgrPattern = regexp.MustCompile(`\x1b\[[0-9;]*m`)
)

type themePalette struct {
	isDark      bool
	termBg      rgbColor
	fgBorder    string
	fgMuted     string
	fgSubtle    string
	fgPrimary   string
	fgAccent    string
	fgSuccess   string
	fgWarning   string
	fgError     string
	fgPlan      string
	fgWatermark string
	fgDiffAdd   string
	fgDiffDel   string
	fgDiffHunk  string
	bgComposer  string
	bgDrawer    string
	bgUserRow   string
	bgCodeRow   string
	bgDiffAdd   string
	bgDiffDel   string
}

func (s *codexSession) paletteLocked() themePalette {
	isDark := true
	hasPageBg := false
	var pageBg rgbColor
	if s.theme != nil {
		isDark = s.theme.Dark
		if raw, ok := s.theme.Colors["pageBg"]; ok {
			if parsed, valid := parseHexRGB(raw); valid {
				pageBg = parsed
				hasPageBg = true
			}
		}
	}

	if isDark {
		termBg := rgbColor{16, 18, 22}
		composerBg := bgComposer
		drawerBg := bgDrawer
		if hasPageBg {
			termBg = pageBg
			composerBg = blendRGB(termBg, rgbColor{255, 255, 255}, 0.12).bgSGR()
			drawerBg = blendRGB(termBg, rgbColor{255, 255, 255}, 0.08).bgSGR()
		}
		wmColor := blendRGB(termBg, rgbColor{210, 221, 235}, 0.18).fgSGR()
		return themePalette{
			isDark:      true,
			termBg:      termBg,
			fgBorder:    fgBorder,
			fgMuted:     fgMuted,
			fgSubtle:    fgSubtle,
			fgPrimary:   fgPrimary,
			fgAccent:    "\x1b[38;2;99;168;248m", // #63A8F8
			fgSuccess:   fgSuccess,
			fgWarning:   fgWarning,
			fgError:     fgError,
			fgPlan:      fgPlan,
			fgWatermark: wmColor,
			fgDiffAdd:   fgDiffAdd,
			fgDiffDel:   fgDiffDel,
			fgDiffHunk:  fgDiffHunk,
			bgComposer:  composerBg,
			bgDrawer:    drawerBg,
			bgUserRow:   bgUserRow,
			bgCodeRow:   bgCodeRow,
			bgDiffAdd:   bgDiffAddDark,
			bgDiffDel:   bgDiffDelDark,
		}
	}

	// Light theme palette: 4% black tint over light bg (#F2F4F7 default), #1C64C8 accent.
	termBg := rgbColor{252, 253, 255}
	composerRGB := rgbColor{242, 244, 247} // #F2F4F7
	drawerRGB := rgbColor{236, 239, 244}
	if hasPageBg {
		termBg = pageBg
		composerRGB = blendRGB(termBg, rgbColor{0, 0, 0}, 0.04)
		drawerRGB = blendRGB(termBg, rgbColor{0, 0, 0}, 0.06)
	}
	wmColor := blendRGB(termBg, rgbColor{40, 56, 78}, 0.18).fgSGR()
	return themePalette{
		isDark:      false,
		termBg:      termBg,
		fgBorder:    "\x1b[38;2;186;194;204m",
		fgMuted:     "\x1b[38;2;100;110;122m",
		fgSubtle:    "\x1b[38;2;64;72;82m",
		fgPrimary:   "\x1b[38;2;24;28;34m",
		fgAccent:    "\x1b[38;2;28;100;200m", // #1C64C8
		fgSuccess:   "\x1b[38;2;26;127;55m",
		fgWarning:   "\x1b[38;2;154;103;0m",
		fgError:     "\x1b[38;2;207;34;46m",
		fgPlan:      "\x1b[38;2;130;56;176m",
		fgWatermark: wmColor,
		fgDiffAdd:   "\x1b[38;2;17;99;41m",
		fgDiffDel:   "\x1b[38;2;164;14;38m",
		fgDiffHunk:  "\x1b[38;2;28;100;200m",
		bgComposer:  composerRGB.bgSGR(),
		bgDrawer:    drawerRGB.bgSGR(),
		bgUserRow:   blendRGB(termBg, rgbColor{0, 0, 0}, 0.05).bgSGR(),
		bgCodeRow:   blendRGB(termBg, rgbColor{0, 0, 0}, 0.04).bgSGR(),
		bgDiffAdd:   bgDiffAddLight,
		bgDiffDel:   bgDiffDelLight,
	}
}
func (s *codexSession) paintLocked() {
	if s.out == nil || s.closed || s.suspended {
		return
	}
	cols := s.cols
	rows := s.rows
	if cols < minRenderCols {
		cols = minRenderCols
	}
	if rows < minRenderRows {
		rows = minRenderRows
	}

	frameLines, cursorRow, cursorCol, showCursor := s.renderFrameLocked(cols, rows)

	var b strings.Builder
	b.Grow(rows * (cols + 24))
	// Begin synchronized update, hide cursor while painting, disable auto-wrap.
	b.WriteString("\x1b[?2026h\x1b[?25l\x1b[?7l")
	for r := range rows {
		line := ""
		if r < len(frameLines) {
			line = frameLines[r]
		}
		if s.noColor {
			line = stripColorSGR(line)
		}
		line = clampLineWidth(line, cols)
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[2K%s", r+1, line)
	}
	if showCursor && cursorRow >= 0 && cursorRow < rows && cursorCol >= 0 && cursorCol < cols {
		fmt.Fprintf(&b, "\x1b[%d;%dH\x1b[?25h", cursorRow+1, cursorCol+1)
	}
	b.WriteString("\x1b[?2026l")

	payload := b.String()
	if payload == s.lastPaint {
		return
	}
	s.lastPaint = payload
	_, _ = io.WriteString(s.out, payload)
}

// stripColorSGR removes all ANSI color SGR parameters (30-37, 38, 39, 40-47, 48, 49, 90-97, 100-107)
// while preserving non-color text attributes (bold/dim/italic/underline/reverse/reset).
func stripColorSGR(input string) string {
	if !strings.Contains(input, "\x1b[") {
		return input
	}
	return sgrPattern.ReplaceAllStringFunc(input, func(seq string) string {
		paramsStr := seq[2 : len(seq)-1]
		if paramsStr == "" || paramsStr == "0" {
			return seq
		}
		parts := strings.Split(paramsStr, ";")
		kept := make([]string, 0, len(parts))
		for i := 0; i < len(parts); i++ {
			p := parts[i]
			code, err := strconv.Atoi(p)
			if err != nil {
				continue
			}
			// Extended foreground/background colors: 38;5;N, 48;5;N, 38;2;R;G;B, 48;2;R;G;B, 58;...
			if code == 38 || code == 48 || code == 58 {
				if i+1 < len(parts) {
					switch parts[i+1] {
					case "5":
						i += 2
					case "2":
						i += 4
					}
				}
				continue
			}
			// Standard/bright fg/bg and default fg/bg colors.
			if (code >= 30 && code <= 39) || (code >= 40 && code <= 49) ||
				(code >= 90 && code <= 97) || (code >= 100 && code <= 107) {
				continue
			}
			kept = append(kept, p)
		}
		if len(kept) == 0 {
			return ""
		}
		return "\x1b[" + strings.Join(kept, ";") + "m"
	})
}

func clampLineWidth(line string, cols int) string {
	if cols <= 0 {
		return ""
	}
	w := tui.VisibleWidth(line)
	if w > cols {
		line = tui.TruncateToWidth(line, cols, "", false)
	}
	if strings.Contains(line, "\x1b[") && !strings.HasSuffix(line, ansiReset) {
		line += ansiReset
	}
	return line
}

func (s *codexSession) style(code, text string) string {
	if s.noColor || code == "" {
		return text
	}
	return code + text + ansiReset
}

func (s *codexSession) renderFrameLocked(cols, rows int) (lines []string, cursorRow, cursorCol int, showCursor bool) {
	// Fullscreen overlay owns the entire screen when present.
	if fs, ok := s.activeFullscreenOverlayLocked(); ok {
		out := make([]string, rows)
		for i := range rows {
			if i < len(fs.Lines) {
				out[i] = clampLineWidth(fs.Lines[i], cols)
			}
		}
		return out, 0, 0, false
	}

	// Full-screen Folder access trust onboarding prompt matches upstream
	// codex-rs/tui/src/onboarding/trust_directory.rs:58-220.
	if sel, ok := s.activeFolderTrustSelectorLocked(); ok {
		return s.renderFolderTrustScreenLocked(sel, cols, rows), 0, 0, false
	}

	// Full-screen Resume Session browser matches upstream codex-rs/tui/src/resume_picker.rs.
	if sel, ok := s.activeResumeSelectorLocked(); ok {
		return s.renderResumeBrowserLocked(sel, cols, rows), 0, 0, false
	}

	// Right-docked Diff side pane matches upstream codex-rs/tui/src/app/sidebar_document/diff.rs
	// (width ~33% of cols, min 32, max 46, separated by '│' when cols >= 86).
	if diffSel, ok := s.activeDiffSelectorLocked(); ok && !s.agentsOpen && cols >= commandCenterMinSplitCols {
		rightW := min(46, max(32, cols/3))
		leftW := cols - rightW - 1
		leftLines, _, _, _ := s.renderMainPaneLocked(leftW, rows)
		rightLines := s.renderDiffSidePaneLocked(diffSel, rightW, rows)
		pal := s.paletteLocked()
		divColor := ccDividerDark
		if !pal.isDark {
			divColor = ccDividerLight
		}
		divider := s.style(divColor, "│")
		canvas := make([]string, rows)
		for r := range rows {
			l := ""
			if r < len(leftLines) {
				l = leftLines[r]
			}
			l = padRight(clampLineWidth(l, leftW), leftW)
			rr := ""
			if r < len(rightLines) {
				rr = rightLines[r]
			}
			rr = clampLineWidth(rr, rightW)
			canvas[r] = l + ansiReset + divider + rr
		}
		return canvas, 0, 0, false
	}

	var canvas []string
	if s.agentsOpen {
		if cols < commandCenterMinSplitCols {
			// Narrow viewport (<86 cols): fullscreen Command Center.
			canvas = s.renderCommandCenterLocked(cols, rows)
			showCursor = false
		} else {
			// Wide viewport (>=86 cols): docked left-split Command Center + divider + live right pane.
			leftW := commandCenterLeftWidth(cols)
			rightW := cols - leftW - commandCenterGutterWidth
			leftLines := s.renderCommandCenterLocked(leftW, rows)
			rightLines, _, _, _ := s.renderMainPaneLocked(rightW, rows)
			pal := s.paletteLocked()
			divColor := ccDividerDark
			if !pal.isDark {
				divColor = ccDividerLight
			}
			divider := s.style(divColor, "│") + " "
			canvas = make([]string, rows)
			for r := range rows {
				l := ""
				if r < len(leftLines) {
					l = leftLines[r]
				}
				l = padRight(clampLineWidth(l, leftW), leftW)
				rr := ""
				if r < len(rightLines) {
					rr = rightLines[r]
				}
				rr = clampLineWidth(rr, rightW)
				canvas[r] = l + ansiReset + divider + rr
			}
			// Command Center has focus: hide hardware cursor in the right-pane composer.
			showCursor = false
		}
	} else {
		canvas, cursorRow, cursorCol, showCursor = s.renderMainPaneLocked(cols, rows)
	}

	// Composite non-fullscreen overlays on top (using overlayCache for SIGWINCH retention).
	overlays := s.effectiveOverlaysLocked()
	if len(overlays) > 0 {
		for _, ov := range overlays {
			s.compositeOverlayLocked(canvas, ov, cols, rows)
		}
		if s.hasCapturingOverlayLocked() {
			showCursor = false
		}
	}

	return canvas, cursorRow, cursorCol, showCursor
}

func (s *codexSession) renderMainPaneLocked(cols, rows int) (lines []string, cursorRow, cursorCol int, showCursor bool) {
	// Build bottom dock first so composer + statusline ALWAYS stay visible even at 18×5.
	dockLines, dockCursorRow, dockCursorCol, dockShowCursor := s.renderDockLocked(cols, rows)

	// Main transcript fills whatever rows remain above the dock.
	mainBudget := rows - len(dockLines)
	if mainBudget < 0 {
		mainBudget = 0
	}

	var mainView []string
	if mainBudget > 0 {
		allMain := s.renderMainTranscriptLocked(cols)
		maxScroll := max(0, len(allMain)-mainBudget)
		if s.scrollOffset > maxScroll {
			s.scrollOffset = maxScroll
		}
		end := len(allMain) - s.scrollOffset
		start := end - mainBudget
		if start < 0 {
			start = 0
		}
		visible := allMain[start:end]
		mainView = make([]string, mainBudget)
		// Top-align when transcript is shorter than viewport (clean Codex CLI look).
		for i := 0; i < len(visible) && i < mainBudget; i++ {
			mainView[i] = visible[i]
		}
		// Centered braille PiG symbol watermark in the empty vertical center on the startup screen
		// (suppressed when the split Command Center pane is open).
		if s.shouldShowWatermarkLocked() && !s.agentsOpen && s.scrollOffset == 0 {
			headerRows := len(allMain)
			if stageW, stageH, topRow, leftCol, ok := watermarkStageRect(cols, rows, headerRows, mainBudget); ok {
				wmLines := s.renderWatermarkLines(stageW, stageH)
				pad := strings.Repeat(" ", leftCol)
				for i, wl := range wmLines {
					r := topRow + i
					if r >= 0 && r < mainBudget && wl != "" {
						mainView[r] = pad + wl
					}
				}
			}
		}
		if s.scrollOffset > 0 && mainBudget > 0 {
			pal := s.paletteLocked()
			badge := s.style(pal.fgAccent+ansiBold, fmt.Sprintf(" ↑ %d lines (PgDn/End) ", s.scrollOffset))
			bw := tui.VisibleWidth(badge)
			if bw < cols {
				mainView[0] = padRight(tui.TruncateToWidth(mainView[0], cols-bw, "", false), cols-bw) + badge
			}
		}
	}

	canvas := make([]string, 0, rows)
	canvas = append(canvas, mainView...)
	canvas = append(canvas, dockLines...)
	for len(canvas) < rows {
		canvas = append(canvas, "")
	}
	if len(canvas) > rows {
		canvas = canvas[:rows]
	}

	if dockShowCursor && dockCursorRow >= 0 {
		cursorRow = len(mainView) + dockCursorRow
		cursorCol = dockCursorCol
		showCursor = cursorRow >= 0 && cursorRow < rows
	}

	return canvas, cursorRow, cursorCol, showCursor
}

func (s *codexSession) activeFullscreenOverlayLocked() (fe.Overlay, bool) {
	for i := len(s.nodes[fe.RegionOverlay]) - 1; i >= 0; i-- {
		if ov, ok := s.nodes[fe.RegionOverlay][i].Node.(fe.Overlay); ok && ov.Fullscreen {
			return ov, true
		}
	}
	return fe.Overlay{}, false
}

func (s *codexSession) effectiveOverlaysLocked() []fe.Overlay {
	if len(s.nodes[fe.RegionOverlay]) > 0 {
		out := make([]fe.Overlay, 0, len(s.nodes[fe.RegionOverlay]))
		for _, n := range s.nodes[fe.RegionOverlay] {
			ov, ok := n.Node.(fe.Overlay)
			if !ok || ov.Fullscreen {
				continue
			}
			if len(ov.Lines) == 0 {
				if cached, exists := s.overlayCache[n.ID]; exists && len(cached.Lines) > 0 {
					ov = cached
				}
			}
			if len(ov.Lines) > 0 {
				out = append(out, ov)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	// If overlay region momentarily emptied without explicit Remove (or cached during resize),
	// retain cached overlays in order.
	if len(s.overlayOrder) > 0 {
		out := make([]fe.Overlay, 0, len(s.overlayOrder))
		for _, id := range s.overlayOrder {
			if cached, ok := s.overlayCache[id]; ok && !cached.Fullscreen && len(cached.Lines) > 0 {
				out = append(out, cached)
			}
		}
		return out
	}
	return nil
}

func (s *codexSession) renderMainTranscriptLocked(cols int) []string {
	var out []string
	out = append(out, s.renderCodexHeaderCardLocked(cols)...)

	mainNodes := s.nodes[fe.RegionMain]
	for i := 0; i < len(mainNodes); i++ {
		n := mainNodes[i]
		// When tools are collapsed (default), fold completed thinking/tool runs that are
		// followed by a final assistant message into upstream's "▸ Worked for <duration>" summary.
		if !s.expandTools && isCompletedWorkNode(n.Node) {
			j := i
			var totalElapsed time.Duration
			hasTool := false
			var approvalToasts []fe.Toast
			for j < len(mainNodes) {
				if isCompletedWorkNode(mainNodes[j].Node) {
					if tc, ok := mainNodes[j].Node.(fe.ToolCard); ok {
						hasTool = true
						totalElapsed += tc.Elapsed
					}
					j++
					continue
				}
				if toast, ok := mainNodes[j].Node.(fe.Toast); ok && strings.HasPrefix(strings.TrimSpace(toast.Text), "✔ ") {
					approvalToasts = append(approvalToasts, toast)
					j++
					continue
				}
				break
			}
			if hasTool && j < len(mainNodes) && isAssistantMessageNode(mainNodes[j].Node) {
				pal := s.paletteLocked()
				summary := s.style(ansiDim+pal.fgMuted, "▸ Worked for "+formatWorkedDuration(totalElapsed))
				if len(out) > 0 {
					out = append(out, "")
				}
				out = append(out, clampLineWidth(summary, cols))
				for _, toast := range approvalToasts {
					if tb := s.renderToastLocked(toast, cols); len(tb) > 0 {
						out = append(out, tb...)
					}
				}
				i = j - 1
				continue
			}
		}
		var block []string
		switch v := n.Node.(type) {
		case fe.MarkdownText:
			block = s.renderMarkdownTextLocked(v, cols)
		case fe.Thinking:
			block = s.renderThinkingLocked(v, cols)
		case fe.ToolCard:
			block = s.renderToolCardLocked(v, cols)
		case fe.AssistantTurn:
			block = s.renderAssistantTurnLocked(v, cols)
		case fe.Toast:
			block = s.renderToastLocked(v, cols)
		case fe.FormCard:
			block = s.renderFormCardLocked(v, cols)
		case fe.Lines:
			block = s.renderRawLinesLocked(n.ID, v, cols)
		}
		if len(block) > 0 {
			if len(out) > 0 {
				out = append(out, "")
			}
			out = append(out, block...)
		}
	}
	return out
}

func isCompletedWorkNode(node fe.Node) bool {
	switch v := node.(type) {
	case fe.ToolCard:
		return v.Status != fe.ToolRunning && v.Status != fe.ToolPending && !v.Expanded
	case fe.Thinking:
		return !v.Streaming
	case fe.AssistantTurn:
		// Assistant turns that contain only thinking/empty parts (no final markdown text)
		// are folded with adjacent completed tool cards into "▸ Worked for <dur>".
		if len(v.TerminalError) > 0 {
			return false
		}
		for _, p := range v.Parts {
			if p.Markdown != nil && strings.TrimSpace(p.Markdown.Text) != "" {
				return false
			}
			if p.Thinking != nil && p.Thinking.Streaming {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func isAssistantMessageNode(node fe.Node) bool {
	switch v := node.(type) {
	case fe.MarkdownText:
		return v.Role == fe.RoleAssistant
	case fe.AssistantTurn:
		for _, p := range v.Parts {
			if p.Markdown != nil && strings.TrimSpace(p.Markdown.Text) != "" {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// formatWorkedDuration formats measured elapsed duration matching upstream's
// completion_styling_tests.rs ("<1s", "1s", "1m 0s", "2m 5s").
func formatWorkedDuration(d time.Duration) string {
	if d < time.Second {
		return "<1s"
	}
	secs := int(d.Seconds())
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	mins := secs / 60
	rem := secs % 60
	return fmt.Sprintf("%dm %ds", mins, rem)
}

func (s *codexSession) shouldShowWatermarkLocked() bool {
	if s.shortcutsOpen || s.warningsOpen {
		return false
	}
	if len(s.effectiveOverlaysLocked()) > 0 {
		return false
	}
	if !s.isComposerEmptyLocked() {
		return false
	}
	if s.hasActiveSelectorOrSettingsLocked() || s.hasWorkingLocked() {
		return false
	}
	if len(s.codexState.Plan) > 0 {
		return false
	}
	for _, n := range s.nodes[fe.RegionMain] {
		switch n.Node.(type) {
		case fe.MarkdownText, fe.Thinking, fe.ToolCard, fe.AssistantTurn, fe.FormCard:
			return false
		}
	}
	return true
}

func (s *codexSession) renderCodexHeaderCardLocked(cols int) []string {
	version := s.codexState.Version
	if version == "" && s.env.Version != "" {
		version = s.env.Version
	}
	if version == "" {
		version = "0.1.0"
	}
	if !strings.HasPrefix(version, "v") {
		version = "v" + version
	}

	pal := s.paletteLocked()
	if cols < 24 {
		title := s.style(pal.fgAccent, ">_ ") + s.style(pal.fgPrimary+ansiBold, "PiG-Codex")
		return []string{tui.TruncateToWidth(title, cols, "…", false)}
	}

	dir := s.relativizeCwdLocked(s.effectiveCwdLocked())
	titleLine := "  " + s.style(pal.fgAccent, ">_ ") + s.style(pal.fgPrimary+ansiBold, "PiG-Codex") + " " + s.style(ansiDim+pal.fgMuted, "("+version+")")
	dirLine := "     " + s.style(ansiDim+pal.fgMuted, dir)

	lines := []string{
		"",
		tui.TruncateToWidth(titleLine, cols, "…", false),
		tui.TruncateToWidth(dirLine, cols, "…", false),
	}
	// Upstream SessionHeaderHistoryCell shows "  permissions: YOLO mode" when
	// approval_policy == never and sandbox_mode == danger-full-access (history_cell/session.rs:283,395).
	if s.effectiveApprovalLocked() == "never" && s.effectiveSandboxLocked() == "danger-full-access" {
		yoloLine := "  " + s.style(ansiDim+pal.fgMuted, "permissions: ") + s.style(pal.fgPlan+ansiBold, "YOLO mode")
		lines = append(lines, tui.TruncateToWidth(yoloLine, cols, "…", false))
	} else if s.codexState.OSSandbox == "none" && s.codexState.SandboxLabel != "" && s.codexState.SandboxLabel != s.codexState.SandboxMode {
		warnLine := "  " + s.style(ansiDim+pal.fgMuted, "sandbox: ") + s.style(pal.fgWarning, s.codexState.SandboxLabel)
		lines = append(lines, tui.TruncateToWidth(warnLine, cols, "…", false))
	}
	return lines
}

func (s *codexSession) relativizeCwdLocked(cwd string) string {
	if cwd == "" || cwd == "." {
		return "~"
	}
	home := ""
	if s.getenv != nil {
		home = s.getenv("HOME")
		if home == "" {
			home = s.getenv("USERPROFILE")
		}
	}
	home = strings.TrimRight(home, "/\\")
	if home != "" {
		if cwd == home {
			return "~"
		}
		if strings.HasPrefix(cwd, home+"/") || strings.HasPrefix(cwd, home+"\\") {
			return "~" + cwd[len(home):]
		}
	}
	return cwd
}

func (s *codexSession) sandboxColor(mode string) string {
	switch mode {
	case "danger-full-access":
		return fgError + ansiBold
	case "workspace-write":
		return fgWarning
	default:
		return fgSuccess
	}
}

// classifyStockStartupLines splits a fe.Lines node into non-banner lines to render
// and any host warnings extracted from PiG's stock [Extension issues] / [Skill warnings] blocks.
func classifyStockStartupLines(id string, node fe.Lines) (keep []string, warnings []string) {
	// PiG's stock startup logo carries a clickable area (Click != nil) and arrives under
	// generic node IDs like n<N>/p<N>. Suppress the entire logo block while still harvesting
	// any warning lines bundled inside it.
	if node.Click != nil {
		_, warns := filterStartupBannerAndWarnings(node.Lines)
		return nil, warns
	}
	lowerID := strings.ToLower(id)
	if lowerID == "header" || lowerID == "banner" || strings.HasPrefix(lowerID, "header.") {
		_, warns := filterStartupBannerAndWarnings(node.Lines)
		return nil, warns
	}
	if len(node.Lines) == 0 {
		return nil, nil
	}
	return filterStartupBannerAndWarnings(node.Lines)
}
func filterStartupBannerAndWarnings(lines []string) (keep []string, warnings []string) {
	// Detect whether this node contains stock PiG startup banner / resource sections.
	section := "" // "", "suppress", "warnings"
	suppressBannerBlock := false
	var warnBuf []string
	flushWarn := func() {
		if len(warnBuf) > 0 {
			warnings = append(warnings, strings.Join(warnBuf, " "))
			warnBuf = nil
		}
	}
	for _, raw := range lines {
		plain := tui.StripTerminalSequences(raw)
		trimmed := strings.TrimSpace(plain)

		if strings.Contains(plain, codexStatePrefix) {
			continue
		}

		// Check for PiG stock resource/warning section headers.
		switch trimmed {
		case "[Extension issues]", "[Skill warnings]":
			flushWarn()
			section = "warnings"
			continue
		case "[Context]", "[Prompts]", "[Extensions]", "[Skills]", "[Themes]", "[Tools]", "[Keybindings]":
			flushWarn()
			section = "suppress"
			continue
		}

		if section == "warnings" {
			if trimmed == "" {
				flushWarn()
				section = ""
				continue
			}
			warnBuf = append(warnBuf, trimmed)
			continue
		}
		if section == "suppress" {
			if trimmed == "" {
				section = ""
			}
			continue
		}

		// Detect PiG stock pixel-art banner & startup tips.
		if isStockPiGBannerLine(plain, trimmed) {
			suppressBannerBlock = true
			continue
		}
		if suppressBannerBlock && trimmed == "" {
			continue
		}
		suppressBannerBlock = false
		keep = append(keep, raw)
	}
	flushWarn()
	return keep, warnings
}

func isStockPiGBannerLine(plain, trimmed string) bool {
	if trimmed == "" {
		return false
	}
	// Green PiG pixel block lines (half/full block glyphs U+2580..U+259F).
	blockCount := 0
	for _, r := range trimmed {
		if r >= 0x2580 && r <= 0x259F {
			blockCount++
		}
	}
	if blockCount >= 4 {
		return true
	}
	lower := strings.ToLower(trimmed)
	if strings.Contains(lower, "v0.9.0+1.7.0") ||
		strings.Contains(lower, "escape interrupt") ||
		strings.HasPrefix(lower, "press ctrl+o") ||
		strings.Contains(lower, "pig can explain its own features") ||
		strings.Contains(lower, "ctrl+c to clear") ||
		strings.Contains(lower, "ctrl+d to exit") ||
		strings.Contains(lower, "shift+tab to cycle") ||
		strings.Contains(lower, "ctrl+p to cycle") {
		return true
	}
	// Version + keybinding hint line from PiG stock startup (e.g., "v0.9.0 ...").
	if strings.HasPrefix(lower, "v0.") && (strings.Contains(lower, "pig") || strings.Contains(lower, "+1.")) {
		return true
	}
	return false
}

func (s *codexSession) renderRawLinesLocked(id string, node fe.Lines, cols int) []string {
	kept, _ := classifyStockStartupLines(id, node)
	if len(kept) == 0 {
		return nil
	}
	out := make([]string, 0, len(kept))
	isCodexOutput := false
	for _, line := range kept {
		if strings.TrimSpace(tui.StripTerminalSequences(line)) == "[codex-output]" {
			isCodexOutput = true
			continue
		}
		if isCodexOutput {
			line = stripLeadingSingleSpaceANSI(line)
		}
		wrapped := tui.WrapTextWithAnsi(line, cols)
		if len(wrapped) == 0 {
			out = append(out, "")
		} else {
			out = append(out, wrapped...)
		}
	}
	return out
}

// stripLeadingSingleSpaceANSI removes one leading space character from a line
// that may begin with ANSI SGR escape sequences (PiG's custom message box adds
// a 1-space left padding inside the ANSI style).
func stripLeadingSingleSpaceANSI(line string) string {
	if strings.HasPrefix(line, " ") {
		return line[1:]
	}
	i := 0
	for i < len(line) && line[i] == '\x1b' && i+1 < len(line) && line[i+1] == '[' {
		j := i + 2
		for j < len(line) && !((line[j] >= 'A' && line[j] <= 'Z') || (line[j] >= 'a' && line[j] <= 'z')) {
			j++
		}
		if j >= len(line) {
			return line
		}
		i = j + 1
	}
	if i < len(line) && line[i] == ' ' {
		return line[:i] + line[i+1:]
	}
	return line
}

func (s *codexSession) renderMarkdownTextLocked(node fe.MarkdownText, cols int) []string {
	text := strings.TrimRight(node.Text, "\n")
	if text == "" && !node.Streaming {
		return nil
	}
	if node.Role == fe.RoleUser {
		return s.renderUserMessageLocked(text, cols)
	}
	return s.renderAssistantMarkdownLocked(text, node.Streaming, cols)
}

func (s *codexSession) renderUserMessageLocked(text string, cols int) []string {
	pal := s.paletteLocked()
	prefix := s.style(pal.fgAccent+ansiBold, "› ")
	prefixW := tui.VisibleWidth(prefix)
	avail := max(4, cols-prefixW)
	rawLines := strings.Split(text, "\n")
	var out []string
	for i, raw := range rawLines {
		wrapped := tui.WrapTextWithAnsi(raw, avail)
		if len(wrapped) == 0 {
			wrapped = []string{""}
		}
		for j, wline := range wrapped {
			lead := strings.Repeat(" ", prefixW)
			if i == 0 && j == 0 {
				lead = prefix
			}
			row := lead + s.style(pal.fgPrimary, wline)
			if !s.noColor {
				row = pal.bgUserRow + padRight(row, cols) + ansiReset
			}
			out = append(out, row)
		}
	}
	return out
}

func (s *codexSession) renderAssistantMarkdownLocked(text string, streaming bool, cols int) []string {
	pal := s.paletteLocked()
	lines := strings.Split(text, "\n")
	var out []string
	inCode := false

	for i := 0; i < len(lines); i++ {
		raw := lines[i]
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "```") {
			inCode = !inCode
			continue
		}

		if inCode {
			codeAvail := max(4, cols-2)
			wrapped := tui.WrapTextWithAnsi(raw, codeAvail)
			if len(wrapped) == 0 {
				wrapped = []string{""}
			}
			for _, wl := range wrapped {
				out = append(out, "  "+s.style(pal.fgSubtle, wl))
			}
			continue
		}

		// Upstream Codex renders GFM tables with heavy ━━━ header rules and light ─── row rules.
		if isMarkdownTableRow(trimmed) && i+1 < len(lines) && isMarkdownTableSeparator(strings.TrimSpace(lines[i+1])) {
			var tableLines []string
			tableLines = append(tableLines, trimmed)
			j := i + 2
			for j < len(lines) && isMarkdownTableRow(strings.TrimSpace(lines[j])) {
				tableLines = append(tableLines, strings.TrimSpace(lines[j]))
				j++
			}
			out = append(out, s.renderCodexTableLocked(tableLines, pal, cols)...)
			i = j - 1
			continue
		}

		if strings.HasPrefix(trimmed, "#") {
			heading := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			wrapped := tui.WrapTextWithAnsi(s.style(pal.fgPrimary+ansiBold, stripInlineCodeTicks(heading)), cols)
			out = append(out, wrapped...)
			continue
		}

		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
			item := stripInlineCodeTicks(strings.TrimSpace(trimmed[2:]))
			bullet := s.style(pal.fgAccent, "  • ")
			wrapped := tui.WrapTextWithAnsi(item, max(4, cols-4))
			for idx, wl := range wrapped {
				if idx == 0 {
					out = append(out, bullet+wl)
				} else {
					out = append(out, "    "+wl)
				}
			}
			continue
		}

		if trimmed == "" {
			out = append(out, "")
			continue
		}

		cleanRaw := stripInlineCodeTicks(raw)
		// Upstream Codex prefixes the first assistant paragraph with "• ".
		if len(out) == 0 {
			bullet := s.style(pal.fgPrimary, "• ")
			wrapped := tui.WrapTextWithAnsi(cleanRaw, max(4, cols-2))
			for idx, wl := range wrapped {
				if idx == 0 {
					out = append(out, bullet+wl)
				} else {
					out = append(out, "  "+wl)
				}
			}
			continue
		}

		wrapped := tui.WrapTextWithAnsi(cleanRaw, cols)
		out = append(out, wrapped...)
	}

	if streaming {
		cursor := s.style(pal.fgAccent, "▍")
		if len(out) == 0 {
			out = append(out, cursor)
		} else {
			out[len(out)-1] = tui.TruncateToWidth(out[len(out)-1], max(1, cols-1), "", false) + cursor
		}
	}
	return out
}

func stripInlineCodeTicks(s string) string {
	if !strings.Contains(s, "`") {
		return s
	}
	return strings.ReplaceAll(s, "`", "")
}

func isMarkdownTableRow(trimmed string) bool {
	return strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") && strings.Count(trimmed, "|") >= 2
}

func isMarkdownTableSeparator(trimmed string) bool {
	if !isMarkdownTableRow(trimmed) {
		return false
	}
	inner := strings.Trim(trimmed, "|")
	for _, cell := range strings.Split(inner, "|") {
		c := strings.TrimSpace(cell)
		if c == "" {
			return false
		}
		for _, r := range c {
			if r != '-' && r != ':' {
				return false
			}
		}
	}
	return true
}

func splitMarkdownTableCells(row string) []string {
	inner := strings.Trim(strings.TrimSpace(row), "|")
	parts := strings.Split(inner, "|")
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = stripInlineCodeTicks(strings.TrimSpace(p))
	}
	return out
}

func (s *codexSession) renderCodexTableLocked(rows []string, pal themePalette, cols int) []string {
	parsed := make([][]string, len(rows))
	numCols := 0
	for i, r := range rows {
		parsed[i] = splitMarkdownTableCells(r)
		if len(parsed[i]) > numCols {
			numCols = len(parsed[i])
		}
	}
	if numCols == 0 {
		return nil
	}
	widths := make([]int, numCols)
	for _, r := range parsed {
		for c := 0; c < len(r); c++ {
			if w := tui.VisibleWidth(r[c]); w > widths[c] {
				widths[c] = w
			}
		}
	}
	for c := range widths {
		if widths[c] < 3 {
			widths[c] = 3
		}
	}
	formatRule := func(ch string) string {
		parts := make([]string, numCols)
		for c, w := range widths {
			parts[c] = strings.Repeat(ch, w+2)
		}
		return clampLineWidth("  "+s.style(pal.fgBorder, strings.Join(parts, "  ")), cols)
	}
	formatRow := func(r []string, style string) string {
		parts := make([]string, numCols)
		for c, w := range widths {
			val := ""
			if c < len(r) {
				val = r[c]
			}
			cell := " " + padRight(val, w) + " "
			parts[c] = s.style(style, cell)
		}
		return clampLineWidth("  "+strings.Join(parts, "  "), cols)
	}

	var out []string
	out = append(out, formatRow(parsed[0], pal.fgPrimary+ansiBold))
	out = append(out, formatRule("━"))
	for i := 1; i < len(parsed); i++ {
		out = append(out, formatRow(parsed[i], pal.fgSubtle))
		if i+1 < len(parsed) {
			out = append(out, formatRule("─"))
		}
	}
	return out
}

func (s *codexSession) renderThinkingLocked(node fe.Thinking, cols int) []string {
	if node.Hidden || strings.TrimSpace(node.Text) == "" {
		label := "Thinking…"
		if !node.Streaming {
			label = "Thought"
		}
		return []string{s.style(fgMuted+ansiItalic, "• "+label)}
	}
	out := []string{s.style(fgMuted+ansiItalic, "• Thinking")}
	avail := max(4, cols-2)
	for _, raw := range strings.Split(strings.TrimSpace(node.Text), "\n") {
		for _, wl := range tui.WrapTextWithAnsi(raw, avail) {
			out = append(out, s.style(fgMuted+ansiItalic, "  "+wl))
		}
	}
	return out
}

func (s *codexSession) renderAssistantTurnLocked(turn fe.AssistantTurn, cols int) []string {
	var out []string
	for _, part := range turn.Parts {
		if part.Thinking != nil {
			out = append(out, s.renderThinkingLocked(*part.Thinking, cols)...)
		}
		if part.Markdown != nil {
			if len(out) > 0 {
				out = append(out, "")
			}
			out = append(out, s.renderAssistantMarkdownLocked(part.Markdown.Text, part.Markdown.Streaming, cols)...)
		}
	}
	for _, errLine := range turn.TerminalError {
		out = append(out, s.style(fgError, tui.TruncateToWidth(errLine, cols, "…", false)))
	}
	return out
}

func (s *codexSession) renderToolCardLocked(card fe.ToolCard, cols int) []string {
	pal := s.paletteLocked()
	isRunning := card.Status == fe.ToolRunning || card.Status == fe.ToolPending
	title := formatCodexToolTitle(card)
	if isRunning {
		if lines := s.renderRunningPatchPreviewLocked(card, cols); len(lines) > 0 {
			return lines
		}
		runningTitle := formatCodexRunningToolTitle(card)
		return []string{clampLineWidth("    "+s.style(pal.fgMuted, "▸ ")+s.style(pal.fgPrimary, runningTitle), cols)}
	}
	bullet := s.style(pal.fgAccent, "•")
	switch card.Status {
	case fe.ToolDone:
		bullet = s.style(pal.fgSuccess, "•")
	case fe.ToolError:
		bullet = s.style(pal.fgError, "•")
	case fe.ToolCancelled:
		bullet = s.style(pal.fgWarning, "•")
	}

	diffStats := ""
	if card.Diff != nil && strings.TrimSpace(card.Diff.Text) != "" {
		adds, dels := countDiffChanges(card.Diff.Text)
		diffStats = " " + s.style(pal.fgMuted, "(") +
			s.style(pal.fgDiffAdd, fmt.Sprintf("+%d", adds)) + " " +
			s.style(pal.fgDiffDel, fmt.Sprintf("-%d", dels)) +
			s.style(pal.fgMuted, ")")
	}

	elapsed := formatElapsed(card.Elapsed)
	elapsedStr := ""
	if elapsed != "" {
		elapsedStr = " " + s.style(pal.fgMuted, "("+elapsed+")")
	}
	expanded := card.Expanded || s.expandTools
	hint := ""
	if card.Output != "" || card.Diff != nil || len(card.Result) > 0 {
		if expanded {
			hint = s.style(pal.fgMuted, " [Ctrl+E collapse]")
		} else {
			hint = s.style(pal.fgMuted, " [Ctrl+E expand]")
		}
	}

	header := fmt.Sprintf("%s %s%s%s%s", bullet, s.style(pal.fgPrimary+ansiBold, title), diffStats, elapsedStr, hint)
	out := []string{tui.TruncateToWidth(header, cols, "…", false)}

	avail := max(4, cols-4)
	if card.Diff != nil && strings.TrimSpace(card.Diff.Text) != "" {
		diffLines := strings.Split(strings.TrimRight(card.Diff.Text, "\n"), "\n")
		limit := len(diffLines)
		if !expanded && limit > 8 {
			limit = 8
		}
		for i := range limit {
			dl := diffLines[i]
			styled := s.styleDiffLine(dl, pal, avail)
			out = append(out, s.style(pal.fgBorder, "  │ ")+styled)
		}
		if !expanded && len(diffLines) > limit {
			out = append(out, s.style(pal.fgMuted, fmt.Sprintf("  └ … %d more diff lines (Ctrl+E)", len(diffLines)-limit)))
		}
		return out
	}

	// Authentic Codex Plan Update card styling when tool is update_plan / plan.
	if isPlanToolName(card.Name) {
		if steps := extractPlanStepsFromCard(card); len(steps) > 0 {
			for _, st := range steps {
				out = append(out, s.style(pal.fgBorder, "  │ ")+tui.TruncateToWidth(s.formatPlanStepRow(st, pal), avail, "…", false))
			}
			return out
		}
	}

	bodyLines := card.Result
	if len(bodyLines) == 0 && strings.TrimSpace(card.Output) != "" {
		bodyLines = strings.Split(strings.TrimRight(card.Output, "\n"), "\n")
	}
	if len(bodyLines) == 0 {
		return out
	}

	limit := len(bodyLines)
	if !expanded && limit > 4 {
		limit = 4
	}
	for i := range limit {
		out = append(out, s.style(pal.fgBorder, "  │ ")+tui.TruncateToWidth(bodyLines[i], avail, "…", false))
	}
	if !expanded && len(bodyLines) > limit {
		out = append(out, s.style(pal.fgMuted, fmt.Sprintf("  └ … %d more lines (Ctrl+E)", len(bodyLines)-limit)))
	}
	return out
}

func countDiffChanges(diffText string) (adds, dels int) {
	for _, line := range strings.Split(diffText, "\n") {
		switch {
		case strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---"):
			continue
		case strings.HasPrefix(line, "+"):
			adds++
		case strings.HasPrefix(line, "-"):
			dels++
		}
	}
	return adds, dels
}

func isPlanToolName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "update_plan", "plan":
		return true
	default:
		return false
	}
}

func extractPlanStepsFromCard(card fe.ToolCard) []PlanStep {
	if card.Arguments == nil {
		return nil
	}
	rawPlan, ok := card.Arguments["plan"]
	if !ok {
		return nil
	}
	items, ok := rawPlan.([]any)
	if !ok || len(items) == 0 {
		return nil
	}
	steps := make([]PlanStep, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		stepText, _ := m["step"].(string)
		statusText, _ := m["status"].(string)
		if strings.TrimSpace(stepText) != "" {
			steps = append(steps, PlanStep{Step: strings.TrimSpace(stepText), Status: strings.TrimSpace(statusText)})
		}
	}
	return steps
}

func (s *codexSession) formatPlanStepRow(step PlanStep, pal themePalette) string {
	switch strings.ToLower(strings.TrimSpace(step.Status)) {
	case "completed", "done":
		return s.style(pal.fgSuccess, "✔ ") + s.style(ansiStrikeDim, step.Step)
	case "in_progress", "in-progress", "active":
		return s.style(pal.fgAccent+ansiBold, "□ "+step.Step)
	default:
		return s.style(ansiDim+pal.fgMuted, "□ "+step.Step)
	}
}

func formatCodexToolTitle(card fe.ToolCard) string {
	name := strings.ToLower(strings.TrimSpace(card.Name))
	switch name {
	case "bash", "shell", "exec", "run_command", "shell_command", "exec_command":
		if cmd := firstArgString(card.Arguments, "command", "cmd"); cmd != "" {
			return "Ran " + oneLine(cmd)
		}
		if card.Header != "" {
			return "Ran " + strings.TrimPrefix(strings.TrimSpace(card.Header), "$ ")
		}
		return "Ran command"
	case "write_stdin":
		if chars := firstArgString(card.Arguments, "chars", "input"); chars != "" {
			return "Sent stdin " + oneLine(chars)
		}
		return "Sent stdin"
	case "edit", "write", "apply_patch", "patch":
		if p := firstArgString(card.Arguments, "path", "file_path", "file"); p != "" {
			return "Edited " + p
		}
		if card.Diff != nil && card.Diff.Path != "" {
			return "Edited " + card.Diff.Path
		}
		return "Edited file"
	case "update_plan", "plan":
		return "Plan updated"
	case "view_image":
		if p := firstArgString(card.Arguments, "path", "file_path", "file", "image"); p != "" {
			return "Viewed " + p
		}
		return "Viewed image"
	case "request_user_input":
		if q := firstArgString(card.Arguments, "question", "prompt", "title"); q != "" {
			return "Asked " + oneLine(q)
		}
		return "Requested user input"
	case "read", "read_file":
		if p := firstArgString(card.Arguments, "path", "file_path", "file"); p != "" {
			return "Read " + p
		}
	}
	if strings.TrimSpace(card.Header) != "" {
		return oneLine(card.Header)
	}
	if card.Name != "" {
		return card.Name
	}
	return "Tool"
}

func formatCodexRunningToolTitle(card fe.ToolCard) string {
	name := strings.ToLower(strings.TrimSpace(card.Name))
	switch name {
	case "bash", "shell", "exec", "run_command", "shell_command", "exec_command":
		if cmd := firstArgString(card.Arguments, "command", "cmd"); cmd != "" {
			return "Running " + oneLine(cmd)
		}
		if card.Header != "" {
			return "Running " + strings.TrimPrefix(strings.TrimSpace(card.Header), "$ ")
		}
		return "Running command"
	case "edit", "write", "apply_patch", "patch":
		if p := firstArgString(card.Arguments, "path", "file_path", "file"); p != "" {
			return "Editing " + p
		}
		return "Editing file"
	default:
		return formatCodexToolTitle(card)
	}
}

func firstArgString(args map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

type parsedPatchFile struct {
	kind     string // "add", "delete", "update"
	path     string
	movePath string
	added    int
	removed  int
	lines    []patchPreviewLine
}

type patchPreviewLine struct {
	lineNo int
	sign   byte // '+', '-', ' '
	text   string
}

func extractPatchTextFromArgs(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	for _, k := range []string{"input", "patch"} {
		if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func parsePatchPreviewFiles(patchText string) []parsedPatchFile {
	rawLines := strings.Split(strings.ReplaceAll(patchText, "\r\n", "\n"), "\n")
	var files []parsedPatchFile
	var cur *parsedPatchFile
	flush := func() {
		if cur != nil {
			files = append(files, *cur)
			cur = nil
		}
	}
	lineNo := 1
	for _, raw := range rawLines {
		trimmed := strings.TrimSpace(raw)
		switch {
		case trimmed == "*** Begin Patch" || trimmed == "*** End Patch" || strings.HasPrefix(trimmed, "*** Environment ID:"):
			continue
		case strings.HasPrefix(trimmed, "*** Add File: "):
			flush()
			cur = &parsedPatchFile{kind: "add", path: strings.TrimSpace(strings.TrimPrefix(trimmed, "*** Add File: "))}
			lineNo = 1
		case strings.HasPrefix(trimmed, "*** Delete File: "):
			flush()
			cur = &parsedPatchFile{kind: "delete", path: strings.TrimSpace(strings.TrimPrefix(trimmed, "*** Delete File: "))}
			lineNo = 1
		case strings.HasPrefix(trimmed, "*** Update File: "):
			flush()
			cur = &parsedPatchFile{kind: "update", path: strings.TrimSpace(strings.TrimPrefix(trimmed, "*** Update File: "))}
			lineNo = 1
		case cur != nil && strings.HasPrefix(trimmed, "*** Move to: "):
			cur.movePath = strings.TrimSpace(strings.TrimPrefix(trimmed, "*** Move to: "))
		case cur != nil && (trimmed == "@@" || strings.HasPrefix(raw, "@@ ") || trimmed == "*** End of File"):
			continue
		case cur != nil && len(raw) > 0:
			switch raw[0] {
			case '+':
				cur.added++
				cur.lines = append(cur.lines, patchPreviewLine{lineNo: lineNo, sign: '+', text: raw[1:]})
				lineNo++
			case '-':
				cur.removed++
				cur.lines = append(cur.lines, patchPreviewLine{lineNo: lineNo, sign: '-', text: raw[1:]})
				lineNo++
			case ' ':
				cur.lines = append(cur.lines, patchPreviewLine{lineNo: lineNo, sign: ' ', text: raw[1:]})
				lineNo++
			}
		}
	}
	flush()
	return files
}

// renderRunningPatchPreviewLocked renders upstream Codex's pending patch preview
// (codex-rs/tui/src/diff_render.rs:436-514, history_cell/patches.rs:47-54,
// history_cell/activity_preview.rs:7, transcript_view/layout.rs:41-57)
// while an apply_patch tool call is awaiting approval.
func (s *codexSession) renderRunningPatchPreviewLocked(card fe.ToolCard, cols int) []string {
	name := strings.ToLower(strings.TrimSpace(card.Name))
	if name != "apply_patch" && name != "patch" {
		return nil
	}
	patchText := extractPatchTextFromArgs(card.Arguments)
	if patchText == "" {
		return nil
	}
	files := parsePatchPreviewFiles(patchText)
	if len(files) == 0 {
		return nil
	}
	pal := s.paletteLocked()
	expanded := s.patchDetailsExpanded || s.expandTools || card.Expanded
	const detailPreviewLines = 3 // history_cell/activity_preview.rs:7

	var out []string
	formatCounts := func(added, removed int) string {
		return "(" + s.style(pal.fgDiffAdd, fmt.Sprintf("+%d", added)) + " " +
			s.style(pal.fgDiffDel, fmt.Sprintf("-%d", removed)) + ")"
	}
	formatPath := func(f parsedPatchFile) string {
		if f.movePath != "" {
			return f.path + " → " + f.movePath
		}
		return f.path
	}

	if len(files) == 1 {
		f := files[0]
		verb := "Edited"
		switch f.kind {
		case "add":
			verb = "Added"
		case "delete":
			verb = "Deleted"
		}
		hdr := s.style(ansiDim, "• ") + s.style(pal.fgPrimary+ansiBold, verb) + " " +
			s.style(pal.fgPrimary, formatPath(f)) + " " + formatCounts(f.added, f.removed)
		out = append(out, clampLineWidth(hdr, cols))
	} else {
		totalAdd, totalDel := 0, 0
		for _, f := range files {
			totalAdd += f.added
			totalDel += f.removed
		}
		hdr := s.style(ansiDim, "• ") + s.style(pal.fgPrimary+ansiBold, "Edited") +
			fmt.Sprintf(" %d files ", len(files)) + formatCounts(totalAdd, totalDel)
		out = append(out, clampLineWidth(hdr, cols))
	}

	for idx, f := range files {
		if idx > 0 {
			out = append(out, "")
		}
		if len(files) > 1 {
			subHdr := s.style(ansiDim, "  └ ") + s.style(pal.fgPrimary, formatPath(f)) + " " + formatCounts(f.added, f.removed)
			out = append(out, clampLineWidth(subHdr, cols))
		}
		limit := len(f.lines)
		if !expanded && limit > detailPreviewLines {
			limit = detailPreviewLines
		}
		gutterW := 1
		for i := range limit {
			if w := len(strconv.Itoa(f.lines[i].lineNo)); w > gutterW {
				gutterW = w
			}
		}
		for i := range limit {
			pl := f.lines[i]
			numStr := fmt.Sprintf("%*d ", gutterW, pl.lineNo)
			body := string(pl.sign) + pl.text
			var styledBody string
			switch pl.sign {
			case '+':
				styledBody = s.style(pal.fgDiffAdd, body)
			case '-':
				styledBody = s.style(pal.fgDiffDel, body)
			default:
				styledBody = s.style(pal.fgSubtle, body)
			}
			out = append(out, clampLineWidth("    "+s.style(pal.fgMuted, numStr)+styledBody, cols))
		}
	}

	disclosure := "+ Show details"
	if expanded {
		disclosure = "− Hide details"
	}
	out = append(out, clampLineWidth("    "+s.style(pal.fgMuted, disclosure), cols))
	return out
}

func (s *codexSession) styleDiffLine(line string, pal themePalette, avail int) string {
	trunc := tui.TruncateToWidth(line, avail, "…", false)
	switch {
	case strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---"):
		return s.style(pal.fgMuted+ansiBold, trunc)
	case strings.HasPrefix(line, "@@"):
		return s.style(pal.fgDiffHunk, trunc)
	case strings.HasPrefix(line, "+"):
		if s.noColor {
			return trunc
		}
		return pal.bgDiffAdd + pal.fgDiffAdd + padRight(trunc, avail) + ansiReset
	case strings.HasPrefix(line, "-"):
		if s.noColor {
			return trunc
		}
		return pal.bgDiffDel + pal.fgDiffDel + padRight(trunc, avail) + ansiReset
	default:
		return s.style(pal.fgSubtle, trunc)
	}
}

func (s *codexSession) renderToastLocked(toast fe.Toast, cols int) []string {
	// Warning toasts are routed to the F2 warnings drawer rather than cluttering the transcript.
	if toast.Level == fe.ToastWarning {
		return nil
	}
	pal := s.paletteLocked()
	color := pal.fgAccent
	if toast.Level == fe.ToastError {
		color = pal.fgError
	}
	text := strings.TrimRight(toast.Text, "\n")
	if strings.TrimSpace(text) == "" && len(toast.Lines) > 0 {
		text = strings.Join(toast.Lines, "\n")
	}
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if strings.HasPrefix(text, "✔ ") {
		body := strings.TrimPrefix(text, "✔ ")
		badge := s.style(pal.fgSuccess+ansiBold, "✔ ")
		avail := max(4, cols-2)
		wrapped := tui.WrapTextWithAnsi(body, avail)
		out := make([]string, 0, len(wrapped))
		for i, wl := range wrapped {
			if i == 0 {
				out = append(out, badge+s.style(pal.fgPrimary, wl))
			} else {
				out = append(out, "  "+s.style(pal.fgPrimary, wl))
			}
		}
		return out
	}
	badge := s.style(color+ansiBold, "• ")
	if toast.Level == fe.ToastError {
		badge = s.style(color+ansiBold, "■ ")
	}
	badgeW := tui.VisibleWidth(badge)
	avail := max(4, cols-badgeW)
	indent := strings.Repeat(" ", badgeW)
	rawLines := strings.Split(text, "\n")
	out := make([]string, 0, len(rawLines))
	first := true
	for _, raw := range rawLines {
		wrapped := tui.WrapTextWithAnsi(raw, avail)
		if len(wrapped) == 0 {
			wrapped = []string{""}
		}
		for _, wl := range wrapped {
			if first {
				out = append(out, tui.TruncateToWidth(badge+wl, cols, "…", false))
				first = false
			} else {
				out = append(out, tui.TruncateToWidth(indent+wl, cols, "…", false))
			}
		}
	}
	return out
}

func (s *codexSession) renderFormCardLocked(form fe.FormCard, cols int) []string {
	var body []string
	for _, sec := range form.Sections {
		if sec.Title != "" {
			body = append(body, s.style(fgPrimary+ansiBold, sec.Title))
		}
		for _, field := range sec.Fields {
			body = append(body, fmt.Sprintf("• %s (%s)", field.Label, field.Kind))
		}
	}
	title := form.Title
	if title == "" {
		title = "Form"
	}
	return s.renderRoundedBox(cols, title, body, fgBorder, fgAccent+ansiBold)
}

func (s *codexSession) renderDockLocked(cols, rows int) (lines []string, cursorRow, cursorCol int, showCursor bool) {
	var (
		working   *fe.Working
		selector  *fe.Selector
		settings  *fe.Settings
		editor    *fe.Editor
		dockAbove []string
		dockBelow []string
	)

	for _, n := range s.nodes[fe.RegionDock] {
		switch v := n.Node.(type) {
		case fe.Working:
			cp := v
			working = &cp
		case fe.Selector:
			// When /diff is rendered as the right-docked side pane (wide viewport),
			// keep the left pane showing the normal composer + statusline.
			if isCodexDiffSelector(v) && !s.agentsOpen && cols >= commandCenterMinSplitCols-46 {
				continue
			}
			cp := v
			selector = &cp
		case fe.Settings:
			cp := v
			settings = &cp
		case fe.Editor:
			cp := v
			editor = &cp
		case fe.Lines:
			// When a capturing overlay is active, PiG's TuiSurface.dockEntries
			// (tui_surface.go:670-679) collapses the entire dock into a single
			// "dock" Lines blob. Skip it by source when a capturing overlay is
			// open. When an extension mounts a non-overlay ui.custom component
			// in the editor's place (e.g., pig-mcp-adapter), PiG also collapses
			// the custom component + stock statusLine into "dock" with no
			// structured Editor/Footer nodes; in that case strip only the exact
			// 2-line stock statusLine tail.
			if n.ID == "dock" {
				if !s.hasCapturingOverlayLocked() {
					lines := filterDockLines(v.Lines)
					if editor == nil && selector == nil && settings == nil {
						lines = stripCollapsedStockStatusLine(lines)
					}
					dockAbove = append(dockAbove, lines...)
				}
			} else if n.ID == "dock.below" {
				dockBelow = append(dockBelow, filterDockLines(v.Lines)...)
			}
		}
	}

	// Retain cached editor when capturing overlays hide it so composer chrome never disappears.
	if editor == nil && selector == nil && settings == nil && s.lastEditor != nil {
		cp := *s.lastEditor
		editor = &cp
	}
	if editor == nil && selector == nil && settings == nil {
		editor = &fe.Editor{Placeholder: "Ask PiG-Codex to do anything", Sendable: true}
	}

	isApprovalModal := s.warningsOpen || (selector != nil && (isCodexApprovalSelector(*selector) || isCodexBorderlessPicker(*selector) || isCodexModelSelector(*selector) || isCodexThemeSelector(*selector) || isCodexStatusSelector(*selector) || isCodexStatuslineSelector(*selector) || isCodexPluginsSelector(*selector) || isCodexWarningsSelector(*selector) || isCodexConfigSelector(*selector)))
	composerHasText := editor != nil && editor.Text != ""
	composerShellMode := editor != nil && strings.HasPrefix(editor.Text, "!")
	composerPopupOpen := editor != nil && (editor.Autocomplete != nil && len(editor.Autocomplete.Items) > 0 || (strings.HasPrefix(editor.Text, "/") && len(dockBelow) > 0) || (strings.Contains(editor.Text, "@") && len(dockBelow) > 0))
	var footerLines []string
	if !isApprovalModal {
		footerLines = s.renderCodexFooterLocked(cols, working, composerHasText, composerShellMode, composerPopupOpen)
	}
	if rows <= 5 && len(footerLines) > 1 {
		// At ultra-compact heights (e.g. 18x5), keep 3 composer rows + 2 footer rows = 5 rows!
		// That fits exactly in 5 rows; only trim if rows < 5.
		if rows < 5 {
			footerLines = footerLines[:1]
		}
	}

	statusRows := len(footerLines)
	availForDock := rows - statusRows
	if availForDock < 3 {
		availForDock = 3
	}

	// Build primary interactive area (selector, settings, or flat shaded composer band).
	var primary []string
	primaryCursorRow, primaryCursorCol := -1, -1
	primaryShowCursor := false
	switch {
	case s.warningsOpen:
		primary = s.renderWarningsViewLocked(nil, cols, availForDock)
	case selector != nil:
		maxSelRows := max(3, min(availForDock, rows-statusRows))
		primary = s.renderSelectorLocked(*selector, cols, maxSelRows)
	case settings != nil:
		maxSetRows := max(3, min(availForDock, rows-statusRows))
		primary = s.renderSettingsLocked(*settings, cols, maxSetRows)
	default:
		maxComposerRows := max(3, min(6, availForDock))
		primary, primaryCursorRow, primaryCursorCol, primaryShowCursor = s.renderComposerLocked(*editor, working, cols, maxComposerRows)
	}

	// Optional extras above composer when vertical space allows (never crowd out composer).
	var prefix []string
	remaining := rows - statusRows - len(primary)

	// Interactive drawers above composer (Shortcuts via ?).
	if !s.warningsOpen && s.shortcutsOpen && remaining >= 3 {
		maxDrawer := min(remaining, 16)
		if rows <= 24 {
			maxDrawer = min(remaining, 11)
		}
		drawer := s.renderShortcutsDrawerLocked(cols, maxDrawer)
		if len(drawer) > 0 && len(drawer) <= remaining {
			prefix = append(prefix, drawer...)
			remaining -= len(drawer)
		}
	}
	// Plan card above composer when plan is non-empty and either actively running or in Plan Mode.
	if len(s.codexState.Plan) > 0 && (working != nil || s.codexState.PlanMode) && remaining >= 3 {
		planBox := s.renderPlanCardLocked(cols, min(remaining, 8))
		if len(planBox) <= remaining {
			prefix = append(prefix, planBox...)
			remaining -= len(planBox)
		}
	}

	// Queued steering and follow-up message preview above composer (upstream pending_input_preview.rs).
	if (len(s.codexState.SteeringMessages) > 0 || len(s.codexState.FollowUpMessages) > 0) && remaining >= 2 {
		qLines := s.renderQueuedMessagesLocked(cols, min(remaining, 8))
		if len(qLines) > 0 && len(qLines) <= remaining {
			prefix = append(prefix, qLines...)
			remaining -= len(qLines)
		}
	}

	// Working indicator row above composer/selector/settings when active (suppressed while approval modal owns dock).
	if working != nil && !isApprovalModal && remaining >= 1 {
		prefix = append(prefix, s.renderWorkingRowLocked(*working, cols))
		remaining--
	}
	// Compact dockAbove lines if room permits.
	for _, dl := range dockAbove {
		if remaining <= 0 {
			break
		}
		prefix = append(prefix, clampLineWidth(dl, cols))
		remaining--
	}

	// Upstream renders slash (/) and file-mention (@) autocomplete popups immediately above the composer.
	var suffix []string
	if editor != nil && editor.Autocomplete != nil && len(editor.Autocomplete.Items) > 0 &&
		(editor.Autocomplete.IsSlash || editor.Autocomplete.IsMention) {
		popupLines := s.renderStructuredAutocompleteLocked(editor.Autocomplete, cols, remaining)
		for _, line := range popupLines {
			if remaining <= 0 {
				break
			}
			prefix = append(prefix, line)
			remaining--
		}
	} else if editor != nil && strings.HasPrefix(editor.Text, "/") && len(dockBelow) > 0 {
		parsed := formatSlashPopupRows(dockBelow, cols)
		for _, line := range parsed {
			if remaining <= 0 {
				break
			}
			prefix = append(prefix, line)
			remaining--
		}
	} else if editor != nil && strings.Contains(editor.Text, "@") && len(dockBelow) > 0 {
		parsed := formatMentionPopupRows(dockBelow, cols)
		for _, line := range parsed {
			if remaining <= 0 {
				break
			}
			prefix = append(prefix, line)
			remaining--
		}
	} else {
		for _, dl := range dockBelow {
			if remaining <= 0 {
				break
			}
			suffix = append(suffix, clampLineWidth(dl, cols))
			remaining--
		}
	}

	out := make([]string, 0, len(prefix)+len(primary)+len(suffix)+len(footerLines))
	out = append(out, prefix...)
	cursorBase := len(out)
	out = append(out, primary...)
	out = append(out, suffix...)
	out = append(out, footerLines...)

	if primaryShowCursor && primaryCursorRow >= 0 {
		cursorRow = cursorBase + primaryCursorRow
		cursorCol = primaryCursorCol
		showCursor = true
	}
	return out, cursorRow, cursorCol, showCursor
}

func filterDockLines(lines []string) []string {
	var out []string
	for _, line := range lines {
		plain := strings.TrimSpace(tui.StripTerminalSequences(line))
		if plain == "" || strings.Contains(plain, codexStatePrefix) {
			continue
		}
		out = append(out, line)
	}
	return out
}

// stripCollapsedStockStatusLine strips PiG's 2-line stock statusLine
// (`<cwd>` followed by `<pct>%/<ctx> ... (<provider>) <model> • <effort>`) ONLY
// from the tail of a collapsed "dock" blob produced when ui.custom replaces the
// editor (tui_surface.go:670-679). Normal widget lines are untouched.
func stripCollapsedStockStatusLine(lines []string) []string {
	end := len(lines)
	for end > 0 && strings.TrimSpace(tui.StripTerminalSequences(lines[end-1])) == "" {
		end--
	}
	if end == 0 {
		return lines
	}
	lastPlain := strings.TrimSpace(tui.StripTerminalSequences(lines[end-1]))
	if !isExactStockPigUsageLine(lastPlain) {
		return lines
	}
	cut := end - 1
	if cut > 0 {
		prevPlain := strings.TrimSpace(tui.StripTerminalSequences(lines[cut-1]))
		if strings.HasPrefix(prevPlain, "/") || strings.HasPrefix(prevPlain, "~") {
			cut--
		}
	}
	return lines[:cut]
}

// isExactStockPigUsageLine matches PiG's exact stock statusLine usage/model row:
// "<num>%/<ctx> ... (<provider>) <model> • <effort>" (or "$<cost> ... <num>%/<ctx>").
func isExactStockPigUsageLine(plain string) bool {
	hasPctCtx := false
	for _, tok := range strings.Fields(plain) {
		if idx := strings.Index(tok, "%/"); idx > 0 && idx+2 < len(tok) {
			if tok[0] >= '0' && tok[0] <= '9' {
				hasPctCtx = true
				break
			}
		}
	}
	if !hasPctCtx {
		return false
	}
	return strings.Contains(plain, "   ") && strings.Contains(plain, ") ") && strings.Contains(plain, " • ")
}

// formatSlashPopupRows converts PiG's stock autocomplete popup rows into
// upstream Codex's compact column-aligned "› /cmd  desc" / "  /cmd  desc" format.
func formatSlashPopupRows(lines []string, cols int) []string {
	type entry struct {
		selected bool
		cmd      string
		desc     string
		raw      string
	}
	var entries []entry
	maxCmdW := 0
	for _, raw := range lines {
		plain := tui.StripTerminalSequences(raw)
		trimmed := strings.TrimSpace(plain)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "(") && strings.HasSuffix(trimmed, ")") && strings.Contains(trimmed, "/") {
			continue
		}
		selected := false
		rest := ""
		if strings.HasPrefix(plain, "→ ") {
			selected = true
			rest = strings.TrimSpace(strings.TrimPrefix(plain, "→ "))
		} else if strings.HasPrefix(plain, "  ") {
			rest = strings.TrimSpace(strings.TrimPrefix(plain, "  "))
		} else {
			entries = append(entries, entry{raw: raw})
			continue
		}
		fields := strings.SplitN(rest, " ", 2)
		cmd := fields[0]
		if !strings.HasPrefix(cmd, "/") {
			cmd = "/" + cmd
		}
		desc := ""
		if len(fields) == 2 {
			desc = strings.TrimSpace(fields[1])
		}
		desc = codexSlashDescription(cmd, desc)
		if w := tui.VisibleWidth(cmd); w > maxCmdW {
			maxCmdW = w
		}
		entries = append(entries, entry{selected: selected, cmd: cmd, desc: desc})
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.raw != "" {
			out = append(out, clampLineWidth(e.raw, cols))
			continue
		}
		lead := "  "
		if e.selected {
			lead = "› "
		}
		if e.desc == "" {
			out = append(out, clampLineWidth(lead+e.cmd, cols))
			continue
		}
		pad := strings.Repeat(" ", max(2, maxCmdW-tui.VisibleWidth(e.cmd)+2))
		out = append(out, clampLineWidth(lead+e.cmd+pad+e.desc, cols))
	}
	return out
}

// renderStructuredAutocompleteLocked renders PiG's structured fe.Autocomplete popup
// (slash commands or @-file search) in upstream Codex's compact format above the composer.
func (s *codexSession) renderStructuredAutocompleteLocked(ac *fe.Autocomplete, cols, maxRows int) []string {
	if ac == nil || len(ac.Items) == 0 || maxRows <= 0 {
		return nil
	}
	pal := s.paletteLocked()
	items := ac.Items
	selectedIdx := ac.Selected
	if ac.IsSlash {
		items, selectedIdx = reorderCodexSlashItems(ac.Items, ac.Selected)
		if len(items) == 0 {
			return nil
		}
	}
	limit := ac.MaxVisible
	if ac.IsSlash {
		// Upstream Codex displays up to 8 slash command rows
		// (codex-rs/tui/src/bottom_pane/command_popup.rs:MAX_POPUP_ROWS = 8).
		limit = 8
	} else if limit <= 0 || limit > 8 {
		limit = 8
	}
	if limit > maxRows {
		limit = maxRows
	}
	start := ac.FirstVisible
	if start < 0 {
		start = 0
	}
	if selectedIdx < start {
		start = selectedIdx
	}
	if selectedIdx >= start+limit {
		start = selectedIdx - limit + 1
	}
	if start+limit > len(items) {
		start = max(0, len(items)-limit)
	}
	end := min(len(items), start+limit)

	maxLabelW := 0
	labels := make([]string, end-start)
	for i := start; i < end; i++ {
		it := items[i]
		lbl := it.Label
		if lbl == "" {
			lbl = it.Value
		}
		if ac.IsSlash && !strings.HasPrefix(lbl, "/") {
			lbl = "/" + lbl
		}
		labels[i-start] = lbl
		if w := tui.VisibleWidth(lbl); w > maxLabelW {
			maxLabelW = w
		}
	}

	out := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		it := items[i]
		lbl := labels[i-start]
		selected := i == selectedIdx
		lead := "  "
		if selected {
			lead = s.style(pal.fgAccent+ansiBold, "› ")
		}
		styledLbl := lbl
		if selected {
			styledLbl = s.style(pal.fgPrimary+ansiBold, lbl)
		} else {
			styledLbl = s.style(pal.fgSubtle, lbl)
		}
		desc := codexSlashDescription(lbl, it.Description)
		if strings.TrimSpace(desc) == "" {
			out = append(out, clampLineWidth(lead+styledLbl, cols))
			continue
		}
		pad := strings.Repeat(" ", max(2, maxLabelW-tui.VisibleWidth(lbl)+2))
		out = append(out, clampLineWidth(lead+styledLbl+pad+s.style(ansiDim+pal.fgMuted, desc), cols))
	}
	return out
}

// codexSlashPopupOrder is the exact presentation order from
// codex-rs/tui/src/slash_command.rs:15-85, restricted to commands pig-codex provides.
var codexSlashPopupOrder = map[string]int{
	"model":        1,
	"permissions":  2,
	"skills":       3,
	"review":       4,
	"rename":       5,
	"new":          6,
	"resume":       7,
	"fork":         8,
	"init":         9,
	"compact":      10,
	"plan":         11,
	"agents":       12,
	"copy":         13,
	"export":       14,
	"diff":         15,
	"status":       16,
	"warnings":     17,
	"cd":           18,
	"pwd":          19,
	"debug-config": 20,
	"title":        21,
	"statusline":   22,
	"theme":        23,
	"mcp":          24,
	"plugins":      25,
	"logout":       26,
	"quit":         27,
	"exit":         28,
	"rollout":      29,
	"ps":           30,
	"stop":         31,
	"clear":        32,
}

func reorderCodexSlashItems(items []fe.AutocompleteItem, selected int) ([]fe.AutocompleteItem, int) {
	var selectedKey string
	if selected >= 0 && selected < len(items) {
		selectedKey = strings.TrimPrefix(strings.TrimSpace(items[selected].Value), "/")
		if selectedKey == "" {
			selectedKey = strings.TrimPrefix(strings.TrimSpace(items[selected].Label), "/")
		}
	}
	type ranked struct {
		item fe.AutocompleteItem
		rank int
	}
	kept := make([]ranked, 0, len(items))
	for _, it := range items {
		key := strings.TrimPrefix(strings.TrimSpace(it.Value), "/")
		if key == "" {
			key = strings.TrimPrefix(strings.TrimSpace(it.Label), "/")
		}
		if r, ok := codexSlashPopupOrder[key]; ok {
			kept = append(kept, ranked{item: it, rank: r})
		}
	}
	if len(kept) == 0 {
		return items, selected
	}
	for i := 1; i < len(kept); i++ {
		for j := i; j > 0 && kept[j].rank < kept[j-1].rank; j-- {
			kept[j], kept[j-1] = kept[j-1], kept[j]
		}
	}
	out := make([]fe.AutocompleteItem, len(kept))
	newSel := 0
	for i, r := range kept {
		out[i] = r.item
		key := strings.TrimPrefix(strings.TrimSpace(r.item.Value), "/")
		if key == "" {
			key = strings.TrimPrefix(strings.TrimSpace(r.item.Label), "/")
		}
		if key == selectedKey {
			newSel = i
		}
	}
	return out, newSel
}

// formatMentionPopupRows formats stock dock.below @-file mention lines to upstream's "› path" style.
func formatMentionPopupRows(lines []string, cols int) []string {
	var out []string
	for _, raw := range lines {
		plain := tui.StripTerminalSequences(raw)
		trimmed := strings.TrimSpace(plain)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "(") && strings.HasSuffix(trimmed, ")") && strings.Contains(trimmed, "/") {
			continue
		}
		if strings.HasPrefix(plain, "→ ") {
			out = append(out, clampLineWidth("› "+strings.TrimSpace(strings.TrimPrefix(plain, "→ ")), cols))
		} else if strings.HasPrefix(plain, "  ") {
			out = append(out, clampLineWidth("  "+strings.TrimSpace(strings.TrimPrefix(plain, "  ")), cols))
		} else {
			out = append(out, clampLineWidth(raw, cols))
		}
	}
	return out
}

func (s *codexSession) renderWorkingRowLocked(w fe.Working, cols int) string {
	pal := s.paletteLocked()
	frames := w.Frames
	if frames == nil {
		frames = defaultSpinnerFrames
	}
	spin := ""
	if len(frames) > 0 {
		spin = frames[s.spinnerTick%len(frames)] + " "
	}
	msg := strings.TrimSpace(w.Message)
	if msg == "" {
		msg = "Working"
	}
	elapsedSec := 0
	if !w.StartedAt.IsZero() {
		if d := time.Since(w.StartedAt); d > 0 {
			elapsedSec = int(d.Seconds())
		}
	} else if !s.workingSince.IsZero() {
		if d := time.Since(s.workingSince); d > 0 {
			elapsedSec = int(d.Seconds())
		}
	}
	meta := fmt.Sprintf(" (%ds • esc to interrupt)", elapsedSec)
	row := "  " + s.style(pal.fgAccent+ansiBold, spin) + s.style(pal.fgAccent, msg) + s.style(ansiDim+pal.fgMuted, meta)
	return tui.TruncateToWidth(row, cols, "…", false)
}

// renderQueuedMessagesLocked renders real steering and follow-up queued messages
// from CodexState in upstream pending_input_preview.rs format.
func (s *codexSession) renderQueuedMessagesLocked(cols, maxRows int) []string {
	if maxRows < 2 || (len(s.codexState.SteeringMessages) == 0 && len(s.codexState.FollowUpMessages) == 0) {
		return nil
	}
	pal := s.paletteLocked()
	var out []string
	if len(s.codexState.SteeringMessages) > 0 {
		out = append(out, clampLineWidth(s.style(ansiDim+pal.fgMuted, "• ")+s.style(pal.fgPrimary, "Messages to be submitted after next tool call"), cols))
		if len(out) < maxRows {
			out = append(out, clampLineWidth(s.style(ansiDim+pal.fgMuted, "  (press ")+s.style(ansiBold+pal.fgMuted, "esc")+s.style(ansiDim+pal.fgMuted, " to interrupt and send immediately)"), cols))
		}
		for _, msg := range s.codexState.SteeringMessages {
			if len(out) >= maxRows {
				break
			}
			out = append(out, clampLineWidth(s.style(ansiDim+pal.fgMuted, "  ↳ "+oneLine(msg)), cols))
		}
	}
	if len(s.codexState.FollowUpMessages) > 0 && len(out) < maxRows {
		if len(out) > 0 && len(out)+2 <= maxRows {
			out = append(out, "")
		}
		out = append(out, clampLineWidth(s.style(ansiDim+pal.fgMuted, "• ")+s.style(pal.fgPrimary, "Queued follow-up inputs"), cols))
		for _, msg := range s.codexState.FollowUpMessages {
			if len(out) >= maxRows {
				break
			}
			out = append(out, clampLineWidth(s.style(ansiDim+pal.fgMuted, "  ↳ ")+s.style(ansiDim+ansiItalic+pal.fgMuted, oneLine(msg)), cols))
		}
	}
	return out
}

func (s *codexSession) renderPlanCardLocked(cols, maxRows int) []string {
	if maxRows < 3 || len(s.codexState.Plan) == 0 {
		return nil
	}
	pal := s.paletteLocked()
	doneCount := 0
	for _, step := range s.codexState.Plan {
		if strings.EqualFold(step.Status, "completed") || strings.EqualFold(step.Status, "done") {
			doneCount++
		}
	}
	title := fmt.Sprintf("Plan (%d/%d) [Ctrl+P]", doneCount, len(s.codexState.Plan))
	if s.planCollapsed {
		return s.renderRoundedBox(cols, title, []string{s.style(pal.fgMuted, "collapsed — press Ctrl+P to expand")}, pal.fgBorder, pal.fgAccent+ansiBold)
	}

	maxBody := max(1, maxRows-2)
	body := make([]string, 0, min(len(s.codexState.Plan), maxBody))
	for i, step := range s.codexState.Plan {
		if len(body) >= maxBody {
			if len(body) > 0 {
				body[len(body)-1] = s.style(pal.fgMuted, fmt.Sprintf("… +%d more steps", len(s.codexState.Plan)-i+1))
			}
			break
		}
		body = append(body, s.formatPlanStepRow(step, pal))
	}
	return s.renderRoundedBox(cols, title, body, pal.fgBorder, pal.fgAccent+ansiBold)
}

func (s *codexSession) renderComposerLocked(ed fe.Editor, working *fe.Working, cols, maxRows int) (lines []string, cursorRow, cursorCol int, showCursor bool) {
	if maxRows < 3 {
		maxRows = 3
	}
	_ = working
	pal := s.paletteLocked()

	isShellMode := strings.HasPrefix(ed.Text, "!")
	promptGlyph := "› "
	promptStyle := pal.fgPrimary + ansiBold
	if isShellMode {
		promptGlyph = "! "
		promptStyle = pal.fgWarning + ansiBold
	}
	promptW := tui.VisibleWidth(promptGlyph)
	rightMargin := 1
	textAvail := max(1, cols-promptW-rightMargin)

	maxBodyRows := max(1, maxRows-2)
	body := make([]string, 0, maxBodyRows)

	if ed.Text == "" {
		_, diffSplit := s.activeDiffSelectorLocked()
		unfocused := s.agentsOpen || diffSplit
		ph := ed.Placeholder
		if ph == "" || strings.Contains(ph, "Ask Codex") {
			ph = "Ask PiG-Codex to do anything"
		}
		if unfocused {
			ph = ""
		}
		truncPh := tui.TruncateToWidth(ph, textAvail, "…", false)
		body = append(body, s.renderShadedBandRow(cols, pal.bgComposer, promptStyle, promptGlyph, ansiDim+pal.fgMuted, truncPh))
		cursorRow = 1
		cursorCol = promptW
		showCursor = ed.Sendable && !unfocused
	} else {
		rawLines := strings.Split(ed.Text, "\n")
		curLineIdx, curColUTF16 := cursorLineAndCol(ed.Text, ed.Cursor)
		startLine := 0
		if len(rawLines) > maxBodyRows {
			startLine = curLineIdx - maxBodyRows + 1
			if startLine < 0 {
				startLine = 0
			}
			if startLine+maxBodyRows > len(rawLines) {
				startLine = len(rawLines) - maxBodyRows
			}
		}
		endLine := min(len(rawLines), startLine+maxBodyRows)
		for i := startLine; i < endLine; i++ {
			leadText := strings.Repeat(" ", promptW)
			leadStyle := ""
			if i == 0 {
				leadText = promptGlyph
				leadStyle = promptStyle
			}
			lineText := rawLines[i]
			if i == 0 && isShellMode {
				lineText = strings.TrimPrefix(lineText, "!")
			}
			disp := formatPastePlaceholders(lineText, ed.Pastes)
			if tui.VisibleWidth(disp) > textAvail {
				disp = tui.TruncateToWidth(disp, textAvail, "…", false)
			}
			body = append(body, s.renderShadedBandRow(cols, pal.bgComposer, leadStyle, leadText, pal.fgPrimary, disp))
			if i == curLineIdx {
				prefixText := utf16Prefix(lineText, curColUTF16)
				visOff := tui.VisibleWidth(prefixText)
				if visOff > textAvail-1 {
					visOff = textAvail - 1
				}
				cursorRow = 1 + (i - startLine)
				cursorCol = promptW + visOff
				showCursor = ed.Sendable
			}
		}
	}

	padRow := s.renderShadedEmptyRow(cols, pal.bgComposer)
	band := make([]string, 0, len(body)+2)
	band = append(band, padRow)
	band = append(band, body...)
	band = append(band, padRow)
	return band, cursorRow, cursorCol, showCursor
}

var pasteMarkerRe = regexp.MustCompile(`\[paste #(\d+)[^\]]*\]`)

// formatPastePlaceholders normalizes PiG's "[paste #N ...]" markers into
// upstream Codex's "[Pasted Content N chars]" placeholder using real Paste data.
func formatPastePlaceholders(line string, pastes map[int]string) string {
	if len(pastes) == 0 || !strings.Contains(line, "[paste #") {
		return line
	}
	return pasteMarkerRe.ReplaceAllStringFunc(line, func(match string) string {
		sub := pasteMarkerRe.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		id, err := strconv.Atoi(sub[1])
		if err != nil {
			return match
		}
		content, ok := pastes[id]
		if !ok {
			return match
		}
		return fmt.Sprintf("[Pasted Content %d chars]", len([]rune(content)))
	})
}

func (s *codexSession) renderShadedEmptyRow(cols int, bg string) string {
	if s.noColor || bg == "" {
		return ""
	}
	return bg + strings.Repeat(" ", cols) + ansiReset
}

func (s *codexSession) renderShadedBandRow(cols int, bg, leadStyle, leadText, textStyle, text string) string {
	if s.noColor || bg == "" {
		return tui.TruncateToWidth(leadText+text, cols, "…", false)
	}
	var b strings.Builder
	b.WriteString(bg)
	if leadStyle != "" {
		b.WriteString(leadStyle)
	}
	b.WriteString(leadText)
	b.WriteString(ansiReset)
	b.WriteString(bg)
	if textStyle != "" {
		b.WriteString(textStyle)
	}
	b.WriteString(text)
	used := tui.VisibleWidth(leadText) + tui.VisibleWidth(text)
	if used < cols {
		b.WriteString(ansiReset)
		b.WriteString(bg)
		b.WriteString(strings.Repeat(" ", cols-used))
	}
	b.WriteString(ansiReset)
	return b.String()
}

func (s *codexSession) renderShortcutsDrawerLocked(cols, maxRows int) []string {
	if maxRows < 3 {
		return nil
	}
	pal := s.paletteLocked()
	// Port of codex-rs/tui/src/bottom_pane/shortcut_overlay.rs:192-290, 322-503
	// and codex-rs/tui/src/shortcut_help.rs:38-100.
	type shortcutEntry struct {
		key    string
		action string
	}
	type shortcutGroup struct {
		title   string
		entries []shortcutEntry
	}
	groups := [3]shortcutGroup{
		{
			title: "Compose",
			entries: []shortcutEntry{
				{"/", "Commands"},
				{"@", "Mention files"},
				{"!", "Shell command"},
				{"⌃j", "New line"},
				{"⌃v", "Paste image"},
				{"⌃g", "External editor"},
				{"⌃r", "Search history"},
				{"esc esc", "Edit last message"},
			},
		},
		{
			title: "Session",
			entries: []shortcutEntry{
				{"tab", "Queue message"},
				{"⇧tab", "Change mode"},
				{"⌥,", "Less reasoning"},
				{"⌥.", "More reasoning"},
				{"f8", "Voice"},
				{"←", "Agents (empty prompt)"},
				{"⌥← / ⌥→", "Subagents (empty prompt)"},
				{"f4", "Inspect activity"},
				{"⌃c", "Interrupt"},
			},
		},
		{
			title: "Transcript (open first)",
			entries: []shortcutEntry{
				{"⌃t", "Open transcript"},
				{"f3", "Find text"},
				{"pgup / pgdn", "Scroll"},
				{"⌃space", "Start selection"},
				{"⌃home / ⌃end", "Top / latest"},
				{"⇧⌥, / ⇧⌥.", "Top / latest"},
			},
		},
	}

	formatGroup := func(g shortcutGroup) ([]string, int) {
		keyW := 0
		for _, e := range g.entries {
			if w := tui.VisibleWidth(e.key); w > keyW {
				keyW = w
			}
		}
		plainLines := make([]string, 0, len(g.entries)+1)
		styledLines := make([]string, 0, len(g.entries)+1)
		plainLines = append(plainLines, g.title)
		styledLines = append(styledLines, s.style(pal.fgPrimary+ansiBold, g.title))
		for _, e := range g.entries {
			pad := strings.Repeat(" ", max(0, keyW-tui.VisibleWidth(e.key))+2)
			plainLines = append(plainLines, e.key+pad+e.action)
			styledLines = append(styledLines, s.style(pal.fgAccent, e.key)+pad+s.style(pal.fgPrimary, e.action))
		}
		maxW := 0
		for _, pl := range plainLines {
			if w := tui.VisibleWidth(pl); w > maxW {
				maxW = w
			}
		}
		return styledLines, maxW
	}

	var colLines [3][]string
	var colW [3]int
	for i, g := range groups {
		colLines[i], colW[i] = formatGroup(g)
	}

	const colGap = 4
	avail := max(1, cols-2)
	var body []string
	mergeCols := func(colsSlice [][]string, widths []int) []string {
		h := 0
		for _, c := range colsSlice {
			if len(c) > h {
				h = len(c)
			}
		}
		res := make([]string, 0, h)
		for r := range h {
			var b strings.Builder
			b.WriteString("  ")
			for ci, c := range colsSlice {
				cell := ""
				if r < len(c) {
					cell = c[r]
				}
				b.WriteString(cell)
				if ci+1 < len(colsSlice) {
					pad := max(0, widths[ci]-tui.VisibleWidth(cell)) + colGap
					b.WriteString(strings.Repeat(" ", pad))
				}
			}
			res = append(res, clampLineWidth(b.String(), cols))
		}
		return res
	}

	if colW[0]+colW[1]+colW[2]+colGap*2 <= avail {
		body = mergeCols(colLines[:], colW[:])
	} else if colW[0]+colGap+max(colW[1], colW[2]) <= avail {
		right := make([]string, 0, len(colLines[1])+1+len(colLines[2]))
		right = append(right, colLines[1]...)
		right = append(right, "")
		right = append(right, colLines[2]...)
		body = mergeCols([][]string{colLines[0], right}, []int{colW[0], max(colW[1], colW[2])})
	} else {
		for i, c := range colLines {
			if i > 0 {
				body = append(body, "")
			}
			for _, ln := range c {
				body = append(body, clampLineWidth("  "+ln, cols))
			}
		}
	}

	heading := clampLineWidth("  "+s.style(pal.fgPrimary+ansiBold, "Keyboard shortcuts")+s.style(pal.fgMuted, "  ·  Tab: Keyboard"), cols)
	footer := clampLineWidth("  "+s.style(pal.fgAccent, "/keymap")+s.style(pal.fgMuted, " customize"), cols)
	lines := make([]string, 0, len(body)+4)
	lines = append(lines, heading, "")
	lines = append(lines, body...)
	lines = append(lines, "", footer)

	// Clamp height matching shortcut_overlay.rs:491-501.
	if len(lines) > maxRows && maxRows > 0 {
		bodyBudget := max(0, maxRows-1)
		if bodyBudget > 1 {
			lines = lines[:bodyBudget-1]
			lines = append(lines, clampLineWidth("  "+s.style(ansiDim+pal.fgMuted, "… resize to see all"), cols))
		} else {
			lines = lines[:0]
		}
		lines = append(lines, footer)
	}
	return lines
}

func (s *codexSession) renderWarningsDrawerLocked(cols, maxRows int) []string {
	if maxRows < 3 {
		return nil
	}
	pal := s.paletteLocked()
	warns := s.activeWarningsLocked()
	out := make([]string, 0, min(maxRows, 6))
	if len(warns) == 0 {
		out = append(out, s.renderShadedBandRow(cols, pal.bgDrawer, pal.fgWarning+ansiBold, "  Warnings · 0 of 0", ansiDim+pal.fgMuted, "  (Esc or F2 to close)"))
		out = append(out, s.renderShadedBandRow(cols, pal.bgDrawer, "", "  ", pal.fgMuted, "No active warnings."))
		out = append(out, s.renderShadedEmptyRow(cols, pal.bgDrawer))
		return out
	}
	idx := s.warningIndex
	if idx < 0 || idx >= len(warns) {
		idx = 0
	}
	header := fmt.Sprintf("  Warnings · %d of %d", idx+1, len(warns))
	hint := "  ←/→ cycle · k keep & next · Esc dismiss"
	if len(warns) == 1 {
		hint = "  k keep · Esc dismiss"
	}
	out = append(out, s.renderShadedBandRow(cols, pal.bgDrawer, pal.fgWarning+ansiBold, header, ansiDim+pal.fgMuted, hint))

	avail := max(4, cols-4)
	wrapped := tui.WrapTextWithAnsi(warns[idx], avail)
	maxBody := max(1, maxRows-2)
	if len(wrapped) > maxBody {
		wrapped = wrapped[:maxBody]
	}
	for i, wl := range wrapped {
		leadStyle := pal.fgWarning
		leadText := "  ⚠ "
		if i > 0 {
			leadStyle = ""
			leadText = "    "
		}
		out = append(out, s.renderShadedBandRow(cols, pal.bgDrawer, leadStyle, leadText, pal.fgPrimary, tui.TruncateToWidth(wl, avail, "…", false)))
	}
	out = append(out, s.renderShadedEmptyRow(cols, pal.bgDrawer))
	return out
}

func cursorLineAndCol(text string, cursorUTF16 int) (lineIdx, colUTF16 int) {
	if cursorUTF16 < 0 {
		cursorUTF16 = 0
	}
	pos := 0
	for _, r := range text {
		if pos >= cursorUTF16 {
			break
		}
		units := 1
		if r > 0xFFFF {
			units = 2
		}
		if r == '\n' {
			lineIdx++
			colUTF16 = 0
		} else {
			colUTF16 += units
		}
		pos += units
	}
	return lineIdx, colUTF16
}

func utf16Prefix(s string, units int) string {
	if units <= 0 {
		return ""
	}
	encoded := utf16.Encode([]rune(s))
	if units >= len(encoded) {
		return s
	}
	return string(utf16.Decode(encoded[:units]))
}

func isCodexApprovalSelector(sel fe.Selector) bool {
	t := strings.TrimSpace(sel.Title)
	return strings.HasPrefix(t, "Would you like to run the following command?") ||
		strings.HasPrefix(t, "Would you like to make the following edits?") ||
		strings.HasPrefix(t, "Would you like to grant these permissions?") ||
		strings.HasPrefix(t, "Do you want to approve network access")
}

func isCodexBorderlessPicker(sel fe.Selector) bool {
	t := strings.TrimSpace(sel.Title)
	return t == "Skills" || strings.HasPrefix(t, "Skills\n") ||
		t == "Select a review preset" ||
		t == "Update Model Permissions"
}

func isCodexModelSelector(sel fe.Selector) bool {
	t := strings.TrimSpace(sel.Title)
	return t == "Select model" || t == "Select Model and Effort" || strings.HasPrefix(t, "Select Model")
}

func isCodexThemeSelector(sel fe.Selector) bool {
	t := strings.TrimSpace(sel.Title)
	return t == "Select Syntax Theme" || strings.HasPrefix(t, "Select Syntax Theme\n")
}
func isCodexStatusSelector(sel fe.Selector) bool {
	t := strings.TrimSpace(sel.Title)
	return t == "Session status" || strings.HasPrefix(t, "Session status\n")
}

func isCodexStatuslineSelector(sel fe.Selector) bool {
	t := strings.TrimSpace(sel.Title)
	return t == "Configure Status Line" || strings.HasPrefix(t, "Configure Status Line\n") ||
		t == "Configure Terminal Title" || strings.HasPrefix(t, "Configure Terminal Title\n")
}

func isCodexDiffSelector(sel fe.Selector) bool {
	return strings.TrimSpace(sel.Title) == "Diff"
}

func isCodexFolderTrustSelector(sel fe.Selector) bool {
	t := strings.TrimSpace(sel.Title)
	return t == "Folder access" || strings.HasPrefix(t, "Folder access\n")
}

func (s *codexSession) activeDiffSelectorLocked() (fe.Selector, bool) {
	for _, n := range s.nodes[fe.RegionDock] {
		if sel, ok := n.Node.(fe.Selector); ok && isCodexDiffSelector(sel) {
			return sel, true
		}
	}
	return fe.Selector{}, false
}

func (s *codexSession) activeFolderTrustSelectorLocked() (fe.Selector, bool) {
	for _, n := range s.nodes[fe.RegionDock] {
		if sel, ok := n.Node.(fe.Selector); ok && isCodexFolderTrustSelector(sel) {
			return sel, true
		}
	}
	return fe.Selector{}, false
}

func isCodexPluginsSelector(sel fe.Selector) bool {
	t := strings.TrimSpace(sel.Title)
	return t == "Plugins" || strings.HasPrefix(t, "Plugins\n")
}

func isCodexWarningsSelector(sel fe.Selector) bool {
	return strings.TrimSpace(sel.Title) == "Warnings"
}

func isCodexResumeSelector(sel fe.Selector) bool {
	t := strings.TrimSpace(sel.Title)
	return strings.HasPrefix(t, "Resume Session") || t == "Resume a previous session"
}

func (s *codexSession) activeResumeSelectorLocked() (fe.Selector, bool) {
	for _, n := range s.nodes[fe.RegionDock] {
		if sel, ok := n.Node.(fe.Selector); ok && isCodexResumeSelector(sel) {
			return sel, true
		}
	}
	return fe.Selector{}, false
}

// codexSlashDescription normalizes PiG built-in slash command descriptions to match
// upstream codex-rs/tui/src/slash_command.rs:95-165 for commands Codex defines.
// PiG-only commands (such as /login) keep PiG's own description verbatim.
func codexSlashDescription(cmd, desc string) string {
	switch strings.TrimPrefix(strings.TrimSpace(cmd), "/") {
	case "model":
		return "choose what model and reasoning effort to use"
	case "export":
		return "export the conversation as markdown"
	case "copy":
		return "copy the last response or part of it"
	case "fork":
		return "fork the current chat"
	case "logout":
		return "log out of Codex"
	case "new":
		return "start a new chat during a conversation"
	case "resume":
		return "resume a saved chat"
	default:
		return desc
	}
}
func (s *codexSession) renderApprovalSelectorLocked(sel fe.Selector, cols, maxRows int) []string {
	pal := s.paletteLocked()
	titleLines := strings.Split(strings.TrimSpace(sel.Title), "\n")
	heading := titleLines[0]
	extraHeader := titleLines[1:]

	var out []string
	out = append(out, clampLineWidth("  "+s.style(pal.fgPrimary+ansiBold, heading), cols))
	out = append(out, "")

	innerAvail := max(4, cols-4)
	for _, raw := range extraHeader {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, "Reason:"):
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "Reason:"))
			out = append(out, clampLineWidth("  "+s.style(pal.fgSubtle, "Reason: ")+s.style(ansiItalic+pal.fgPrimary, rest), cols))
		case strings.HasPrefix(trimmed, "Permission rule:"):
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "Permission rule:"))
			out = append(out, clampLineWidth("  "+s.style(pal.fgSubtle, "Permission rule: ")+s.style(pal.fgAccent, rest), cols))
		case strings.HasPrefix(trimmed, "$ "):
			out = append(out, clampLineWidth("  "+s.style(pal.fgPrimary+ansiBold, trimmed), cols))
		case strings.HasPrefix(trimmed, "+") || strings.HasPrefix(trimmed, "-") || strings.HasPrefix(trimmed, "@@"):
			out = append(out, clampLineWidth("  "+s.styleDiffLine(raw, pal, innerAvail), cols))
		default:
			out = append(out, clampLineWidth("  "+s.style(pal.fgSubtle, raw), cols))
		}
	}
	if sel.Description != "" {
		for _, dl := range strings.Split(sel.Description, "\n") {
			if strings.TrimSpace(dl) != "" {
				out = append(out, clampLineWidth("  "+s.style(pal.fgSubtle, dl), cols))
			}
		}
	}
	out = append(out, "")

	for _, it := range sel.Items {
		marker := "  "
		style := pal.fgSubtle
		if it.ID == sel.Selected {
			marker = s.style(pal.fgAccent+ansiBold, "› ")
			style = pal.fgPrimary + ansiBold
		}
		// Wrap multi-column picker rows ("1. Label  Description") at the
		// description column when wider than cols, matching upstream
		// codex-rs/tui/src/bottom_pane/list_selection_view.rs.
		if idx := strings.Index(it.Label, "  "); idx > 0 && isCodexBorderlessPicker(sel) && tui.VisibleWidth(marker+it.Label) > cols {
			leftPart := it.Label[:idx]
			descPart := strings.TrimSpace(it.Label[idx+2:])
			indentCol := 2 + tui.VisibleWidth(leftPart) + 2
			descAvail := max(10, cols-indentCol)
			wrapped := tui.WrapTextWithAnsi(descPart, descAvail)
			for wi, wl := range wrapped {
				if wi == 0 {
					out = append(out, clampLineWidth(marker+s.style(style, leftPart+"  "+wl), cols))
				} else {
					out = append(out, clampLineWidth(strings.Repeat(" ", indentCol)+s.style(pal.fgSubtle, wl), cols))
				}
			}
			continue
		}
		out = append(out, clampLineWidth(marker+s.style(style, it.Label), cols))
	}
	out = append(out, "")
	hint := sel.Status
	if strings.TrimSpace(hint) == "" {
		if isCodexBorderlessPicker(sel) {
			hint = "enter select · esc back"
		} else {
			hint = "Press enter to confirm or esc to cancel"
		}
	}
	out = append(out, clampLineWidth("  "+s.style(ansiDim+pal.fgMuted, hint), cols))

	if len(out) > maxRows && maxRows > 0 {
		out = out[:maxRows]
	}
	return out
}

// renderStatusCardSelectorLocked renders upstream Codex's tabbed Session status card
// (codex-rs/tui/src/chatwidget/status_view.rs:209-392, status/card.rs:716-908).
func (s *codexSession) renderStatusCardSelectorLocked(sel fe.Selector, cols, maxRows int) []string {
	pal := s.paletteLocked()
	ver := "v" + s.codexState.Version
	if ver == "v" {
		ver = "v0.1.0"
	}
	titleLeft := "  " + s.style(pal.fgAccent, ">_ ") + s.style(pal.fgPrimary+ansiBold, "Session status")
	verStyled := s.style(ansiDim+pal.fgMuted, ver)
	gap := max(2, cols-tui.VisibleWidth(titleLeft)-tui.VisibleWidth(verStyled))
	header := clampLineWidth(titleLeft+strings.Repeat(" ", gap)+verStyled, cols)

	tabs := clampLineWidth(
		"   "+s.style(pal.fgPrimary+ansiBold, "Overview")+"   "+s.style(pal.fgMuted, "Configuration")+"   "+s.style(pal.fgMuted, "Session"),
		cols,
	)

	out := []string{header, "", tabs, ""}
	for _, it := range sel.Items {
		out = append(out, clampLineWidth("  "+s.style(pal.fgPrimary, it.Label), cols))
	}
	out = append(out, "", "", "", "", clampLineWidth("  "+s.style(ansiDim+pal.fgMuted, "←/→ tabs · ↑/↓/j/k select · c copy all · esc close"), cols), "")
	if len(out) > maxRows && maxRows > 0 {
		out = out[:maxRows]
	}
	return out
}

// renderStatuslineSelectorLocked renders upstream Codex's Configure Status Line picker
// (codex-rs/tui/src/bottom_pane/status_line_setup.rs:354-410).
func (s *codexSession) renderStatuslineSelectorLocked(sel fe.Selector, cols, maxRows int) []string {
	pal := s.paletteLocked()
	titleLines := strings.Split(strings.TrimSpace(sel.Title), "\n")
	heading := titleLines[0]
	isTitle := heading == "Configure Terminal Title"
	sub := "Select which items to display in the status line."
	if isTitle {
		sub = "Select which items to display in the terminal title."
	}
	if len(titleLines) > 1 && strings.TrimSpace(titleLines[1]) != "" {
		sub = titleLines[1]
	}
	out := []string{
		clampLineWidth("  "+s.style(pal.fgPrimary+ansiBold, heading), cols),
		clampLineWidth("  "+s.style(pal.fgSubtle, sub), cols),
		"",
		clampLineWidth("  "+s.style(pal.fgMuted, "Type to search"), cols),
		"",
	}
	itemCap := 8
	if !isTitle {
		// Account for the separator row after "Use theme colors" so total visible rows match upstream (8).
		itemCap = 7
	}
	maxItems := max(1, min(itemCap, min(len(sel.Items), maxRows-len(out)-3)))
	for i := range maxItems {
		it := sel.Items[i]
		marker := "  "
		style := pal.fgSubtle
		if it.ID == sel.Selected {
			marker = s.style(pal.fgAccent+ansiBold, "› ")
			style = pal.fgPrimary + ansiBold
		}
		out = append(out, clampLineWidth(marker+s.style(style, it.Label), cols))
		if !isTitle && i == 0 && len(sel.Items) > 1 {
			out = append(out, clampLineWidth("  "+s.style(pal.fgBorder, "───────────────────────"), cols))
		}
	}
	if len(sel.Items) > maxItems {
		out = append(out, clampLineWidth(s.style(pal.fgMuted, "↓"), cols))
	}
	if isTitle {
		projName := filepath.Base(s.effectiveCwdLocked())
		if projName == "" || projName == "." || projName == string(filepath.Separator) {
			projName = s.relativizeCwdLocked(s.effectiveCwdLocked())
		}
		out = append(out, clampLineWidth("  "+s.style(pal.fgSubtle, "[ ! ] Action Required | thread name | "+projName), cols))
	} else if preview := strings.Join(s.renderStatuslinePreviewSegmentsLocked(), " · "); preview != "" {
		out = append(out, clampLineWidth("  "+s.style(pal.fgSubtle, preview), cols))
	}
	out = append(out, clampLineWidth("  "+s.style(ansiDim+pal.fgMuted, "space toggle · ←/→ reorder · enter save · esc cancel"), cols))
	if len(out) > maxRows && maxRows > 0 {
		out = out[:maxRows]
	}
	return out
}

// renderDiffSidePaneLocked renders Codex's right-docked /diff sidebar pane
// (codex-rs/tui/src/app/sidebar_document/diff.rs).
func (s *codexSession) renderDiffSidePaneLocked(sel fe.Selector, width, rows int) []string {
	pal := s.paletteLocked()
	out := make([]string, rows)
	if width <= 0 || rows <= 0 {
		return out
	}
	// Row 0 header: " Diff       ×  ...  +  ›"
	leftHdr := " " + s.style(pal.fgPrimary+ansiBold, "Diff") + "       " + s.style(pal.fgMuted, "×")
	rightHdr := s.style(pal.fgMuted, "+  ›")
	gap := width - tui.VisibleWidth(leftHdr) - tui.VisibleWidth(rightHdr) - 2
	if gap < 1 {
		out[0] = clampLineWidth(leftHdr, width)
	} else {
		out[0] = clampLineWidth(leftHdr+strings.Repeat(" ", gap)+rightHdr, width)
	}
	// Body rows (word-wrapped to pane width - 1) in rows [1 .. rows-1).
	bodyW := max(4, width-1)
	var wrapped []string
	for _, item := range sel.Items {
		for _, wl := range tui.WrapTextWithAnsi(item.Label, bodyW) {
			wrapped = append(wrapped, " "+s.styleDiffLine(wl, pal, bodyW))
		}
	}
	bodyBudget := max(0, rows-2)
	for i := 0; i < len(wrapped) && i < bodyBudget; i++ {
		out[1+i] = clampLineWidth(wrapped[i], width)
	}
	// Footer row at bottom of side pane.
	if rows >= 2 {
		out[rows-1] = clampLineWidth(" "+s.style(ansiDim+pal.fgMuted, "esc close · ↑/↓ read · f3 find …"), width)
	}
	return out
}

// renderDiffSelectorLocked renders Codex's /diff panel in narrow viewports.
func (s *codexSession) renderDiffSelectorLocked(sel fe.Selector, cols, maxRows int) []string {
	pal := s.paletteLocked()
	out := []string{
		clampLineWidth("  "+s.style(pal.fgPrimary+ansiBold, "Diff")+"       "+s.style(pal.fgMuted, "×"), cols),
	}
	bodyBudget := max(1, maxRows-2)
	for i := 0; i < len(sel.Items) && i < bodyBudget; i++ {
		out = append(out, clampLineWidth("  "+s.styleDiffLine(sel.Items[i].Label, pal, max(4, cols-2)), cols))
	}
	out = append(out, clampLineWidth("  "+s.style(ansiDim+pal.fgMuted, "esc close · ↑/↓ read · f3 find …"), cols))
	return out
}

// renderFolderTrustScreenLocked renders Codex's Folder access trust onboarding
// prompt (codex-rs/tui/src/onboarding/trust_directory.rs:58-220).
func (s *codexSession) renderFolderTrustScreenLocked(sel fe.Selector, cols, rows int) []string {
	pal := s.paletteLocked()
	out := make([]string, rows)
	if cols <= 0 || rows <= 0 {
		return out
	}
	var lines []string
	lines = append(lines, "")
	var rawLines []string
	rawLines = append(rawLines, strings.Split(sel.Title, "\n")...)
	if strings.TrimSpace(sel.Description) != "" {
		rawLines = append(rawLines, strings.Split(sel.Description, "\n")...)
	}
	// Fallback to s.codexState.Cwd + Codex disclosure if host stripped multiline title.
	if len(rawLines) <= 1 {
		if s.codexState.Cwd != "" {
			rawLines = append(rawLines, s.codexState.Cwd)
		}
		rawLines = append(rawLines,
			"",
			"Trust this folder? Codex can read, edit, and run files here, subject to your permission settings. Folder settings can run code automatically, even without a model request. Continue only if you trust these files. Your trust decision will be saved.",
		)
	}
	bodyW := max(10, cols-4)
	for i, raw := range rawLines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			lines = append(lines, "")
			continue
		}
		switch {
		case i == 0:
			lines = append(lines, "  "+s.style(pal.fgPrimary+ansiBold, trimmed))
		case i == 1:
			lines = append(lines, "  "+s.style(ansiDim+pal.fgMuted, centerTruncatePath(trimmed, bodyW)))
		case strings.HasPrefix(trimmed, "Note: "):
			for _, wl := range tui.WrapTextWithAnsi(trimmed, bodyW) {
				lines = append(lines, "  "+s.style(pal.fgWarning, wl))
			}
		case strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "~"):
			lines = append(lines, "  "+s.style(ansiDim+pal.fgMuted, centerTruncatePath(trimmed, bodyW)))
		default:
			for _, wl := range tui.WrapTextWithAnsi(trimmed, bodyW) {
				lines = append(lines, "  "+s.style(pal.fgPrimary, wl))
			}
		}
	}
	lines = append(lines, "")
	for idx, it := range sel.Items {
		selected := it.ID == sel.Selected
		lead := "  "
		style := pal.fgPrimary
		if selected {
			lead = s.style(pal.fgAccent+ansiBold, "› ")
			style = pal.fgAccent + ansiBold
		}
		lines = append(lines, lead+s.style(style, fmt.Sprintf("%d. %s", idx+1, it.Label)))
	}
	lines = append(lines, "")
	lines = append(lines, "  "+s.style(pal.fgPrimary, "enter")+s.style(ansiDim+pal.fgMuted, " continue · ")+s.style(pal.fgPrimary, "esc")+s.style(ansiDim+pal.fgMuted, " back · ")+s.style(pal.fgPrimary, "⌃c")+s.style(ansiDim+pal.fgMuted, " quit"))

	for i := 0; i < len(lines) && i < rows; i++ {
		out[i] = clampLineWidth(lines[i], cols)
	}
	return out
}

// centerTruncatePath mirrors codex-rs/tui/src/text_formatting.rs:107-315 center_truncate_path:
// truncates by path segments keeping leading and trailing segments with a single '…'
// segment between them whenever possible.
func centerTruncatePath(path string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	if tui.VisibleWidth(path) <= maxWidth {
		return path
	}
	if maxWidth <= 3 {
		return tui.TruncateToWidth(path, maxWidth, "", false)
	}
	sep := string(os.PathSeparator)
	if !strings.Contains(path, sep) && strings.Contains(path, "/") {
		sep = "/"
	}
	if strings.Contains(path, sep) {
		hasLeading := strings.HasPrefix(path, sep)
		trimmed := strings.Trim(path, sep)
		rawSegs := strings.Split(trimmed, sep)
		segs := make([]string, 0, len(rawSegs))
		for _, seg := range rawSegs {
			if seg != "" {
				segs = append(segs, seg)
			}
		}
		n := len(segs)
		if n >= 3 {
			assemble := func(left, right int) string {
				var b strings.Builder
				if hasLeading {
					b.WriteString(sep)
				}
				for i := range left {
					if i > 0 {
						b.WriteString(sep)
					}
					b.WriteString(segs[i])
				}
				if left+right < n {
					if left > 0 {
						b.WriteString(sep)
					}
					b.WriteString("…")
				}
				for i := n - right; i < n; i++ {
					if b.Len() > 0 && !strings.HasSuffix(b.String(), sep) {
						b.WriteString(sep)
					}
					b.WriteString(segs[i])
				}
				return b.String()
			}
			// Upstream prioritizes keeping >= min(2, n-1) trailing segments, then
			// maximizing left segments, then right segments (text_formatting.rs:197-220).
			desiredSuffix := min(2, n-1)
			type pair struct{ l, r int }
			var prio, fallback []pair
			for l := n; l >= 1; l-- {
				minR := 1
				if l == n {
					minR = 0
				}
				for r := n - l; r >= minR; r-- {
					if r >= desiredSuffix {
						prio = append(prio, pair{l, r})
					} else {
						fallback = append(fallback, pair{l, r})
					}
				}
			}
			for _, p := range append(prio, fallback...) {
				cand := assemble(p.l, p.r)
				if tui.VisibleWidth(cand) <= maxWidth {
					return cand
				}
			}
		}
	}
	runes := []rune(path)
	if len(runes) <= maxWidth {
		return path
	}
	leftLen := (maxWidth - 1) / 2
	rightLen := maxWidth - 1 - leftLen
	return string(runes[:leftLen]) + "…" + string(runes[len(runes)-rightLen:])
}

// renderPluginsSelectorLocked renders upstream Codex's tabbed Plugins browser
// (codex-rs/tui/src/chatwidget/plugin_catalog.rs:747-771).
func (s *codexSession) renderPluginsSelectorLocked(sel fe.Selector, cols, maxRows int) []string {
	pal := s.paletteLocked()
	titleLines := strings.Split(strings.TrimSpace(sel.Title), "\n")
	sub1 := "Browse plugins from available marketplaces."
	sub2 := "Installed 0 of 0 available plugins."
	if len(titleLines) > 1 {
		sub1 = titleLines[1]
	}
	if len(titleLines) > 2 {
		sub2 = titleLines[2]
	}
	out := []string{
		clampLineWidth("  "+s.style(pal.fgPrimary+ansiBold, "Plugins"), cols),
		clampLineWidth("  "+s.style(pal.fgSubtle, sub1), cols),
		clampLineWidth("  "+s.style(pal.fgSubtle, sub2), cols),
		"",
		clampLineWidth("   "+s.style(pal.fgPrimary+ansiBold, "All Plugins")+"   "+s.style(pal.fgMuted, "Installed (0)   OpenAI Curated   Workspace   Shared with me   Add Marketplace"), cols),
		"",
		clampLineWidth("  "+s.style(pal.fgMuted, "Type to search plugins"), cols),
		"",
	}
	for _, it := range sel.Items {
		marker := "  "
		style := pal.fgSubtle
		if it.ID == sel.Selected {
			marker = s.style(pal.fgAccent+ansiBold, "› ")
			style = pal.fgPrimary + ansiBold
		}
		out = append(out, clampLineWidth(marker+s.style(style, it.Label), cols))
	}
	for len(out)+1 < min(maxRows, 18) {
		out = append(out, "")
	}
	out = append(out, clampLineWidth("  "+s.style(ansiDim+pal.fgMuted, "←/→ tabs · enter details · tab toggle · esc close"), cols))
	if len(out) > maxRows && maxRows > 0 {
		out = out[:maxRows]
	}
	return out
}

// renderWarningsSelectorLocked renders upstream Codex's Warnings overlay panel
// (codex-rs/tui/src/bottom_pane/warnings_view_render.rs:17-105).
func (s *codexSession) renderWarningsSelectorLocked(sel fe.Selector, cols, maxRows int) []string {
	return s.renderWarningsViewLocked(&sel, cols, maxRows)
}

// renderWarningsViewLocked renders the 12-row bottom-pane Warnings view shared
// by `/warnings` and `F2` (codex-rs/tui/src/bottom_pane/warnings_view_render.rs:17-105).
func (s *codexSession) renderWarningsViewLocked(sel *fe.Selector, cols, maxRows int) []string {
	pal := s.paletteLocked()
	warns := s.activeWarningsLocked()
	total := len(warns)
	if total == 0 && sel != nil && len(sel.Items) > 0 && sel.Items[0].Label != "No warnings" {
		total = len(sel.Items)
	}
	idx := s.warningIndex
	if idx < 0 || idx >= total {
		idx = 0
	}
	header := "Warnings"
	if total > 0 {
		header = fmt.Sprintf("Warnings · %d of %d · Startup", idx+1, total)
	}
	const contentRows = 10 // WARNING_PANEL_CONTENT_ROWS (warnings_view_render.rs:17)
	panelHeight := contentRows + 2
	if maxRows > 0 && panelHeight > maxRows {
		panelHeight = max(3, maxRows)
	}
	out := make([]string, 0, panelHeight)
	out = append(out, clampLineWidth("  "+s.style(pal.fgPrimary+ansiBold, header), cols))
	if panelHeight > 3 {
		out = append(out, "")
	}
	var bodyLines []string
	if len(warns) > 0 {
		bodyLines = tui.WrapTextWithAnsi(warns[idx], max(4, cols-4))
	} else if sel != nil && len(sel.Items) > 0 {
		bodyLines = tui.WrapTextWithAnsi(sel.Items[0].Label, max(4, cols-4))
	} else {
		bodyLines = []string{"No warnings"}
	}
	bodyBudget := max(1, panelHeight-3)
	for i := range bodyBudget {
		if i < len(bodyLines) {
			style := pal.fgPrimary
			if total == 0 {
				style = pal.fgSubtle
			}
			out = append(out, clampLineWidth("  "+s.style(style, bodyLines[i]), cols))
		} else {
			out = append(out, "")
		}
	}
	footerHint := "k keep & next · esc dismiss & close · ⌃o copy"
	if total > 1 {
		footerHint = "k keep & next · esc dismiss & close · ⌃o copy · ←/→ warning"
	}
	out = append(out, clampLineWidth("  "+s.style(ansiDim+pal.fgMuted, footerHint), cols))
	return out
}

func isCodexConfigSelector(sel fe.Selector) bool {
	t := strings.TrimSpace(sel.Title)
	return t == "Configuration" || strings.HasPrefix(t, "Configuration\n")
}

// renderConfigSelectorLocked renders upstream Codex's /config panel
// (codex-rs/tui/src/config_panel/render.rs:424-464).
func (s *codexSession) renderConfigSelectorLocked(sel fe.Selector, cols, maxRows int) []string {
	pal := s.paletteLocked()
	out := []string{
		clampLineWidth("  "+s.style(pal.fgPrimary+ansiBold, "Configuration"), cols),
		clampLineWidth("  "+s.style(pal.fgSubtle, "Changes save automatically"), cols),
		"",
		clampLineWidth("   "+s.style(pal.fgPrimary+ansiBold, "Appearance"), cols),
		"",
	}
	for i, it := range sel.Items {
		selected := (sel.Selected != "" && it.ID == sel.Selected) || (sel.Selected == "" && i == 0)
		if selected {
			out = append(out, clampLineWidth(s.style(pal.fgAccent+ansiBold, "› ")+s.style(pal.fgPrimary+ansiBold, it.Label), cols))
		} else {
			out = append(out, clampLineWidth("  "+s.style(pal.fgPrimary, it.Label), cols))
		}
	}
	out = append(out, "", clampLineWidth("  "+s.style(ansiDim+pal.fgMuted, "enter open · esc close"), cols))
	if len(out) > maxRows && maxRows > 0 {
		out = out[:maxRows]
	}
	return out
}

// renderResumeBrowserLocked renders upstream Codex's full-screen session browser
// (codex-rs/tui/src/resume_picker.rs:171,2721-2845,4234).
func (s *codexSession) renderResumeBrowserLocked(sel fe.Selector, cols, rows int) []string {
	pal := s.paletteLocked()
	out := make([]string, rows)
	if rows <= 0 {
		return out
	}
	set := func(r int, line string) {
		if r >= 0 && r < rows {
			out[r] = clampLineWidth(line, cols)
		}
	}
	set(0, " "+s.style(pal.fgPrimary+ansiBold, "Resume a previous session"))
	set(2, " "+s.style(pal.fgSubtle, "Filter:  ")+s.style(pal.fgPrimary+ansiBold, "Cwd")+"  "+s.style(pal.fgMuted, "All")+"    "+s.style(pal.fgSubtle, "Status:  ")+s.style(pal.fgPrimary+ansiBold, "Active")+"  "+s.style(pal.fgMuted, "Archived")+"    "+s.style(pal.fgSubtle, "Sort:  ")+s.style(pal.fgPrimary+ansiBold, "Updated")+"  "+s.style(pal.fgMuted, "Created"))
	if sel.Query != "" {
		set(4, " "+s.style(pal.fgPrimary, "Search: "+sel.Query))
	} else {
		set(4, " "+s.style(pal.fgMuted, "Type to search"))
	}

	footerStart := max(6, rows-4)
	if len(sel.Items) == 0 {
		set(6, "  "+s.style(pal.fgMuted+ansiItalic, "No sessions yet"))
	} else {
		row := 6
		for _, it := range sel.Items {
			if row >= footerStart {
				break
			}
			marker := "  "
			style := pal.fgSubtle
			if it.ID == sel.Selected {
				marker = s.style(pal.fgAccent+ansiBold, "› ")
				style = pal.fgPrimary + ansiBold
			}
			set(row, marker+s.style(style, it.Label))
			row++
		}
	}
	countStr := fmt.Sprintf(" %d / %d · 100%% ─", len(sel.Items), len(sel.Items))
	ruleW := max(0, cols-tui.VisibleWidth(countStr))
	set(rows-4, s.style(pal.fgBorder, strings.Repeat("─", ruleW)+countStr))
	set(rows-3, " "+s.style(ansiDim+pal.fgMuted, "enter resume   esc exit   ⌃c exit   tab focus sort/filter   ←/→ change option"))
	set(rows-2, " "+s.style(ansiDim+pal.fgMuted, "⌃o comfortable view   ⌃t transcript   ⌃e expand   ↑/↓ browse"))
	return out
}

// renderModelSelectorLocked renders Codex's compact numbered "Select Model and Effort"
// picker over PiG's real configured model list (codex-rs/tui/src/chatwidget/model_popups.rs:269-328).
func (s *codexSession) renderModelSelectorLocked(sel fe.Selector, cols, maxRows int) []string {
	pal := s.paletteLocked()
	out := []string{
		clampLineWidth("  "+s.style(pal.fgPrimary+ansiBold, "Select Model and Effort"), cols),
		"",
	}
	if sel.Query != "" {
		out = append(out, clampLineWidth("  "+s.style(pal.fgMuted, "Filter: ")+s.style(pal.fgPrimary, sel.Query), cols))
	} else {
		out = append(out, "")
	}
	if len(sel.Items) == 0 {
		out = append(out, clampLineWidth("  "+s.style(pal.fgMuted, "(no matching models)"), cols))
	} else {
		selIdx := 0
		for i, it := range sel.Items {
			if it.ID == sel.Selected {
				selIdx = i
				break
			}
		}
		// Show up to 8 visible models in a compact borderless list.
		itemBudget := min(8, max(1, maxRows-5))
		start, end, above, below := computeWindow(len(sel.Items), selIdx, itemBudget)
		if above > 0 {
			out = append(out, clampLineWidth(s.style(pal.fgMuted, "↑"), cols))
		}
		// Compute name column width for neat alignment.
		maxNameW := 0
		names := make([]string, end-start)
		for i := start; i < end; i++ {
			it := sel.Items[i]
			label := it.Label
			if it.Checked {
				label += " (current)"
			}
			rowName := fmt.Sprintf("%d. %s", i+1, label)
			names[i-start] = rowName
			if w := tui.VisibleWidth(rowName); w > maxNameW {
				maxNameW = w
			}
		}
		for i := start; i < end; i++ {
			it := sel.Items[i]
			rowName := names[i-start]
			selected := it.ID == sel.Selected
			marker := "  "
			nameStyle := pal.fgPrimary
			if selected {
				marker = s.style(pal.fgAccent+ansiBold, "› ")
				nameStyle = pal.fgAccent + ansiBold
			}
			desc := strings.TrimSpace(it.Detail)
			if desc == "" {
				out = append(out, clampLineWidth(marker+s.style(nameStyle, rowName), cols))
			} else {
				pad := strings.Repeat(" ", max(2, maxNameW-tui.VisibleWidth(rowName)+2))
				out = append(out, clampLineWidth(marker+s.style(nameStyle, rowName)+pad+s.style(ansiDim+pal.fgMuted, desc), cols))
			}
		}
		if below > 0 {
			out = append(out, clampLineWidth(s.style(pal.fgMuted, "↓"), cols))
		}
	}
	out = append(out, "", clampLineWidth("  "+s.style(ansiDim+pal.fgMuted, "enter select · esc back"), cols))
	if len(out) > maxRows && maxRows > 0 {
		out = out[:maxRows]
	}
	return out
}

// renderThemeSelectorLocked renders Codex's "Select Syntax Theme" picker with
// the exact side-by-side Rust diff preview from codex-rs/tui/src/theme_picker.rs:86-142.
func (s *codexSession) renderThemeSelectorLocked(sel fe.Selector, cols, maxRows int) []string {
	pal := s.paletteLocked()
	out := []string{
		clampLineWidth("  "+s.style(pal.fgPrimary+ansiBold, "Select Syntax Theme"), cols),
		clampLineWidth("  "+s.style(pal.fgMuted, "Move up/down to live preview themes"), cols),
		"",
	}
	// Upstream WIDE_PREVIEW_ROWS (theme_picker.rs:86-127).
	type previewRow struct {
		num  string
		sign string
		code string
	}
	widePreview := []previewRow{
		{"31", " ", "fn summarize(users: &[User]) -> String {"},
		{"32", "-", "    let active = users.iter().filter(|u| u.is_active).count();"},
		{"32", "+", "    let active = users.iter().filter(|u| u.is_active()).count();"},
		{"33", " ", "    let names: Vec<&str> = users.iter().map(User::name).take(3).collect();"},
		{"34", "-", "    format!(\"{} active: {}\", active, names.join(\", \"))"},
		{"34", "+", "    format!(\"{active} active users: {}\", names.join(\", \"))"},
		{"35", "+", "        .trim()"},
		{"36", " ", "}"},
	}
	// Build left list column.
	var leftRows []string
	qText := "Type to filter themes..."
	qStyle := ansiDim + pal.fgMuted
	if sel.Query != "" {
		qText = sel.Query
		qStyle = pal.fgPrimary
	}
	leftRows = append(leftRows, "  "+s.style(qStyle, qText))
	selIdx := 0
	for i, it := range sel.Items {
		if it.ID == sel.Selected {
			selIdx = i
			break
		}
	}
	listBudget := min(8, max(3, maxRows-6))
	start, end, above, below := computeWindow(len(sel.Items), selIdx, listBudget)
	if above > 0 {
		leftRows = append(leftRows, s.style(pal.fgMuted, "↑"))
	}
	for i := start; i < end; i++ {
		it := sel.Items[i]
		marker := "  "
		style := pal.fgPrimary
		if it.ID == sel.Selected {
			marker = s.style(pal.fgAccent+ansiBold, "› ")
			style = pal.fgAccent + ansiBold
		}
		lbl := it.Label
		if it.Checked {
			lbl += " (current)"
		}
		leftRows = append(leftRows, marker+s.style(style, lbl))
	}
	if below > 0 {
		leftRows = append(leftRows, s.style(pal.fgMuted, "↓"))
	}

	// Side-by-side preview when terminal is wide enough (>= 86 cols; theme_picker.rs:130).
	if cols >= 86 {
		leftW := cols / 2
		rightW := cols - leftW
		rowCount := max(len(leftRows), len(widePreview))
		for i := 0; i < rowCount; i++ {
			l := ""
			if i < len(leftRows) {
				l = leftRows[i]
			}
			l = padRight(clampLineWidth(l, leftW), leftW)
			r := ""
			if i < len(widePreview) {
				pr := widePreview[i]
				lineText := fmt.Sprintf("  %s %s %s", pr.num, pr.sign, pr.code)
				switch pr.sign {
				case "+":
					r = s.style(pal.bgDiffAdd+pal.fgDiffAdd, tui.TruncateToWidth(lineText, rightW, "", false))
				case "-":
					r = s.style(pal.bgDiffDel+pal.fgDiffDel, tui.TruncateToWidth(lineText, rightW, "", false))
				default:
					r = s.style(pal.fgSubtle, tui.TruncateToWidth(lineText, rightW, "", false))
				}
			}
			out = append(out, clampLineWidth(l+ansiReset+r, cols))
		}
	} else {
		for _, l := range leftRows {
			out = append(out, clampLineWidth(l, cols))
		}
	}
	out = append(out, clampLineWidth("  "+s.style(ansiDim+pal.fgMuted, "enter select · esc back"), cols))
	if len(out) > maxRows && maxRows > 0 {
		out = out[:maxRows]
	}
	return out
}

func (s *codexSession) renderSelectorLocked(sel fe.Selector, cols, maxRows int) []string {
	if maxRows < 3 {
		maxRows = 3
	}
	if isCodexStatusSelector(sel) {
		return s.renderStatusCardSelectorLocked(sel, cols, maxRows)
	}
	if isCodexStatuslineSelector(sel) {
		return s.renderStatuslineSelectorLocked(sel, cols, maxRows)
	}
	if isCodexDiffSelector(sel) {
		return s.renderDiffSelectorLocked(sel, cols, maxRows)
	}
	if isCodexModelSelector(sel) {
		return s.renderModelSelectorLocked(sel, cols, maxRows)
	}
	if isCodexThemeSelector(sel) {
		return s.renderThemeSelectorLocked(sel, cols, maxRows)
	}
	if isCodexPluginsSelector(sel) {
		return s.renderPluginsSelectorLocked(sel, cols, maxRows)
	}
	if isCodexWarningsSelector(sel) {
		return s.renderWarningsSelectorLocked(sel, cols, maxRows)
	}
	if isCodexConfigSelector(sel) {
		return s.renderConfigSelectorLocked(sel, cols, maxRows)
	}
	if isCodexApprovalSelector(sel) || isCodexBorderlessPicker(sel) {
		return s.renderApprovalSelectorLocked(sel, cols, maxRows)
	}
	title := strings.TrimSpace(sel.Title)
	if title == "" {
		title = "Select"
	}
	innerBudget := max(1, maxRows-2)
	var header []string
	var footer []string

	if len(sel.Tabs) > 0 {
		parts := make([]string, 0, len(sel.Tabs))
		for _, tab := range sel.Tabs {
			if tab.ID == sel.Tab {
				parts = append(parts, s.style(fgAccent+ansiBold, "["+tab.Label+"]"))
			} else {
				parts = append(parts, s.style(fgMuted, " "+tab.Label+" "))
			}
		}
		header = append(header, strings.Join(parts, " "))
	}
	if sel.Description != "" {
		header = append(header, s.style(fgSubtle, sel.Description))
	}
	if sel.Searchable || sel.Query != "" {
		q := sel.Query
		if q == "" {
			q = s.style(fgMuted, "type to filter…")
		} else {
			q = s.style(fgPrimary, q)
		}
		header = append(header, s.style(fgAccent, "/ ")+q)
	}
	if sel.Confirm != "" {
		footer = append(footer, s.style(fgWarning+ansiBold, "Confirm: ")+s.style(fgPrimary, sel.Confirm)+s.style(fgMuted, " (Enter yes / Esc no)"))
	}
	if sel.Status != "" {
		footer = append(footer, s.style(fgMuted, sel.Status))
	}

	itemBudget := innerBudget - len(header) - len(footer)
	if itemBudget < 1 {
		// Trim header/footer before sacrificing items if terminal is tiny.
		if len(header) > 1 {
			header = header[:1]
		}
		itemBudget = max(1, innerBudget-len(header)-len(footer))
	}

	var items []string
	if sel.Loading && len(sel.Items) == 0 {
		frame := defaultSpinnerFrames[s.spinnerTick%len(defaultSpinnerFrames)]
		items = append(items, s.style(fgAccent, frame+" Loading…"))
	} else if len(sel.Items) == 0 {
		items = append(items, s.style(fgMuted, "(no matching items)"))
	} else {
		selIdx := 0
		for i, it := range sel.Items {
			if it.ID == sel.Selected {
				selIdx = i
				break
			}
		}
		start, end, above, below := computeWindow(len(sel.Items), selIdx, itemBudget)
		if above > 0 {
			items = append(items, s.style(fgMuted, fmt.Sprintf("  ↑ %d more", above)))
		}
		for i := start; i < end; i++ {
			it := sel.Items[i]
			indent := strings.Repeat("  ", max(0, it.Depth))
			marker := "  "
			if it.ID == sel.Selected {
				marker = s.style(fgAccent+ansiBold, "› ")
			}
			check := ""
			if it.Checked {
				check = s.style(fgSuccess, "✓ ")
			}
			label := it.Label
			if it.ID == sel.Selected {
				label = s.style(fgPrimary+ansiBold, label)
			} else {
				label = s.style(fgSubtle, label)
			}
			detail := ""
			if it.Detail != "" {
				detail = " " + s.style(fgMuted, it.Detail)
			}
			items = append(items, indent+marker+check+label+detail)
		}
		if below > 0 {
			items = append(items, s.style(fgMuted, fmt.Sprintf("  ↓ %d more", below)))
		}
	}

	body := make([]string, 0, len(header)+len(items)+len(footer))
	body = append(body, header...)
	body = append(body, items...)
	body = append(body, footer...)
	if len(body) > innerBudget {
		body = body[:innerBudget]
	}

	return s.renderRoundedBox(cols, title, body, fgBorder, fgAccent+ansiBold)
}

func (s *codexSession) renderSettingsLocked(set fe.Settings, cols, maxRows int) []string {
	if maxRows < 3 {
		maxRows = 3
	}
	innerBudget := max(1, maxRows-2)
	var header []string
	if set.Searchable || set.Query != "" {
		q := set.Query
		if q == "" {
			q = s.style(fgMuted, "type to filter settings…")
		} else {
			q = s.style(fgPrimary, q)
		}
		header = append(header, s.style(fgAccent, "/ ")+q)
	}

	var descRow []string
	selIdx := 0
	for i, it := range set.Items {
		if it.ID == set.Selected {
			selIdx = i
			if it.Description != "" {
				descRow = append(descRow, s.style(fgMuted, it.Description))
			}
			break
		}
	}

	itemBudget := max(1, innerBudget-len(header)-len(descRow))
	var items []string
	if len(set.Items) == 0 {
		items = append(items, s.style(fgMuted, "(no matching settings)"))
	} else {
		start, end, above, below := computeWindow(len(set.Items), selIdx, itemBudget)
		if above > 0 {
			items = append(items, s.style(fgMuted, fmt.Sprintf("  ↑ %d more", above)))
		}
		for i := start; i < end; i++ {
			it := set.Items[i]
			marker := "  "
			label := s.style(fgSubtle, it.Label)
			if it.ID == set.Selected {
				marker = s.style(fgAccent+ansiBold, "› ")
				label = s.style(fgPrimary+ansiBold, it.Label)
			}
			val := s.style(fgAccent, it.Value)
			if it.Submenu {
				val += s.style(fgMuted, " ›")
			}
			items = append(items, fmt.Sprintf("%s%s  %s", marker, label, val))
		}
		if below > 0 {
			items = append(items, s.style(fgMuted, fmt.Sprintf("  ↓ %d more", below)))
		}
	}

	body := make([]string, 0, len(header)+len(items)+len(descRow))
	body = append(body, header...)
	body = append(body, items...)
	body = append(body, descRow...)
	if len(body) > innerBudget {
		body = body[:innerBudget]
	}
	return s.renderRoundedBox(cols, "Settings", body, fgBorder, fgAccent+ansiBold)
}

// computeWindow centers a visible slice [start, end) around selected within budget rows,
// reserving rows for ↑/↓ overflow indicators when items exceed budget.
func computeWindow(total, selected, budget int) (start, end, above, below int) {
	if total <= 0 || budget <= 0 {
		return 0, 0, 0, 0
	}
	if total <= budget {
		return 0, total, 0, 0
	}
	if selected < 0 {
		selected = 0
	}
	if selected >= total {
		selected = total - 1
	}
	if budget == 1 {
		return selected, selected + 1, 0, 0
	}
	if budget == 2 {
		if selected < total-1 {
			return selected, selected + 1, 0, total - (selected + 1)
		}
		return selected, selected + 1, selected, 0
	}

	// Iteratively settle indicator rows (0, 1, or 2).
	start = max(0, selected-budget/2)
	for iter := 0; iter < 3; iter++ {
		needAbove := start > 0
		slots := budget
		if needAbove {
			slots--
		}
		end = start + slots
		needBelow := end < total
		if needBelow {
			slots--
			end = start + slots
		}
		if slots < 1 {
			slots = 1
			end = start + 1
		}
		if selected < start {
			start = selected
		} else if selected >= end {
			start = selected - slots + 1
		}
		if start < 0 {
			start = 0
		}
		if start+slots > total {
			start = max(0, total-slots)
		}
		end = min(total, start+slots)
	}
	above = start
	below = total - end
	return start, end, above, below
}

// renderCodexFooterLocked renders Codex v0.174.0's exact 2-line footer:
//
//	Line 1:  <Model> <effort> · <cwd relativized to ~> [· <gitBranch>] [· ctx <N>%] [· <sandbox>]
//	Line 2:  ← for agents · ? for shortcuts        [⚠ N warning · f2 to view | Plan mode (shift+tab)]
func (s *codexSession) renderCodexFooterLocked(cols int, working *fe.Working, composerHasText, composerShellMode, composerPopupOpen bool) []string {
	// Line 1: render configured statusline items in order (upstream status_line items).
	segments := s.renderStatuslineSegmentsLocked()
	pal := s.paletteLocked()
	line1Text := "  " + strings.Join(segments, " · ")
	line1 := s.style(pal.fgMuted, tui.TruncateToWidth(line1Text, cols, "…", false))
	warns := s.activeWarningsLocked()
	_, diffSplit := s.activeDiffSelectorLocked()
	if s.agentsOpen || (diffSplit && cols >= commandCenterMinSplitCols-46) {
		// Upstream shows only the statusline row in the unfocused main pane while
		// Command Center or the right-docked Diff pane owns focus.
		return []string{line1, ""}
	}
	if (composerPopupOpen || (composerHasText && !composerShellMode)) && working == nil && len(warns) == 0 && !s.codexState.PlanMode {
		// Upstream hides the hint line while typing a non-shell draft or browsing a popup while idle.
		return []string{line1}
	}

	// Line 2: left hint + right-aligned warning badge, Shell mode, or plan mode indicator.
	// Upstream shows "? / esc close" when the shortcut overlay is open
	// (codex-rs/tui/src/bottom_pane/shortcut_overlay.rs:464-477),
	// "  tab to queue message" while working with a draft,
	// "  esc to interrupt" while working with an empty composer, and "? for shortcuts" when idle & empty.
	if s.shortcutsOpen {
		return []string{line1, clampLineWidth("  "+s.style(pal.fgPrimary, "?")+s.style(pal.fgMuted, " / ")+s.style(pal.fgPrimary, "esc")+s.style(pal.fgMuted, " close"), cols)}
	}
	leftText := "  ? for shortcuts"
	if len(s.codexState.Sessions) > 1 {
		leftText = "  ← for agents · ? for shortcuts"
	}
	if composerHasText && working == nil {
		leftText = ""
	}
	if working != nil {
		if composerHasText {
			leftText = "  tab to queue message"
		} else {
			leftText = "  esc to interrupt"
		}
	}
	left := s.style(ansiDim+pal.fgMuted, leftText)
	right := ""
	if composerShellMode {
		right = s.style(pal.fgError, "Shell mode") + " "
	} else if s.codexState.PlanMode && len(warns) > 0 {
		word := "warning"
		if len(warns) > 1 {
			word = "warnings"
		}
		planPart := s.style(pal.fgPlan, "Plan mode (⇧tab to cycle)")
		badge := s.style(pal.fgWarning, fmt.Sprintf("⚠ %d %s", len(warns), word))
		tail := s.style(pal.fgMuted, " · ") + s.style(pal.fgPrimary+ansiBold, "f2") + s.style(pal.fgMuted, " to view")
		right = planPart + s.style(pal.fgMuted, " · ") + badge + tail + " "
	} else if len(warns) > 0 {
		word := "warning"
		if len(warns) > 1 {
			word = "warnings"
		}
		badge := s.style(pal.fgWarning, fmt.Sprintf("⚠ %d %s", len(warns), word))
		tail := s.style(pal.fgMuted, " · ") + s.style(pal.fgPrimary+ansiBold, "f2") + s.style(pal.fgMuted, " to view")
		right = badge + tail + " "
	} else if s.codexState.PlanMode {
		right = s.style(pal.fgPlan, "Plan mode (⇧tab to cycle)") + " "
	}
	var line2 string
	if right == "" {
		line2 = tui.TruncateToWidth(left, cols, "…", false)
	} else {
		rw := tui.VisibleWidth(right)
		if cols <= rw+6 {
			line2 = tui.TruncateToWidth(left, cols, "…", false)
		} else {
			leftMax := cols - rw
			leftTrunc := tui.TruncateToWidth(left, leftMax, "…", false)
			line2 = padRight(leftTrunc, leftMax) + right
		}
	}

	return []string{line1, line2}
}

// renderStatuslineSegmentsLocked formats upstream StatusLineItem values from
// CodexState.Statusline (defaulting to model-with-reasoning + current-dir + git-branch).
func (s *codexSession) renderStatuslineSegmentsLocked() []string {
	items := s.codexState.Statusline
	if len(items) == 0 {
		items = []string{"model-with-reasoning", "current-dir", "git-branch", "context-used", "sandbox"}
	}
	model := s.effectiveModelLocked()
	effort := s.effectiveEffortLocked()
	cwd := s.relativizeCwdLocked(s.effectiveCwdLocked())
	branch := s.effectiveGitBranchLocked()
	sandbox := s.effectiveSandboxLocked()
	approval := s.effectiveApprovalLocked()

	segments := make([]string, 0, len(items))
	for _, raw := range items {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "model-with-reasoning":
			if model != "" {
				if effort != "" {
					segments = append(segments, model+" "+effort)
				} else {
					segments = append(segments, model)
				}
			}
		case "model-name", "model":
			if model != "" {
				segments = append(segments, model)
			}
		case "reasoning-effort", "effort":
			if effort != "" {
				segments = append(segments, effort)
			}
		case "current-dir", "cwd", "project-root":
			if cwd != "" {
				segments = append(segments, cwd)
			}
		case "git-branch", "branch":
			if branch != "" {
				if s.codexState.GitDirty {
					segments = append(segments, branch+"*")
				} else {
					segments = append(segments, branch)
				}
			}
		case "context-used", "context-remaining":
			if s.lastFooter != nil && !s.lastFooter.ContextUsage.Unknown && s.lastFooter.ContextUsage.ContextWindow > 0 {
				pct := int(s.lastFooter.ContextUsage.Percent + 0.5)
				if pct > 0 {
					segments = append(segments, fmt.Sprintf("ctx %d%%", pct))
				}
			}
		case "sandbox", "sandbox-mode":
			if sandbox == "read-only" || sandbox == "danger-full-access" {
				segments = append(segments, sandbox)
			}
		case "approval-policy", "permissions":
			if approval != "" {
				segments = append(segments, approval)
			}
		case "profile":
			if s.codexState.Profile != "" {
				segments = append(segments, "profile:"+s.codexState.Profile)
			}
		case "codex-version", "version":
			if s.codexState.Version != "" {
				segments = append(segments, "v"+strings.TrimPrefix(s.codexState.Version, "v"))
			}
		case "plan-mode":
			if s.codexState.PlanMode {
				segments = append(segments, "plan")
			}
		case "active-procs", "processes":
			if n := len(s.codexState.ActiveProcs); n > 0 {
				segments = append(segments, fmt.Sprintf("%d proc", n))
			}
		}
	}
	// to the status line once a turn has started (codex-rs/tui/src/app/thread_title.rs:97,
	// bottom_pane/status_line_setup.rs:232).
	if title := s.firstUserMessageTitleLocked(); title != "" {
		segments = append(segments, title)
	}
	return segments
}

// renderStatuslinePreviewSegmentsLocked formats statusline preview segments for
// /statusline, including placeholder "thread name" when thread-name is enabled
// (codex-rs/tui/src/bottom_pane/status_line_setup.rs:275, status_surface_preview.rs).
func (s *codexSession) renderStatuslinePreviewSegmentsLocked() []string {
	segments := s.renderStatuslineSegmentsLocked()
	items := s.codexState.Statusline
	if len(items) == 0 {
		items = []string{"model-with-reasoning", "current-dir", "thread-name"}
	}
	for _, raw := range items {
		if strings.ToLower(strings.TrimSpace(raw)) == "thread-name" {
			segments = append(segments, "thread name")
			break
		}
	}
	return segments
}

func (s *codexSession) firstUserMessageTitleLocked() string {
	for _, n := range s.nodes[fe.RegionMain] {
		if mt, ok := n.Node.(fe.MarkdownText); ok && mt.Role == fe.RoleUser {
			t := oneLine(mt.Text)
			if t != "" {
				return tui.TruncateToWidth(t, 48, "…", false)
			}
		}
	}
	return ""
}

func (s *codexSession) effectiveModelLocked() string {
	if m := strings.TrimSpace(s.codexState.Model); m != "" && !strings.EqualFold(m, "unknown") {
		return m
	}
	if s.lastFooter != nil {
		if m := strings.TrimSpace(s.lastFooter.Model); m != "" && !strings.EqualFold(m, "unknown") {
			return m
		}
	}
	return ""
}

func (s *codexSession) effectiveEffortLocked() string {
	if s.codexState.Effort != "" {
		return s.codexState.Effort
	}
	if s.lastFooter != nil && s.lastFooter.ThinkingLevel != "" {
		return s.lastFooter.ThinkingLevel
	}
	return "medium"
}

func (s *codexSession) effectiveApprovalLocked() string {
	if s.codexState.ApprovalPolicy != "" {
		return s.codexState.ApprovalPolicy
	}
	return "on-request"
}

func (s *codexSession) effectiveSandboxLocked() string {
	if s.codexState.SandboxMode != "" {
		return s.codexState.SandboxMode
	}
	return "workspace-write"
}

func (s *codexSession) effectiveCwdLocked() string {
	if s.codexState.Cwd != "" {
		return s.codexState.Cwd
	}
	if s.lastFooter != nil && s.lastFooter.Cwd != "" {
		return s.lastFooter.Cwd
	}
	return "."
}

func (s *codexSession) effectiveGitBranchLocked() string {
	if s.codexState.GitBranch != "" {
		return s.codexState.GitBranch
	}
	if s.lastFooter != nil && s.lastFooter.GitBranch != "" {
		return s.lastFooter.GitBranch
	}
	return ""
}

// renderRoundedBox builds a symmetric single-border rounded box (╭─ ... ─╮ / │ ... │ / ╰─ ... ─╯)
// of exact width cols.
func (s *codexSession) renderRoundedBox(cols int, title string, body []string, borderStyle, titleStyle string) []string {
	if cols < 4 {
		out := make([]string, 0, len(body))
		for _, b := range body {
			out = append(out, tui.TruncateToWidth(b, cols, "", false))
		}
		return out
	}

	innerW := cols - 4 // "│ " + content + " │"
	if innerW < 0 {
		innerW = 0
	}

	// Top border: ╭─ <title> ─...─╮
	var top string
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle != "" && cols >= 8 {
		maxTitleW := cols - 6 // "╭─ " + title + " ─╮"
		truncTitle := tui.TruncateToWidth(cleanTitle, maxTitleW, "…", false)
		tw := tui.VisibleWidth(truncTitle)
		fill := cols - 5 - tw
		if fill < 0 {
			fill = 0
		}
		top = s.style(borderStyle, "╭─ ") + s.style(titleStyle, truncTitle) + s.style(borderStyle, " "+strings.Repeat("─", fill)+"╮")
	} else {
		top = s.style(borderStyle, "╭"+strings.Repeat("─", cols-2)+"╮")
	}

	lines := make([]string, 0, len(body)+2)
	lines = append(lines, top)
	leftWall := s.style(borderStyle, "│")
	rightWall := s.style(borderStyle, "│")
	for _, raw := range body {
		trimmed := tui.TruncateToWidth(raw, innerW, "…", false)
		padded := padRight(trimmed, innerW)
		lines = append(lines, leftWall+" "+padded+" "+rightWall)
	}
	bottom := s.style(borderStyle, "╰"+strings.Repeat("─", cols-2)+"╯")
	lines = append(lines, bottom)
	return lines
}

// compositeOverlayLocked draws an overlay onto canvas while:
// - clamping its height to rows and preserving its top ╭─ and bottom ╰─ borders,
// - avoiding double-boxing overlays that already have their own box border.
func (s *codexSession) compositeOverlayLocked(canvas []string, ov fe.Overlay, cols, rows int) {
	if len(ov.Lines) == 0 || rows <= 0 || cols <= 0 {
		return
	}

	ovLines := make([]string, len(ov.Lines))
	copy(ovLines, ov.Lines)

	// Determine natural overlay width.
	ovW := ov.Width
	for _, l := range ovLines {
		if w := tui.VisibleWidth(l); w > ovW {
			ovW = w
		}
	}
	if ovW <= 0 {
		ovW = min(cols, 40)
	}

	// Only wrap in a rounded box if the overlay lines do NOT already carry box borders
	// (prevents ForbidDoubleBox violations).
	alreadyBoxed := hasBoxBorder(ovLines)
	if !alreadyBoxed && cols >= 6 && rows >= 3 {
		boxW := min(cols, ovW+4)
		maxBody := max(1, rows-2)
		body := ovLines
		if len(body) > maxBody {
			body = body[:maxBody]
		}
		ovLines = s.renderRoundedBox(boxW, "", body, fgBorder, fgAccent+ansiBold)
		ovW = boxW
	} else {
		// Clamp height to rows while preserving top and bottom border rows.
		if len(ovLines) > rows {
			if rows >= 2 && alreadyBoxed {
				clamped := make([]string, 0, rows)
				clamped = append(clamped, ovLines[:rows-1]...)
				clamped = append(clamped, ovLines[len(ovLines)-1])
				ovLines = clamped
			} else {
				ovLines = ovLines[:rows]
			}
		}
		if ovW > cols {
			ovW = cols
		}
	}

	ovH := len(ovLines)
	startRow, startCol := anchorPosition(ov.Anchor, cols, rows, ovW, ovH)

	for i, raw := range ovLines {
		r := startRow + i
		if r < 0 || r >= rows {
			continue
		}
		line := tui.TruncateToWidth(raw, ovW, "", false)
		line = padRight(line, ovW)
		if startCol == 0 && ovW >= cols {
			canvas[r] = line
			continue
		}
		base := canvas[r]
		left := tui.SliceByColumn(base, 0, startCol, false)
		left = padRight(left, startCol)
		rightStart := startCol + ovW
		right := ""
		if rightStart < cols {
			right = tui.SliceByColumn(base, rightStart, cols-rightStart, false)
		}
		canvas[r] = left + ansiReset + line + ansiReset + right
	}
}

func hasBoxBorder(lines []string) bool {
	if len(lines) < 2 {
		return false
	}
	first := strings.TrimSpace(tui.StripTerminalSequences(lines[0]))
	last := strings.TrimSpace(tui.StripTerminalSequences(lines[len(lines)-1]))
	topOK := strings.HasPrefix(first, "╭") || strings.HasPrefix(first, "┌") || strings.HasPrefix(first, "╔") || strings.HasPrefix(first, "+-")
	botOK := strings.HasPrefix(last, "╰") || strings.HasPrefix(last, "└") || strings.HasPrefix(last, "╚") || strings.HasPrefix(last, "+-")
	return topOK && botOK
}

func anchorPosition(anchor string, cols, rows, ovW, ovH int) (row, col int) {
	switch anchor {
	case "top-left":
		row, col = 0, 0
	case "top-center":
		row, col = 0, (cols-ovW)/2
	case "top-right":
		row, col = 0, cols-ovW
	case "left-center":
		row, col = (rows-ovH)/2, 0
	case "right-center":
		row, col = (rows-ovH)/2, cols-ovW
	case "bottom-left":
		row, col = rows-ovH, 0
	case "bottom-center":
		row, col = rows-ovH, (cols-ovW)/2
	case "bottom-right":
		row, col = rows-ovH, cols-ovW
	default: // "center"
		row, col = (rows-ovH)/2, (cols-ovW)/2
	}
	if row < 0 {
		row = 0
	}
	if col < 0 {
		col = 0
	}
	if row+ovH > rows {
		row = max(0, rows-ovH)
	}
	if col+ovW > cols {
		col = max(0, cols-ovW)
	}
	return row, col
}

func padRight(text string, targetWidth int) string {
	w := tui.VisibleWidth(text)
	if w >= targetWidth {
		return text
	}
	return text + strings.Repeat(" ", targetWidth-w)
}
