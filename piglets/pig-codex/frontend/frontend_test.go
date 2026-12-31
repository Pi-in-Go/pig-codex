package frontend

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	fe "github.com/Pi-in-Go/PiG/extensions/sdk/frontend"
	"github.com/Pi-in-Go/PiG/extensions/sdk/tui"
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

func TestSidebarHideToggleMCPStatuslineAndPersistentFooter(t *testing.T) {
	cs, _ := openTestSession(t, 120, 30, map[string]string{"HOME": "/home/tester"})
	state := CodexState{
		Model:      "gpt-5.3-codex",
		Cwd:        "/home/tester/work",
		Persistent: true,
		Statusline: []string{"model", "mcp:docs"},
		Goal:       "Ship the release",
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	_ = cs.Apply(fe.Frame{Ops: []fe.Op{
		{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "keep my draft", Cursor: 13, Sendable: true}},
		{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{
			ExtensionStatuses: []string{codexStatePrefix + string(raw)},
		}},
	}})

	// Ctrl+X a opens the Command Center sidebar.
	if !cs.HandleInput("\x18") || !cs.HandleInput("a") {
		t.Fatalf("expected Ctrl+X a chord to be consumed")
	}
	cs.mu.Lock()
	lines, _, _, _ := cs.renderFrameLocked(120, 30)
	cs.mu.Unlock()
	if plain := tui.StripTerminalSequences(strings.Join(lines, "\n")); !strings.Contains(plain, "Command Center") {
		t.Fatalf("expected Command Center split before hide toggle:\n%s", plain)
	}

	// Ctrl+X o hides sidebars without disturbing the draft.
	if !cs.HandleInput("\x18") || !cs.HandleInput("o") {
		t.Fatalf("expected Ctrl+X o chord to be consumed")
	}
	cs.mu.Lock()
	hidden := cs.sidebarsHidden
	agentsOpen := cs.agentsOpen
	lines, _, _, _ = cs.renderFrameLocked(120, 30)
	cs.mu.Unlock()
	if !hidden || agentsOpen {
		t.Fatalf("expected sidebars hidden and focus returned, hidden=%v agentsOpen=%v", hidden, agentsOpen)
	}
	plain := tui.StripTerminalSequences(strings.Join(lines, "\n"))
	if strings.Contains(plain, "Command Center") {
		t.Fatalf("expected Command Center hidden after Ctrl+X o:\n%s", plain)
	}
	for _, want := range []string{"mcp:docs", "∞ Persistent", "keep my draft"} {
		if !strings.Contains(plain, want) {
			t.Errorf("expected %q after hiding sidebars:\n%s", want, plain)
		}
	}

	// Toggling back restores the sidebar state.
	if !cs.HandleInput("\x18") || !cs.HandleInput("o") {
		t.Fatalf("expected second Ctrl+X o chord to be consumed")
	}
	cs.mu.Lock()
	if cs.sidebarsHidden {
		cs.mu.Unlock()
		t.Fatalf("expected second Ctrl+X o to restore sidebars")
	}
	cs.mu.Unlock()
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

func TestCodexStateExtractionNoJSONLeakAndTwoLineFooter(t *testing.T) {
	cs, _ := openTestSession(t, 100, 28, map[string]string{"HOME": "/home/tester"})

	state := CodexState{
		Model:          "gpt-6.1-sol",
		Effort:         "medium",
		ApprovalPolicy: "on-request",
		SandboxMode:    "danger-full-access",
		PlanMode:       true,
		Cwd:            "/home/tester/work/app",
		GitBranch:      "feat/codex",
		GitDirty:       true,
		Version:        "0.1.0",
		Statusline:     []string{"model-with-reasoning", "current-dir", "git-branch", "context-used", "sandbox"},
		Sessions:       []SessionSummary{{ID: "s1", Source: "pig", Title: "Current", Status: "ready", Active: true}, {ID: "s2", Source: "codex", Title: "Other", Status: "inactive"}},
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
	// Never leak raw statusline item IDs or OpenAI Codex branding.
	for _, forbidden := range []string{"model · effort · permissions", "OpenAI Codex", "Ask Codex"} {
		if strings.Contains(plain, forbidden) {
			t.Fatalf("forbidden string %q appeared in rendered frame:\n%s", forbidden, plain)
		}
	}
	// Check PiG-Codex unboxed header, flat composer placeholder, and 2-line footer.
	for _, want := range []string{
		">_ PiG-Codex (v0.1.0)",
		"~/work/app",
		"Ask PiG-Codex to do anything",
		"gpt-6.1-sol medium · ~/work/app · feat/codex* · ctx 42% · danger-full-access",
		"← for agents · ? for shortcuts",
		"Plan mode (⇧tab to cycle)",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("expected rendered frame to contain %q, got:\n%s", want, plain)
		}
	}
	// Header and composer must NOT be wrapped in rounded boxes.
	if strings.Contains(plain, "╭") || strings.Contains(plain, "╰") {
		t.Errorf("expected unboxed header and flat composer band with zero rounded box borders:\n%s", plain)
	}
}

func TestPlanBoxRenderingAndCollapseToggle(t *testing.T) {
	cs, _ := openTestSession(t, 88, 24, nil)

	state := CodexState{
		Model:    "gpt-5.3-codex",
		PlanMode: true,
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

	for _, want := range []string{"Plan (1/3)", "✔ Inspect repository", "□ Implement frontend", "□ Run porter audit"} {
		if !strings.Contains(plain, want) {
			t.Errorf("expected plan box to contain %q, got:\n%s", want, plain)
		}
	}
	rawJoined := strings.Join(lines, "\n")
	if !strings.Contains(rawJoined, ansiStrikeDim) {
		t.Errorf("expected completed plan step to use strikethrough dim SGR %q", ansiStrikeDim)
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
		if topCount != botCount {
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

func TestStockBannerSuppressionAndWarningCaptureToF2Drawer(t *testing.T) {
	cs, _ := openTestSession(t, 100, 32, map[string]string{"HOME": "/home/tester"})

	state := CodexState{
		Model:    "gpt-6.1-sol",
		Effort:   "medium",
		Cwd:      "/home/tester",
		Version:  "0.1.0",
		Warnings: []string{"Codex config deprecated key"},
	}
	rawJSON, _ := json.Marshal(state)

	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{
				Kind:   fe.Insert,
				Region: fe.RegionMain,
				ID:     "startup.banner",
				Index:  0,
				Node: fe.Lines{Lines: []string{
					"████████  ██  ██████",
					"v0.9.0+1.7.0  escape interrupt",
					"Press ctrl+o to expand tools",
					"PiG can explain its own features",
					"",
					"[Context]",
					"  AGENTS.md",
					"",
					"[Skills]",
					"  ovnfs",
					"",
					"[Extension issues]",
					"  legacy-ext failed to load",
					"",
					"[Skill warnings]",
					"  broken-skill missing frontmatter",
				}},
			},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Sendable: true}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{
				ExtensionStatuses: []string{"codex-state:" + string(rawJSON)},
			}},
		},
	})

	cs.mu.Lock()
	lines, _, _, _ := cs.renderFrameLocked(100, 32)
	cs.mu.Unlock()
	plain := tui.StripTerminalSequences(strings.Join(lines, "\n"))

	for _, forbidden := range []string{"v0.9.0+1.7.0", "escape interrupt", "PiG can explain", "[Context]", "[Skills]", "[Extension issues]", "legacy-ext failed"} {
		if strings.Contains(plain, forbidden) {
			t.Errorf("expected stock PiG startup line %q to be suppressed, got:\n%s", forbidden, plain)
		}
	}
	if !strings.Contains(plain, "⚠ 3 warnings · f2 to view") {
		t.Fatalf("expected 3 merged warnings badge in footer, got:\n%s", plain)
	}

	// Press F2 (\x1bOQ) to open the warnings drawer.
	if !cs.HandleInput("\x1bOQ") {
		t.Fatalf("expected F2 to toggle warnings drawer")
	}
	cs.mu.Lock()
	drawerLines, _, _, _ := cs.renderFrameLocked(100, 32)
	cs.mu.Unlock()
	drawerPlain := tui.StripTerminalSequences(strings.Join(drawerLines, "\n"))
	if !strings.Contains(drawerPlain, "Warnings · 1 of 3") || !strings.Contains(drawerPlain, "Codex config deprecated key") {
		t.Fatalf("expected first warning in drawer, got:\n%s", drawerPlain)
	}

	// Cycle with Right arrow to the captured host warning.
	if !cs.HandleInput("\x1b[C") {
		t.Fatalf("expected Right arrow to cycle warnings")
	}
	cs.mu.Lock()
	drawerLines2, _, _, _ := cs.renderFrameLocked(100, 32)
	cs.mu.Unlock()
	drawerPlain2 := tui.StripTerminalSequences(strings.Join(drawerLines2, "\n"))
	if !strings.Contains(drawerPlain2, "Warnings · 2 of 3") || !strings.Contains(drawerPlain2, "legacy-ext failed to load") {
		t.Fatalf("expected second warning after Right arrow, got:\n%s", drawerPlain2)
	}

	// Press 'k' to keep & advance to warning 3 of 3.
	if !cs.HandleInput("k") {
		t.Fatalf("expected 'k' to keep and advance to next warning")
	}
	cs.mu.Lock()
	drawerLines3, _, _, _ := cs.renderFrameLocked(100, 32)
	cs.mu.Unlock()
	drawerPlain3 := tui.StripTerminalSequences(strings.Join(drawerLines3, "\n"))
	if !strings.Contains(drawerPlain3, "Warnings · 3 of 3") || !strings.Contains(drawerPlain3, "broken-skill missing frontmatter") {
		t.Fatalf("expected third warning after 'k', got:\n%s", drawerPlain3)
	}

	// Press Esc to dismiss all warnings and close drawer.
	if !cs.HandleInput("\x1b") {
		t.Fatalf("expected Esc to dismiss warnings drawer")
	}
	cs.mu.Lock()
	afterDismiss, _, _, _ := cs.renderFrameLocked(100, 32)
	cs.mu.Unlock()
	afterPlain := tui.StripTerminalSequences(strings.Join(afterDismiss, "\n"))
	if strings.Contains(afterPlain, "⚠ 3 warnings") || strings.Contains(afterPlain, "Warnings ·") {
		t.Fatalf("expected warnings dismissed after Esc, got:\n%s", afterPlain)
	}
}

func TestCenteredBrailleWatermarkAndDisappearance(t *testing.T) {
	cs, _ := openTestSession(t, 100, 36, nil)

	// Provide a custom Mark to verify frame.Mark capture too.
	mark := &fe.Mark{
		Width:  6,
		Height: 6,
		Pixels: []fe.MarkPixel{
			{X: 1, Y: 1, Color: "#ff99cc"}, {X: 2, Y: 1, Color: "#ff99cc"}, {X: 3, Y: 1, Color: "#ff99cc"}, {X: 4, Y: 1, Color: "#ff99cc"},
			{X: 1, Y: 2, Color: "#ff99cc"}, {X: 2, Y: 2, Color: "#ff99cc"}, {X: 3, Y: 2, Color: "#ff99cc"}, {X: 4, Y: 2, Color: "#ff99cc"},
			{X: 1, Y: 3, Color: "#ff99cc"}, {X: 2, Y: 3, Color: "#ff99cc"}, {X: 3, Y: 3, Color: "#ff99cc"}, {X: 4, Y: 3, Color: "#ff99cc"},
		},
	}
	_ = cs.Apply(fe.Frame{
		Mark: mark,
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "", Sendable: true}},
		},
	})

	cs.mu.Lock()
	lines, _, _, _ := cs.renderFrameLocked(100, 36)
	cs.mu.Unlock()
	if !containsBraille(strings.Join(lines, "\n")) {
		t.Fatalf("expected centered braille watermark on empty startup screen")
	}

	// Typing into composer hides watermark.
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Update, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "hello", Cursor: 5, Sendable: true}},
		},
	})
	cs.mu.Lock()
	typingLines, _, _, _ := cs.renderFrameLocked(100, 36)
	cs.mu.Unlock()
	if containsBraille(strings.Join(typingLines, "\n")) {
		t.Fatalf("expected watermark to hide when composer has text")
	}

	// Clearing composer + adding a real user message keeps watermark hidden.
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Update, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "", Sendable: true}},
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "msg.1", Index: 0, Node: fe.MarkdownText{Role: fe.RoleUser, Text: "hi"}},
		},
	})
	cs.mu.Lock()
	afterMsgLines, _, _, _ := cs.renderFrameLocked(100, 36)
	cs.mu.Unlock()
	if containsBraille(strings.Join(afterMsgLines, "\n")) {
		t.Fatalf("expected watermark to stay hidden once user turn exists")
	}
}

func containsBraille(s string) bool {
	for _, r := range s {
		if r >= 0x2801 && r <= 0x28FF {
			return true
		}
	}
	return false
}

func TestShortcutsDrawerToggleAndFlatShadedComposer(t *testing.T) {
	cs, _ := openTestSession(t, 90, 28, nil)
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "", Sendable: true}},
		},
	})

	// Verify flat shaded composer band uses bgComposer (\x1b[48;2;30;34;38m) and clean cursor position.
	cs.mu.Lock()
	baseLines, curRow, curCol, showCur := cs.renderFrameLocked(90, 28)
	cs.mu.Unlock()
	if !showCur || curRow < 0 || curCol != 2 {
		t.Fatalf("expected cursor at col 2 (after '› '), got show=%v row=%d col=%d", showCur, curRow, curCol)
	}
	if !strings.Contains(strings.Join(baseLines, "\n"), bgComposer) {
		t.Fatalf("expected flat shaded composer background SGR %q", bgComposer)
	}

	// Press '?' on empty composer to open shortcuts drawer.
	if !cs.HandleInput("?") {
		t.Fatalf("expected '?' on empty composer to open shortcuts drawer")
	}
	cs.mu.Lock()
	openLines, _, _, _ := cs.renderFrameLocked(90, 28)
	cs.mu.Unlock()
	openPlain := tui.StripTerminalSequences(strings.Join(openLines, "\n"))
	if !strings.Contains(openPlain, "Keyboard shortcuts") || !strings.Contains(openPlain, "Change mode") {
		t.Fatalf("expected shortcuts drawer visible, got:\n%s", openPlain)
	}

	// Press Esc to close shortcuts drawer.
	if !cs.HandleInput("\x1b") {
		t.Fatalf("expected Esc to close shortcuts drawer")
	}
	cs.mu.Lock()
	closedLines, _, _, _ := cs.renderFrameLocked(90, 28)
	cs.mu.Unlock()
	if strings.Contains(tui.StripTerminalSequences(strings.Join(closedLines, "\n")), "Keyboard shortcuts") {
		t.Fatalf("expected shortcuts drawer closed after Esc")
	}

	// Pressing '?' when composer is non-empty must NOT be stolen by shortcuts drawer.
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Update, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "why", Cursor: 3, Sendable: true}},
		},
	})
	if cs.HandleInput("?") {
		t.Fatalf("expected '?' to pass through when composer is non-empty")
	}
}

func TestStructuredTranscriptClickSuppressionWarningToastAndToolTitles(t *testing.T) {
	cs, _ := openTestSession(t, 100, 30, nil)

	// Verify StructuredTranscriptSession is implemented and enables Toasts/AssistantTurns/FormCards.
	opts := cs.StructuredTranscript()
	if !opts.Toasts || !opts.AssistantTurns || !opts.FormCards {
		t.Fatalf("expected all StructuredTranscriptOptions enabled, got %+v", opts)
	}

	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			// PiG stock logo arrives under generic ID "n0" with Click != nil.
			{
				Kind:   fe.Insert,
				Region: fe.RegionMain,
				ID:     "n0",
				Index:  0,
				Node: fe.Lines{
					Lines: []string{"custom logo row 1", "custom logo row 2"},
					Click: &fe.Area{Row: 0, Column: 0, Rows: 2, Columns: 17},
				},
			},
			// Warning toast should route into F2 warnings drawer instead of transcript.
			{
				Kind:   fe.Insert,
				Region: fe.RegionMain,
				ID:     "n1",
				Index:  1,
				Node: fe.Toast{
					Level: fe.ToastWarning,
					Text:  "MCP server timed out",
				},
			},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "editing", Cursor: 3, Sendable: true}},
		},
	})

	cs.mu.Lock()
	lines, _, _, _ := cs.renderFrameLocked(100, 30)
	cs.mu.Unlock()
	plain := tui.StripTerminalSequences(strings.Join(lines, "\n"))

	if strings.Contains(plain, "custom logo row 1") {
		t.Fatalf("expected Click != nil startup logo under ID n0 to be suppressed:\n%s", plain)
	}
	if strings.Contains(plain, "[warn] MCP server timed out") {
		t.Fatalf("expected warning toast to be routed to warnings drawer, not transcript:\n%s", plain)
	}
	if !strings.Contains(plain, "⚠ 1 warning · f2 to view") {
		t.Fatalf("expected warning toast routed to footer warning badge:\n%s", plain)
	}

	// When editor has text, Ctrl+E and Ctrl+P must NOT be stolen (preserve editor end-of-line/history).
	if cs.HandleInput("\x1b[101;5u") {
		t.Fatalf("expected Ctrl+E to pass through to editor when editor has text")
	}
	if cs.HandleInput("\x1b[112;5u") {
		t.Fatalf("expected Ctrl+P to pass through to editor when editor has text")
	}
	// Ctrl+T and Ctrl+O always toggle tool expansion.
	if !cs.HandleInput("\x1b[116;5u") || !cs.expandTools {
		t.Fatalf("expected Ctrl+T to toggle expandTools")
	}
	if !cs.HandleInput("\x1b[111;5u") || cs.expandTools {
		t.Fatalf("expected Ctrl+O to toggle expandTools back off")
	}

	// Verify Codex tool card title formatting for all Codex tool names.
	cases := []struct {
		card fe.ToolCard
		want string
	}{
		{fe.ToolCard{Name: "shell_command", Arguments: map[string]any{"command": "go test ./..."}}, "Ran go test ./..."},
		{fe.ToolCard{Name: "exec_command", Arguments: map[string]any{"cmd": "ls -la"}}, "Ran ls -la"},
		{fe.ToolCard{Name: "write_stdin", Arguments: map[string]any{"chars": "y"}}, "Sent stdin y"},
		{fe.ToolCard{Name: "apply_patch", Arguments: map[string]any{"path": "render.go"}}, "Edited render.go"},
		{fe.ToolCard{Name: "update_plan"}, "Plan updated"},
		{fe.ToolCard{Name: "view_image", Arguments: map[string]any{"path": "shot.png"}}, "Viewed shot.png"},
		{fe.ToolCard{Name: "request_user_input", Arguments: map[string]any{"question": "Deploy now?"}}, "Asked Deploy now?"},
	}
	for _, tc := range cases {
		if got := formatCodexToolTitle(tc.card); got != tc.want {
			t.Errorf("formatCodexToolTitle(%q) = %q, want %q", tc.card.Name, got, tc.want)
		}
	}
}

func TestLightAndDarkThemeBlendingAndStudioWatermark(t *testing.T) {
	cs, _ := openTestSession(t, 100, 36, nil)

	// Dark theme with custom pageBg (#101216): composer gets 12% white tint, accent is #63A8F8.
	_ = cs.Apply(fe.Frame{
		Theme: &fe.Theme{
			Name:   "dark",
			Dark:   true,
			Colors: map[string]string{"pageBg": "#101216"},
		},
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "", Sendable: true}},
		},
	})
	cs.mu.Lock()
	darkPal := cs.paletteLocked()
	darkLines, _, _, _ := cs.renderFrameLocked(100, 36)
	cs.mu.Unlock()

	wantDarkComposer := blendRGB(rgbColor{0x10, 0x12, 0x16}, rgbColor{255, 255, 255}, 0.12).bgSGR()
	if darkPal.bgComposer != wantDarkComposer {
		t.Errorf("dark bgComposer = %q, want %q", darkPal.bgComposer, wantDarkComposer)
	}
	if darkPal.fgAccent != "\x1b[38;2;99;168;248m" {
		t.Errorf("dark fgAccent = %q, want #63A8F8", darkPal.fgAccent)
	}
	darkJoined := strings.Join(darkLines, "\n")
	if !containsBraille(darkJoined) {
		t.Fatalf("expected studio 3D SDF braille watermark in dark theme")
	}
	// Verify per-cell truecolor shading emits multiple distinct RGB foregrounds on the watermark.
	wmColorRe := regexp.MustCompile(`\x1b\[38;2;\d+;\d+;\d+m`)
	uniqueColors := make(map[string]struct{})
	for _, m := range wmColorRe.FindAllString(darkJoined, -1) {
		uniqueColors[m] = struct{}{}
	}
	if len(uniqueColors) < 5 {
		t.Errorf("expected per-cell 3D directional studio shading (>=5 unique RGBs), got %d", len(uniqueColors))
	}

	// Light theme with custom pageBg (#FFFFFF): composer gets 4% black tint, accent is #1C64C8.
	_ = cs.Apply(fe.Frame{
		Theme: &fe.Theme{
			Name:   "light",
			Dark:   false,
			Colors: map[string]string{"pageBg": "#FFFFFF"},
		},
	})
	cs.mu.Lock()
	lightPal := cs.paletteLocked()
	lightLines, _, _, _ := cs.renderFrameLocked(100, 36)
	cs.mu.Unlock()

	wantLightComposer := blendRGB(rgbColor{255, 255, 255}, rgbColor{0, 0, 0}, 0.04).bgSGR()
	if lightPal.bgComposer != wantLightComposer {
		t.Errorf("light bgComposer = %q, want %q", lightPal.bgComposer, wantLightComposer)
	}
	if lightPal.fgAccent != "\x1b[38;2;28;100;200m" {
		t.Errorf("light fgAccent = %q, want #1C64C8", lightPal.fgAccent)
	}
	if lightPal.bgDiffAdd != bgDiffAddLight || lightPal.bgDiffDel != bgDiffDelLight {
		t.Errorf("light diff backgrounds = (%q, %q), want (%q, %q)", lightPal.bgDiffAdd, lightPal.bgDiffDel, bgDiffAddLight, bgDiffDelLight)
	}
	if !strings.Contains(strings.Join(lightLines, "\n"), wantLightComposer) {
		t.Errorf("expected light composer band bg %q in rendered frame", wantLightComposer)
	}
}

func TestWorkingShimmerRowAndElapsedTimer(t *testing.T) {
	cs, _ := openTestSession(t, 90, 24, nil)

	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{
				Kind:   fe.Insert,
				Region: fe.RegionDock,
				ID:     "working",
				Index:  0,
				Node: fe.Working{
					Kind:          fe.WorkingAgent,
					Message:       "Analyzing code",
					StartedAt:     time.Now().Add(-4 * time.Second),
					Interruptible: true,
				},
			},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 1, Node: fe.Editor{Sendable: true}},
		},
	})

	cs.mu.Lock()
	lines, _, _, _ := cs.renderFrameLocked(90, 24)
	cs.mu.Unlock()
	plain := tui.StripTerminalSequences(strings.Join(lines, "\n"))

	if !strings.Contains(plain, "Analyzing code") {
		t.Fatalf("expected working message in dock, got:\n%s", plain)
	}
	if !strings.Contains(plain, "s • esc to interrupt)") {
		t.Fatalf("expected elapsed + esc to interrupt hint in working row, got:\n%s", plain)
	}
	hasSpinner := false
	for _, f := range defaultSpinnerFrames {
		if strings.Contains(plain, f) {
			hasSpinner = true
			break
		}
	}
	if !hasSpinner {
		t.Fatalf("expected braille spinner frame in working row, got:\n%s", plain)
	}
}

func TestCodexDiffBgColorsAndPlanUpdateToolCard(t *testing.T) {
	cs, _ := openTestSession(t, 100, 30, nil)

	_ = cs.Apply(fe.Frame{
		Theme: &fe.Theme{Name: "dark", Dark: true},
		Ops: []fe.Op{
			{
				Kind:   fe.Insert,
				Region: fe.RegionMain,
				ID:     "tool.diff",
				Index:  0,
				Node: fe.ToolCard{
					Name:   "edit",
					Status: fe.ToolDone,
					Diff: &fe.Diff{
						Path: "render.go",
						Text: "@@ -1,2 +1,3 @@\n-oldLine\n+newLine1\n+newLine2\n context",
					},
				},
			},
			{
				Kind:   fe.Insert,
				Region: fe.RegionMain,
				ID:     "tool.plan",
				Index:  1,
				Node: fe.ToolCard{
					Name:   "update_plan",
					Status: fe.ToolDone,
					Arguments: map[string]any{
						"plan": []any{
							map[string]any{"step": "Design schema", "status": "completed"},
							map[string]any{"step": "Write tests", "status": "in_progress"},
							map[string]any{"step": "Ship release", "status": "pending"},
						},
					},
				},
			},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Sendable: true}},
		},
	})

	cs.mu.Lock()
	darkLines, _, _, _ := cs.renderFrameLocked(100, 30)
	cs.mu.Unlock()
	darkRaw := strings.Join(darkLines, "\n")
	darkPlain := tui.StripTerminalSequences(darkRaw)

	if !strings.Contains(darkPlain, "• Edited render.go (+2 -1)") {
		t.Errorf("expected diff header '• Edited render.go (+2 -1)', got:\n%s", darkPlain)
	}
	if !strings.Contains(darkRaw, bgDiffAddDark) || !strings.Contains(darkRaw, bgDiffDelDark) {
		t.Errorf("expected dark diff add/del bg SGRs (%q, %q)", bgDiffAddDark, bgDiffDelDark)
	}
	for _, want := range []string{"✔ Design schema", "□ Write tests", "□ Ship release"} {
		if !strings.Contains(darkPlain, want) {
			t.Errorf("expected plan tool card row %q, got:\n%s", want, darkPlain)
		}
	}
	if !strings.Contains(darkRaw, ansiStrikeDim) {
		t.Errorf("expected strikethrough dim SGR %q on completed plan step", ansiStrikeDim)
	}

	// Switch to light theme and verify light diff bg SGRs.
	_ = cs.Apply(fe.Frame{Theme: &fe.Theme{Name: "light", Dark: false}})
	cs.mu.Lock()
	lightLines, _, _, _ := cs.renderFrameLocked(100, 30)
	cs.mu.Unlock()
	lightRaw := strings.Join(lightLines, "\n")
	if !strings.Contains(lightRaw, bgDiffAddLight) || !strings.Contains(lightRaw, bgDiffDelLight) {
		t.Errorf("expected light diff add/del bg SGRs (%q, %q)", bgDiffAddLight, bgDiffDelLight)
	}
}

func TestShiftTabPlanToggleAndLeftAgentsDrawer(t *testing.T) {
	var buf bytes.Buffer
	var sent []string
	sess, err := New().Open(fe.Env{
		Out:     &buf,
		Columns: 100,
		Getenv:  func(string) string { return "" },
		Send: func(text string) {
			sent = append(sent, text)
		},
	})
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	cs := sess.(*codexSession)
	t.Cleanup(func() { _ = cs.Close() })
	cs.mu.Lock()
	cs.cols = 100
	cs.rows = 28
	cs.mu.Unlock()

	state := CodexState{
		Model:    "gpt-6.1-sol",
		Effort:   "high",
		PlanMode: true,
		Warnings: []string{"sample warning"},
		ActiveProcs: []ProcSummary{
			{ID: 1, Command: "go test ./...", Running: true},
			{ID: 2, Command: "npm run build", Running: false},
		},
	}
	rawJSON, _ := json.Marshal(state)
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "", Sendable: true}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{
				ExtensionStatuses: []string{"codex-state:" + string(rawJSON)},
			}},
		},
	})

	// Shift+Tab sends "/plan toggle".
	if !cs.HandleInput("\x1b[Z") {
		t.Fatalf("expected Shift+Tab to be handled")
	}
	if len(sent) != 1 || sent[0] != "/plan toggle" {
		t.Fatalf("expected Send('/plan toggle'), got %v", sent)
	}

	// Footer Line 2 must show Plan mode (⇧tab to cycle) even when warnings are also present.
	cs.mu.Lock()
	baseLines, _, _, _ := cs.renderFrameLocked(100, 28)
	cs.mu.Unlock()
	basePlain := tui.StripTerminalSequences(strings.Join(baseLines, "\n"))
	if !strings.Contains(basePlain, "Plan mode (⇧tab to cycle)") {
		t.Fatalf("expected Plan mode (⇧tab to cycle) in footer, got:\n%s", basePlain)
	}

	// Left arrow on empty composer opens the left-split Command Center sidebar.
	if !cs.HandleInput("\x1b[D") {
		t.Fatalf("expected Left arrow on empty composer to open Command Center")
	}
	cs.mu.Lock()
	ccLines, _, _, showCursor := cs.renderFrameLocked(100, 28)
	cs.mu.Unlock()
	if showCursor {
		t.Errorf("expected hardware cursor hidden in right pane while Command Center is focused")
	}
	ccPlain := tui.StripTerminalSequences(strings.Join(ccLines, "\n"))
	for _, want := range []string{"Command Center", "by Project", "All 3", "Needs you 0", "Untitled task", "#1 go test", "#2 npm run build", "│", ">_ PiG-Codex"} {
		if !strings.Contains(ccPlain, want) {
			t.Errorf("expected Command Center frame to contain %q, got:\n%s", want, ccPlain)
		}
	}

	// Esc closes Command Center.
	if !cs.HandleInput("\x1b") {
		t.Fatalf("expected Esc to close Command Center")
	}
	cs.mu.Lock()
	closedLines, _, _, _ := cs.renderFrameLocked(100, 28)
	cs.mu.Unlock()
	if strings.Contains(tui.StripTerminalSequences(strings.Join(closedLines, "\n")), "Command Center") {
		t.Fatalf("expected Command Center closed after Esc")
	}
}

func TestCommandCenterSplitNavigationGroupingFilterAndTakeover(t *testing.T) {
	var buf bytes.Buffer
	var sent []string
	sess, err := New().Open(fe.Env{
		Out:     &buf,
		Columns: 120,
		Getenv: func(k string) string {
			if k == "HOME" {
				return "/home/tester"
			}
			return ""
		},
		Send: func(text string) {
			sent = append(sent, text)
		},
	})
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	cs := sess.(*codexSession)
	t.Cleanup(func() { _ = cs.Close() })
	cs.mu.Lock()
	cs.cols = 120
	cs.rows = 36
	cs.mu.Unlock()

	state := CodexState{
		Model:   "gpt-6.1-sol",
		Effort:  "medium",
		Cwd:     "/home/tester/PiG-launch-newer",
		Version: "0.1.0",
		Sessions: []SessionSummary{
			{
				ID:     "pig-active-1",
				Source: "pig",
				Title:  "Active PiG task",
				Cwd:    "/home/tester",
				Status: "ready",
				Active: true,
			},
			{
				ID:        "codex-rollout-42",
				Source:    "codex",
				Title:     "Fix auth regression",
				Cwd:       "/home/tester",
				Status:    "needs_you",
				CodexPath: "/home/tester/.codex/sessions/2026/12/04/rollout-42.jsonl",
			},
			{
				ID:        "linked-99",
				Source:    "linked",
				Title:     "Refactor sidebar",
				Cwd:       "/home/tester/PiG-launch-newer",
				Status:    "working",
				CodexPath: "/home/tester/.codex/sessions/2026/12/04/rollout-99.jsonl",
				PigPath:   "/home/tester/.pig/sessions/linked-99.jsonl",
			},
		},
	}
	rawJSON, _ := json.Marshal(state)
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "", Sendable: true}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{
				ExtensionStatuses: []string{"codex-state:" + string(rawJSON)},
			}},
		},
	})

	// Open Command Center via Left arrow on empty composer.
	if !cs.HandleInput("\x1b[D") {
		t.Fatalf("expected Left arrow to open Command Center")
	}

	cs.mu.Lock()
	lines, _, _, showCursor := cs.renderFrameLocked(120, 36)
	cs.mu.Unlock()
	if showCursor {
		t.Errorf("expected cursor hidden while Command Center is open")
	}
	raw := strings.Join(lines, "\n")
	plain := tui.StripTerminalSequences(raw)
	for _, want := range []string{
		"Command Center",
		"by Project",
		"All 3",
		"Needs you 1",
		"~  2",
		"~/PiG-launch-newer  1",
		"Active PiG task",
		"Fix auth regression",
		"Needs input · codex",
		"Refactor sidebar",
		"Working · linked",
		"│",
		">_ PiG-Codex (v0.1.0)",
		"? help · esc back",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("expected 120x36 Command Center split frame to contain %q, got:\n%s", want, plain)
		}
	}
	if !strings.Contains(raw, ccSelBgDark) {
		t.Errorf("expected dark blue selection bar SGR %q in rendered frame", ccSelBgDark)
	}
	if !strings.Contains(raw, ccSelFgNavyBold) {
		t.Errorf("expected dark navy bold selection fg SGR %q in rendered frame", ccSelFgNavyBold)
	}

	// Cycle grouping with 'g' -> Status -> Directory -> Project.
	if !cs.HandleInput("g") {
		t.Fatalf("expected 'g' to cycle grouping")
	}
	cs.mu.Lock()
	statusGroupLines, _, _, _ := cs.renderFrameLocked(120, 36)
	cs.mu.Unlock()
	if !strings.Contains(tui.StripTerminalSequences(strings.Join(statusGroupLines, "\n")), "by Status") {
		t.Errorf("expected 'by Status' after pressing g")
	}
	_ = cs.HandleInput("g")
	cs.mu.Lock()
	dirGroupLines, _, _, _ := cs.renderFrameLocked(120, 36)
	cs.mu.Unlock()
	if !strings.Contains(tui.StripTerminalSequences(strings.Join(dirGroupLines, "\n")), "by Directory") {
		t.Errorf("expected 'by Directory' after second g")
	}
	_ = cs.HandleInput("g") // back to Project

	// Cycle filter with Tab -> Needs you (only codex-rollout-42).
	if !cs.HandleInput("\t") {
		t.Fatalf("expected Tab to cycle filter")
	}
	cs.mu.Lock()
	filteredLines, _, _, _ := cs.renderFrameLocked(120, 36)
	cs.mu.Unlock()
	filteredPlain := tui.StripTerminalSequences(strings.Join(filteredLines, "\n"))
	if !strings.Contains(filteredPlain, "Fix auth regression") || strings.Contains(filteredPlain, "Refactor sidebar") {
		t.Errorf("expected Needs you filter to show only needs_you session, got:\n%s", filteredPlain)
	}
	// Shift+Tab returns to All.
	_ = cs.HandleInput("\x1b[Z")

	// Navigate down to codex-rollout-42 and press Enter to dispatch /takeover.
	if !cs.HandleInput("\x1b[B") {
		t.Fatalf("expected Down arrow to move selection")
	}
	if !cs.HandleInput("\r") {
		t.Fatalf("expected Enter to trigger takeover")
	}
	if len(sent) != 1 || sent[0] != "/takeover codex-rollout-42" {
		t.Fatalf("expected Send('/takeover codex-rollout-42'), got %v", sent)
	}

	// Re-open with Ctrl+x a and close with Right arrow.
	if !cs.HandleInput("\x18") || !cs.HandleInput("a") {
		t.Fatalf("expected Ctrl+x a to open Command Center")
	}
	cs.mu.Lock()
	reopened := cs.agentsOpen
	cs.mu.Unlock()
	if !reopened {
		t.Fatalf("expected Command Center open after Ctrl+x a")
	}
	if !cs.HandleInput("\x1b[C") {
		t.Fatalf("expected Right arrow to close Command Center")
	}
	cs.mu.Lock()
	closedAfterRight := !cs.agentsOpen
	cs.mu.Unlock()
	if !closedAfterRight {
		t.Fatalf("expected Command Center closed after Right arrow")
	}
}

func TestCommandCenterNarrowFullscreenFallback(t *testing.T) {
	cs, _ := openTestSession(t, 72, 24, map[string]string{"HOME": "/home/tester"})
	state := CodexState{
		Model:   "gpt-6.1-sol",
		Version: "0.1.0",
		Cwd:     "/home/tester",
		Sessions: []SessionSummary{
			{ID: "s1", Source: "codex", Title: "Narrow session", Cwd: "/home/tester", Status: "ready", Active: true},
		},
	}
	rawJSON, _ := json.Marshal(state)
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "", Sendable: true}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{
				ExtensionStatuses: []string{"codex-state:" + string(rawJSON)},
			}},
		},
	})

	if !cs.HandleInput("\x1b[D") {
		t.Fatalf("expected Left arrow to open Command Center")
	}
	cs.mu.Lock()
	lines, _, _, showCursor := cs.renderFrameLocked(72, 24)
	cs.mu.Unlock()
	if showCursor {
		t.Errorf("expected cursor hidden in narrow fullscreen Command Center")
	}
	plain := tui.StripTerminalSequences(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "Command Center") || !strings.Contains(plain, "Narrow session") {
		t.Fatalf("expected narrow fullscreen Command Center content, got:\n%s", plain)
	}
	// At cols < 86, right pane and vertical split divider must NOT be rendered.
	if strings.Contains(plain, "│") || strings.Contains(plain, ">_ PiG-Codex") {
		t.Errorf("expected fullscreen Command Center without split divider or right pane at 72 cols, got:\n%s", plain)
	}
	for i, l := range lines {
		if w := tui.VisibleWidth(l); w > 72 {
			t.Errorf("narrow line %d width %d > 72: %q", i, w, tui.StripTerminalSequences(l))
		}
	}
}

func TestWarningDeduplicationAcrossWrappedLinesAndMultiLineToast(t *testing.T) {
	cs, _ := openTestSession(t, 80, 26, nil)
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{
				Kind:   fe.Insert,
				Region: fe.RegionMain,
				ID:     "startup.banner",
				Index:  0,
				Node: fe.Lines{Lines: []string{
					"[Skill warnings]",
					"  skill-alpha failed because",
					"  frontmatter was wrapped across",
					"  three terminal lines",
					"",
				}},
			},
			{
				Kind:   fe.Insert,
				Region: fe.RegionMain,
				ID:     "toast.1",
				Index:  1,
				Node: fe.Toast{
					Level: fe.ToastInfo,
					Text:  "Line one of toast\nLine two of toast",
				},
			},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Sendable: true}},
		},
	})

	cs.mu.Lock()
	warns := cs.activeWarningsLocked()
	lines, _, _, _ := cs.renderFrameLocked(80, 26)
	cs.mu.Unlock()

	if len(warns) != 1 {
		t.Fatalf("expected wrapped warning block joined into 1 warning, got %d: %v", len(warns), warns)
	}
	plain := tui.StripTerminalSequences(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "Line one of toast") || !strings.Contains(plain, "Line two of toast") {
		t.Fatalf("expected both lines of multi-line toast rendered, got:\n%s", plain)
	}
}

// TestUpstreamPinnedSnapshotRenderParity verifies frontend rendering of
// approval overlays, Update Model Permissions picker, and slash command popup
// rows against pinned openai/codex@b5f14a17b3 snapshots.
func TestUpstreamPinnedSnapshotRenderParity(t *testing.T) {
	// 1. Slash command popup rows formatted as "› /cmd  desc" above composer, dropping "(N/M)".
	cs, _ := openTestSession(t, 100, 26, map[string]string{"HOME": "/home/tester"})
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "/init", Cursor: 5, Sendable: true}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "dock.below", Index: 1, Node: fe.Lines{Lines: []string{
				"→ init   create an AGENTS.md file with instructions for Codex",
				"  status show current session configuration and token usage",
				"(1/2)",
			}}},
		},
	})
	cs.mu.Lock()
	lines, _, _, _ := cs.renderFrameLocked(100, 26)
	cs.mu.Unlock()
	plain := tui.StripTerminalSequences(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "› /init") || !strings.Contains(plain, "  /status") {
		t.Fatalf("expected upstream › /cmd popup format, got:\n%s", plain)
	}
	if strings.Contains(plain, "(1/2)") {
		t.Fatalf("expected stock PiG (1/2) counter omitted in slash popup, got:\n%s", plain)
	}
	if strings.Index(plain, "› /init") > strings.Index(plain, "\n› /init\n") && !strings.Contains(plain, "› /init") {
		t.Fatalf("expected slash popup rendered above composer")
	}

	// 2. Approval overlay selector renders upstream multi-choice labels cleanly.
	cs2, _ := openTestSession(t, 120, 24, map[string]string{"HOME": "/home/tester"})
	_ = cs2.Apply(fe.Frame{
		Ops: []fe.Op{
			{
				Kind:   fe.Insert,
				Region: fe.RegionDock,
				ID:     "selector",
				Index:  0,
				Node: fe.Selector{
					Title:       "Would you like to grant these permissions?",
					Description: "Reason: need workspace access",
					Selected:    "turn",
					Status:      "Press enter to confirm or esc to cancel",
					Items: []fe.SelectorItem{
						{ID: "turn", Label: "1. Yes, grant these permissions for this turn (y)"},
						{ID: "auto", Label: "2. Yes, grant for this turn with strict auto review (r)"},
						{ID: "session", Label: "3. Yes, grant these permissions for this session (a)"},
						{ID: "deny", Label: "4. No, continue without permissions (d)"},
					},
				},
			},
		},
	})
	cs2.mu.Lock()
	apLines, _, _, _ := cs2.renderFrameLocked(120, 24)
	cs2.mu.Unlock()
	apPlain := tui.StripTerminalSequences(strings.Join(apLines, "\n"))
	for _, want := range []string{
		"Would you like to grant these permissions?",
		"Reason: need workspace access",
		"› 1. Yes, grant these permissions for this turn (y)",
		"2. Yes, grant for this turn with strict auto review (r)",
		"3. Yes, grant these permissions for this session (a)",
		"4. No, continue without permissions (d)",
		"Press enter to confirm or esc to cancel",
	} {
		if !strings.Contains(apPlain, want) {
			t.Errorf("approval overlay missing %q in:\n%s", want, apPlain)
		}
	}
}

// TestApprovalOverlayExecPatchAndComposerPopups verifies upstream unboxed
// exec/patch approval overlays, structured @-mention autocomplete, shell mode
// prompt (! cmd), and real Paste placeholder rendering.
func TestApprovalOverlayExecPatchAndComposerPopups(t *testing.T) {
	// 1. Exec approval overlay with command preview and numbered choices.
	cs, _ := openTestSession(t, 120, 24, map[string]string{"HOME": "/home/tester"})
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{
				Kind:   fe.Insert,
				Region: fe.RegionDock,
				ID:     "selector.exec",
				Index:  0,
				Node: fe.Selector{
					Title:    "Would you like to run the following command?\nReason: untrusted policy\n$ git pull origin main",
					Selected: "1",
					Items: []fe.SelectorItem{
						{ID: "1", Label: "1. Yes, proceed (y)"},
						{ID: "2", Label: "2. Yes, and don't ask again for commands that start with `git pull` (p)"},
						{ID: "3", Label: "3. No, and tell Codex what to do differently (esc)"},
					},
				},
			},
		},
	})
	cs.mu.Lock()
	lines, _, _, _ := cs.renderFrameLocked(120, 24)
	cs.mu.Unlock()
	plain := tui.StripTerminalSequences(strings.Join(lines, "\n"))
	for _, want := range []string{
		"Would you like to run the following command?",
		"Reason: untrusted policy",
		"$ git pull origin main",
		"› 1. Yes, proceed",
		"2. Yes, and don't ask again for commands that start with `git pull`",
		"Press enter to confirm or esc to cancel",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("exec approval overlay missing %q in:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "╭") || strings.Contains(plain, "╰") {
		t.Errorf("approval overlay should render unboxed like upstream, got:\n%s", plain)
	}

	// 2. Patch approval overlay with diff preview.
	cs2, _ := openTestSession(t, 120, 24, map[string]string{"HOME": "/home/tester"})
	_ = cs2.Apply(fe.Frame{
		Ops: []fe.Op{
			{
				Kind:   fe.Insert,
				Region: fe.RegionDock,
				ID:     "selector.patch",
				Index:  0,
				Node: fe.Selector{
					Title:    "Would you like to make the following edits?\n*** Update File: main.go\n@@ -1 +1 @@\n-old\n+new",
					Selected: "1",
					Items: []fe.SelectorItem{
						{ID: "1", Label: "1. Yes, proceed"},
						{ID: "2", Label: "2. Yes, and don't ask again for these files"},
						{ID: "3", Label: "3. No, and tell Codex what to do differently"},
					},
				},
			},
		},
	})
	cs2.mu.Lock()
	pLines, _, _, _ := cs2.renderFrameLocked(120, 24)
	cs2.mu.Unlock()
	pPlain := tui.StripTerminalSequences(strings.Join(pLines, "\n"))
	for _, want := range []string{
		"Would you like to make the following edits?",
		"*** Update File: main.go",
		"-old",
		"+new",
		"› 1. Yes, proceed",
		"2. Yes, and don't ask again for these files",
	} {
		if !strings.Contains(pPlain, want) {
			t.Errorf("patch approval overlay missing %q in:\n%s", want, pPlain)
		}
	}

	// 3. dock.below @-mention popup fallback and intact paste marker rendering.
	cs3, _ := openTestSession(t, 100, 24, map[string]string{"HOME": "/home/tester"})
	_ = cs3.Apply(fe.Frame{
		Ops: []fe.Op{
			{
				Kind:   fe.Insert,
				Region: fe.RegionDock,
				ID:     "editor",
				Index:  0,
				Node: fe.Editor{
					Text:     "@README [paste #1 +12 lines]",
					Cursor:   7,
					Sendable: true,
				},
			},
			{
				Kind:   fe.Insert,
				Region: fe.RegionDock,
				ID:     "dock.below",
				Index:  1,
				Node: fe.Lines{
					Lines: []string{"→ README.md", "  NOTICE"},
				},
			},
		},
	})
	cs3.mu.Lock()
	cLines, _, _, _ := cs3.renderFrameLocked(100, 24)
	cs3.mu.Unlock()
	cPlain := tui.StripTerminalSequences(strings.Join(cLines, "\n"))
	for _, want := range []string{"› README.md", "  NOTICE", "[paste #1 +12 lines]"} {
		if !strings.Contains(cPlain, want) {
			t.Errorf("composer popup/paste missing %q in:\n%s", want, cPlain)
		}
	}

	// 4. Shell mode (!echo hi -> "! echo hi").
	cs4, _ := openTestSession(t, 100, 24, map[string]string{"HOME": "/home/tester"})
	_ = cs4.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "!echo hi", Cursor: 8, Sendable: true}},
		},
	})
	cs4.mu.Lock()
	sLines, _, _, _ := cs4.renderFrameLocked(100, 24)
	cs4.mu.Unlock()
	sPlain := tui.StripTerminalSequences(strings.Join(sLines, "\n"))
	if !strings.Contains(sPlain, "! echo hi") {
		t.Errorf("expected shell mode '! echo hi', got:\n%s", sPlain)
	}
}

// TestQueuedMessagesPreviewFromCodexState verifies real SteeringMessages and
// FollowUpMessages in CodexState render in upstream pending_input_preview.rs format.
func TestQueuedMessagesPreviewFromCodexState(t *testing.T) {
	cs, _ := openTestSession(t, 100, 28, map[string]string{"HOME": "/home/tester"})
	state := CodexState{
		Model:            "gpt-6.1-sol",
		Effort:           "medium",
		Cwd:              "/home/tester/work",
		Version:          "0.1.0",
		SteeringMessages: []string{"Please continue."},
		FollowUpMessages: []string{"Queued follow-up question"},
	}
	rawJSON, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal CodexState: %v", err)
	}
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Sendable: true}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{
				ExtensionStatuses: []string{"codex-state:" + string(rawJSON)},
			}},
		},
	})
	cs.mu.Lock()
	lines, _, _, _ := cs.renderFrameLocked(100, 28)
	cs.mu.Unlock()
	plain := tui.StripTerminalSequences(strings.Join(lines, "\n"))
	for _, want := range []string{
		"Messages to be submitted after next tool call",
		"Please continue.",
		"Queued follow-up inputs",
		"Queued follow-up question",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("queued messages preview missing %q in:\n%s", want, plain)
		}
	}
}

// TestApprovalShortcutKeysAndWorkedForMarkdownParity verifies real (y)/(p)/(a)/(esc)
// shortcut routing via Env.Act, collapsed "▸ Worked for <dur>" folding, borderless
// code blocks, and Unicode ━━━/─── table rendering.
func TestApprovalShortcutKeysAndWorkedForMarkdownParity(t *testing.T) {
	var acts []fe.Action
	var buf bytes.Buffer
	sess, err := New().Open(fe.Env{
		Out:     &buf,
		Columns: 100,
		Getenv:  func(k string) string { return "" },
		Act:     func(a fe.Action) { acts = append(acts, a) },
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	cs := sess.(*codexSession)
	defer cs.Close()

	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{{
			Kind:   fe.Insert,
			Region: fe.RegionDock,
			ID:     "selector.exec",
			Index:  0,
			Node: fe.Selector{
				Title:    "Would you like to run the following command?\nEnvironment: local\n$ git status",
				Selected: "1",
				Items: []fe.SelectorItem{
					{ID: "1", Label: "1. Yes, proceed (y)"},
					{ID: "2", Label: "2. Yes, and don't ask again for commands that start with `git status` (p)"},
					{ID: "3", Label: "3. No, and tell Codex what to do differently (esc)"},
				},
			},
		}},
	})
	if !cs.HandleInput("p") || len(acts) != 1 || acts[0].Kind != fe.Choose || acts[0].Item != "2" {
		t.Fatalf("expected 'p' shortcut to choose item 2, got acts=%+v", acts)
	}
	if !cs.HandleInput("y") || len(acts) != 2 || acts[1].Kind != fe.Choose || acts[1].Item != "1" {
		t.Fatalf("expected 'y' shortcut to choose item 1, got acts=%+v", acts)
	}
	// Key 'a' is NOT offered in this prompt (only (y), (p), (esc)) -> must do nothing.
	if cs.HandleInput("a") || len(acts) != 2 {
		t.Fatalf("expected unoffered 'a' shortcut to do nothing, got acts=%+v", acts)
	}
	if !cs.HandleInput("\x1b") || len(acts) != 3 || acts[2].Kind != fe.Dismiss || acts[2].Node != "selector.exec" {
		t.Fatalf("expected Esc to dismiss selector.exec, got acts=%+v", acts)
	}

	// Effective model must be empty (not a hardcoded literal) when neither CodexState nor Footer set one.
	csNoModel, _ := openTestSession(t, 100, 28, map[string]string{"HOME": "/home/tester"})
	csNoModel.mu.Lock()
	if m := csNoModel.effectiveModelLocked(); m != "" {
		csNoModel.mu.Unlock()
		t.Fatalf("expected empty effectiveModelLocked without host/state model, got %q", m)
	}
	// YOLO header line appears only when approval_policy=never AND sandbox_mode=danger-full-access.
	csNoModel.codexState.ApprovalPolicy = "never"
	csNoModel.codexState.SandboxMode = "danger-full-access"
	yoloHeader := tui.StripTerminalSequences(strings.Join(csNoModel.renderCodexHeaderCardLocked(100), "\n"))
	csNoModel.codexState.SandboxMode = "workspace-write"
	safeHeader := tui.StripTerminalSequences(strings.Join(csNoModel.renderCodexHeaderCardLocked(100), "\n"))
	csNoModel.mu.Unlock()
	if !strings.Contains(yoloHeader, "permissions: YOLO mode") {
		t.Errorf("expected YOLO header line for never+danger-full-access, got:\n%s", yoloHeader)
	}
	if strings.Contains(safeHeader, "YOLO mode") {
		t.Errorf("unexpected YOLO header line for never+workspace-write:\n%s", safeHeader)
	}
	// Collapsed "▸ Worked for <dur>" folding + borderless code + Unicode table.
	cs2, _ := openTestSession(t, 100, 28, map[string]string{"HOME": "/home/tester"})
	_ = cs2.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "u1", Index: 0, Node: fe.MarkdownText{Role: fe.RoleUser, Text: "inspect"}},
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "tc1", Index: 1, Node: fe.ToolCard{Name: "exec_command", Status: fe.ToolDone, Elapsed: 350 * time.Millisecond}},
			{Kind: fe.Insert, Region: fe.RegionMain, ID: "a1", Index: 2, Node: fe.MarkdownText{Role: fe.RoleAssistant, Text: "Done:\n\n```go\nfmt.Println(1)\n```\n\n| Step | Status |\n|---|---|\n| Inspect | done |\n| Patch | done |"}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Sendable: true}},
		},
	})
	cs2.mu.Lock()
	lines, _, _, _ := cs2.renderFrameLocked(100, 28)
	cs2.mu.Unlock()
	plain := tui.StripTerminalSequences(strings.Join(lines, "\n"))
	for _, want := range []string{"▸ Worked for <1s", "• Done:", "  fmt.Println(1)", "━", "─", "Inspect", "done"} {
		if !strings.Contains(plain, want) {
			t.Errorf("rendered turn missing %q in:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "┌─") || strings.Contains(plain, "└─") {
		t.Errorf("expected borderless code block, got:\n%s", plain)
	}
}

// TestCapturingOverlaySkipsCollapsedDockBlobAndPreservesExtensionWidget verifies
// that when a capturing overlay (e.g. pig-mcp-adapter) is active, PiG's collapsed
// "dock" Lines blob (containing the stock statusLine) is excluded by source,
// while normal extension widget lines containing "%/", "(" and "•" survive when
// no capturing overlay is open.
func TestCapturingOverlaySkipsCollapsedDockBlobAndPreservesExtensionWidget(t *testing.T) {
	cs, _ := openTestSession(t, 100, 24, map[string]string{"HOME": "/home/tester"})
	widgetLine := "coverage 85.0%/100% (tests) • passing"

	// 1. Without a capturing overlay, extension widget lines with %/, (, • survive.
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "dock", Index: 0, Node: fe.Lines{Lines: []string{widgetLine}}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 1, Node: fe.Editor{Sendable: true}},
		},
	})
	cs.mu.Lock()
	linesOpen, _, _, _ := cs.renderFrameLocked(100, 24)
	cs.mu.Unlock()
	plainOpen := tui.StripTerminalSequences(strings.Join(linesOpen, "\n"))
	if !strings.Contains(plainOpen, widgetLine) {
		t.Fatalf("extension widget line with %%/(/• should survive without capturing overlay; got:\n%s", plainOpen)
	}

	// 2. With a capturing overlay open, PiG collapses the dock (including its
	//    stock statusLine) into a single "dock" Lines blob; it must be excluded
	//    by source, not by matching text.
	stockFooter := "0.0%/128k (auto)                    (stub) stub-codex • medium"
	_ = cs.Apply(fe.Frame{
		Ops: []fe.Op{
			{Kind: fe.Remove, Region: fe.RegionDock, ID: "editor"},
			{Kind: fe.Update, Region: fe.RegionDock, ID: "dock", Node: fe.Lines{Lines: []string{"/tmp/work", stockFooter}}},
			{Kind: fe.Insert, Region: fe.RegionOverlay, ID: "overlay.mcp", Index: 0, Node: fe.Overlay{
				Lines:  []string{"MCP servers", "No MCP servers configured."},
				Anchor: "center",
			}},
		},
	})
	cs.mu.Lock()
	linesOv, _, _, _ := cs.renderFrameLocked(100, 24)
	cs.mu.Unlock()
	plainOv := tui.StripTerminalSequences(strings.Join(linesOv, "\n"))
	if strings.Contains(plainOv, "0.0%/128k") || strings.Contains(plainOv, "/tmp/work") {
		t.Fatalf("collapsed dock blob leaked while capturing overlay was open:\n%s", plainOv)
	}
	if !strings.Contains(plainOv, "MCP servers") {
		t.Fatalf("expected capturing overlay content to render:\n%s", plainOv)
	}

	// 3. When ui.custom replaces the editor without an overlay (e.g., pig-mcp-adapter),
	//    stripCollapsedStockStatusLine strips only the exact 2-line stock tail,
	//    while preserving custom widget lines that happen to contain "%/", "(", "•".
	custom := []string{
		"MCP servers",
		"coverage 85.0%/100% (tests) • passing",
		"/tmp/work",
		"0.0%/128k (auto)                    (stub) stub-codex • medium",
	}
	got := stripCollapsedStockStatusLine(custom)
	if len(got) != 2 || got[0] != "MCP servers" || got[1] != "coverage 85.0%/100% (tests) • passing" {
		t.Fatalf("stripCollapsedStockStatusLine = %#v, want first 2 lines preserved", got)
	}
}
