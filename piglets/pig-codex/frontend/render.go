package frontend

import (
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

var (
	ansiReset   = "\x1b[0m"
	ansiBold    = "\x1b[1m"
	ansiDim     = "\x1b[2m"
	ansiItalic  = "\x1b[3m"
	ansiReverse = "\x1b[7m"

	// OpenAI Codex CLI crisp palette (slate/neutral + cyan/emerald/amber/coral accents).
	fgBorder   = "\x1b[38;5;240m"
	fgMuted    = "\x1b[38;5;245m"
	fgSubtle   = "\x1b[38;5;250m"
	fgPrimary  = "\x1b[38;5;255m"
	fgAccent   = "\x1b[38;5;39m"  // crisp Codex blue/cyan
	fgSuccess  = "\x1b[38;5;42m"  // emerald green
	fgWarning  = "\x1b[38;5;214m" // warm amber
	fgError    = "\x1b[38;5;203m" // soft coral red
	fgDiffAdd  = "\x1b[38;5;42m"
	fgDiffDel  = "\x1b[38;5;203m"
	fgDiffHunk = "\x1b[38;5;75m"
	bgUserRow  = "\x1b[48;5;236m"
	bgCodeRow  = "\x1b[48;5;235m"

	defaultSpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

	// Matches CSI SGR sequences (\x1b[...m).
	sgrPattern = regexp.MustCompile(`\x1b\[[0-9;]*m`)
)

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
		if s.scrollOffset > 0 && mainBudget > 0 {
			badge := s.style(fgAccent+ansiBold, fmt.Sprintf(" ↑ %d lines (PgDn/End) ", s.scrollOffset))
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
	for _, n := range mainNodes {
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

func (s *codexSession) renderCodexHeaderCardLocked(cols int) []string {
	if cols < 24 {
		title := s.style(fgAccent+ansiBold, ">_ OpenAI Codex")
		return []string{tui.TruncateToWidth(title, cols, "…", false)}
	}

	version := s.codexState.Version
	if version == "" && s.env.Version != "" {
		version = s.env.Version
	}
	headerTitle := ">_ OpenAI Codex (pig-codex)"
	if version != "" {
		headerTitle = fmt.Sprintf(">_ OpenAI Codex (pig-codex %s)", version)
	}

	model := s.effectiveModelLocked()
	effort := s.effectiveEffortLocked()
	approval := s.effectiveApprovalLocked()
	sandbox := s.effectiveSandboxLocked()
	cwd := s.effectiveCwdLocked()
	branch := s.effectiveGitBranchLocked()

	innerW := cols - 4
	if innerW < 10 {
		innerW = 10
	}

	var body []string
	modelLine := fmt.Sprintf("model:    %s", s.style(fgPrimary+ansiBold, model))
	if effort != "" {
		modelLine += s.style(fgMuted, "  effort: ") + s.style(fgAccent, effort)
	}
	if s.codexState.Profile != "" {
		modelLine += s.style(fgMuted, "  profile: ") + s.style(fgSubtle, s.codexState.Profile)
	}
	body = append(body, modelLine)

	policyLine := fmt.Sprintf("approval: %s", s.style(fgSubtle, approval))
	policyLine += s.style(fgMuted, "  sandbox: ") + s.style(s.sandboxColor(sandbox), sandbox)
	if s.codexState.PlanMode {
		policyLine += s.style(fgAccent+ansiBold, "  [PLAN MODE]")
	}
	body = append(body, policyLine)

	dirLine := fmt.Sprintf("dir:      %s", s.style(fgSubtle, cwd))
	if branch != "" {
		dirty := ""
		if s.codexState.GitDirty {
			dirty = "*"
		}
		dirLine += s.style(fgMuted, "  git: ") + s.style(fgSuccess, branch+dirty)
	}
	body = append(body, dirLine)

	return s.renderRoundedBox(cols, headerTitle, body, fgBorder, fgAccent+ansiBold)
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

func (s *codexSession) renderRawLinesLocked(id string, node fe.Lines, cols int) []string {
	// Skip PiG's stock ASCII header/banner when we already render the Codex header card.
	lowerID := strings.ToLower(id)
	if lowerID == "header" || lowerID == "banner" || strings.HasPrefix(lowerID, "header.") {
		return nil
	}
	if len(node.Lines) == 0 {
		return nil
	}
	out := make([]string, 0, len(node.Lines))
	for _, line := range node.Lines {
		plain := tui.StripTerminalSequences(line)
		// Never leak raw codex-state JSON or stock PiG footer lines if they arrive in Lines.
		if strings.Contains(plain, codexStatePrefix) {
			continue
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
	prefix := s.style(fgAccent+ansiBold, "› ")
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
			row := lead + s.style(fgPrimary, wline)
			if !s.noColor {
				row = bgUserRow + padRight(row, cols) + ansiReset
			}
			out = append(out, row)
		}
	}
	return out
}

func (s *codexSession) renderAssistantMarkdownLocked(text string, streaming bool, cols int) []string {
	lines := strings.Split(text, "\n")
	var out []string
	inCode := false
	codeLang := ""

	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "```") {
			if !inCode {
				inCode = true
				codeLang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
				label := "code"
				if codeLang != "" {
					label = codeLang
				}
				bar := s.style(fgMuted, "  ┌─ "+label)
				out = append(out, tui.TruncateToWidth(bar, cols, "…", false))
			} else {
				inCode = false
				codeLang = ""
				out = append(out, s.style(fgMuted, "  └─"))
			}
			continue
		}

		if inCode {
			codeAvail := max(4, cols-4)
			wrapped := tui.WrapTextWithAnsi(raw, codeAvail)
			if len(wrapped) == 0 {
				wrapped = []string{""}
			}
			for _, wl := range wrapped {
				row := s.style(fgMuted, "  │ ") + s.style(fgSubtle, wl)
				if !s.noColor {
					row = bgCodeRow + padRight(row, cols) + ansiReset
				}
				out = append(out, row)
			}
			continue
		}

		if strings.HasPrefix(trimmed, "#") {
			heading := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			wrapped := tui.WrapTextWithAnsi(s.style(fgPrimary+ansiBold, heading), cols)
			out = append(out, wrapped...)
			continue
		}

		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
			item := strings.TrimSpace(trimmed[2:])
			bullet := s.style(fgAccent, "• ")
			wrapped := tui.WrapTextWithAnsi(item, max(4, cols-2))
			for idx, wl := range wrapped {
				if idx == 0 {
					out = append(out, bullet+wl)
				} else {
					out = append(out, "  "+wl)
				}
			}
			continue
		}

		if trimmed == "" {
			out = append(out, "")
			continue
		}

		wrapped := tui.WrapTextWithAnsi(raw, cols)
		out = append(out, wrapped...)
	}

	if inCode {
		out = append(out, s.style(fgMuted, "  └─"))
	}
	if streaming {
		cursor := s.style(fgAccent, "▍")
		if len(out) == 0 {
			out = append(out, cursor)
		} else {
			out[len(out)-1] = tui.TruncateToWidth(out[len(out)-1], max(1, cols-1), "", false) + cursor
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
	bullet := s.style(fgAccent, "•")
	switch card.Status {
	case fe.ToolDone:
		bullet = s.style(fgSuccess, "•")
	case fe.ToolError:
		bullet = s.style(fgError, "•")
	case fe.ToolCancelled:
		bullet = s.style(fgWarning, "•")
	case fe.ToolRunning, fe.ToolPending:
		frame := defaultSpinnerFrames[s.spinnerTick%len(defaultSpinnerFrames)]
		bullet = s.style(fgAccent, frame)
	}

	title := formatCodexToolTitle(card)
	elapsed := formatElapsed(card.Elapsed)
	if elapsed != "" {
		title += " " + s.style(fgMuted, "("+elapsed+")")
	}
	expanded := card.Expanded || s.expandTools
	hint := ""
	if card.Output != "" || card.Diff != nil || len(card.Result) > 0 {
		if expanded {
			hint = s.style(fgMuted, " [Ctrl+E collapse]")
		} else {
			hint = s.style(fgMuted, " [Ctrl+E expand]")
		}
	}

	header := fmt.Sprintf("%s %s%s", bullet, s.style(fgPrimary+ansiBold, title), hint)
	out := []string{tui.TruncateToWidth(header, cols, "…", false)}

	avail := max(4, cols-4)
	if card.Diff != nil && strings.TrimSpace(card.Diff.Text) != "" {
		diffLines := strings.Split(strings.TrimRight(card.Diff.Text, "\n"), "\n")
		limit := len(diffLines)
		if !expanded && limit > 8 {
			limit = 8
		}
		for i := 0; i < limit; i++ {
			dl := diffLines[i]
			styled := s.styleDiffLine(dl)
			out = append(out, s.style(fgBorder, "  │ ")+tui.TruncateToWidth(styled, avail, "…", false))
		}
		if !expanded && len(diffLines) > limit {
			out = append(out, s.style(fgMuted, fmt.Sprintf("  └ … %d more diff lines (Ctrl+E)", len(diffLines)-limit)))
		}
		return out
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
	for i := 0; i < limit; i++ {
		out = append(out, s.style(fgBorder, "  │ ")+tui.TruncateToWidth(bodyLines[i], avail, "…", false))
	}
	if !expanded && len(bodyLines) > limit {
		out = append(out, s.style(fgMuted, fmt.Sprintf("  └ … %d more lines (Ctrl+E)", len(bodyLines)-limit)))
	}
	return out
}

func formatCodexToolTitle(card fe.ToolCard) string {
	name := strings.ToLower(strings.TrimSpace(card.Name))
	switch name {
	case "bash", "shell", "exec", "run_command":
		if cmd, ok := card.Arguments["command"].(string); ok && strings.TrimSpace(cmd) != "" {
			return "Ran " + oneLine(cmd)
		}
		if card.Header != "" {
			return "Ran " + strings.TrimPrefix(strings.TrimSpace(card.Header), "$ ")
		}
		return "Ran command"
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

func (s *codexSession) styleDiffLine(line string) string {
	switch {
	case strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---"):
		return s.style(fgMuted+ansiBold, line)
	case strings.HasPrefix(line, "@@"):
		return s.style(fgDiffHunk, line)
	case strings.HasPrefix(line, "+"):
		return s.style(fgDiffAdd, line)
	case strings.HasPrefix(line, "-"):
		return s.style(fgDiffDel, line)
	default:
		return s.style(fgSubtle, line)
	}
}

func (s *codexSession) renderToastLocked(toast fe.Toast, cols int) []string {
	color := fgAccent
	prefix := "info"
	switch toast.Level {
	case fe.ToastWarning:
		color = fgWarning
		prefix = "warn"
	case fe.ToastError:
		color = fgError
		prefix = "error"
	}
	text := strings.TrimSpace(toast.Text)
	if text == "" && len(toast.Lines) > 0 {
		text = strings.Join(toast.Lines, " ")
	}
	return []string{tui.TruncateToWidth(s.style(color+ansiBold, "["+prefix+"] ")+text, cols, "…", false)}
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
			cp := v
			selector = &cp
		case fe.Settings:
			cp := v
			settings = &cp
		case fe.Editor:
			cp := v
			editor = &cp
		case fe.Lines:
			if n.ID == "dock" {
				dockAbove = append(dockAbove, filterDockLines(v.Lines)...)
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
		editor = &fe.Editor{Placeholder: "Ask Codex anything…", Sendable: true}
	}

	statusLine := s.renderCodexStatuslineLocked(cols)

	// Always reserve 1 row for statusline and at least 3 rows for composer/selector box.
	statusRows := 1
	availForDock := rows - statusRows
	if availForDock < 3 {
		availForDock = 3
	}

	// Build primary interactive area (selector, settings, or rounded composer).
	var primary []string
	primaryCursorRow, primaryCursorCol := -1, -1
	primaryShowCursor := false
	switch {
	case selector != nil:
		maxSelRows := max(3, min(availForDock, rows-2))
		primary = s.renderSelectorLocked(*selector, cols, maxSelRows)
	case settings != nil:
		maxSetRows := max(3, min(availForDock, rows-2))
		primary = s.renderSettingsLocked(*settings, cols, maxSetRows)
	default:
		maxComposerRows := max(3, min(6, availForDock))
		primary, primaryCursorRow, primaryCursorCol, primaryShowCursor = s.renderComposerLocked(*editor, working, cols, maxComposerRows)
	}

	// Optional extras above composer when vertical space allows (never crowd out composer).
	var prefix []string
	remaining := rows - statusRows - len(primary)

	// Plan card above composer when plan is non-empty and we have room.
	if len(s.codexState.Plan) > 0 && remaining >= 3 {
		planBox := s.renderPlanCardLocked(cols, min(remaining, 8))
		if len(planBox) <= remaining {
			prefix = append(prefix, planBox...)
			remaining -= len(planBox)
		}
	}

	// Working bar above selector/settings if composer didn't already show it.
	if working != nil && (selector != nil || settings != nil) && remaining >= 1 {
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

	// Compact dockBelow (e.g. slash completion popup) if room permits.
	var suffix []string
	for _, dl := range dockBelow {
		if remaining <= 0 {
			break
		}
		suffix = append(suffix, clampLineWidth(dl, cols))
		remaining--
	}

	out := make([]string, 0, len(prefix)+len(primary)+len(suffix)+1)
	out = append(out, prefix...)
	cursorBase := len(out)
	out = append(out, primary...)
	out = append(out, suffix...)
	out = append(out, statusLine)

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

func (s *codexSession) renderWorkingRowLocked(w fe.Working, cols int) string {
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
		msg = "Working…"
	}
	hint := ""
	if w.Interruptible {
		hint = s.style(fgMuted, " (Esc to interrupt)")
	}
	return tui.TruncateToWidth(s.style(fgAccent, spin)+s.style(fgPrimary, msg)+hint, cols, "…", false)
}

func (s *codexSession) renderPlanCardLocked(cols, maxRows int) []string {
	if maxRows < 3 || len(s.codexState.Plan) == 0 {
		return nil
	}
	doneCount := 0
	for _, step := range s.codexState.Plan {
		if strings.EqualFold(step.Status, "completed") {
			doneCount++
		}
	}
	title := fmt.Sprintf("Plan (%d/%d) [Ctrl+P]", doneCount, len(s.codexState.Plan))
	if s.planCollapsed {
		return s.renderRoundedBox(cols, title, []string{s.style(fgMuted, "collapsed — press Ctrl+P to expand")}, fgBorder, fgAccent+ansiBold)
	}

	maxBody := max(1, maxRows-2)
	body := make([]string, 0, min(len(s.codexState.Plan), maxBody))
	for i, step := range s.codexState.Plan {
		if len(body) >= maxBody {
			if len(body) > 0 {
				body[len(body)-1] = s.style(fgMuted, fmt.Sprintf("… +%d more steps", len(s.codexState.Plan)-i+1))
			}
			break
		}
		var icon, textStyle string
		switch strings.ToLower(strings.TrimSpace(step.Status)) {
		case "completed", "done":
			icon = s.style(fgSuccess, "☑")
			textStyle = fgMuted
		case "in_progress", "in-progress", "active":
			icon = s.style(fgAccent+ansiBold, "◐")
			textStyle = fgPrimary + ansiBold
		default:
			icon = s.style(fgMuted, "☐")
			textStyle = fgSubtle
		}
		body = append(body, icon+" "+s.style(textStyle, step.Step))
	}
	return s.renderRoundedBox(cols, title, body, fgBorder, fgAccent+ansiBold)
}

func (s *codexSession) renderComposerLocked(ed fe.Editor, working *fe.Working, cols, maxRows int) (lines []string, cursorRow, cursorCol int, showCursor bool) {
	if maxRows < 3 {
		maxRows = 3
	}
	title := ""
	if working != nil {
		frames := working.Frames
		if frames == nil {
			frames = defaultSpinnerFrames
		}
		spin := ""
		if len(frames) > 0 {
			spin = frames[s.spinnerTick%len(frames)] + " "
		}
		msg := strings.TrimSpace(tui.StripTerminalSequences(working.Message))
		if msg == "" {
			msg = "Working…"
		}
		title = spin + msg
	} else if s.codexState.PlanMode {
		title = "Plan Mode"
	}

	// Inner width between "│ " and " │".
	innerW := max(1, cols-4)
	prompt := s.style(fgAccent+ansiBold, "› ")
	promptW := tui.VisibleWidth(prompt)
	if innerW <= promptW+1 {
		prompt = s.style(fgAccent+ansiBold, "›")
		promptW = tui.VisibleWidth(prompt)
	}
	textAvail := max(1, innerW-promptW)

	maxBodyRows := max(1, maxRows-2)
	var body []string

	if ed.Text == "" {
		ph := ed.Placeholder
		if ph == "" {
			ph = "Ask Codex anything…"
		}
		body = []string{prompt + s.style(fgMuted, tui.TruncateToWidth(ph, textAvail, "…", false))}
		cursorRow = 1
		cursorCol = 2 + promptW
		showCursor = ed.Sendable
	} else {
		rawLines := strings.Split(ed.Text, "\n")
		curLineIdx, curColUTF16 := cursorLineAndCol(ed.Text, ed.Cursor)
		// Window visible lines around cursor line if editor has more lines than maxBodyRows.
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
			lead := strings.Repeat(" ", promptW)
			if i == 0 {
				lead = prompt
			}
			lineText := rawLines[i]
			disp := lineText
			if tui.VisibleWidth(disp) > textAvail {
				disp = tui.TruncateToWidth(disp, textAvail, "…", false)
			}
			body = append(body, lead+s.style(fgPrimary, disp))
			if i == curLineIdx {
				prefixText := utf16Prefix(lineText, curColUTF16)
				visOff := tui.VisibleWidth(prefixText)
				if visOff > textAvail-1 {
					visOff = textAvail - 1
				}
				cursorRow = 1 + (i - startLine)
				cursorCol = 2 + promptW + visOff
				showCursor = ed.Sendable
			}
		}
	}

	box := s.renderRoundedBox(cols, title, body, fgBorder, fgAccent+ansiBold)
	return box, cursorRow, cursorCol, showCursor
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

func (s *codexSession) renderSelectorLocked(sel fe.Selector, cols, maxRows int) []string {
	if maxRows < 3 {
		maxRows = 3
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

func (s *codexSession) renderCodexStatuslineLocked(cols int) string {
	parts := make([]string, 0, 8)

	model := s.effectiveModelLocked()
	if model != "" {
		parts = append(parts, s.style(fgPrimary+ansiBold, model))
	}
	if effort := s.effectiveEffortLocked(); effort != "" {
		parts = append(parts, s.style(fgAccent, effort))
	}
	if approval := s.effectiveApprovalLocked(); approval != "" {
		parts = append(parts, s.style(fgSubtle, approval))
	}
	if sandbox := s.effectiveSandboxLocked(); sandbox != "" {
		parts = append(parts, s.style(s.sandboxColor(sandbox), sandbox))
	}
	if branch := s.effectiveGitBranchLocked(); branch != "" {
		dirty := ""
		if s.codexState.GitDirty {
			dirty = "*"
		}
		parts = append(parts, s.style(fgSuccess, branch+dirty))
	}
	if s.lastFooter != nil && !s.lastFooter.ContextUsage.Unknown && s.lastFooter.ContextUsage.ContextWindow > 0 {
		pct := int(s.lastFooter.ContextUsage.Percent + 0.5)
		ctxColor := fgMuted
		if pct >= 85 {
			ctxColor = fgError
		} else if pct >= 65 {
			ctxColor = fgWarning
		}
		parts = append(parts, s.style(ctxColor, fmt.Sprintf("ctx %d%%", pct)))
	}
	if s.codexState.PlanMode {
		parts = append(parts, s.style(fgAccent+ansiBold, "plan"))
	}
	for _, extra := range s.codexState.Statusline {
		if clean := strings.TrimSpace(extra); clean != "" {
			parts = append(parts, s.style(fgMuted, clean))
		}
	}
	if s.lastFooter != nil {
		for _, ext := range s.lastFooter.ExtensionStatuses {
			plain := strings.TrimSpace(tui.StripTerminalSequences(ext))
			if plain == "" || strings.Contains(plain, codexStatePrefix) {
				continue
			}
			parts = append(parts, ext)
		}
	}

	sep := s.style(fgMuted, " · ")
	left := " " + strings.Join(parts, sep)
	right := s.style(fgMuted, "? help ")

	rw := tui.VisibleWidth(right)
	if cols <= rw+6 {
		return tui.TruncateToWidth(left, cols, "…", false)
	}
	leftMax := cols - rw
	left = tui.TruncateToWidth(left, leftMax, "…", false)
	return padRight(left, leftMax) + right
}

func (s *codexSession) effectiveModelLocked() string {
	if s.codexState.Model != "" {
		return s.codexState.Model
	}
	if s.lastFooter != nil && s.lastFooter.Model != "" {
		return s.lastFooter.Model
	}
	return "gpt-5.3-codex"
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
