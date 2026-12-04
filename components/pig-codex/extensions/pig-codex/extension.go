package pigcodex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MichaelKinsy/PiG/extensions/sdk"
)

const (
	codexVersion      = "0.1.0"
	statusPrefix      = "codex-state:"
	statusKey         = "codex"
	gitProbeTimeout   = 3 * time.Second
	gitDiffTimeout    = 5 * time.Second
	maxGitDiffBytes   = 64 * 1024
	maxAgentsFileSize = 32 * 1024
)

// CodexState is the agreed JSON snapshot published via
// ctx.SetStatus("codex", "codex-state:"+json) to the pig-codex frontend.
type CodexState struct {
	Model          string     `json:"model"`
	Effort         string     `json:"effort"`
	ApprovalPolicy string     `json:"approvalPolicy"`
	SandboxMode    string     `json:"sandboxMode"`
	PlanMode       bool       `json:"planMode"`
	Plan           []PlanStep `json:"plan"`
	Profile        string     `json:"profile"`
	Cwd            string     `json:"cwd"`
	GitBranch      string     `json:"gitBranch"`
	GitDirty       bool       `json:"gitDirty"`
	Statusline     []string   `json:"statusline"`
	Version        string     `json:"version"`
	CodexHome      string     `json:"codexHome"`
	Permissions    string     `json:"permissions"`
}

type codexRuntime struct {
	mu sync.RWMutex

	cfg       CodexConfig
	cwd       string
	planMode  bool
	plan      []PlanStep
	gitBranch string
	gitDirty  bool

	// Single-flight async git probe coordination.
	gitProbeRunning bool
	gitProbePending bool
	shutdown        bool
	probeCancel     context.CancelFunc
	probeWg         sync.WaitGroup
}

func newCodexRuntime() *codexRuntime {
	return &codexRuntime{
		cfg: DefaultConfig(),
	}
}

// Extension constructs the pig-codex PiG extension.
func Extension() *sdk.Extension {
	ext := sdk.New("pig-codex")
	rt := newCodexRuntime()

	rt.registerTools(ext)
	rt.registerLifecycle(ext)
	rt.registerCommands(ext)

	return ext
}

func (s *codexRuntime) registerLifecycle(ext *sdk.Extension) {
	ext.OnEvent(sdk.EventSessionStart, func(ctx sdk.Context, _ map[string]any) (any, error) {
		cwd := ctx.Cwd()
		home, _ := os.UserHomeDir()
		cfg := LoadConfig(cwd, home)

		// Sync with active host model if present and not explicitly overridden by env.
		if hostModel := strings.TrimSpace(ctx.Model()); hostModel != "" && os.Getenv("PIG_CODEX_MODEL") == "" {
			cfg.Model = hostModel
		}

		s.mu.Lock()
		s.cfg = cfg
		s.cwd = cwd
		s.shutdown = false
		s.mu.Unlock()

		for _, w := range cfg.Warnings {
			if ctx.HasUI() {
				ctx.Notify("pig-codex config warning: "+w, "warning")
			}
		}

		s.publishState(ctx)
		s.triggerGitProbe(ctx)
		return nil, nil
	})

	ext.OnEvent(sdk.EventBeforeAgentStart, func(ctx sdk.Context, data map[string]any) (any, error) {
		// Always use sections.Set("codex", ...) — NEVER ForceSystemPrompt!
		opts, ok := data["systemPromptOptions"].(map[string]any)
		if !ok || opts == nil {
			return nil, nil
		}
		sections, ok := opts["sections"].(*sdk.SystemPromptSections)
		if !ok || sections == nil {
			return nil, nil
		}
		sections.Set("codex", s.buildPromptSection())
		return nil, nil
	})

	ext.OnEvent(sdk.EventToolCall, func(ctx sdk.Context, data map[string]any) (any, error) {
		toolName := stringParam(data, "toolName")
		if toolName == "" {
			toolName = stringParam(data, "name")
		}
		input, _ := data["input"].(map[string]any)
		if input == nil {
			input, _ = data["args"].(map[string]any)
		}

		pol, sb, _ := s.policyAndRoot(ctx)
		verdict := EvaluateToolCall(pol, sb, toolName, input)
		if blocked, reason := enforcePolicyOnContext(ctx, toolName, verdict); blocked {
			return map[string]any{
				"block":  true,
				"reason": reason,
			}, nil
		}
		return nil, nil
	})

	ext.OnEvent(sdk.EventTurnEnd, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.syncHostModel(ctx)
		s.publishState(ctx)
		s.triggerGitProbe(ctx)
		return nil, nil
	})

	ext.OnEvent(sdk.EventAgentSettled, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.syncHostModel(ctx)
		s.publishState(ctx)
		return nil, nil
	})

	ext.OnEvent(sdk.EventSessionShutdown, func(_ sdk.Context, _ map[string]any) (any, error) {
		s.stopProbes()
		return nil, nil
	})
}

func (s *codexRuntime) registerCommands(ext *sdk.Extension) {
	ext.Command("status", "Show Codex session status (model, effort, approvals, sandbox, git, plan, tokens)", func(ctx sdk.Context, _ string) error {
		return s.cmdStatus(ctx)
	})

	ext.Command("diff", "Show git diff for the current workspace", func(ctx sdk.Context, args string) error {
		return s.cmdDiff(ctx, args)
	})

	ext.RegisterCommand("plan", sdk.CommandOptions{
		Description: "Toggle plan mode (on/off) or display current plan steps",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			return filterCompletions(prefix, []sdk.AutocompleteItem{
				{Value: "on", Description: "Enable plan mode"},
				{Value: "off", Description: "Disable plan mode"},
				{Value: "clear", Description: "Clear current plan steps"},
			}), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.cmdPlan(ctx, args)
		},
	})

	ext.RegisterCommand("approvals", sdk.CommandOptions{
		Description: "Get or set Codex approval policy (untrusted|on-failure|on-request|never)",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			return filterCompletions(prefix, []sdk.AutocompleteItem{
				{Value: string(ApprovalUntrusted), Description: "Ask before any mutating command or edit"},
				{Value: string(ApprovalOnFailure), Description: "Ask only after sandboxed failure"},
				{Value: string(ApprovalOnRequest), Description: "Allow workspace edits, prompt on dangerous commands"},
				{Value: string(ApprovalNever), Description: "Never prompt for approval"},
			}), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.cmdApprovals(ctx, args)
		},
	})

	ext.RegisterCommand("sandbox", sdk.CommandOptions{
		Description: "Get or set Codex sandbox mode (read-only|workspace-write|danger-full-access)",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			return filterCompletions(prefix, []sdk.AutocompleteItem{
				{Value: string(SandboxReadOnly), Description: "Forbid all file writes and mutating shell commands"},
				{Value: string(SandboxWorkspaceWrite), Description: "Allow writes only inside workspace root"},
				{Value: string(SandboxDangerFullAccess), Description: "Allow unrestricted filesystem and command access"},
			}), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.cmdSandbox(ctx, args)
		},
	})

	ext.Command("model", "Get or set the active Codex model", func(ctx sdk.Context, args string) error {
		return s.cmdModel(ctx, args)
	})

	ext.RegisterCommand("effort", sdk.CommandOptions{
		Description: "Get or set reasoning effort (low|medium|high)",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			return filterCompletions(prefix, []sdk.AutocompleteItem{
				{Value: string(EffortLow), Description: "Fast, minimal reasoning"},
				{Value: string(EffortMedium), Description: "Balanced reasoning (default)"},
				{Value: string(EffortHigh), Description: "Deep reasoning"},
			}), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.cmdEffort(ctx, args)
		},
	})

	ext.Command("statusline", "View or configure statusline items (e.g. /statusline model effort permissions git cwd)", func(ctx sdk.Context, args string) error {
		return s.cmdStatusline(ctx, args)
	})

	ext.Command("debug-config", "Show resolved Codex config layers, provenance, and warnings", func(ctx sdk.Context, _ string) error {
		return s.cmdDebugConfig(ctx)
	})

	ext.Command("help", "Show pig-codex command reference", func(ctx sdk.Context, _ string) error {
		return s.cmdHelp(ctx)
	})
}

// ── State & Protocol Helpers ─────────────────────────────────────────────────

func (s *codexRuntime) snapshotState() CodexState {
	s.mu.RLock()
	defer s.mu.RUnlock()

	plan := make([]PlanStep, len(s.plan))
	copy(plan, s.plan)
	statusline := slices.Clone(s.cfg.Statusline)
	if len(statusline) == 0 {
		statusline = DefaultStatusline()
	}

	return CodexState{
		Model:          s.cfg.Model,
		Effort:         string(s.cfg.Effort),
		ApprovalPolicy: string(s.cfg.ApprovalPolicy),
		SandboxMode:    string(s.cfg.SandboxMode),
		PlanMode:       s.planMode,
		Plan:           plan,
		Profile:        s.cfg.Profile,
		Cwd:            s.cwd,
		GitBranch:      s.gitBranch,
		GitDirty:       s.gitDirty,
		Statusline:     statusline,
		Version:        codexVersion,
		CodexHome:      s.cfg.CodexHome,
		Permissions:    PermissionsLabel(s.cfg.ApprovalPolicy, s.cfg.SandboxMode),
	}
}

func (s *codexRuntime) publishState(ctx sdk.Context) {
	if os.Getenv("PIG_CODEX_STOCK_TUI") == "1" {
		return
	}
	if ctx.Mode() != "tui" {
		return
	}
	raw, err := json.Marshal(s.snapshotState())
	if err != nil {
		return
	}
	ctx.SetStatus(statusKey, statusPrefix+string(raw))
}

func (s *codexRuntime) syncHostModel(ctx sdk.Context) {
	hostModel := strings.TrimSpace(ctx.Model())
	if hostModel == "" {
		return
	}
	s.mu.Lock()
	if s.cfg.Model == "" || s.cfg.Model != hostModel {
		s.cfg.Model = hostModel
	}
	s.mu.Unlock()
}

func (s *codexRuntime) policyAndRoot(ctx sdk.Context) (ApprovalPolicy, SandboxMode, string) {
	s.mu.RLock()
	pol := s.cfg.ApprovalPolicy
	sb := s.cfg.SandboxMode
	root := s.cwd
	s.mu.RUnlock()

	if root == "" {
		root = ctx.Cwd()
	}
	if root == "" {
		root, _ = os.Getwd()
	}
	return pol, sb, root
}

func (s *codexRuntime) setPlan(steps []PlanStep) {
	s.mu.Lock()
	s.plan = slices.Clone(steps)
	s.mu.Unlock()
}

func (s *codexRuntime) persistPigConfig() error {
	s.mu.RLock()
	path := s.cfg.PigConfigPath
	codexHome := s.cfg.CodexHome
	pf := PigConfigFile{
		Model:          s.cfg.Model,
		Effort:         s.cfg.Effort,
		ApprovalPolicy: s.cfg.ApprovalPolicy,
		SandboxMode:    s.cfg.SandboxMode,
		Profile:        s.cfg.Profile,
		Statusline:     slices.Clone(s.cfg.Statusline),
	}
	s.mu.RUnlock()
	if path == "" {
		return nil
	}
	return SavePigConfig(path, codexHome, pf)
}

func (s *codexRuntime) buildPromptSection() string {
	st := s.snapshotState()
	s.mu.RLock()
	agentsFiles := slices.Clone(s.cfg.AgentsFiles)
	s.mu.RUnlock()

	var b strings.Builder
	fmt.Fprintf(&b, "Codex runtime mode: sandbox=%s, approval_policy=%s, effort=%s", st.SandboxMode, st.ApprovalPolicy, st.Effort)
	if st.PlanMode {
		b.WriteString(", plan_mode=ON (outline and update the plan via update_plan before making edits)")
	}
	b.WriteString(".\n")
	b.WriteString("Available Codex tools: shell_command, apply_patch (V4A *** Begin Patch ... *** End Patch), update_plan, view_image, request_user_input.\n")

	if len(st.Plan) > 0 {
		b.WriteString("Current plan:\n")
		for _, step := range st.Plan {
			fmt.Fprintf(&b, "- [%s] %s\n", step.Status, step.Step)
		}
	}

	for _, f := range agentsFiles {
		data, err := os.ReadFile(f)
		if err != nil || len(data) == 0 {
			continue
		}
		if len(data) > maxAgentsFileSize {
			data = data[:maxAgentsFileSize]
		}
		fmt.Fprintf(&b, "\n--- Instructions from %s ---\n%s\n", f, strings.TrimSpace(string(data)))
	}

	return strings.TrimSpace(b.String())
}

// ── Async Single-Flight Git Probe ────────────────────────────────────────────

func (s *codexRuntime) triggerGitProbe(ctx sdk.Context) {
	s.mu.Lock()
	if s.shutdown {
		s.mu.Unlock()
		return
	}
	if s.gitProbeRunning {
		s.gitProbePending = true
		s.mu.Unlock()
		return
	}
	s.gitProbeRunning = true
	cwd := s.cwd
	probeCtx, cancel := context.WithCancel(context.Background())
	s.probeCancel = cancel
	s.probeWg.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.probeWg.Done()
		for {
			branch, dirty := probeGitStatus(probeCtx, cwd)

			s.mu.Lock()
			changed := s.gitBranch != branch || s.gitDirty != dirty
			s.gitBranch = branch
			s.gitDirty = dirty
			again := s.gitProbePending && !s.shutdown
			s.gitProbePending = false
			if !again {
				s.gitProbeRunning = false
				s.probeCancel = nil
			}
			cwd = s.cwd
			s.mu.Unlock()

			if changed && probeCtx.Err() == nil {
				s.publishState(ctx)
			}
			if !again || probeCtx.Err() != nil {
				return
			}
		}
	}()
}

func (s *codexRuntime) stopProbes() {
	s.mu.Lock()
	s.shutdown = true
	cancel := s.probeCancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.probeWg.Wait()
}

// probeGitStatus queries git branch and dirty state using --no-optional-locks
// and a bounded context timeout so it never holds .git/index.lock or hangs.
func probeGitStatus(parent context.Context, cwd string) (branch string, dirty bool) {
	if cwd == "" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(parent, gitProbeTimeout)
	defer cancel()

	brCmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "rev-parse", "--abbrev-ref", "HEAD")
	brCmd.Dir = cwd
	brOut, err := brCmd.Output()
	if err != nil {
		return "", false
	}
	branch = strings.TrimSpace(string(brOut))

	stCmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "status", "--porcelain")
	stCmd.Dir = cwd
	stOut, err := stCmd.Output()
	if err != nil {
		return branch, false
	}
	dirty = len(bytes.TrimSpace(stOut)) > 0
	return branch, dirty
}

// ── Slash Command Implementations ────────────────────────────────────────────

func (s *codexRuntime) cmdStatus(ctx sdk.Context) error {
	st := s.snapshotState()
	var b strings.Builder
	b.WriteString("Codex Status\n")
	fmt.Fprintf(&b, "  Model:       %s\n", st.Model)
	fmt.Fprintf(&b, "  Effort:      %s\n", st.Effort)
	fmt.Fprintf(&b, "  Approvals:   %s\n", st.ApprovalPolicy)
	fmt.Fprintf(&b, "  Sandbox:     %s\n", st.SandboxMode)
	fmt.Fprintf(&b, "  Permissions: %s\n", st.Permissions)
	if st.Profile != "" {
		fmt.Fprintf(&b, "  Profile:     %s\n", st.Profile)
	}
	if st.GitBranch != "" {
		dirtyMark := ""
		if st.GitDirty {
			dirtyMark = " (dirty)"
		}
		fmt.Fprintf(&b, "  Git:         %s%s\n", st.GitBranch, dirtyMark)
	}
	fmt.Fprintf(&b, "  Plan mode:   %v\n", st.PlanMode)
	if len(st.Plan) > 0 {
		done := 0
		for _, step := range st.Plan {
			if step.Status == "completed" {
				done++
			}
		}
		fmt.Fprintf(&b, "  Plan:        %d/%d completed\n", done, len(st.Plan))
	}
	if usage, err := ctx.GetContextUsage(); err == nil && usage != nil && usage.Tokens != nil {
		if usage.Percent != nil {
			fmt.Fprintf(&b, "  Tokens:      %d (%.1f%%)\n", *usage.Tokens, *usage.Percent)
		} else {
			fmt.Fprintf(&b, "  Tokens:      %d\n", *usage.Tokens)
		}
	}
	return sendCommandOutput(ctx, strings.TrimRight(b.String(), "\n"))
}

func (s *codexRuntime) cmdDiff(ctx sdk.Context, args string) error {
	_, _, cwd := s.policyAndRoot(ctx)
	runCtx, cancel := context.WithTimeout(context.Background(), gitDiffTimeout)
	defer cancel()

	// Check if cwd is inside a git repository first.
	checkCmd := exec.CommandContext(runCtx, "git", "--no-optional-locks", "rev-parse", "--is-inside-work-tree")
	checkCmd.Dir = cwd
	if out, err := checkCmd.Output(); err != nil || strings.TrimSpace(string(out)) != "true" {
		return sendCommandOutput(ctx, "Not a git repository.")
	}

	gitArgs := []string{"--no-optional-locks", "diff"}
	if extra := strings.Fields(args); len(extra) > 0 {
		gitArgs = append(gitArgs, extra...)
	}
	diffCmd := exec.CommandContext(runCtx, "git", gitArgs...)
	diffCmd.Dir = cwd
	buf := &cappedBuffer{limit: maxGitDiffBytes}
	diffCmd.Stdout = buf
	diffCmd.Stderr = buf
	_ = diffCmd.Run()

	text := strings.TrimSpace(buf.buf.String())
	if text == "" {
		return sendCommandOutput(ctx, "No unstaged changes.")
	}
	if buf.truncated {
		text += "\n[diff truncated at 64 KiB]"
	}
	return sendCommandOutput(ctx, text)
}

func (s *codexRuntime) cmdPlan(ctx sdk.Context, args string) error {
	arg := strings.ToLower(strings.TrimSpace(args))
	switch arg {
	case "on":
		s.mu.Lock()
		s.planMode = true
		s.mu.Unlock()
		s.publishState(ctx)
		return sendCommandOutput(ctx, "Plan mode enabled.")
	case "off":
		s.mu.Lock()
		s.planMode = false
		s.mu.Unlock()
		s.publishState(ctx)
		return sendCommandOutput(ctx, "Plan mode disabled.")
	case "clear":
		s.mu.Lock()
		s.plan = nil
		s.mu.Unlock()
		s.publishState(ctx)
		return sendCommandOutput(ctx, "Plan cleared.")
	case "":
		st := s.snapshotState()
		var b strings.Builder
		fmt.Fprintf(&b, "Plan mode: %v", st.PlanMode)
		if len(st.Plan) == 0 {
			b.WriteString("\nNo active plan steps.")
		} else {
			for _, step := range st.Plan {
				fmt.Fprintf(&b, "\n- [%s] %s", step.Status, step.Step)
			}
		}
		return sendCommandOutput(ctx, b.String())
	default:
		return sendCommandOutput(ctx, "Usage: /plan [on|off|clear]")
	}
}

func (s *codexRuntime) cmdApprovals(ctx sdk.Context, args string) error {
	arg := strings.TrimSpace(args)
	if arg == "" {
		st := s.snapshotState()
		return sendCommandOutput(ctx, fmt.Sprintf("Current approval policy: %s (valid: untrusted, on-failure, on-request, never)", st.ApprovalPolicy))
	}
	pol, ok := ParseApprovalPolicy(arg)
	if !ok {
		return sendCommandOutput(ctx, fmt.Sprintf("Invalid approval policy %q. Valid values: untrusted, on-failure, on-request, never", arg))
	}
	s.mu.Lock()
	s.cfg.ApprovalPolicy = pol
	s.mu.Unlock()
	_ = s.persistPigConfig()
	s.publishState(ctx)
	return sendCommandOutput(ctx, fmt.Sprintf("Approval policy set to %s.", pol))
}

func (s *codexRuntime) cmdSandbox(ctx sdk.Context, args string) error {
	arg := strings.TrimSpace(args)
	if arg == "" {
		st := s.snapshotState()
		return sendCommandOutput(ctx, fmt.Sprintf("Current sandbox mode: %s (valid: read-only, workspace-write, danger-full-access)", st.SandboxMode))
	}
	sb, ok := ParseSandboxMode(arg)
	if !ok {
		return sendCommandOutput(ctx, fmt.Sprintf("Invalid sandbox mode %q. Valid values: read-only, workspace-write, danger-full-access", arg))
	}
	s.mu.Lock()
	s.cfg.SandboxMode = sb
	s.mu.Unlock()
	_ = s.persistPigConfig()
	s.publishState(ctx)
	return sendCommandOutput(ctx, fmt.Sprintf("Sandbox mode set to %s.", sb))
}

func (s *codexRuntime) cmdModel(ctx sdk.Context, args string) error {
	arg := strings.TrimSpace(args)
	if arg == "" {
		st := s.snapshotState()
		return sendCommandOutput(ctx, fmt.Sprintf("Current model: %s", st.Model))
	}
	s.mu.Lock()
	s.cfg.Model = arg
	s.mu.Unlock()
	_, _ = ctx.SetModelNamed(arg)
	_ = s.persistPigConfig()
	s.publishState(ctx)
	return sendCommandOutput(ctx, fmt.Sprintf("Model set to %s.", arg))
}

func (s *codexRuntime) cmdEffort(ctx sdk.Context, args string) error {
	arg := strings.TrimSpace(args)
	if arg == "" {
		st := s.snapshotState()
		return sendCommandOutput(ctx, fmt.Sprintf("Current reasoning effort: %s (valid: low, medium, high)", st.Effort))
	}
	eff, ok := ParseReasoningEffort(arg)
	if !ok {
		return sendCommandOutput(ctx, fmt.Sprintf("Invalid reasoning effort %q. Valid values: low, medium, high", arg))
	}
	s.mu.Lock()
	s.cfg.Effort = eff
	s.mu.Unlock()
	ctx.SetThinkingLevel(string(eff))
	_ = s.persistPigConfig()
	s.publishState(ctx)
	return sendCommandOutput(ctx, fmt.Sprintf("Reasoning effort set to %s.", eff))
}

func (s *codexRuntime) cmdStatusline(ctx sdk.Context, args string) error {
	fields := strings.Fields(strings.ReplaceAll(args, ",", " "))
	if len(fields) == 0 {
		st := s.snapshotState()
		return sendCommandOutput(ctx, "Current statusline items: "+strings.Join(st.Statusline, ", "))
	}
	if len(fields) == 1 && strings.EqualFold(fields[0], "reset") {
		fields = DefaultStatusline()
	}
	s.mu.Lock()
	s.cfg.Statusline = fields
	s.mu.Unlock()
	_ = s.persistPigConfig()
	s.publishState(ctx)
	return sendCommandOutput(ctx, "Statusline updated: "+strings.Join(fields, ", "))
}

func (s *codexRuntime) cmdDebugConfig(ctx sdk.Context) error {
	s.mu.RLock()
	cfg := s.cfg
	s.mu.RUnlock()

	var b strings.Builder
	b.WriteString("Codex Resolved Config\n")
	fmt.Fprintf(&b, "  CodexHome (read-only): %s\n", cfg.CodexHome)
	fmt.Fprintf(&b, "  PigConfig (writable):  %s\n", cfg.PigConfigPath)
	fmt.Fprintf(&b, "  Model: %s | Effort: %s | Approvals: %s | Sandbox: %s\n",
		cfg.Model, cfg.Effort, cfg.ApprovalPolicy, cfg.SandboxMode)
	b.WriteString("Layers:\n")
	for _, l := range cfg.Layers {
		status := "missing"
		if l.Exists {
			status = "loaded"
		}
		ro := "rw"
		if l.ReadOnly {
			ro = "ro"
		}
		fmt.Fprintf(&b, "  - %s (%s, %s): %s\n", l.Name, status, ro, l.Path)
		if l.Warning != "" {
			fmt.Fprintf(&b, "      warning: %s\n", l.Warning)
		}
	}
	if len(cfg.AgentsFiles) > 0 {
		b.WriteString("AGENTS.md files:\n")
		for _, f := range cfg.AgentsFiles {
			fmt.Fprintf(&b, "  - %s\n", f)
		}
	}
	if len(cfg.Warnings) > 0 {
		b.WriteString("Warnings:\n")
		for _, w := range cfg.Warnings {
			fmt.Fprintf(&b, "  - %s\n", w)
		}
	}
	return sendCommandOutput(ctx, strings.TrimRight(b.String(), "\n"))
}

func (s *codexRuntime) cmdHelp(ctx sdk.Context) error {
	help := strings.Join([]string{
		"pig-codex Slash Commands:",
		"  /status                    Show model, effort, approvals, sandbox, git, plan, and token usage",
		"  /diff [git-diff-args]      Show bounded git diff for the workspace",
		"  /plan [on|off|clear]       Toggle plan mode or show current plan steps",
		"  /approvals <policy>        Set approval policy (untrusted|on-failure|on-request|never)",
		"  /sandbox <mode>            Set sandbox mode (read-only|workspace-write|danger-full-access)",
		"  /model <name>              Get or set active model",
		"  /effort <level>            Get or set reasoning effort (low|medium|high)",
		"  /statusline [items|reset]  Configure statusline items",
		"  /debug-config              Show resolved config layers and provenance",
		"  /help                      Show this command reference",
	}, "\n")
	return sendCommandOutput(ctx, help)
}

func sendCommandOutput(ctx sdk.Context, text string) error {
	if ctx.HasUI() {
		ctx.Notify(text, "info")
	}
	_ = ctx.SendMessage("codex-info", text, true, sdk.SendMessageOptions{TriggerTurn: sdk.Bool(false)})
	return nil
}

func filterCompletions(prefix string, items []sdk.AutocompleteItem) []sdk.AutocompleteItem {
	p := strings.ToLower(strings.TrimSpace(prefix))
	if p == "" {
		return items
	}
	var out []sdk.AutocompleteItem
	for _, it := range items {
		if strings.HasPrefix(strings.ToLower(it.Value), p) {
			out = append(out, it)
		}
	}
	return out
}
