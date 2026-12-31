package frontend

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	ternfe "github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend"
	fe "github.com/Pi-in-Go/PiG/extensions/sdk/frontend"
	"github.com/Pi-in-Go/PiG/extensions/sdk/tui"
)

const (
	codexStatePrefix = "codex-state:"
	defaultCols      = 80
	defaultRows      = 24
	minRenderCols    = 12
	minRenderRows    = 5
)

// PlanStep represents one step in the Codex plan checklist.
type PlanStep struct {
	Step   string `json:"step"`
	Status string `json:"status"`
}

// ProcSummary describes a background process tracked by the pig-codex extension.
type ProcSummary struct {
	ID      int    `json:"id"`
	Command string `json:"command"`
	Running bool   `json:"running"`
}

// SessionSummary describes a Codex, PiG, or linked session shown in the Command Center sidebar.
type SessionSummary struct {
	ID        string `json:"id"`
	Source    string `json:"source"`              // "codex" | "pig" | "linked"
	Title     string `json:"title"`               // session title or "Untitled task"
	Cwd       string `json:"cwd"`                 // absolute working directory
	Status    string `json:"status"`              // "ready" | "working" | "needs_you" | "inactive"
	Active    bool   `json:"active,omitempty"`    // currently loaded session
	UpdatedAt string `json:"updatedAt,omitempty"` // RFC3339
	Path      string `json:"path,omitempty"`      // primary file path (Codex rollout or PiG session)
	CodexPath string `json:"codexPath,omitempty"` // linked Codex rollout path (for live write-back)
	PigPath   string `json:"pigPath,omitempty"`   // linked PiG session path
	GitBranch string `json:"gitBranch,omitempty"`
}

// CodexState is the JSON snapshot published by the pig-codex extension
// through Footer.ExtensionStatuses with the "codex-state:" prefix.
type CodexState struct {
	Model                string           `json:"model"`
	Effort               string           `json:"effort"`
	ApprovalPolicy       string           `json:"approvalPolicy"`
	SandboxMode          string           `json:"sandboxMode"`
	SandboxLabel         string           `json:"sandboxLabel,omitempty"`
	OSSandbox            string           `json:"osSandbox,omitempty"`
	PlanMode             bool             `json:"planMode"`
	Plan                 []PlanStep       `json:"plan"`
	Profile              string           `json:"profile"`
	Cwd                  string           `json:"cwd"`
	GitBranch            string           `json:"gitBranch"`
	GitDirty             bool             `json:"gitDirty"`
	Statusline           []string         `json:"statusline"`
	Version              string           `json:"version"`
	CodexHome            string           `json:"codexHome"`
	Permissions          string           `json:"permissions"`
	Goal                 string           `json:"goal,omitempty"`
	GoalAwaiting         bool             `json:"goalAwaiting,omitempty"`
	Persistent           bool             `json:"persistent,omitempty"`
	Verbosity            string           `json:"verbosity,omitempty"`
	ReasoningSummary     string           `json:"reasoningSummary,omitempty"`
	ApprovalsReviewer    string           `json:"approvalsReviewer,omitempty"`
	MonthlySpendUSD      float64          `json:"monthlySpendUSD,omitempty"`
	MonthlySpendLimitUSD float64          `json:"monthlySpendLimitUSD,omitempty"`
	MonthlySpendResetAt  string           `json:"monthlySpendResetAt,omitempty"`
	MonthlySpendWarning  string           `json:"monthlySpendWarning,omitempty"`
	Warnings             []string         `json:"warnings,omitempty"`
	ActiveProcs          []ProcSummary    `json:"activeProcs,omitempty"`
	Sessions             []SessionSummary `json:"sessions,omitempty"`
	SteeringMessages     []string         `json:"steeringMessages,omitempty"`
	FollowUpMessages     []string         `json:"followUpMessages,omitempty"`
}

// Frontend is the factory symbol discovered by PiG's fused Piglet builder.
func Frontend() fe.Frontend {
	return ternfe.Or(newCodexNativeFrontend(), &codexFrontend{})
}

// New returns the pig-codex native PiG D91 TUI frontend (Tern-native with ANSI fallback).
func New() fe.Frontend {
	return Frontend()
}

type codexFrontend struct{}

func (f *codexFrontend) Open(env fe.Env) (fe.Session, error) {
	getenv := env.Getenv
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	if getenv("PIG_CODEX_STOCK_TUI") == "1" {
		return nil, nil
	}

	cols, rows := resolveInitialSize(env.Columns, getenv)
	noColor := getenv("NO_COLOR") != ""
	mouseEnabled := getenv("PIG_CODEX_NO_MOUSE") != "1"

	s := &codexSession{
		env:          env,
		out:          env.Out,
		getenv:       getenv,
		cols:         cols,
		rows:         rows,
		noColor:      noColor,
		mouseEnabled: mouseEnabled,
		nodes: map[fe.Region][]treeNode{
			fe.RegionMain:    nil,
			fe.RegionDock:    nil,
			fe.RegionOverlay: nil,
		},
		overlayCache: make(map[string]fe.Overlay),
		stopCh:       make(chan struct{}),
		spinnerTick:  0,
	}

	s.enterAltScreenLocked()
	s.startResizeWatcher()
	return s, nil
}

func resolveInitialSize(envCols int, getenv func(string) string) (cols, rows int) {
	if qCols, qRows, ok := queryTerminalSize(); ok {
		cols, rows = qCols, qRows
	}
	if cols <= 0 && envCols > 0 {
		cols = envCols
	}
	if cols <= 0 {
		if v, err := strconv.Atoi(strings.TrimSpace(getenv("COLUMNS"))); err == nil && v > 0 {
			cols = v
		}
	}
	if rows <= 0 {
		if v, err := strconv.Atoi(strings.TrimSpace(getenv("LINES"))); err == nil && v > 0 {
			rows = v
		}
	}
	if cols <= 0 {
		cols = defaultCols
	}
	if rows <= 0 {
		rows = defaultRows
	}
	return cols, rows
}

type treeNode struct {
	ID   string
	Node fe.Node
}

type codexSession struct {
	mu           sync.Mutex
	env          fe.Env
	out          io.Writer
	getenv       func(string) string
	cols         int
	rows         int
	noColor      bool
	mouseEnabled bool
	altActive    bool
	suspended    bool
	closed       bool

	nodes        map[fe.Region][]treeNode
	theme        *fe.Theme
	mark         *fe.Mark
	sessionFile  string
	programState string

	codexState        CodexState
	hasCodexState     bool
	hostWarnings      []string
	dismissedWarnings map[string]struct{}
	lastFooter        *fe.Footer
	lastEditor        *fe.Editor
	overlayCache      map[string]fe.Overlay
	overlayOrder      []string
	activeOverlays    map[string]struct{}

	scrollOffset         int // 0 = pinned to bottom; >0 = scrolled up by N visual lines
	expandTools          bool
	patchDetailsExpanded bool
	planCollapsed        bool
	sidebarsHidden       bool
	shortcutsOpen        bool
	warningsOpen         bool
	agentsOpen           bool
	ccSelected           int
	ccScroll             int
	ccFilter             ccFilter
	ccGroupBy            ccGroupBy
	ccHelpOpen           bool
	ctrlXPrefix          bool
	warningIndex         int
	spinnerTick          int
	workingSince         time.Time
	stopCh               chan struct{}
	stopOnce             sync.Once
	spinStopCh           chan struct{}
	spinRunning          bool
	lastPaint            string
	inputStarted         bool
}

var (
	_ fe.Session                     = (*codexSession)(nil)
	_ fe.ScreenSession               = (*codexSession)(nil)
	_ fe.ProgramStatusSession        = (*codexSession)(nil)
	_ fe.StructuredTranscriptSession = (*codexSession)(nil)
)

func (s *codexSession) StructuredTranscript() fe.StructuredTranscriptOptions {
	return fe.StructuredTranscriptOptions{
		Toasts:         true,
		AssistantTurns: true,
		FormCards:      true,
	}
}

func (s *codexSession) startResizeWatcher() {
	go watchResize(s.stopCh, func(cols, rows int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed || s.suspended {
			return
		}
		if cols > 0 && rows > 0 && (cols != s.cols || rows != s.rows) {
			s.cols = cols
			s.rows = rows
			s.paintLocked()
		}
	})
}

func (s *codexSession) refreshSizeLocked() {
	if qCols, qRows, ok := queryTerminalSize(); ok && qCols > 0 && qRows > 0 {
		s.cols = qCols
		s.rows = qRows
		return
	}
	if s.cols <= 0 {
		s.cols = defaultCols
	}
	if s.rows <= 0 {
		s.rows = defaultRows
	}
}

func (s *codexSession) enterAltScreenLocked() {
	if s.out == nil || s.altActive {
		return
	}
	var seq strings.Builder
	// Enter alternate screen, disable auto-wrap, hide cursor, clear screen.
	seq.WriteString("\x1b[?1049h\x1b[?7l\x1b[?25l\x1b[2J\x1b[H")
	if s.mouseEnabled {
		seq.WriteString("\x1b[?1000h\x1b[?1006h")
	}
	_, _ = io.WriteString(s.out, seq.String())
	s.altActive = true
}

func (s *codexSession) leaveAltScreenLocked() {
	if s.out == nil || !s.altActive {
		return
	}
	var seq strings.Builder
	if s.mouseEnabled {
		seq.WriteString("\x1b[?1006l\x1b[?1000l")
	}
	// Reset SGR, re-enable auto-wrap, show cursor, leave alternate screen.
	seq.WriteString("\x1b[0m\x1b[?7h\x1b[?25h\x1b[?1049l")
	_, _ = io.WriteString(s.out, seq.String())
	s.altActive = false
}

func (s *codexSession) InputReady() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inputStarted = true
}

func (s *codexSession) Columns() (main, dock int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshSizeLocked()
	w := s.cols
	if w < minRenderCols {
		w = minRenderCols
	}
	return w, w
}

func (s *codexSession) Screen() (fe.Screen, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.suspended {
		return fe.Screen{}, false
	}
	s.refreshSizeLocked()
	return fe.Screen{
		Columns: s.cols,
		Rows:    s.rows,
	}, true
}

func (s *codexSession) ProgramStatus(report string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.programState = report
}

func (s *codexSession) Apply(frame fe.Frame) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.refreshSizeLocked()

	if frame.SessionFile != nil {
		s.sessionFile = *frame.SessionFile
	}
	if frame.Theme != nil {
		t := *frame.Theme
		if frame.Theme.Colors != nil {
			t.Colors = make(map[string]string, len(frame.Theme.Colors))
			for k, v := range frame.Theme.Colors {
				t.Colors[k] = v
			}
		}
		s.theme = &t
	}
	if frame.Mark != nil {
		cp := *frame.Mark
		if len(frame.Mark.Pixels) > 0 {
			cp.Pixels = make([]fe.MarkPixel, len(frame.Mark.Pixels))
			copy(cp.Pixels, frame.Mark.Pixels)
		}
		s.mark = &cp
	}

	for _, op := range frame.Ops {
		s.applyOpLocked(op)
	}

	s.syncDerivedStateLocked()
	s.syncSpinnerLocked()
	if !s.suspended {
		s.paintLocked()
	}
	return nil
}

func (s *codexSession) applyOpLocked(op fe.Op) {
	list := s.nodes[op.Region]
	switch op.Kind {
	case fe.Insert:
		idx := op.Index
		if idx < 0 {
			idx = 0
		}
		if idx > len(list) {
			idx = len(list)
		}
		item := treeNode{ID: op.ID, Node: op.Node}
		list = append(list, treeNode{})
		copy(list[idx+1:], list[idx:])
		list[idx] = item
		s.nodes[op.Region] = list
	case fe.Update:
		for i := range list {
			if list[i].ID == op.ID {
				list[i].Node = op.Node
				s.nodes[op.Region] = list
				return
			}
		}
		// Fallback if ID wasn't found yet.
		s.nodes[op.Region] = append(list, treeNode{ID: op.ID, Node: op.Node})
	case fe.Remove:
		for i := range list {
			if list[i].ID == op.ID {
				list = append(list[:i], list[i+1:]...)
				s.nodes[op.Region] = list
				break
			}
		}
		if op.Region == fe.RegionOverlay {
			delete(s.overlayCache, op.ID)
			s.removeOverlayOrderLocked(op.ID)
		}
	}
}

func (s *codexSession) removeOverlayOrderLocked(id string) {
	for i, existing := range s.overlayOrder {
		if existing == id {
			s.overlayOrder = append(s.overlayOrder[:i], s.overlayOrder[i+1:]...)
			return
		}
	}
}

func (s *codexSession) syncDerivedStateLocked() {
	// Track overlays and cache non-empty overlay content across transient SIGWINCH frames.
	if s.activeOverlays == nil {
		s.activeOverlays = make(map[string]struct{})
	}
	clear(s.activeOverlays)
	for _, n := range s.nodes[fe.RegionOverlay] {
		ov, ok := n.Node.(fe.Overlay)
		if !ok {
			continue
		}
		s.activeOverlays[n.ID] = struct{}{}
		if len(ov.Lines) > 0 {
			s.overlayCache[n.ID] = ov
			found := false
			for _, id := range s.overlayOrder {
				if id == n.ID {
					found = true
					break
				}
			}
			if !found {
				s.overlayOrder = append(s.overlayOrder, n.ID)
			}
		}
	}

	// Extract and cache Editor and Footer (stripping codex-state: JSON).
	for _, n := range s.nodes[fe.RegionDock] {
		switch v := n.Node.(type) {
		case fe.Editor:
			cp := v
			s.lastEditor = &cp
		case fe.Footer:
			sanitized := s.extractCodexStateLocked(v)
			s.lastFooter = &sanitized
		}
	}

	// Extract host extension/skill warnings from main region startup Lines nodes and warning Toasts.
	var hostWarns []string
	for _, n := range s.nodes[fe.RegionMain] {
		switch v := n.Node.(type) {
		case fe.Lines:
			_, warns := classifyStockStartupLines(n.ID, v)
			hostWarns = append(hostWarns, warns...)
		case fe.Toast:
			if v.Level == fe.ToastWarning {
				msg := strings.TrimSpace(tui.StripTerminalSequences(v.Text))
				if msg == "" && len(v.Lines) > 0 {
					msg = strings.TrimSpace(tui.StripTerminalSequences(strings.Join(v.Lines, " ")))
				}
				if msg != "" {
					hostWarns = append(hostWarns, msg)
				}
			}
		}
	}
	s.hostWarnings = hostWarns
}

func (s *codexSession) extractCodexStateLocked(f fe.Footer) fe.Footer {
	if len(f.ExtensionStatuses) == 0 {
		return f
	}
	cleaned := make([]string, 0, len(f.ExtensionStatuses))
	for _, raw := range f.ExtensionStatuses {
		plain := strings.TrimSpace(tui.StripTerminalSequences(raw))
		if idx := strings.Index(plain, codexStatePrefix); idx >= 0 {
			payload := strings.TrimSpace(plain[idx+len(codexStatePrefix):])
			var parsed CodexState
			if err := json.Unmarshal([]byte(payload), &parsed); err == nil {
				s.codexState = parsed
				s.hasCodexState = true
			}
			// Always strip any status containing codex-state: so raw JSON never leaks.
			continue
		}
		if plain != "" {
			cleaned = append(cleaned, raw)
		}
	}
	f.ExtensionStatuses = cleaned
	return f
}

func (s *codexSession) hasWorkingLocked() bool {
	for _, n := range s.nodes[fe.RegionDock] {
		if _, ok := n.Node.(fe.Working); ok {
			return true
		}
	}
	return false
}

func (s *codexSession) syncSpinnerLocked() {
	working := s.hasWorkingLocked()
	if working {
		if s.workingSince.IsZero() {
			s.workingSince = time.Now()
		}
	} else {
		s.workingSince = time.Time{}
	}
	if working && !s.spinRunning && !s.closed && !s.suspended {
		stop := make(chan struct{})
		s.spinStopCh = stop
		s.spinRunning = true
		go func() {
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stop:
					return
				case <-s.stopCh:
					return
				case <-ticker.C:
					s.mu.Lock()
					if s.closed || s.suspended || !s.hasWorkingLocked() {
						if s.spinStopCh == stop {
							s.spinStopCh = nil
							s.spinRunning = false
						}
						s.mu.Unlock()
						return
					}
					s.spinnerTick++
					s.paintLocked()
					s.mu.Unlock()
				}
			}
		}()
	} else if !working && s.spinRunning {
		close(s.spinStopCh)
		s.spinStopCh = nil
		s.spinRunning = false
	}
}

func (s *codexSession) HandleInput(data string) bool {
	if data == "" {
		return false
	}
	// Never treat Kitty key-release events as frontend actions.
	if tui.IsKeyRelease(data) {
		return false
	}

	var sendCmd string
	var sendFn func(string)
	handled := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed || s.suspended {
			return false
		}

		// Handle SGR mouse wheel scrolling and "+ Show details" disclosure click.
		if s.handleMouseLocked(data) {
			return true
		}

		// Handle approval overlay shortcut keys ((y), (p), (a), (d), (r), (esc)) via Env.Act.
		if act, ok := s.matchApprovalShortcutLocked(data); ok {
			if s.env.Act != nil {
				s.env.Act(act)
			}
			return true
		}

		// Do not steal keys when a capturing overlay, selector, or settings dialog owns focus.
		if s.hasCapturingOverlayLocked() || s.hasActiveSelectorOrSettingsLocked() {
			return false
		}

		// Handle Ctrl+X chord prefix (Ctrl+x a opens Command Center).
		if s.ctrlXPrefix {
			s.ctrlXPrefix = false
			if isRuneKey(data, "a") {
				s.agentsOpen = !s.agentsOpen
				if s.agentsOpen {
					s.sidebarsHidden = false
					s.shortcutsOpen = false
					s.warningsOpen = false
					s.ccHelpOpen = false
					s.initCommandCenterSelectionLocked()
				}
				s.paintLocked()
				return true
			}
			// Ctrl+X o hides both sidebars and returns focus to the conversation
			// without disturbing the draft (codex 0.179 #68006).
			if isRuneKey(data, "o") {
				s.sidebarsHidden = !s.sidebarsHidden
				if s.sidebarsHidden {
					s.agentsOpen = false
					s.ccHelpOpen = false
				}
				s.paintLocked()
				return true
			}
		}
		if tui.MatchesKey(data, tui.Key.Ctrl("x")) {
			s.ctrlXPrefix = true
			return true
		}

		// Handle F2 warnings drawer toggle anytime (outside capturing overlays/selectors).
		if isF2Key(data) {
			s.warningsOpen = !s.warningsOpen
			if s.warningsOpen {
				s.shortcutsOpen = false
				s.agentsOpen = false
				s.ccHelpOpen = false
				warns := s.activeWarningsLocked()
				if s.warningIndex >= len(warns) {
					s.warningIndex = 0
				}
			}
			s.paintLocked()
			return true
		}

		// Handle keys while the warnings drawer is open.
		if s.warningsOpen {
			switch {
			case isEscapeKey(data):
				if s.dismissedWarnings == nil {
					s.dismissedWarnings = make(map[string]struct{})
				}
				for _, w := range s.activeWarningsLocked() {
					s.dismissedWarnings[w] = struct{}{}
				}
				s.warningsOpen = false
				s.warningIndex = 0
				s.paintLocked()
				return true
			case isLeftKey(data):
				if n := len(s.activeWarningsLocked()); n > 0 {
					s.warningIndex = (s.warningIndex - 1 + n) % n
					s.paintLocked()
				}
				return true
			case isRightKey(data), isKeepKey(data):
				if n := len(s.activeWarningsLocked()); n > 0 {
					s.warningIndex = (s.warningIndex + 1) % n
					s.paintLocked()
				}
				return true
			}
		}

		// Handle keys while the Command Center sidebar is open and focused.
		if s.agentsOpen {
			var ccHandled bool
			ccHandled, sendCmd, sendFn = s.handleCommandCenterInputLocked(data)
			return ccHandled
		}

		// Handle keys while the shortcuts drawer is open.
		if s.shortcutsOpen {
			if isEscapeKey(data) || isQuestionKey(data) {
				s.shortcutsOpen = false
				s.paintLocked()
				return true
			}
		}

		// Shift+Tab cycles plan mode via /plan toggle when no overlay is open.
		if isShiftTabKey(data) {
			if s.env.Send != nil {
				sendCmd = "/plan toggle"
				sendFn = s.env.Send
			}
			return true
		}

		// Pressing '←' on an empty composer opens the Command Center sidebar.
		if isLeftKey(data) && s.isComposerEmptyLocked() {
			s.agentsOpen = true
			s.shortcutsOpen = false
			s.warningsOpen = false
			s.ccHelpOpen = false
			s.initCommandCenterSelectionLocked()
			s.paintLocked()
			return true
		}

		// Pressing '?' on an empty composer toggles the shortcuts drawer.
		if isQuestionKey(data) && s.isComposerEmptyLocked() {
			s.shortcutsOpen = !s.shortcutsOpen
			if s.shortcutsOpen {
				s.warningsOpen = false
				s.agentsOpen = false
			}
			s.paintLocked()
			return true
		}

		switch {
		case tui.MatchesKey(data, tui.Key.Ctrl("t")), tui.MatchesKey(data, tui.Key.Ctrl("o")):
			s.expandTools = !s.expandTools
			s.paintLocked()
			return true
		case tui.MatchesKey(data, tui.Key.Ctrl("e")):
			if !s.isComposerEmptyLocked() {
				return false
			}
			s.expandTools = !s.expandTools
			s.paintLocked()
			return true
		case tui.MatchesKey(data, tui.Key.Ctrl("p")):
			if !s.isComposerEmptyLocked() {
				return false
			}
			if len(s.codexState.Plan) > 0 {
				s.planCollapsed = !s.planCollapsed
				s.paintLocked()
				return true
			}
			return false
		case tui.MatchesKey(data, tui.Key.PageUp), tui.MatchesKey(data, tui.Key.Shift("up")):
			step := max(3, s.rows/3)
			s.scrollOffset += step
			s.paintLocked()
			return true
		case tui.MatchesKey(data, tui.Key.PageDown), tui.MatchesKey(data, tui.Key.Shift("down")):
			if s.scrollOffset == 0 {
				return false
			}
			step := max(3, s.rows/3)
			s.scrollOffset = max(0, s.scrollOffset-step)
			s.paintLocked()
			return true
		case tui.MatchesKey(data, tui.Key.End):
			if s.scrollOffset > 0 {
				s.scrollOffset = 0
				s.paintLocked()
				return true
			}
			return false
		}
		return false
	}()
	if sendFn != nil && sendCmd != "" {
		sendFn(sendCmd)
	}
	return handled
}

func isF2Key(data string) bool {
	if data == "\x1bOQ" || data == "\x1b[12~" || data == "\x1b[57365u" {
		return true
	}
	return tui.MatchesKey(data, tui.Key.F2) || tui.MatchesKey(data, "f2")
}

func isEscapeKey(data string) bool {
	return data == "\x1b" || tui.MatchesKey(data, tui.Key.Escape)
}

func isLeftKey(data string) bool {
	return tui.MatchesKey(data, "left") || tui.MatchesKey(data, tui.Key.Left)
}

func isRightKey(data string) bool {
	return tui.MatchesKey(data, "right") || tui.MatchesKey(data, tui.Key.Right)
}

func isShiftTabKey(data string) bool {
	return data == "\x1b[Z" || tui.MatchesKey(data, "shift+tab") || tui.MatchesKey(data, tui.Key.Shift("tab"))
}

func isTabKey(data string) bool {
	return data == "\t" || tui.MatchesKey(data, "tab") || tui.MatchesKey(data, tui.Key.Tab)
}

func isUpKey(data string) bool {
	return tui.MatchesKey(data, "up") || tui.MatchesKey(data, tui.Key.Up)
}

func isDownKey(data string) bool {
	return tui.MatchesKey(data, "down") || tui.MatchesKey(data, tui.Key.Down)
}

func isEnterKey(data string) bool {
	return data == "\r" || data == "\n" || tui.MatchesKey(data, "enter") || tui.MatchesKey(data, tui.Key.Enter)
}

func isRuneKey(data, want string) bool {
	if strings.EqualFold(data, want) {
		return true
	}
	if ch, ok := tui.DecodePrintableKey(data); ok && strings.EqualFold(ch, want) {
		return true
	}
	return false
}

func isKeepKey(data string) bool {
	if data == "k" || data == "K" {
		return true
	}
	if ch, ok := tui.DecodePrintableKey(data); ok && (ch == "k" || ch == "K") {
		return true
	}
	return false
}

func isQuestionKey(data string) bool {
	if data == "?" {
		return true
	}
	if ch, ok := tui.DecodePrintableKey(data); ok && ch == "?" {
		return true
	}
	return false
}

func (s *codexSession) isComposerEmptyLocked() bool {
	for _, n := range s.nodes[fe.RegionDock] {
		if ed, ok := n.Node.(fe.Editor); ok {
			return ed.Text == ""
		}
	}
	if s.lastEditor != nil {
		return s.lastEditor.Text == ""
	}
	return true
}

func (s *codexSession) activeWarningsLocked() []string {
	total := len(s.codexState.Warnings) + len(s.hostWarnings)
	if total == 0 {
		return nil
	}
	seen := make(map[string]struct{}, total)
	out := make([]string, 0, total)
	add := func(list []string) {
		for _, raw := range list {
			clean := strings.TrimSpace(tui.StripTerminalSequences(raw))
			if clean == "" {
				continue
			}
			if _, dismissed := s.dismissedWarnings[clean]; dismissed {
				continue
			}
			if _, dup := seen[clean]; dup {
				continue
			}
			seen[clean] = struct{}{}
			out = append(out, clean)
		}
	}
	add(s.codexState.Warnings)
	add(s.hostWarnings)
	return out
}

func (s *codexSession) handleMouseLocked(data string) bool {
	if !strings.HasPrefix(data, "\x1b[<") {
		return false
	}
	end := strings.IndexAny(data[3:], "Mm")
	if end < 0 {
		return false
	}
	release := data[3+end] == 'm'
	body := data[3 : 3+end]
	parts := strings.Split(body, ";")
	if len(parts) != 3 {
		return false
	}
	btn, err := strconv.Atoi(parts[0])
	if err != nil {
		return false
	}
	// SGR wheel up = 64, wheel down = 65 (with optional modifier bits).
	switch btn & 0x43 {
	case 64:
		s.scrollOffset += 3
		s.paintLocked()
		return true
	case 65:
		if s.scrollOffset > 0 {
			s.scrollOffset = max(0, s.scrollOffset-3)
			s.paintLocked()
		}
		return true
	}
	// Left-click release on a "+ Show details" / "− Hide details" disclosure row
	// toggles inline patch detail expansion (codex-rs/tui/src/transcript_view/layout.rs:41-57).
	if !release && (btn&0x43) == 0 {
		if s.hasRunningPatchCardLocked() {
			s.patchDetailsExpanded = !s.patchDetailsExpanded
			s.paintLocked()
			return true
		}
	}
	return false
}

func (s *codexSession) hasRunningPatchCardLocked() bool {
	for _, n := range s.nodes[fe.RegionMain] {
		if tc, ok := n.Node.(fe.ToolCard); ok && (tc.Status == fe.ToolRunning || tc.Status == fe.ToolPending) {
			name := strings.ToLower(strings.TrimSpace(tc.Name))
			if name == "apply_patch" || name == "patch" {
				if extractPatchTextFromArgs(tc.Arguments) != "" {
					return true
				}
			}
		}
	}
	return false
}

func (s *codexSession) hasCapturingOverlayLocked() bool {
	for _, n := range s.nodes[fe.RegionOverlay] {
		if ov, ok := n.Node.(fe.Overlay); ok && !ov.NonCapturing {
			return true
		}
	}
	return false
}

func (s *codexSession) hasActiveSelectorOrSettingsLocked() bool {
	for _, n := range s.nodes[fe.RegionDock] {
		switch n.Node.(type) {
		case fe.Selector, fe.Settings:
			return true
		}
	}
	return false
}

// matchApprovalShortcutLocked matches single-key approval shortcuts (y, p, a, d, r)
// against an active Codex approval Selector's item suffix "(k)" and returns the
// corresponding fe.Action (Choose item or Dismiss on esc).
func (s *codexSession) matchApprovalShortcutLocked(data string) (fe.Action, bool) {
	var (
		selID string
		sel   fe.Selector
		found bool
	)
	for _, n := range s.nodes[fe.RegionDock] {
		if v, ok := n.Node.(fe.Selector); ok && isCodexApprovalSelector(v) {
			selID = n.ID
			sel = v
			found = true
			break
		}
	}
	if !found {
		return fe.Action{}, false
	}
	if isEscapeKey(data) {
		return fe.Action{Node: selID, Kind: fe.Dismiss}, true
	}
	for _, key := range []string{"y", "p", "a", "d", "r"} {
		if isRuneKey(data, key) {
			suffix := "(" + key + ")"
			for _, it := range sel.Items {
				if strings.HasSuffix(strings.TrimSpace(it.Label), suffix) {
					return fe.Action{Node: selID, Kind: fe.Choose, Item: it.ID}, true
				}
			}
		}
	}
	return fe.Action{}, false
}

func (s *codexSession) Suspend() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.suspended {
		return
	}
	s.suspended = true
	if s.spinRunning {
		close(s.spinStopCh)
		s.spinStopCh = nil
		s.spinRunning = false
	}
	s.leaveAltScreenLocked()
}

func (s *codexSession) Resume() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !s.suspended {
		return
	}
	s.suspended = false
	s.lastPaint = ""
	s.refreshSizeLocked()
	s.enterAltScreenLocked()
	s.syncSpinnerLocked()
	s.paintLocked()
}

func (s *codexSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})
	if s.spinRunning {
		close(s.spinStopCh)
		s.spinStopCh = nil
		s.spinRunning = false
	}
	s.leaveAltScreenLocked()
	return nil
}

// formatBytesOrCount is unused placeholder guard; keep helpers minimal.
func formatElapsed(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}
