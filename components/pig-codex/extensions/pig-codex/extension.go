package pigcodex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MichaelKinsy/PiG/extensions/sdk"
)

const (
	codexVersion    = "0.1.0"
	statusPrefix    = "codex-state:"
	statusKey       = "codex"
	gitProbeTimeout = 3 * time.Second
	gitDiffTimeout  = 5 * time.Second
	maxGitDiffBytes = 64 * 1024
)

const initAgentsPrompt = `Generate a file named AGENTS.md that serves as a contributor guide for this repository.
Before writing, check whether AGENTS.md already exists in the current working directory. If it does, do not overwrite or modify it.
Your goal is to produce a clear, concise, and well-structured document with descriptive headings and actionable explanations for each section.
Follow the outline below, but adapt as needed — add sections if relevant, and omit those that do not apply to this project.

Document Requirements

- Title the document "Repository Guidelines".
- Use Markdown headings (#, ##, etc.) for structure.
- Keep the document concise. 200-400 words is optimal.
- Keep explanations short, direct, and specific to this repository.
- Provide examples where helpful (commands, directory paths, naming patterns).
- Maintain a professional, instructional tone.

Recommended Sections

Project Structure & Module Organization

- Outline the project structure, including where the source code, tests, and assets are located.

Build, Test, and Development Commands

- List key commands for building, testing, and running locally (e.g., npm test, make build).
- Briefly explain what each command does.

Coding Style & Naming Conventions

- Specify indentation rules, language-specific style preferences, and naming patterns.
- Include any formatting or linting tools used.

Testing Guidelines

- Identify testing frameworks and coverage requirements.
- State test naming conventions and how to run tests.

Commit & Pull Request Guidelines

- Summarize commit message conventions found in the project's Git history.
- Outline pull request requirements (descriptions, linked issues, screenshots, etc.).

(Optional) Add other sections if relevant, such as Security & Configuration Tips, Architecture Overview, or Agent-Specific Instructions.`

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
	Warnings       []string   `json:"warnings,omitempty"`
}

type codexRuntime struct {
	mu sync.RWMutex

	cfg        CodexConfig
	cwd        string
	planMode   bool
	plan       []PlanStep
	gitBranch  string
	gitDirty   bool
	agentsText string
	agentsWarn []string
	execMgr    *execManager

	// Single-flight async git probe coordination.
	gitProbeRunning bool
	gitProbePending bool
	shutdown        bool
	probeCancel     context.CancelFunc
	probeWg         sync.WaitGroup
}

func newCodexRuntime() *codexRuntime {
	return &codexRuntime{
		cfg:     DefaultConfig(),
		execMgr: newExecManager(),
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

		agentsText, agentsWarn := LoadAgentsInstructions(cfg.AgentsFiles, cfg.ProjectDocMaxBytes)

		s.mu.Lock()
		s.cfg = cfg
		s.cwd = cwd
		s.agentsText = agentsText
		s.agentsWarn = agentsWarn
		s.shutdown = false
		s.mu.Unlock()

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
		if blocked, reason := enforcePolicyOnContext(ctx, toolName, verdict, summarizeToolCallDetail(toolName, input)); blocked {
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
		s.execMgr.stopAll()
		return nil, nil
	})
}

func (s *codexRuntime) registerCommands(ext *sdk.Extension) {
	ext.Command("init", "Generate an AGENTS.md contributor guide for this repository", func(ctx sdk.Context, _ string) error {
		return s.cmdInit(ctx)
	})

	ext.RegisterCommand("permissions", sdk.CommandOptions{
		Description: "Choose a permission preset (read-only | auto | full-access)",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			return filterCompletions(prefix, []sdk.AutocompleteItem{
				{Value: "read-only", Description: "Read Only (on-request + read-only)"},
				{Value: "auto", Description: "Auto (Default) (on-request + workspace-write)"},
				{Value: "full-access", Description: "Full Access (never + danger-full-access)"},
			}), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.cmdPermissions(ctx, args)
		},
	})

	ext.RegisterCommand("review", sdk.CommandOptions{
		Description: "Review code changes (base branch, uncommitted, commit, or custom instructions)",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			return filterCompletions(prefix, []sdk.AutocompleteItem{
				{Value: "uncommitted", Description: "Review staged, unstaged, and untracked changes"},
				{Value: "base", Description: "Review against a base branch"},
				{Value: "commit", Description: "Review a specific commit"},
			}), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.cmdReview(ctx, args)
		},
	})

	ext.Command("status", "Show PiG-Codex session status (overview, configuration, session)", func(ctx sdk.Context, _ string) error {
		return s.cmdStatus(ctx)
	})

	ext.Command("diff", "Show git diff and untracked files for the current workspace", func(ctx sdk.Context, args string) error {
		return s.cmdDiff(ctx, args)
	})

	ext.Command("ps", "List running exec_command background sessions", func(ctx sdk.Context, _ string) error {
		return s.cmdPS(ctx)
	})

	ext.Command("stop", "Terminate a running exec_command session (/stop <id|all>)", func(ctx sdk.Context, args string) error {
		return s.cmdStop(ctx, args)
	})

	ext.Command("mcp", "List configured MCP servers from config.toml", func(ctx sdk.Context, _ string) error {
		return s.cmdMCP(ctx)
	})

	ext.Command("skills", "List discovered skills", func(ctx sdk.Context, _ string) error {
		return s.cmdSkills(ctx)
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
		Description: "Get or set PiG-Codex approval policy (untrusted|on-failure|on-request|never)",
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
		Description: "Get or set PiG-Codex sandbox mode (read-only|workspace-write|danger-full-access)",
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

	ext.RegisterCommand("effort", sdk.CommandOptions{
		Description: "Get or set reasoning effort (none|minimal|low|medium|high|xhigh|max)",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			return filterCompletions(prefix, []sdk.AutocompleteItem{
				{Value: string(EffortNone), Description: "Disable reasoning"},
				{Value: string(EffortMinimal), Description: "Minimal reasoning"},
				{Value: string(EffortLow), Description: "Fast, light reasoning"},
				{Value: string(EffortMedium), Description: "Balanced reasoning (default)"},
				{Value: string(EffortHigh), Description: "Deep reasoning"},
				{Value: string(EffortXHigh), Description: "Extra-high reasoning"},
				{Value: string(EffortMax), Description: "Maximum reasoning"},
			}), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.cmdEffort(ctx, args)
		},
	})

	ext.Command("statusline", "View or configure statusline items (e.g. /statusline model-with-reasoning current-dir git-branch)", func(ctx sdk.Context, args string) error {
		return s.cmdStatusline(ctx, args)
	})

	ext.Command("debug-config", "Show resolved PiG-Codex config layers, provenance, and warnings", func(ctx sdk.Context, _ string) error {
		return s.cmdDebugConfig(ctx)
	})

	ext.Command("help", "Show PiG-Codex command reference", func(ctx sdk.Context, _ string) error {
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

	warnings := make([]string, 0, len(s.cfg.Warnings)+len(s.agentsWarn))
	warnings = append(warnings, s.cfg.Warnings...)
	warnings = append(warnings, s.agentsWarn...)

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
		Warnings:       warnings,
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
	agentsText := s.agentsText
	agentsFiles := slices.Clone(s.cfg.AgentsFiles)
	maxBytes := s.cfg.ProjectDocMaxBytes
	instructions := strings.TrimSpace(s.cfg.Instructions)
	s.mu.RUnlock()

	var b strings.Builder
	fmt.Fprintf(&b, "PiG-Codex runtime mode: sandbox=%s, approval_policy=%s, effort=%s", st.SandboxMode, st.ApprovalPolicy, st.Effort)
	if st.PlanMode {
		b.WriteString(", plan_mode=ON (outline and update the plan via update_plan before making edits)")
	}
	b.WriteString(".\n")
	b.WriteString("Available PiG-Codex tools: exec_command, write_stdin, shell_command, apply_patch (V4A *** Begin Patch ... *** End Patch), update_plan, view_image, request_user_input.\n")

	if instructions != "" {
		fmt.Fprintf(&b, "\n%s\n", instructions)
	}

	if len(st.Plan) > 0 {
		b.WriteString("Current plan:\n")
		for _, step := range st.Plan {
			fmt.Fprintf(&b, "- [%s] %s\n", step.Status, step.Step)
		}
	}

	if agentsText == "" && len(agentsFiles) > 0 {
		agentsText, _ = LoadAgentsInstructions(agentsFiles, maxBytes)
	}
	if agentsText != "" {
		b.WriteByte('\n')
		b.WriteString(agentsText)
		b.WriteByte('\n')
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

func (s *codexRuntime) cmdInit(ctx sdk.Context) error {
	if err := ctx.SendUserMessage(initAgentsPrompt, ""); err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Unable to submit /init prompt: %v", err))
	}
	return nil
}

func (s *codexRuntime) cmdPermissions(ctx sdk.Context, args string) error {
	arg := strings.ToLower(strings.TrimSpace(args))

	const (
		presetReadOnly   = "Read Only — on-request + read-only"
		presetAuto       = "Auto (Default) — on-request + workspace-write"
		presetFullAccess = "Full Access — never + danger-full-access"
	)

	applyPreset := func(pol ApprovalPolicy, sb SandboxMode, label string) error {
		s.mu.Lock()
		s.cfg.ApprovalPolicy = pol
		s.cfg.SandboxMode = sb
		s.mu.Unlock()
		_ = s.persistPigConfig()
		s.publishState(ctx)
		return sendCommandOutput(ctx, fmt.Sprintf("Permissions set to %s (approval_policy=%s, sandbox_mode=%s).", label, pol, sb))
	}

	if arg == "" {
		if !ctx.HasUI() {
			st := s.snapshotState()
			return sendCommandOutput(ctx, fmt.Sprintf("Current permissions: %s (approval_policy=%s, sandbox_mode=%s). Usage: /permissions [read-only|auto|full-access]", st.Permissions, st.ApprovalPolicy, st.SandboxMode))
		}
		choice, ok, err := ctx.Select("Select permissions preset", []string{
			presetReadOnly,
			presetAuto,
			presetFullAccess,
		})
		if err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Failed to open permissions picker: %v", err))
		}
		if !ok {
			return nil
		}
		switch fmt.Sprint(choice) {
		case presetReadOnly:
			return applyPreset(ApprovalOnRequest, SandboxReadOnly, "Read Only")
		case presetAuto:
			return applyPreset(ApprovalOnRequest, SandboxWorkspaceWrite, "Auto (Default)")
		case presetFullAccess:
			return applyPreset(ApprovalNever, SandboxDangerFullAccess, "Full Access")
		default:
			return sendCommandOutput(ctx, fmt.Sprintf("Unknown permissions preset %q.", fmt.Sprint(choice)))
		}
	}

	switch arg {
	case "read-only", "readonly", "ro":
		return applyPreset(ApprovalOnRequest, SandboxReadOnly, "Read Only")
	case "auto", "default", "workspace-write":
		return applyPreset(ApprovalOnRequest, SandboxWorkspaceWrite, "Auto (Default)")
	case "full-access", "full", "danger-full-access":
		return applyPreset(ApprovalNever, SandboxDangerFullAccess, "Full Access")
	default:
		return sendCommandOutput(ctx, fmt.Sprintf("Invalid permissions preset %q. Valid values: read-only, auto, full-access", arg))
	}
}

func (s *codexRuntime) cmdReview(ctx sdk.Context, args string) error {
	trimmed := strings.TrimSpace(args)
	_, _, cwd := s.policyAndRoot(ctx)

	const (
		uncommittedPrompt = "Review the current code changes (staged, unstaged, and untracked files) and provide prioritized findings."
		presetBaseBranch  = "Review against a base branch"
		presetUncommitted = "Review uncommitted changes"
		presetCommit      = "Review a commit"
		presetCustom      = "Custom review instructions"
	)

	submit := func(prompt string) error {
		if err := ctx.SendUserMessage(prompt, ""); err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Unable to submit /review prompt: %v", err))
		}
		return nil
	}

	baseBranchPrompt := func(branch string) string {
		branch = strings.TrimSpace(branch)
		if branch == "" {
			branch = "main"
		}
		runCtx, cancel := context.WithTimeout(context.Background(), gitProbeTimeout)
		defer cancel()
		mbCmd := exec.CommandContext(runCtx, "git", "--no-optional-locks", "merge-base", "HEAD", branch)
		mbCmd.Dir = cwd
		if out, err := mbCmd.Output(); err == nil {
			if sha := strings.TrimSpace(string(out)); sha != "" {
				return fmt.Sprintf("Review the code changes against the base branch '%s'. The merge base commit for this comparison is %s. Run `git diff %s` to inspect the changes relative to %s. Provide prioritized, actionable findings.", branch, sha, sha, branch)
			}
		}
		return fmt.Sprintf("Review the code changes against the base branch '%s'. Start by finding the merge diff between the current branch and %s, then run `git diff` against that SHA to see what changes we would merge into the %s branch. Provide prioritized, actionable findings.", branch, branch, branch)
	}

	commitPrompt := func(sha string) string {
		sha = strings.TrimSpace(sha)
		return fmt.Sprintf("Review the code changes introduced by commit %s. Provide prioritized, actionable findings.", sha)
	}

	if trimmed != "" {
		fields := strings.Fields(trimmed)
		switch strings.ToLower(fields[0]) {
		case "uncommitted":
			return submit(uncommittedPrompt)
		case "base":
			if len(fields) >= 2 {
				return submit(baseBranchPrompt(fields[1]))
			}
			if ctx.HasUI() {
				val, ok, err := ctx.Input("Base branch to review against", "main")
				if err != nil || !ok {
					return nil
				}
				return submit(baseBranchPrompt(fmt.Sprint(val)))
			}
			return submit(baseBranchPrompt("main"))
		case "commit":
			if len(fields) >= 2 {
				return submit(commitPrompt(fields[1]))
			}
			if ctx.HasUI() {
				val, ok, err := ctx.Input("Commit SHA or ref to review", "HEAD")
				if err != nil || !ok {
					return nil
				}
				return submit(commitPrompt(fmt.Sprint(val)))
			}
			return submit(commitPrompt("HEAD"))
		default:
			return submit(trimmed)
		}
	}

	if !ctx.HasUI() {
		return sendCommandOutput(ctx, "Usage: /review [uncommitted | base <branch> | commit <sha> | <custom instructions>]")
	}

	choice, ok, err := ctx.Select("Select a review preset", []string{
		presetBaseBranch,
		presetUncommitted,
		presetCommit,
		presetCustom,
	})
	if err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Failed to open review picker: %v", err))
	}
	if !ok {
		return nil
	}

	switch fmt.Sprint(choice) {
	case presetBaseBranch:
		val, ok, err := ctx.Input("Base branch to review against", "main")
		if err != nil || !ok {
			return nil
		}
		return submit(baseBranchPrompt(fmt.Sprint(val)))
	case presetUncommitted:
		return submit(uncommittedPrompt)
	case presetCommit:
		val, ok, err := ctx.Input("Commit SHA or ref to review", "HEAD")
		if err != nil || !ok {
			return nil
		}
		sha := strings.TrimSpace(fmt.Sprint(val))
		if sha == "" {
			sha = "HEAD"
		}
		return submit(commitPrompt(sha))
	case presetCustom:
		val, ok, err := ctx.Input("Custom review instructions", "Focus on security and edge cases...")
		if err != nil || !ok {
			return nil
		}
		custom := strings.TrimSpace(fmt.Sprint(val))
		if custom == "" {
			return nil
		}
		return submit(custom)
	default:
		return nil
	}
}

func (s *codexRuntime) cmdPS(ctx sdk.Context) error {
	sessions := s.execMgr.list()
	if len(sessions) == 0 {
		return sendCommandOutput(ctx, "No running exec_command sessions.")
	}
	var b strings.Builder
	b.WriteString("Running exec_command sessions:\n")
	for _, info := range sessions {
		state := "running"
		if !info.Running {
			state = fmt.Sprintf("exited(%d)", info.ExitCode)
		}
		elapsed := time.Since(info.StartedAt).Truncate(time.Second)
		fmt.Fprintf(&b, "  #%d  [%s, %s]  %s\n", info.ID, state, elapsed, info.Command)
	}
	return sendCommandOutput(ctx, strings.TrimRight(b.String(), "\n"))
}

func (s *codexRuntime) cmdStop(ctx sdk.Context, args string) error {
	arg := strings.TrimSpace(args)
	if arg == "" || strings.EqualFold(arg, "all") {
		count := s.execMgr.stopAll()
		if count == 0 {
			return sendCommandOutput(ctx, "No running exec_command sessions to stop.")
		}
		return sendCommandOutput(ctx, fmt.Sprintf("Stopped %d exec_command session(s).", count))
	}
	id, err := strconv.Atoi(arg)
	if err != nil || id <= 0 {
		return sendCommandOutput(ctx, fmt.Sprintf("Invalid session ID %q. Usage: /stop <id|all>", arg))
	}
	if !s.execMgr.stop(id) {
		return sendCommandOutput(ctx, fmt.Sprintf("No active exec_command session with ID %d.", id))
	}
	return sendCommandOutput(ctx, fmt.Sprintf("Stopped exec_command session #%d.", id))
}

func (s *codexRuntime) cmdMCP(ctx sdk.Context) error {
	s.mu.RLock()
	servers := make(map[string]MCPServerConfig, len(s.cfg.MCPServers))
	for k, v := range s.cfg.MCPServers {
		servers[k] = v
	}
	s.mu.RUnlock()

	if len(servers) == 0 {
		return sendCommandOutput(ctx, "No MCP servers configured in config.toml.")
	}
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)

	var b strings.Builder
	b.WriteString("Configured MCP Servers:\n")
	for _, name := range names {
		srv := servers[name]
		status := "enabled"
		if srv.Enabled != nil && !*srv.Enabled {
			status = "disabled"
		}
		transport := "stdio"
		target := strings.TrimSpace(srv.Command + " " + strings.Join(srv.Args, " "))
		if srv.URL != "" {
			transport = "http"
			target = srv.URL
		}
		if target == "" {
			target = "(unconfigured)"
		}
		fmt.Fprintf(&b, "  - %s [%s, %s]: %s\n", name, transport, status, target)
	}
	return sendCommandOutput(ctx, strings.TrimRight(b.String(), "\n"))
}

func (s *codexRuntime) cmdSkills(ctx sdk.Context) error {
	var lines []string
	seen := map[string]bool{}

	if cmds, err := ctx.GetCommands(); err == nil {
		for _, cmd := range cmds {
			if cmd.Source != "skill" {
				continue
			}
			if seen[cmd.Name] {
				continue
			}
			seen[cmd.Name] = true
			if cmd.Description != "" {
				lines = append(lines, fmt.Sprintf("  - %s: %s", cmd.Name, cmd.Description))
			} else {
				lines = append(lines, fmt.Sprintf("  - %s", cmd.Name))
			}
		}
	}

	// Also scan standard skill directories ($CODEX_HOME/skills and <cwd>/.codex/skills).
	s.mu.RLock()
	codexHome := s.cfg.CodexHome
	cwd := s.cwd
	s.mu.RUnlock()
	for _, dir := range []string{
		filepath.Join(codexHome, "skills"),
		filepath.Join(cwd, ".codex", "skills"),
	} {
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") || seen[name] {
				continue
			}
			if e.IsDir() {
				if _, err := os.Stat(filepath.Join(dir, name, "SKILL.md")); err == nil {
					seen[name] = true
					lines = append(lines, fmt.Sprintf("  - %s (%s)", name, filepath.Join(dir, name)))
				}
			}
		}
	}

	if len(lines) == 0 {
		return sendCommandOutput(ctx, "No skills discovered.")
	}
	sort.Strings(lines)
	return sendCommandOutput(ctx, "Discovered Skills:\n"+strings.Join(lines, "\n"))
}

func (s *codexRuntime) cmdStatus(ctx sdk.Context) error {
	st := s.snapshotState()
	var b strings.Builder
	b.WriteString("PiG-Codex Status\n\n")

	b.WriteString("Overview\n")
	fmt.Fprintf(&b, "  Version:     PiG-Codex v%s\n", st.Version)
	fmt.Fprintf(&b, "  Directory:   %s\n", st.Cwd)
	if st.GitBranch != "" {
		dirtyMark := ""
		if st.GitDirty {
			dirtyMark = " (dirty)"
		}
		fmt.Fprintf(&b, "  Git branch:  %s%s\n", st.GitBranch, dirtyMark)
	}

	b.WriteString("\nConfiguration\n")
	fmt.Fprintf(&b, "  Model:       %s\n", st.Model)
	fmt.Fprintf(&b, "  Effort:      %s\n", st.Effort)
	fmt.Fprintf(&b, "  Permissions: %s (%s / %s)\n", st.Permissions, st.ApprovalPolicy, st.SandboxMode)
	if st.Profile != "" {
		fmt.Fprintf(&b, "  Profile:     %s\n", st.Profile)
	}

	b.WriteString("\nSession\n")
	fmt.Fprintf(&b, "  Plan mode:   %v\n", st.PlanMode)
	if len(st.Plan) > 0 {
		done := 0
		for _, step := range st.Plan {
			if step.Status == "completed" {
				done++
			}
		}
		fmt.Fprintf(&b, "  Plan steps:  %d/%d completed\n", done, len(st.Plan))
	}
	if usage, err := ctx.GetContextUsage(); err == nil && usage != nil && usage.Tokens != nil {
		if usage.Percent != nil {
			fmt.Fprintf(&b, "  Context:     %d tokens (%.1f%%)\n", *usage.Tokens, *usage.Percent)
		} else {
			fmt.Fprintf(&b, "  Context:     %d tokens\n", *usage.Tokens)
		}
	}
	if running := len(s.execMgr.list()); running > 0 {
		fmt.Fprintf(&b, "  Processes:   %d active (see /ps)\n", running)
	}
	if len(st.Warnings) > 0 {
		fmt.Fprintf(&b, "  Warnings:    %d\n", len(st.Warnings))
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

	statusCmd := exec.CommandContext(runCtx, "git", "--no-optional-locks", "status", "--short")
	statusCmd.Dir = cwd
	statusOut, _ := statusCmd.Output()
	var untracked []string
	for _, line := range strings.Split(strings.TrimRight(string(statusOut), "\n"), "\n") {
		if strings.HasPrefix(line, "?? ") {
			untracked = append(untracked, line)
		}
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

	diffText := strings.TrimSpace(buf.buf.String())
	if diffText == "" && len(untracked) == 0 {
		return sendCommandOutput(ctx, "No changes.")
	}

	var b strings.Builder
	if len(untracked) > 0 {
		b.WriteString("Untracked files:\n")
		for _, u := range untracked {
			b.WriteString(u)
			b.WriteByte('\n')
		}
		if diffText != "" {
			b.WriteByte('\n')
		}
	}
	if diffText != "" {
		b.WriteString(diffText)
		if buf.truncated {
			b.WriteString("\n[diff truncated at 64 KiB]")
		}
	}
	return sendCommandOutput(ctx, strings.TrimRight(b.String(), "\n"))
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

func (s *codexRuntime) cmdEffort(ctx sdk.Context, args string) error {
	arg := strings.TrimSpace(args)
	if arg == "" {
		st := s.snapshotState()
		return sendCommandOutput(ctx, fmt.Sprintf("Current reasoning effort: %s (valid: none, minimal, low, medium, high, xhigh, max)", st.Effort))
	}
	eff, ok := ParseReasoningEffort(arg)
	if !ok {
		return sendCommandOutput(ctx, fmt.Sprintf("Invalid reasoning effort %q. Valid values: none, minimal, low, medium, high, xhigh, max", arg))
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
	b.WriteString("PiG-Codex Resolved Config\n")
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
		"PiG-Codex Slash Commands:",
		"  /init                      Generate an AGENTS.md contributor guide for this repository",
		"  /permissions [preset]      Choose permission preset (read-only | auto | full-access)",
		"  /review [target]           Review changes (uncommitted | base <branch> | commit <sha> | custom)",
		"  /status                    Show overview, configuration, and session status",
		"  /diff [git-diff-args]      Show untracked files and bounded git diff",
		"  /ps                        List running exec_command background sessions",
		"  /stop <id|all>             Terminate running exec_command session(s)",
		"  /mcp                       List configured MCP servers",
		"  /skills                    List discovered skills",
		"  /plan [on|off|clear]       Toggle plan mode or show current plan steps",
		"  /approvals <policy>        Set approval policy (untrusted|on-failure|on-request|never)",
		"  /sandbox <mode>            Set sandbox mode (read-only|workspace-write|danger-full-access)",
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
		return nil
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
