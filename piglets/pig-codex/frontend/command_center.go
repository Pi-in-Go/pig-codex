package frontend

import (
	"fmt"
	"strings"

	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

const (
	commandCenterMinSplitCols = 86
	commandCenterGutterWidth  = 2 // 1-col vertical divider '│' + 1-col gap

	ccDividerDark   = "\x1b[38;2;74;80;88m"
	ccDividerLight  = "\x1b[38;2;208;215;222m" // #D0D7DE
	ccSelBgDark     = "\x1b[48;2;99;168;248m"  // #63A8F8
	ccSelBgLight    = "\x1b[48;2;164;205;251m" // #A4CDFB
	ccSelFgNavyBold = "\x1b[38;2;0;0;46;1m"
	ccDotActiveBlue = "\x1b[38;2;59;130;246m" // #3B82F6
)

type ccFilter int

const (
	ccFilterAll ccFilter = iota
	ccFilterNeedsYou
	ccFilterWorking
	ccFilterReady
	ccFilterInactive
	ccFilterCount
)

func (f ccFilter) label() string {
	switch f {
	case ccFilterNeedsYou:
		return "Needs you"
	case ccFilterWorking:
		return "Working"
	case ccFilterReady:
		return "Ready"
	case ccFilterInactive:
		return "Inactive"
	default:
		return "All"
	}
}

type ccGroupBy int

const (
	ccGroupByProject ccGroupBy = iota
	ccGroupByStatus
	ccGroupByDirectory
	ccGroupByCount
)

func (g ccGroupBy) label() string {
	switch g {
	case ccGroupByStatus:
		return "Status"
	case ccGroupByDirectory:
		return "Directory"
	default:
		return "Project"
	}
}

type ccGroup struct {
	label    string
	sessions []SessionSummary
}

func commandCenterLeftWidth(cols int) int {
	maxW := min(40, cols-50)
	w := 36
	if w > maxW {
		w = maxW
	}
	if w < 26 {
		w = 26
	}
	return w
}

func normalizeSessionStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "needs_you", "needs-you", "needs_input", "needs input", "waiting":
		return "needs_you"
	case "working", "running", "active", "busy":
		return "working"
	case "inactive", "idle", "stopped", "done", "closed":
		return "inactive"
	case "ready", "":
		return "ready"
	default:
		return "ready"
	}
}

func sessionStatusDisplay(status string) string {
	switch normalizeSessionStatus(status) {
	case "needs_you":
		return "Needs input"
	case "working":
		return "Working"
	case "inactive":
		return "Inactive"
	default:
		return "Ready"
	}
}

func (s *codexSession) effectiveSessionsLocked() []SessionSummary {
	if len(s.codexState.Sessions) > 0 {
		out := make([]SessionSummary, len(s.codexState.Sessions))
		for i, sess := range s.codexState.Sessions {
			if strings.TrimSpace(sess.Title) == "" {
				sess.Title = "Untitled task"
			}
			sess.Status = normalizeSessionStatus(sess.Status)
			if sess.Source == "" {
				sess.Source = "pig"
			}
			if sess.Cwd == "" {
				sess.Cwd = s.effectiveCwdLocked()
			}
			out[i] = sess
		}
		return out
	}

	// Fallback when CodexState.Sessions is empty: current PiG-Codex session + ActiveProcs.
	cwd := s.effectiveCwdLocked()
	status := "ready"
	if s.hasWorkingLocked() {
		status = "working"
	}
	out := make([]SessionSummary, 0, 1+len(s.codexState.ActiveProcs))
	out = append(out, SessionSummary{
		ID:        "current",
		Source:    "pig",
		Title:     "Untitled task",
		Cwd:       cwd,
		Status:    status,
		Active:    true,
		GitBranch: s.effectiveGitBranchLocked(),
	})
	for _, proc := range s.codexState.ActiveProcs {
		pStatus := "inactive"
		if proc.Running {
			pStatus = "working"
		}
		out = append(out, SessionSummary{
			ID:     fmt.Sprintf("proc-%d", proc.ID),
			Source: "pig",
			Title:  fmt.Sprintf("#%d %s", proc.ID, oneLine(proc.Command)),
			Cwd:    cwd,
			Status: pStatus,
		})
	}
	return out
}

func (s *codexSession) filteredAndGroupedSessionsLocked() (groups []ccGroup, flat []SessionSummary, counts [ccFilterCount]int) {
	all := s.effectiveSessionsLocked()
	counts[ccFilterAll] = len(all)
	filtered := make([]SessionSummary, 0, len(all))
	for _, sess := range all {
		st := normalizeSessionStatus(sess.Status)
		switch st {
		case "needs_you":
			counts[ccFilterNeedsYou]++
		case "working":
			counts[ccFilterWorking]++
		case "ready":
			counts[ccFilterReady]++
		case "inactive":
			counts[ccFilterInactive]++
		}
		if s.ccFilter == ccFilterAll ||
			(s.ccFilter == ccFilterNeedsYou && st == "needs_you") ||
			(s.ccFilter == ccFilterWorking && st == "working") ||
			(s.ccFilter == ccFilterReady && st == "ready") ||
			(s.ccFilter == ccFilterInactive && st == "inactive") {
			filtered = append(filtered, sess)
		}
	}

	switch s.ccGroupBy {
	case ccGroupByStatus:
		order := []struct {
			key   string
			label string
		}{
			{"needs_you", "Needs you"},
			{"working", "Working"},
			{"ready", "Ready"},
			{"inactive", "Inactive"},
		}
		buckets := make(map[string][]SessionSummary, 4)
		for _, sess := range filtered {
			st := normalizeSessionStatus(sess.Status)
			buckets[st] = append(buckets[st], sess)
		}
		for _, entry := range order {
			if list := buckets[entry.key]; len(list) > 0 {
				groups = append(groups, ccGroup{label: entry.label, sessions: list})
				flat = append(flat, list...)
			}
		}
	case ccGroupByDirectory:
		idxByKey := make(map[string]int)
		for _, sess := range filtered {
			key := strings.TrimSpace(sess.Cwd)
			if key == "" {
				key = "~"
			}
			if idx, ok := idxByKey[key]; ok {
				groups[idx].sessions = append(groups[idx].sessions, sess)
			} else {
				idxByKey[key] = len(groups)
				groups = append(groups, ccGroup{label: key, sessions: []SessionSummary{sess}})
			}
		}
		for _, g := range groups {
			flat = append(flat, g.sessions...)
		}
	default: // ccGroupByProject
		idxByKey := make(map[string]int)
		for _, sess := range filtered {
			key := s.relativizeCwdLocked(sess.Cwd)
			if key == "" {
				key = "~"
			}
			if idx, ok := idxByKey[key]; ok {
				groups[idx].sessions = append(groups[idx].sessions, sess)
			} else {
				idxByKey[key] = len(groups)
				groups = append(groups, ccGroup{label: key, sessions: []SessionSummary{sess}})
			}
		}
		for _, g := range groups {
			flat = append(flat, g.sessions...)
		}
	}
	return groups, flat, counts
}

func (s *codexSession) initCommandCenterSelectionLocked() {
	_, flat, _ := s.filteredAndGroupedSessionsLocked()
	s.ccScroll = 0
	s.ccSelected = 0
	for i, sess := range flat {
		if sess.Active {
			s.ccSelected = i
			return
		}
	}
}

func (s *codexSession) handleCommandCenterInputLocked(data string) (handled bool, sendCmd string, sendFn func(string)) {
	// Let Ctrl+C / Ctrl+D pass through to the host.
	if tui.MatchesKey(data, tui.Key.Ctrl("c")) || tui.MatchesKey(data, tui.Key.Ctrl("d")) {
		return false, "", nil
	}

	switch {
	case isEscapeKey(data), isRightKey(data):
		s.agentsOpen = false
		s.ccHelpOpen = false
		s.paintLocked()
		return true, "", nil

	case isUpKey(data), isRuneKey(data, "k"):
		_, flat, _ := s.filteredAndGroupedSessionsLocked()
		if len(flat) > 0 && s.ccSelected > 0 {
			s.ccSelected--
			s.paintLocked()
		}
		return true, "", nil

	case isDownKey(data), isRuneKey(data, "j"):
		_, flat, _ := s.filteredAndGroupedSessionsLocked()
		if len(flat) > 0 && s.ccSelected < len(flat)-1 {
			s.ccSelected++
			s.paintLocked()
		}
		return true, "", nil

	case isShiftTabKey(data):
		s.ccFilter = (s.ccFilter - 1 + ccFilterCount) % ccFilterCount
		s.ccSelected = 0
		s.ccScroll = 0
		s.paintLocked()
		return true, "", nil

	case isTabKey(data):
		s.ccFilter = (s.ccFilter + 1) % ccFilterCount
		s.ccSelected = 0
		s.ccScroll = 0
		s.paintLocked()
		return true, "", nil

	case isRuneKey(data, "g"):
		s.ccGroupBy = (s.ccGroupBy + 1) % ccGroupByCount
		s.ccSelected = 0
		s.ccScroll = 0
		s.paintLocked()
		return true, "", nil

	case isRuneKey(data, "n"):
		s.agentsOpen = false
		s.ccHelpOpen = false
		s.paintLocked()
		if s.env.Send != nil {
			return true, "/clear", s.env.Send
		}
		return true, "", nil

	case isQuestionKey(data):
		s.ccHelpOpen = !s.ccHelpOpen
		s.paintLocked()
		return true, "", nil

	case isEnterKey(data):
		_, flat, _ := s.filteredAndGroupedSessionsLocked()
		var target *SessionSummary
		if s.ccSelected >= 0 && s.ccSelected < len(flat) {
			cp := flat[s.ccSelected]
			target = &cp
		}
		s.agentsOpen = false
		s.ccHelpOpen = false
		s.paintLocked()
		if target != nil && !target.Active && target.ID != "" && !strings.HasPrefix(target.ID, "proc-") {
			if s.env.Send != nil {
				return true, "/takeover " + target.ID, s.env.Send
			}
		}
		return true, "", nil
	}

	// Consume other keys while Command Center has focus so they don't type into the unfocused composer.
	return true, "", nil
}

func (s *codexSession) renderCommandCenterLocked(width, rows int) []string {
	out := make([]string, rows)
	if width <= 0 || rows <= 0 {
		return out
	}
	pal := s.paletteLocked()
	groups, flat, counts := s.filteredAndGroupedSessionsLocked()

	if len(flat) == 0 {
		s.ccSelected = 0
		s.ccScroll = 0
	} else {
		if s.ccSelected < 0 {
			s.ccSelected = 0
		}
		if s.ccSelected >= len(flat) {
			s.ccSelected = len(flat) - 1
		}
	}

	// Row 0: "  Command Center  by Project  g"
	titlePart := s.style(pal.fgPrimary+ansiBold, "Command Center")
	groupPart := s.style(pal.fgMuted, "  by "+s.ccGroupBy.label())
	gBadge := s.style(ansiDim+pal.fgMuted, "  g")
	row0 := "  " + titlePart + groupPart + gBadge
	out[0] = clampLineWidth(row0, width)

	// Row 1: Filter tabs ("  All <N>  Needs you <M> ...")
	if rows >= 2 {
		out[1] = clampLineWidth(s.renderCommandCenterTabsLocked(width, pal, counts), width)
	}
	// Row 2: horizontal separator rule (matches upstream app/agent_center/render.rs).
	if rows >= 3 && width >= 4 {
		out[2] = clampLineWidth("  "+s.style(pal.fgBorder, strings.Repeat("─", max(1, width-4))), width)
	}
	footerStart := rows - 1
	var helpLines []string
	if s.ccHelpOpen && rows >= 8 {
		helpLines = []string{
			s.style(pal.fgMuted, "  ↑/↓ move · enter open · n new"),
			s.style(pal.fgMuted, "  tab filter · g group · →/esc back"),
		}
		footerStart = rows - 1 - len(helpLines)
	}

	// Render grouped session list in rows [4 .. footerStart) (blank row 3 after separator).
	listTop := 4
	listBudget := footerStart - listTop
	if listBudget > 0 {
		if len(flat) == 0 {
			emptyMsg := fmt.Sprintf("  No %s sessions.", strings.ToLower(s.ccFilter.label()))
			out[listTop] = clampLineWidth(s.style(ansiDim+pal.fgMuted, emptyMsg), width)
		} else {
			type visualRow struct {
				text       string
				sessionIdx int // -1 for group header
			}
			vrows := make([]visualRow, 0, len(groups)+len(flat)*2)
			selStartRow := 0
			selEndRow := 0
			selGroupHeaderRow := -1
			flatIdx := 0
			for gi, g := range groups {
				if gi > 0 {
					vrows = append(vrows, visualRow{text: "", sessionIdx: -1})
				}
				groupHeaderRow := len(vrows)
				vrows = append(vrows, visualRow{
					text:       s.renderCommandCenterGroupHeaderLocked(g.label, len(g.sessions), width, pal),
					sessionIdx: -1,
				})
				for si, sess := range g.sessions {
					selected := flatIdx == s.ccSelected
					r1, r2 := s.renderCommandCenterSessionRowsLocked(sess, selected, width, pal)
					if selected {
						selStartRow = len(vrows)
						selEndRow = len(vrows) + 1
						if si == 0 {
							selGroupHeaderRow = groupHeaderRow
						}
					}
					vrows = append(vrows,
						visualRow{text: r1, sessionIdx: flatIdx},
						visualRow{text: r2, sessionIdx: flatIdx},
					)
					flatIdx++
				}
			}

			// Keep selected session (and its group header if first in group) in view.
			wantTop := selStartRow
			if selGroupHeaderRow >= 0 && selGroupHeaderRow < wantTop {
				wantTop = selGroupHeaderRow
			}
			if wantTop < s.ccScroll {
				s.ccScroll = wantTop
			}
			if selEndRow >= s.ccScroll+listBudget {
				s.ccScroll = selEndRow - listBudget + 1
			}
			maxScroll := max(0, len(vrows)-listBudget)
			if s.ccScroll > maxScroll {
				s.ccScroll = maxScroll
			}
			if s.ccScroll < 0 {
				s.ccScroll = 0
			}

			for i := 0; i < listBudget && s.ccScroll+i < len(vrows); i++ {
				out[listTop+i] = clampLineWidth(vrows[s.ccScroll+i].text, width)
			}
		}
	}

	// Inline help lines above footer when toggled.
	for i, hl := range helpLines {
		r := footerStart + i
		if r >= 0 && r < rows-1 {
			out[r] = clampLineWidth(hl, width)
		}
	}

	// Bottom footer row.
	if rows >= 4 {
		footerText := "  ? help · esc back · ↑/↓ move · enter open"
		footerTrunc := tui.TruncateToWidth(footerText, max(1, width-4), " …", false)
		out[rows-1] = clampLineWidth(s.style(ansiDim+pal.fgMuted, footerTrunc), width)
	}
	return out
}

func (s *codexSession) renderCommandCenterTabsLocked(width int, pal themePalette, counts [ccFilterCount]int) string {
	tabs := []ccFilter{ccFilterAll, ccFilterNeedsYou}
	if s.ccFilter != ccFilterAll && s.ccFilter != ccFilterNeedsYou {
		tabs = append(tabs, s.ccFilter)
	}
	var b strings.Builder
	b.WriteString("  ")
	for i, tab := range tabs {
		if i > 0 {
			b.WriteString(" ")
		}
		label := fmt.Sprintf(" %s %d ", tab.label(), counts[tab])
		if tab == s.ccFilter {
			if s.noColor {
				b.WriteString(ansiReverse + label + ansiReset)
			} else {
				b.WriteString(pal.bgComposer + pal.fgPrimary + ansiBold + label + ansiReset)
			}
		} else {
			b.WriteString(s.style(pal.fgMuted, label))
		}
	}
	rendered := b.String()
	// Upstream renders a dim '›' overflow indicator at the right edge of the tab bar
	// when additional filter tabs exist beyond the visible strip (agent_center/render.rs:239-244).
	if width >= 10 {
		w := tui.VisibleWidth(rendered)
		gap := width - 2 - w - 1
		if gap >= 1 {
			rendered += strings.Repeat(" ", gap) + s.style(ansiDim+pal.fgMuted, "›")
		}
	}
	return tui.TruncateToWidth(rendered, width, "…", false)
}

func (s *codexSession) renderCommandCenterGroupHeaderLocked(label string, count, width int, pal themePalette) string {
	countStr := fmt.Sprintf("  %d", count)
	avail := max(4, width-2-len(countStr)-2)
	dispLabel := centerTruncatePath(label, avail)
	return "  " + s.style(ansiDim+pal.fgMuted, dispLabel) + s.style(ansiDim+pal.fgMuted, countStr)
}

func (s *codexSession) renderCommandCenterSessionRowsLocked(sess SessionSummary, selected bool, width int, pal themePalette) (string, string) {
	status := normalizeSessionStatus(sess.Status)
	dot := "○"
	dotStyle := ansiDim + pal.fgMuted
	switch {
	case status == "needs_you":
		dot = "●"
		dotStyle = pal.fgError + ansiBold
	case status == "working":
		dot = "●"
		dotStyle = pal.fgSuccess + ansiBold
	}
	selGlyph := " "
	if selected {
		selGlyph = "›"
	}

	title := strings.TrimSpace(oneLine(sess.Title))
	if title == "" {
		title = "Untitled task"
	}

	statusLabel := sessionStatusDisplay(status)
	switch strings.ToLower(strings.TrimSpace(sess.Source)) {
	case "codex":
		statusLabel += " · codex"
	case "linked":
		statusLabel += " · linked"
	}

	// Prefix layout: " › ● " = 5 cols; Line 2: "     " = 5 cols (aligned under Title).
	titleBudget := max(4, width-6)
	truncTitle := tui.TruncateToWidth(title, titleBudget, "…", false)
	statusBudget := max(4, width-6)
	truncStatus := tui.TruncateToWidth(statusLabel, statusBudget, "…", false)

	if selected {
		line1Plain := "  " + selGlyph + " " + dot + " " + truncTitle
		line2Plain := "      " + truncStatus
		return s.renderCommandCenterSelectedRow(line1Plain, width, pal),
			s.renderCommandCenterSelectedRow(line2Plain, width, pal)
	}

	line1 := "  " + selGlyph + " " + s.style(dotStyle, dot) + " " + s.style(pal.fgPrimary, truncTitle)
	line2 := "      " + s.style(ansiDim+pal.fgMuted, truncStatus)
	return line1, line2
}

func (s *codexSession) renderCommandCenterSelectedRow(plain string, width int, pal themePalette) string {
	padded := padRight(tui.TruncateToWidth(plain, width, "…", false), width)
	if s.noColor {
		return ansiReverse + padded + ansiReset
	}
	bg := ccSelBgDark
	if !pal.isDark {
		bg = ccSelBgLight
	}
	return bg + ccSelFgNavyBold + padded + ansiReset
}

func truncateLeftPath(path string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	if tui.VisibleWidth(path) <= maxWidth {
		return path
	}
	if maxWidth <= 2 {
		return tui.TruncateToWidth(path, maxWidth, "", false)
	}
	// Prefer keeping the trailing path component as "…/<tail>".
	if idx := strings.LastIndexAny(path, "/\\"); idx >= 0 && idx+1 < len(path) {
		tail := "…" + path[idx:]
		if tui.VisibleWidth(tail) <= maxWidth {
			return tail
		}
	}
	runes := []rune(path)
	if len(runes) >= maxWidth {
		return "…" + string(runes[len(runes)-(maxWidth-1):])
	}
	return tui.TruncateToWidth(path, maxWidth, "…", false)
}
