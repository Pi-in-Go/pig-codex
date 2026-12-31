package pigcodex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Pi-in-Go/PiG/extensions/sdk"
)

func startSessionHarness(t *testing.T, ws string) *testHost {
	t.Helper()
	h, cleanup := startExtensionHarness(t, ws)
	t.Cleanup(cleanup)
	h.sendRequest("ev-start", map[string]any{
		"method":     "event",
		"event":      "session_start",
		"handler_id": h.handlers["session_start"],
		"args":       map[string]any{},
	})
	return h
}

func TestGoalAndPersistentStateCommands(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home, ".pig", "agent"))
	ws := t.TempDir()
	h := startSessionHarness(t, ws)

	h.sendRequest("cmd-goal", map[string]any{"method": "command", "tool": "goal", "args": ""})
	st := h.codexState()
	if !st.GoalAwaiting || !st.Persistent {
		t.Fatalf("expected /goal to await task and enable persistent mode, got %+v", st)
	}

	// Next normal user message supplies the objective.
	h.sendRequest("ev-input", map[string]any{
		"method":     "event",
		"event":      sdk.EventInput,
		"handler_id": h.handlers[sdk.EventInput],
		"args":       map[string]any{"text": "Fix the failing tests"},
	})
	st = h.codexState()
	if st.Goal != "Fix the failing tests" || st.GoalAwaiting {
		t.Fatalf("expected captured goal, got %+v", st)
	}

	h.sendRequest("cmd-persistent-off", map[string]any{"method": "command", "tool": "persistent", "args": "off"})
	if h.codexState().Persistent {
		t.Fatalf("expected /persistent off to disable persistent mode")
	}
	h.sendRequest("cmd-persistent-on", map[string]any{"method": "command", "tool": "persistent", "args": "on"})
	if !h.codexState().Persistent {
		t.Fatalf("expected /persistent on to enable persistent mode")
	}
	h.sendRequest("cmd-goal-status", map[string]any{"method": "command", "tool": "goal", "args": "status"})
	if !strings.Contains(h.lastOutput(), "Fix the failing tests") {
		t.Fatalf("expected /goal status to show objective, got %q", h.lastOutput())
	}
	h.sendRequest("cmd-goal-clear", map[string]any{"method": "command", "tool": "goal", "args": "clear"})
	if h.codexState().Goal != "" {
		t.Fatalf("expected /goal clear to clear objective")
	}
}

func TestMonthlySpendWarningsAndStatusRendering(t *testing.T) {
	// Thresholds: 70% and 85%, showing the higher crossing once.
	if lvl, msg := MonthlySpendWarningFor(6.9, 10); lvl != 0 || msg != "" {
		t.Fatalf("expected no warning at 69%%, got level=%d msg=%q", lvl, msg)
	}
	if lvl, msg := MonthlySpendWarningFor(7.0, 10); lvl != 70 || !strings.Contains(msg, "70%") {
		t.Fatalf("expected 70%% warning, got level=%d msg=%q", lvl, msg)
	}
	if lvl, msg := MonthlySpendWarningFor(8.5, 10); lvl != 85 || !strings.Contains(msg, "85%") {
		t.Fatalf("expected 85%% warning, got level=%d msg=%q", lvl, msg)
	}
	if lvl, _ := MonthlySpendWarningFor(99, 0); lvl != 0 {
		t.Fatalf("expected uncapped limit to produce no warning")
	}

	home := t.TempDir()
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte("monthly_spend_limit_usd = 6.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexDir)
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home, ".pig", "agent"))
	t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home, ".config", "pig-codex", "config.json"))
	ws := t.TempDir()
	h, cleanup := startExtensionHarness(t, ws)
	defer cleanup()

	// $10/1M input, $50/1M output from harness model pricing: 100k in + 70k out = $4.50 (75% of $6).
	h.mu.Lock()
	h.branchEntries = []sdk.BranchEntry{
		{ID: "e1", Type: "message", Role: "user", Content: "hello"},
		{ID: "e2", Type: "message", Role: "assistant", Content: "done", Usage: &sdk.UsageInfo{Input: 100000, Output: 70000}},
	}
	h.mu.Unlock()
	h.sendRequest("ev-start", map[string]any{
		"method":     "event",
		"event":      "session_start",
		"handler_id": h.handlers["session_start"],
		"args":       map[string]any{},
	})
	st := h.codexState()
	if st.MonthlySpendUSD < 4.49 || st.MonthlySpendUSD > 4.51 || st.MonthlySpendLimitUSD != 6.0 {
		t.Fatalf("unexpected monthly spend state: %+v", st)
	}
	if st.MonthlySpendWarning == "" || !strings.Contains(st.MonthlySpendWarning, "70%") {
		t.Fatalf("expected 70%% monthly spend warning, got %q", st.MonthlySpendWarning)
	}

	h.sendRequest("cmd-status", map[string]any{"method": "command", "tool": "status", "args": ""})
	h.mu.Lock()
	title := h.lastSelectTitle
	h.mu.Unlock()
	if !strings.Contains(title, "Monthly spend: $4.50 of $6.00 (75%)") {
		t.Fatalf("/status missing monthly spend row: %q", title)
	}
	if !strings.Contains(title, "Spend warning: Monthly spend is at 70%") {
		t.Fatalf("/status missing spend warning: %q", title)
	}
}

func TestStatuslineCustomMCPFooter(t *testing.T) {
	home := t.TempDir()
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgTOML := "[mcp_servers.docs]\ncommand = \"npx\"\nargs = [\"-y\", \"docs-mcp\"]\n"
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(cfgTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexDir)
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home, ".pig", "agent"))
	t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home, ".config", "pig-codex", "config.json"))
	ws := t.TempDir()
	h := startSessionHarness(t, ws)

	items := h.sendRequest("cmd-statusline-mcp", map[string]any{
		"method": "command", "tool": "statusline", "args": "mcp:docs",
	})
	if isErr, _ := items["is_error"].(bool); isErr {
		t.Fatalf("statusline mcp:docs errored: %+v", items)
	}
	if st := h.codexState(); len(st.Statusline) != 1 || st.Statusline[0] != "mcp:docs" {
		t.Fatalf("expected mcp:docs statusline, got %v", st.Statusline)
	}

	// UI picker exposes configured MCP servers as custom footer providers.
	h.sendRequest("cmd-statusline-reset", map[string]any{"method": "command", "tool": "statusline", "args": "reset"})
	h.mu.Lock()
	h.selectQueue = []any{"[ ] mcp:docs              Custom status line from MCP server docs"}
	h.mu.Unlock()
	h.sendRequest("cmd-statusline-pick", map[string]any{"method": "command", "tool": "statusline", "args": ""})
	found := false
	for _, item := range h.codexState().Statusline {
		if item == "mcp:docs" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected /statusline picker to allow selecting mcp:docs, got %v", h.codexState().Statusline)
	}
}

func TestSessionPermissionsWorkspaceGoalRestoredAcrossSwitch(t *testing.T) {
	home1 := t.TempDir()
	t.Setenv("HOME", home1)
	t.Setenv("CODEX_HOME", filepath.Join(home1, ".codex"))
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home1, ".pig", "agent"))
	t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home1, ".config", "pig-codex", "config.json"))
	ws := t.TempDir()
	sub := filepath.Join(ws, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	h1, cleanup1 := startExtensionHarness(t, ws)
	h1.sendRequest("ev-start-1", map[string]any{
		"method":     "event",
		"event":      "session_start",
		"handler_id": h1.handlers["session_start"],
		"args":       map[string]any{},
	})
	h1.sendRequest("cmd-cd-sub", map[string]any{"method": "command", "tool": "cd", "args": "sub"})
	h1.sendRequest("cmd-perm-ro", map[string]any{"method": "command", "tool": "permissions", "args": "read-only"})
	h1.sendRequest("cmd-goal-set", map[string]any{"method": "command", "tool": "goal", "args": "Ship the release"})
	h1.sendRequest("ev-before-switch", map[string]any{
		"method":     "event",
		"event":      sdk.EventSessionBeforeSwitch,
		"handler_id": h1.handlers[sdk.EventSessionBeforeSwitch],
		"args":       map[string]any{},
	})
	h1.mu.Lock()
	saved := append([]json.RawMessage(nil), h1.sessionExtraEntries...)
	h1.mu.Unlock()
	if len(saved) == 0 {
		t.Fatalf("expected session_before_switch to persist a session state entry")
	}
	cleanup1()

	// Resume the saved conversation in a fresh runtime whose config defaults differ.
	home2 := t.TempDir()
	t.Setenv("HOME", home2)
	t.Setenv("CODEX_HOME", filepath.Join(home2, ".codex"))
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home2, ".pig", "agent"))
	t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home2, ".config", "pig-codex", "config.json"))
	h2, cleanup2 := startExtensionHarness(t, ws)
	defer cleanup2()
	h2.mu.Lock()
	h2.sessionExtraEntries = saved
	h2.mu.Unlock()
	h2.sendRequest("ev-start-2", map[string]any{
		"method":     "event",
		"event":      "session_start",
		"handler_id": h2.handlers["session_start"],
		"args":       map[string]any{},
	})
	st := h2.codexState()
	if st.SandboxMode != string(SandboxReadOnly) || st.ApprovalPolicy != string(ApprovalOnRequest) {
		t.Fatalf("expected saved permissions restored, got %+v", st)
	}
	if st.Cwd != sub {
		t.Fatalf("expected saved workspace cwd %q restored, got %q", sub, st.Cwd)
	}
	if st.Goal != "Ship the release" || !st.Persistent {
		t.Fatalf("expected saved goal/persistent state restored, got %+v", st)
	}
}

func TestReviewExecFlagsParseAndApply(t *testing.T) {
	ov, rest, err := ParseExecReviewFlags("--effort xhigh --verbosity=high --reasoning-summary concise uncommitted")
	if err != nil {
		t.Fatalf("ParseExecReviewFlags: %v", err)
	}
	if ov.Effort == nil || *ov.Effort != EffortXHigh || ov.Verbosity == nil || *ov.Verbosity != VerbosityHigh ||
		ov.ReasoningSummary == nil || *ov.ReasoningSummary != ReasoningSummaryConcise || rest != "uncommitted" {
		t.Fatalf("unexpected overrides %+v rest=%q", ov, rest)
	}
	if _, _, err := ParseExecReviewFlags("--verbosity huge"); err == nil {
		t.Fatalf("expected invalid --verbosity to fail")
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home, ".pig", "agent"))
	t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home, ".config", "pig-codex", "config.json"))
	ws := t.TempDir()
	h := startSessionHarness(t, ws)

	h.sendRequest("cmd-review-flags", map[string]any{
		"method": "command", "tool": "review",
		"args": "--effort xhigh --verbosity high --reasoning-summary concise uncommitted",
	})
	st := h.codexState()
	if st.Effort != string(EffortXHigh) || st.Verbosity != string(VerbosityHigh) || st.ReasoningSummary != string(ReasoningSummaryConcise) {
		t.Fatalf("review flags not reflected in state: %+v", st)
	}
	if msg := h.lastUserMessage(); !strings.Contains(msg, "Review the current code changes") {
		t.Fatalf("expected uncommitted review prompt, got %q", msg)
	}

	h.sendRequest("cmd-review-bad", map[string]any{
		"method": "command", "tool": "review", "args": "--effort banana",
	})
	if !strings.Contains(h.lastOutput(), "invalid --effort") {
		t.Fatalf("expected invalid effort error, got %q", h.lastOutput())
	}
}

func TestExportRefusesPartialHistoryAndLeavesFileUntouched(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home, ".pig", "agent"))
	t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home, ".config", "pig-codex", "config.json"))
	ws := t.TempDir()
	outPath := filepath.Join(ws, "export.md")
	if err := os.WriteFile(outPath, []byte("keep existing export\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h, cleanup := startExtensionHarness(t, ws)
	defer cleanup()
	h.mu.Lock()
	h.branchEntries = []sdk.BranchEntry{{ID: "e1", Type: "message", Role: "user", Content: "hello"}}
	h.sessionExtraEntries = []json.RawMessage{
		json.RawMessage(`{"type":"message","id":"x1","parentId":"missing-parent","message":{"role":"assistant","content":"partial"}}`),
	}
	h.mu.Unlock()
	h.sendRequest("ev-start", map[string]any{
		"method":     "event",
		"event":      "session_start",
		"handler_id": h.handlers["session_start"],
		"args":       map[string]any{},
	})
	h.sendRequest("cmd-export-partial", map[string]any{"method": "command", "tool": "export", "args": "export.md"})
	if !strings.Contains(h.lastOutput(), "partially loaded") {
		t.Fatalf("expected partial-history refusal, got %q", h.lastOutput())
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "keep existing export\n" {
		t.Fatalf("partial /export overwrote existing file: %q", string(raw))
	}

	// Complete history exports normally.
	ws2 := t.TempDir()
	home2 := t.TempDir()
	t.Setenv("HOME", home2)
	t.Setenv("CODEX_HOME", filepath.Join(home2, ".codex"))
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home2, ".pig", "agent"))
	t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home2, ".config", "pig-codex", "config.json"))
	h2, cleanup2 := startExtensionHarness(t, ws2)
	defer cleanup2()
	h2.mu.Lock()
	h2.branchEntries = []sdk.BranchEntry{
		{ID: "e1", Type: "message", Role: "user", Content: "hello"},
		{ID: "e2", Type: "message", Role: "assistant", Content: "world"},
	}
	h2.mu.Unlock()
	h2.sendRequest("ev-start-2", map[string]any{
		"method":     "event",
		"event":      "session_start",
		"handler_id": h2.handlers["session_start"],
		"args":       map[string]any{},
	})
	h2.sendRequest("cmd-export-ok", map[string]any{"method": "command", "tool": "export", "args": "ok.md"})
	if !strings.Contains(h2.lastOutput(), "Exported conversation (2 messages)") {
		t.Fatalf("expected complete export, got %q", h2.lastOutput())
	}
	raw2, err := os.ReadFile(filepath.Join(ws2, "ok.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw2), "hello") || !strings.Contains(string(raw2), "world") {
		t.Fatalf("export missing messages: %q", string(raw2))
	}
}

func TestPreTurnCompactionAccountsForPendingPrompt(t *testing.T) {
	const reserve = 1000
	if !ShouldCompactForIncomingPrompt(8000, 10000, 1500, reserve) {
		t.Fatalf("expected compaction when current+pending exceeds 9000 soft limit")
	}
	if ShouldCompactForIncomingPrompt(100, 10000, 9500, reserve) {
		t.Fatalf("prompt alone reaching soft limit must not trigger repeated summarization")
	}
	if ShouldCompactForIncomingPrompt(100, 10000, 100, reserve) {
		t.Fatalf("expected no compaction well below limit")
	}
	if ShouldCompactForIncomingPrompt(100, 0, 1000, reserve) {
		t.Fatalf("expected no compaction when context window is unknown")
	}
}

func TestAutomaticApprovalReviewerDefaultAndRouting(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ApprovalPolicy = ApprovalOnRequest
	cfg.SandboxMode = SandboxWorkspaceWrite
	if got := cfg.EffectiveApprovalsReviewer(); got != ReviewerAutoReview {
		t.Fatalf("expected workspace-write default auto_review, got %q", got)
	}
	cfg.ApprovalsReviewer = ReviewerUser
	cfg.ApprovalsReviewerExplicit = true
	if got := cfg.EffectiveApprovalsReviewer(); got != ReviewerUser {
		t.Fatalf("expected explicit manual reviewer, got %q", got)
	}
	cfg = DefaultConfig()
	cfg.ApprovalPolicy = ApprovalOnRequest
	cfg.SandboxMode = SandboxWorkspaceWrite
	cfg.OpenAIBaseURL = "https://custom.example/v1"
	if got := cfg.EffectiveApprovalsReviewer(); got != ReviewerUser {
		t.Fatalf("custom endpoint must not default to auto review, got %q", got)
	}
	cfg.OpenAIBaseURL = ""
	cfg.Features["guardian_approval"] = false
	if got := cfg.EffectiveApprovalsReviewer(); got != ReviewerUser {
		t.Fatalf("guardian_approval=false must not default to auto review, got %q", got)
	}
	cfg = DefaultConfig()
	cfg.ApprovalPolicy = ApprovalOnRequest
	cfg.SandboxMode = SandboxReadOnly
	if got := cfg.EffectiveApprovalsReviewer(); got != ReviewerUser {
		t.Fatalf("non-workspace-write must stay manual, got %q", got)
	}
	// PiG exposes no Guardian reviewer model backend, so prompts fail closed to
	// the user even when the resolved reviewer is auto_review (covered by
	// TestPatchApprovalMatrixChecksDisk).
}

func TestSandboxRetryRequiresSeparateApprovalScope(t *testing.T) {
	root := t.TempDir()
	params := map[string]any{"cmd": "git pull", "tty": false}
	normal := BuildExecApprovalKey(root, "git pull", params)
	retry := BuildSandboxRetryApprovalKey(root, "git pull", params)
	if retry.SandboxPermissions != "require_escalated" {
		t.Fatalf("retry key must require escalated permissions, got %+v", retry)
	}
	if retry.cacheKey() == normal.cacheKey() {
		t.Fatalf("retry approval key must be distinct from the sandboxed command key")
	}
	store := newApprovalStore()
	store.approveCommandForSession(normal)
	if store.isCommandApproved(retry) {
		t.Fatalf("sandboxed approval must not approve retrying without the sandbox")
	}
}

func TestSymlinkAliasesPreserveReadOnlySandboxRestrictions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test skipped on windows")
	}
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	roDir := filepath.Join(realDir, "locked")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	canonReal, err := filepath.EvalSymlinks(realDir)
	if err != nil {
		t.Fatal(err)
	}
	canonRO := filepath.Join(canonReal, "locked")
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(realDir, alias); err != nil {
		t.Fatal(err)
	}

	// A non-existent path under the aliased root resolves through the symlink.
	got := normalizeSandboxPath(filepath.Join(alias, "future", "file.txt"))
	want := filepath.Join(canonReal, "future", "file.txt")
	if got != want {
		t.Fatalf("normalizeSandboxPath(alias/future/file) = %q, want %q", got, want)
	}

	cfg := ExecSandboxConfig{
		Mode:                SandboxWorkspaceWrite,
		WorkspaceRoot:       alias,
		Workdir:             alias,
		ReadOnlySubpaths:    []string{canonRO},
		ExcludeSlashTmp:     true,
		ExcludeTmpdirEnvVar: true,
	}
	specs := workspaceWritableRootsFromConfig(cfg)
	if len(specs) == 0 {
		t.Fatalf("expected writable root specs")
	}
	if specs[0].Root != canonReal {
		t.Fatalf("expected aliased writable root resolved to %q, got %q", canonReal, specs[0].Root)
	}
	foundRO := false
	for _, ex := range specs[0].ExcludedSubpaths {
		if ex == canonRO {
			foundRO = true
		}
	}
	if !foundRO {
		t.Fatalf("read-only subpath %q missing from exclusions: %+v", canonRO, specs[0].ExcludedSubpaths)
	}
	if runtime.GOOS == "darwin" {
		args, err := BuildSeatbeltArgs(cfg, []string{"/bin/echo", "hi"})
		if err != nil {
			t.Fatalf("BuildSeatbeltArgs: %v", err)
		}
		joined := strings.Join(args, "\n")
		if !strings.Contains(joined, "="+canonRO) {
			t.Fatalf("Seatbelt policy missing resolved read-only exclusion %q:\n%s", canonRO, joined)
		}
	}
}
