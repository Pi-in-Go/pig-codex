package frontend

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

func openTestSession(t *testing.T, cols, rows int, extraEnv map[string]string) (*codexSession, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	getenv := func(key string) string {
		if v, ok := extraEnv[key]; ok {
			return v
		}
		switch key {
		case "COLUMNS":
			if cols > 0 {
				return itoa(cols)
			}
		case "LINES":
			if rows > 0 {
				return itoa(rows)
			}
		}
		return ""
	}
	sess, err := New().Open(fe.Env{
		Out:     &buf,
		Columns: cols,
		Getenv:  getenv,
		AppName: "pig-codex",
		Version: "0.1.0",
	})
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	if sess == nil {
		t.Fatalf("Open() returned nil session")
	}
	cs := sess.(*codexSession)
	// Override deterministic viewport dimensions for headless tests where /dev/tty may have its own size.
	cs.mu.Lock()
	if cols > 0 {
		cs.cols = cols
	}
	if rows > 0 {
		cs.rows = rows
	}
	cs.mu.Unlock()
	t.Cleanup(func() {
		_ = cs.Close()
	})
	return cs, &buf
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var digits [20]byte
	i := len(digits)
	for v > 0 {
		i--
		digits[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		digits[i] = '-'
	}
	return string(digits[i:])
}

func TestOpenStockTUIFallback(t *testing.T) {
	var buf bytes.Buffer
	sess, err := New().Open(fe.Env{
		Out:     &buf,
		Columns: 80,
		Getenv: func(key string) string {
			if key == "PIG_CODEX_STOCK_TUI" {
				return "1"
			}
			return ""
		},
	})
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	if sess != nil {
		_ = sess.Close()
		t.Fatalf("expected nil session when PIG_CODEX_STOCK_TUI=1")
	}
}

func TestStartupSizeAndAltScreenGuards(t *testing.T) {
	var buf bytes.Buffer
	// Pass nil Getenv to verify Open never gates size query on env.Getenv != nil.
	sess, err := New().Open(fe.Env{
		Out:     &buf,
		Columns: 96,
		Getenv:  nil,
	})
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	cs := sess.(*codexSession)
	mainCols, dockCols := cs.Columns()
	if mainCols <= 0 || dockCols <= 0 {
		t.Fatalf("expected positive columns, got main=%d dock=%d", mainCols, dockCols)
	}
	enterSeq := buf.String()
	if !strings.Contains(enterSeq, "\x1b[?7l") {
		t.Errorf("expected auto-wrap disable \\x1b[?7l on enter alt screen, got %q", enterSeq)
	}
	if !strings.Contains(enterSeq, "\x1b[?1000h\x1b[?1006h") {
		t.Errorf("expected SGR mouse enable on enter alt screen, got %q", enterSeq)
	}

	buf.Reset()
	if err := cs.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	leaveSeq := buf.String()
	if !strings.Contains(leaveSeq, "\x1b[?7h") {
		t.Errorf("expected auto-wrap restore \\x1b[?7h on leave alt screen, got %q", leaveSeq)
	}
	if !strings.Contains(leaveSeq, "\x1b[?1006l\x1b[?1000l") {
		t.Errorf("expected SGR mouse disable on leave alt screen, got %q", leaveSeq)
	}
}

func TestCodexStateExtractionNoJSONLeak(t *testing.T) {
	cs, _ := openTestSession(t, 100, 28, nil)

	state := CodexState{
		Model:          "gpt-5.3-codex",
		Effort:         "high",
		ApprovalPolicy: "on-request",
		SandboxMode:    "workspace-write",
		PlanMode:       true,
		Cwd:            "/repo/app",
		GitBranch:      "feat/codex",
		GitDirty:       true,
		Version:        "0.9.0",
		Statusline:     []string{"sandbox-ok"},
	}
	rawJSON, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal CodexState: %v", err)
	}

	err = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{
				Kind:   fe.Insert,
				Region: fe.RegionDock,
				ID:     "editor",
				Index:  0,
				Node:   fe.Editor{Text: "", Sendable: true},
			},
			{
				Kind:   fe.Insert,
				Region: fe.RegionDock,
				ID:     "footer",
				Index:  1,
				Node: fe.Footer{
					Model: "fallback-model",
					ContextUsage: fe.ContextUsage{
						Percent:       42.0,
						ContextWindow: 200000,
					},
					ExtensionStatuses: []string{
						"codex-state:" + string(rawJSON),
						"ext-ok",
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}

	cs.mu.Lock()
	lines, _, _, _ := cs.renderFrameLocked(100, 28)
	cs.mu.Unlock()

	plain := tui.StripTerminalSequences(strings.Join(lines, "\n"))
	if strings.Contains(plain, "codex-state:") || strings.Contains(plain, `"approvalPolicy"`) {
		t.Fatalf("raw codex-state JSON leaked into rendered frame:\n%s", plain)
	}
	for _, want := range []string{"gpt-5.3-codex", "high", "on-request", "workspace-write", "feat/codex*", "ctx 42%", "? help"} {
		if !strings.Contains(plain, want) {
			t.Errorf("expected rendered frame to contain %q, got:\n%s", want, plain)
		}
	}
}

func TestPlanBoxRenderingAndCollapseToggle(t *testing.T) {
	cs, _ := openTestSession(t, 88, 24, nil)

	state := CodexState{
		Model: "gpt-5.3-codex",
		Plan: []PlanStep{
			{Step: "Inspect repository", Status: "completed"},
			{Step: "Implement frontend", Status: "in_progress"},
			{Step: "Run porter audit", Status: "pending"},
		},
	}
	rawJSON, _ := json.Marshal(state)
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Sendable: true}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{
				ExtensionStatuses: []string{"codex-state:" + string(rawJSON)},
			}},
		},
	})

	cs.mu.Lock()
	lines, _, _, _ := cs.renderFrameLocked(88, 24)
	cs.mu.Unlock()
	plain := tui.StripTerminalSequences(strings.Join(lines, "\n"))

	for _, want := range []string{"Plan (1/3)", "☑ Inspect repository", "◐ Implement frontend", "☐ Run porter audit"} {
		if !strings.Contains(plain, want) {
			t.Errorf("expected plan box to contain %q, got:\n%s", want, plain)
		}
	}

	// Toggle collapse via Kitty CSI-u Ctrl+P (\x1b[112;5u).
	if !cs.HandleInput("\x1b[112;5u") {
		t.Fatalf("expected HandleInput to consume Kitty Ctrl+P")
	}
	cs.mu.Lock()
	linesCollapsed, _, _, _ := cs.renderFrameLocked(88, 24)
	cs.mu.Unlock()
	plainCollapsed := tui.StripTerminalSequences(strings.Join(linesCollapsed, "\n"))
	if !strings.Contains(plainCollapsed, "collapsed") {
		t.Errorf("expected collapsed plan indicator after Ctrl+P, got:\n%s", plainCollapsed)
	}
}

func TestSelectorConfirmAndWindowing(t *testing.T) {
	cs, _ := openTestSession(t, 80, 14, nil)

	items := make([]fe.SelectorItem, 20)
	for i := range items {
		items[i] = fe.SelectorItem{
			ID:      "item-" + itoa(i),
			Label:   "Option " + itoa(i),
			Detail:  "detail-" + itoa(i),
			Checked: i == 10,
		}
	}
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{
				Kind:   fe.Insert,
				Region: fe.RegionDock,
				ID:     "selector.models",
				Index:  0,
				Node: fe.Selector{
					Title:       "Switch Model",
					Description: "Pick a Codex model",
					Searchable:  true,
					Query:       "opt",
					Items:       items,
					Selected:    "item-10",
					Tabs:        []fe.SelectorTab{{ID: "all", Label: "All"}, {ID: "fast", Label: "Fast"}},
					Tab:         "all",
					Status:      "20 models available",
					Confirm:     "Apply selected model?",
				},
			},
		},
	})

	cs.mu.Lock()
	lines, _, _, _ := cs.renderFrameLocked(80, 14)
	cs.mu.Unlock()
	plain := tui.StripTerminalSequences(strings.Join(lines, "\n"))

	for _, want := range []string{"Switch Model", "[All]", "Pick a Codex model", "/ opt", "Option 10", "↑ ", "↓ ", "Confirm: Apply selected model?", "20 models available"} {
		if !strings.Contains(plain, want) {
			t.Errorf("expected selector frame to contain %q, got:\n%s", want, plain)
		}
	}
}

func TestNoColorZeroColorSGRs(t *testing.T) {
	cs, buf := openTestSession(t, 80, 24, map[string]string{"NO_COLOR": "1"})
	buf.Reset()

	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "msg.1", Index: 0, Node: fe.MarkdownText{Role: fe.RoleUser, Text: "hello"}},
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "tool.1", Index: 1, Node: fe.ToolCard{
				Name:   "edit",
				Status: fe.ToolDone,
				Diff:   &fe.Diff{Path: "main.go", Text: "@@ -1,1 +1,1 @@\n-old\n+new"},
			}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "hi", Cursor: 2, Sendable: true}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{
				Model:             "gpt-5.3-codex",
				ExtensionStatuses: []string{"\x1b[38;5;196mred-status\x1b[0m"},
			}},
		},
	})

	painted := buf.String()
	if painted == "" {
		t.Fatalf("expected non-empty paint output")
	}
	colorRe := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	for _, seq := range colorRe.FindAllString(painted, -1) {
		if hasColorSGR(seq) {
			t.Fatalf("found forbidden color SGR %q under NO_COLOR=1", seq)
		}
	}
}

func hasColorSGR(seq string) bool {
	params := strings.TrimSuffix(strings.TrimPrefix(seq, "\x1b["), "m")
	if params == "" || params == "0" {
		return false
	}
	for _, p := range strings.Split(params, ";") {
		switch p {
		case "38", "39", "48", "49", "58":
			return true
		}
		if len(p) == 2 && (p[0] == '3' || p[0] == '4' || p[0] == '9') {
			return true
		}
		if len(p) == 3 && strings.HasPrefix(p, "10") {
			return true
		}
	}
	return false
}

func TestOverlaySIGWINCHRetentionAndClamp(t *testing.T) {
	cs, _ := openTestSession(t, 80, 24, nil)

	tallLines := make([]string, 0, 30)
	tallLines = append(tallLines, "╭"+strings.Repeat("─", 38)+"╮")
	for i := range 28 {
		tallLines = append(tallLines, "│ Overlay line "+itoa(i)+strings.Repeat(" ", 24-len(itoa(i)))+"│")
	}
	tallLines = append(tallLines, "╰"+strings.Repeat("─", 38)+"╯")

	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Sendable: true}},
			{Kind: fe.Insert, Region: fe.RegionOverlay, ID: "overlay.help", Index: 0, Node: fe.Overlay{
				Lines:  tallLines,
				Width:  40,
				Anchor: "center",
			}},
		},
	})

	// Simulate transient empty-lines overlay frame during SIGWINCH shrink to 60x10.
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Update, Region: fe.RegionOverlay, ID: "overlay.help", Index: 0, Node: fe.Overlay{
				Lines:  nil,
				Width:  40,
				Anchor: "center",
			}},
		},
	})

	cs.mu.Lock()
	lines, _, _, _ := cs.renderFrameLocked(60, 10)
	cs.mu.Unlock()

	plain := tui.StripTerminalSequences(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "Overlay line 0") {
		t.Fatalf("expected cached overlay content to be retained across SIGWINCH, got:\n%s", plain)
	}
	// Verify top and bottom borders preserved and no double-boxing.
	if !strings.Contains(lines[0], "╭") || !strings.Contains(lines[len(lines)-1], "╰") {
		t.Errorf("expected clamped overlay to preserve top ╭ and bottom ╰ borders:\n%s", plain)
	}
	if strings.Contains(plain, "╭─╭") || strings.Contains(plain, "│╭") {
		t.Errorf("unexpected double-boxed overlay:\n%s", plain)
	}
}

func TestComposerVisibilityAndBoxSymmetryAtSmallSizes(t *testing.T) {
	sizes := [][2]int{{60, 18}, {18, 5}}
	for _, sz := range sizes {
		cols, rows := sz[0], sz[1]
		cs, _ := openTestSession(t, cols, rows, nil)
		_ = cs.Apply(fe.Frame{
			Ops: []fe.Op{
				{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "fix bug", Cursor: 7, Sendable: true}},
				{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{Model: "gpt-5.3-codex"}},
			},
		})

		cs.mu.Lock()
		lines, _, _, showCursor := cs.renderFrameLocked(cols, rows)
		cs.mu.Unlock()

		if len(lines) != rows {
			t.Fatalf("size %dx%d: expected %d rows, got %d", cols, rows, rows, len(lines))
		}
		if !showCursor {
			t.Errorf("size %dx%d: expected composer cursor visible", cols, rows)
		}

		plain := tui.StripTerminalSequences(strings.Join(lines, "\n"))
		if !strings.Contains(plain, "›") || !strings.Contains(plain, "fix bug") {
			t.Errorf("size %dx%d: composer not visible:\n%s", cols, rows, plain)
		}

		// Verify box symmetry: every ╭ has a matching ╮ and every ╰ has a matching ╯, and widths <= cols.
		topCount, botCount := 0, 0
		for r, line := range lines {
			w := tui.VisibleWidth(line)
			if w > cols {
				t.Errorf("size %dx%d row %d: visible width %d exceeds cols %d: %q", cols, rows, r, w, cols, line)
			}
			p := tui.StripTerminalSequences(line)
			if strings.Contains(p, "╭") {
				topCount++
				if !strings.Contains(p, "╮") {
					t.Errorf("size %dx%d row %d: unmatched ╭ without ╮: %q", cols, rows, r, p)
				}
			}
			if strings.Contains(p, "╰") {
				botCount++
				if !strings.Contains(p, "╯") {
					t.Errorf("size %dx%d row %d: unmatched ╰ without ╯: %q", cols, rows, r, p)
				}
			}
		}
		if topCount == 0 || topCount != botCount {
			t.Errorf("size %dx%d: asymmetric box borders top=%d bot=%d\n%s", cols, rows, topCount, botCount, plain)
		}
	}
}

func TestKittyKeysAndKeyReleaseIgnored(t *testing.T) {
	cs, _ := openTestSession(t, 80, 24, nil)
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "tool.1", Index: 0, Node: fe.ToolCard{
				Name:   "bash",
				Header: "$ ls",
				Status: fe.ToolDone,
				Output: "a\nb\nc\nd\ne\nf\n",
			}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Sendable: true}},
		},
	})

	// Kitty key-release for Ctrl+E (\x1b[101;5:3u) MUST NOT toggle expandTools.
	if cs.HandleInput("\x1b[101;5:3u") {
		t.Fatalf("expected Kitty key-release event to be ignored")
	}
	if cs.expandTools {
		t.Fatalf("expandTools should remain false on key release")
	}

	// Kitty CSI-u press for Ctrl+E (\x1b[101;5u) MUST toggle expandTools.
	if !cs.HandleInput("\x1b[101;5u") {
		t.Fatalf("expected Kitty Ctrl+E press to be handled")
	}
	if !cs.expandTools {
		t.Fatalf("expected expandTools to become true after Kitty Ctrl+E")
	}
}
