package pigcodex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Pi-in-Go/PiG/extensions/sdk"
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

// ProcSummary is a lightweight summary of an active background exec_command session.
type ProcSummary struct {
	ID      int    `json:"id"`
	Command string `json:"command"`
	Running bool   `json:"running"`
}

type codexRuntime struct {
	mu sync.RWMutex

	cfg                 CodexConfig
	cwd                 string
	planMode            bool
	plan                []PlanStep
	gitBranch           string
	gitDirty            bool
	agentsText          string
	agentsWarn          []string
	lastInjectedAgents  string
	execMgr             *execManager
	approvals           *approvalStore
	sessions            []SessionSummary
	linkedCodex         *linkedCodexSession
	plugins             []CodexPlugin
	turnActive          bool
	lastUserPrompt      string
	goal                string
	goalAwaiting        bool
	persistent          bool
	monthlySpendUSD     float64
	monthlySpendLimit   float64
	monthlySpendReset   string
	monthlySpendWarning string
	// Single-flight async git probe coordination.
	gitProbeRunning bool
	gitProbePending bool
	shutdown        bool
	probeCancel     context.CancelFunc
	probeWg         sync.WaitGroup
	registeredMCP   map[string]struct{}
}

func newCodexRuntime() *codexRuntime {
	return &codexRuntime{
		cfg:       DefaultConfig(),
		execMgr:   newExecManager(),
		approvals: newApprovalStore(),
	}
}

// Codex 0.180 automatic approval review default and goal/persistent state
// limits shared with frontend and tests.
const (
	MonthlySpendWarnPercent70 = 70
	MonthlySpendWarnPercent85 = 85
)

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
		// Restore session-scoped permissions/workspace state saved on switch/fork
		// (codex 0.178 preserves each chat's permissions and workspace folders).
		restoredSessionState := s.restoreSessionState(ctx, &cfg, &cwd)
		if !restoredSessionState {
			s.mu.Lock()
			s.goal = ""
			s.goalAwaiting = false
			s.persistent = false
			s.mu.Unlock()
		}
		// Publish initial cwd before any startup prompt so the frontend has the
		// exact working directory for rendering the Folder access screen.
		s.mu.Lock()
		s.cfg = cfg
		s.cwd = cwd
		s.mu.Unlock()
		s.publishState(ctx)

		// Port of Codex's folder trust onboarding prompt
		// (codex-rs/tui/src/onboarding/trust_directory.rs:60-200,
		// codex-rs/tui/src/onboarding/directory_trust.rs:80-140).
		// Shown only when the project has .codex files that would otherwise be
		// ignored and no explicit trust decision has been stored yet.
		if ctx.HasUI() && !cfg.ProjectTrusted && cfg.ProjectTrustLevel == "" && cfg.ProjectHasIgnoredCodexFiles {
			trustTarget := cfg.ProjectTrustTarget
			if trustTarget == "" {
				trustTarget = cwd
			}
			title := buildFolderTrustPromptTitle(cwd, trustTarget)
			choice, ok, err := ctx.SelectWithOptions(title, []string{
				"Trust and continue",
				"Back to Agent Command Center",
			}, sdk.DialogOptions{BlockedKind: "permission"})
			if err == nil && ok && strings.TrimSpace(fmt.Sprint(choice)) == "Trust and continue" {
				if saveErr := saveProjectTrustDecision(cfg.PigConfigPath, cfg.CodexHome, trustTarget, "trusted"); saveErr != nil {
					cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("failed to save project trust decision: %v", saveErr))
				} else {
					cfg = LoadConfig(cwd, home)
				}
			} else if err == nil {
				// User declined or pressed Esc: stay untrusted, keep .codex ignored,
				// and leave the decision unstored (or quit if requested).
			}
		}
		hostModel := strings.TrimSpace(ctx.Model())
		if cfg.ModelExplicit && strings.TrimSpace(cfg.Model) != "" {
			// Skip redundant SetModelNamed when the host already activated the same model id
			// (e.g. CLI `--model stub/stub-codex` matching config `model = "stub-codex"`).
			hostShort := hostModel
			if idx := strings.LastIndex(hostShort, "/"); idx >= 0 {
				hostShort = hostShort[idx+1:]
			}
			if hostModel == cfg.Model || hostShort == cfg.Model {
				cfg.Model = hostModel
			} else if ok, err := ctx.SetModelNamed(cfg.Model); err != nil {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("could not apply configured model %q: %v", cfg.Model, err))
			} else if !ok {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("configured model %q could not be activated (missing provider auth or catalog entry)", cfg.Model))
			}
		} else if hostModel != "" {
			cfg.Model = hostModel
		}
		if cfg.EffortExplicit && cfg.Effort != "" {
			ctx.SetThinkingLevel(string(cfg.Effort))
		}

		agentsText, agentsWarn := LoadAgentsInstructions(cfg.AgentsFiles, cfg.ProjectDocMaxBytes)
		rulesPath := DefaultPigRulesPath(cfg.PigConfigPath)

		s.mu.Lock()
		s.cfg = cfg
		s.cwd = cwd
		s.agentsText = agentsText
		s.agentsWarn = agentsWarn
		s.lastInjectedAgents = ""
		s.shutdown = false
		s.mu.Unlock()
		if leafID, err := ctx.GetLeafID(); err == nil && leafID != nil && *leafID != "" {
			s.syncInjectedAgentsFromBranch(ctx)
		}
		if s.approvals != nil {
			s.approvals.resetSession()
			s.approvals.setRulesFilePath(rulesPath)
			if cfg.CodexHome != "" {
				s.approvals.loadRulesFromFile(filepath.Join(cfg.CodexHome, "rules", "default.rules"))
			}
			// Only load project-local .codex/rules/*.rules when the project is trusted
			// (codex-rs/core/src/exec_policy.rs:749-773).
			if cfg.ProjectTrusted && cwd != "" {
				if entries, err := filepath.Glob(filepath.Join(cwd, ".codex", "rules", "*.rules")); err == nil {
					slices.Sort(entries)
					for _, ep := range entries {
						s.approvals.loadRulesFromFile(ep)
					}
				}
			}
			s.approvals.loadRulesFromFile(rulesPath)
		}
		s.syncCodexMCPServers(ctx, cfg.MCPServers)
		s.refreshMonthlySpend(ctx)
		s.publishState(ctx)
		s.triggerGitProbe(ctx)
		return nil, nil
	})

	ext.OnEvent(sdk.EventSessionBeforeSwitch, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.saveSessionState(ctx)
		s.mu.Lock()
		s.lastInjectedAgents = ""
		s.mu.Unlock()
		if s.approvals != nil {
			s.approvals.resetSession()
		}
		return nil, nil
	})

	ext.OnEvent(sdk.EventSessionBeforeFork, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.saveSessionState(ctx)
		return nil, nil
	})

	ext.OnEvent(sdk.EventSessionTree, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.mu.Lock()
		s.lastInjectedAgents = ""
		s.mu.Unlock()
		if leafID, err := ctx.GetLeafID(); err == nil && leafID != nil && *leafID != "" {
			s.syncInjectedAgentsFromBranch(ctx)
		}
		return nil, nil
	})

	ext.OnEvent(sdk.EventInput, func(ctx sdk.Context, data map[string]any) (any, error) {
		if text := strings.TrimSpace(stringParam(data, "text")); text != "" && !strings.HasPrefix(text, "/") {
			s.mu.Lock()
			s.lastUserPrompt = text
			s.mu.Unlock()
			if s.captureGoalPrompt(text) {
				s.publishState(ctx)
			}
		}
		return nil, nil
	})

	ext.OnEvent(sdk.EventBeforeAgentStart, func(ctx sdk.Context, data map[string]any) (any, error) {
		if prompt := strings.TrimSpace(stringParam(data, "prompt")); prompt != "" {
			s.mu.Lock()
			s.lastUserPrompt = prompt
			s.mu.Unlock()
			if s.captureGoalPrompt(prompt) {
				s.publishState(ctx)
			}
			// Codex 0.180: pre-turn automatic compaction accounts for the
			// incoming prompt text before starting the turn.
			if usage, err := ctx.GetContextUsage(); err == nil && usage != nil && usage.Tokens != nil && usage.ContextWindow > 0 {
				pending := sdk.EstimateTokens(map[string]any{"role": "user", "content": prompt})
				if ShouldCompactForIncomingPrompt(*usage.Tokens, usage.ContextWindow, pending, sdk.DefaultCompactionSettings.ReserveTokens) {
					s.mu.RLock()
					instructions := strings.TrimSpace(s.cfg.CompactPrompt)
					s.mu.RUnlock()
					if instructions == "" {
						instructions = CompactSummarizationPromptTemplate
					}
					ctx.Compact(map[string]any{"customInstructions": instructions})
				}
			}
		}
		// Always use sections.Set("codex", ...) — NEVER ForceSystemPrompt!
		if opts, ok := data["systemPromptOptions"].(map[string]any); ok && opts != nil {
			if sections, ok := opts["sections"].(*sdk.SystemPromptSections); ok && sections != nil {
				sections.Set("codex", s.buildPromptSection())
			}
		}
		if agentsMsg := s.nextAgentsUserInstructionsDiff(); agentsMsg != "" {
			return map[string]any{
				"message": map[string]any{
					"customType": "codex-agents-md",
					"content":    agentsMsg,
					"display":    false,
				},
			}, nil
		}
		return nil, nil
	})

	ext.OnEvent(sdk.EventToolCall, func(ctx sdk.Context, data map[string]any) (any, error) {
		toolName := stringParam(data, "toolName")
		if toolName == "" {
			toolName = stringParam(data, "name")
		}
		toolCallID := stringParam(data, "toolCallId")
		if toolCallID == "" {
			toolCallID = stringParam(data, "callId")
		}
		input, _ := data["input"].(map[string]any)
		if input == nil {
			input, _ = data["args"].(map[string]any)
		}

		pol, sb, root := s.policyAndRoot(ctx)
		verdict := EvaluateToolCallInRoot(pol, sb, root, toolName, input)
		if blocked, reason := s.enforceToolApproval(ctx, root, toolCallID, toolName, input, verdict); blocked {
			return map[string]any{
				"block":  true,
				"reason": reason,
			}, nil
		}
		return nil, nil
	})

	ext.OnEvent(sdk.EventContext, func(_ sdk.Context, data map[string]any) (any, error) {
		rawMsgs, ok := data["messages"].([]any)
		if !ok || len(rawMsgs) == 0 {
			return nil, nil
		}
		filtered := make([]any, 0, len(rawMsgs))
		changed := false
		for _, item := range rawMsgs {
			if m, ok := item.(map[string]any); ok {
				if ct, _ := m["customType"].(string); ct == "codex-output" {
					changed = true
					continue
				}
			}
			filtered = append(filtered, item)
		}
		if !changed {
			return nil, nil
		}
		return map[string]any{"messages": filtered}, nil
	})

	ext.OnEvent(sdk.EventSessionInfoChanged, func(ctx sdk.Context, _ map[string]any) (any, error) {
		name := strings.TrimSpace(ctx.SessionName())
		if name == "" {
			if sn, err := ctx.GetSessionName(); err == nil && sn != nil {
				name = strings.TrimSpace(*sn)
			}
		}
		s.mu.RLock()
		codexHome := s.cfg.CodexHome
		link := s.linkedCodex
		s.mu.RUnlock()
		if link != nil && link.CodexID != "" && name != "" {
			_ = appendCodexSessionIndexTitle(codexHome, link.CodexID, name)
		}
		s.refreshSessions(ctx)
		s.publishState(ctx)
		return nil, nil
	})

	ext.OnEvent(sdk.EventTurnStart, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.mu.Lock()
		s.turnActive = true
		s.mu.Unlock()
		s.refreshSessions(ctx)
		s.publishState(ctx)
		return nil, nil
	})

	ext.OnEvent(sdk.EventMessageEnd, func(_ sdk.Context, data map[string]any) (any, error) {
		s.handleMessageEndForWriteBack(data)
		return nil, nil
	})

	ext.OnEvent(sdk.EventTurnEnd, func(ctx sdk.Context, data map[string]any) (any, error) {
		s.mu.Lock()
		s.turnActive = false
		lastPrompt := s.lastUserPrompt
		s.mu.Unlock()
		if s.approvals != nil {
			s.approvals.resetTurn()
		}
		// On user-interrupted turn (Esc abort), restore the submitted prompt text to the
		// composer matching upstream codex-rs/tui/src/chatwidget/input_restore.rs:474-501.
		if isAbortedTurnEnd(data) && lastPrompt != "" && ctx.HasUI() {
			if curText, err := ctx.GetEditorText(); err == nil && strings.TrimSpace(curText) == "" {
				ctx.SetEditorText(lastPrompt)
			}
			s.mu.Lock()
			s.lastUserPrompt = ""
			s.mu.Unlock()
		}
		s.handleMessageEndForWriteBack(data)
		s.syncHostModel(ctx)
		s.refreshMonthlySpend(ctx)
		s.refreshSessions(ctx)
		s.publishState(ctx)
		s.triggerGitProbe(ctx)
		return nil, nil
	})

	ext.OnEvent(sdk.EventAgentSettled, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.mu.Lock()
		s.turnActive = false
		s.lastUserPrompt = ""
		s.mu.Unlock()
		s.syncHostModel(ctx)
		s.refreshSessions(ctx)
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
	// Registered in upstream codex-rs/tui/src/slash_command.rs presentation order
	// with upstream descriptions.

	ext.RegisterCommand("presets", sdk.CommandOptions{
		Description: "run or save reusable prompts and slash commands",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			return filterCompletions(prefix, []sdk.AutocompleteItem{
				{Value: "list", Description: "List saved presets"},
				{Value: "save", Description: "Save a preset: /presets save <slot> <prompt>"},
				{Value: "run", Description: "Run a saved preset"},
				{Value: "delete", Description: "Delete a saved preset"},
			}), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.cmdPresets(ctx, args)
		},
	})

	ext.RegisterCommand("permissions", sdk.CommandOptions{
		Description: "choose what Codex is allowed to do",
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

	ext.RegisterCommand("experimental", sdk.CommandOptions{
		Description: "toggle experimental features",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			return filterCompletions(prefix, []sdk.AutocompleteItem{
				{Value: "list", Description: "List feature flags"},
				{Value: "enable", Description: "Enable a feature flag"},
				{Value: "disable", Description: "Disable a feature flag"},
			}), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.cmdExperimental(ctx, args)
		},
	})

	ext.Command("skills", "use skills to improve how Codex performs specific tasks", func(ctx sdk.Context, _ string) error {
		return s.cmdSkills(ctx)
	})

	ext.Command("hooks", "view and manage lifecycle hooks", func(ctx sdk.Context, _ string) error {
		return s.cmdHooks(ctx)
	})

	ext.RegisterCommand("review", sdk.CommandOptions{
		Description: "review my current changes and find issues",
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

	ext.Command("rename", "rename the current thread", func(ctx sdk.Context, args string) error {
		return s.cmdRename(ctx, args)
	})

	ext.Command("new", "start a new chat during a conversation", func(ctx sdk.Context, args string) error {
		return s.cmdNew(ctx, args)
	})

	ext.RegisterCommand("archive", sdk.CommandOptions{
		Description: "archive this session",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			return filterCompletions(prefix, []sdk.AutocompleteItem{
				{Value: "list", Description: "List archived session IDs"},
				{Value: "unarchive", Description: "Restore an archived session ID"},
			}), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.cmdArchive(ctx, args)
		},
	})

	ext.RegisterCommand("resume", sdk.CommandOptions{
		Description: "resume a saved chat",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			s.mu.RLock()
			sessCopy := slices.Clone(s.sessions)
			s.mu.RUnlock()
			items := []sdk.AutocompleteItem{
				{Value: "new", Description: "Start a fresh session"},
			}
			for _, sess := range sessCopy {
				items = append(items, sdk.AutocompleteItem{
					Value:       sess.ID,
					Description: fmt.Sprintf("[%s] %s", sess.Source, sess.Title),
				})
			}
			return filterCompletions(prefix, items), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.takeoverSession(ctx, args)
		},
	})

	ext.Command("fork", "fork the current chat", func(ctx sdk.Context, args string) error {
		return s.cmdFork(ctx, args)
	})

	ext.RegisterCommand("worktree", sdk.CommandOptions{
		Description: "start or continue a conversation in a new worktree",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			return filterCompletions(prefix, []sdk.AutocompleteItem{
				{Value: "list", Description: "List git worktrees"},
				{Value: "switch", Description: "Switch working directory to an existing worktree"},
				{Value: "add", Description: "Create a new git worktree and switch to it"},
			}), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.cmdWorktree(ctx, args)
		},
	})

	ext.Command("init", "create an AGENTS.md file with instructions for Codex", func(ctx sdk.Context, _ string) error {
		return s.cmdInit(ctx)
	})

	ext.Command("compact", "summarize conversation to prevent hitting the context limit", func(ctx sdk.Context, args string) error {
		return s.cmdCompact(ctx, args)
	})

	ext.Command("recap", "summarize the current conversation now", func(ctx sdk.Context, _ string) error {
		return s.cmdRecap(ctx)
	})

	ext.RegisterCommand("plan", sdk.CommandOptions{
		Description: "switch to Plan mode",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			return filterCompletions(prefix, []sdk.AutocompleteItem{
				{Value: "toggle", Description: "Toggle plan mode on/off"},
				{Value: "on", Description: "Enable plan mode"},
				{Value: "off", Description: "Disable plan mode"},
				{Value: "clear", Description: "Clear current plan steps"},
			}), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.cmdPlan(ctx, args)
		},
	})

	ext.Command("agents", "open the agent command center", func(ctx sdk.Context, _ string) error {
		return s.cmdAgents(ctx)
	})

	ext.RegisterCommand("goal", sdk.CommandOptions{
		Description: "set the objective for persistent goal mode",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			return filterCompletions(prefix, []sdk.AutocompleteItem{
				{Value: "clear", Description: "Clear the current goal"},
				{Value: "status", Description: "Show the current goal"},
			}), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.cmdGoal(ctx, args)
		},
	})

	ext.RegisterCommand("persistent", sdk.CommandOptions{
		Description: "toggle Persistent reasoning for this session",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			return filterCompletions(prefix, []sdk.AutocompleteItem{
				{Value: "on", Description: "Enable persistent mode"},
				{Value: "off", Description: "Disable persistent mode"},
				{Value: "toggle", Description: "Toggle persistent mode"},
			}), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.cmdPersistent(ctx, args)
		},
	})

	ext.Command("side", "start a side conversation", func(ctx sdk.Context, args string) error {
		return s.cmdBtw(ctx, "side", args)
	})

	ext.Command("btw", "start a side conversation", func(ctx sdk.Context, args string) error {
		return s.cmdBtw(ctx, "btw", args)
	})

	ext.Command("copy", "copy the last response or part of it", func(ctx sdk.Context, _ string) error {
		return s.cmdCopy(ctx)
	})

	ext.Command("export", "export the conversation as markdown", func(ctx sdk.Context, args string) error {
		return s.cmdExport(ctx, args)
	})

	ext.Command("diff", "show git diff (including untracked files)", func(ctx sdk.Context, args string) error {
		return s.cmdDiff(ctx, args)
	})

	ext.Command("mention", "mention a file", func(ctx sdk.Context, args string) error {
		return s.cmdMention(ctx, args)
	})

	ext.Command("status", "show current session configuration and token usage", func(ctx sdk.Context, _ string) error {
		return s.cmdStatus(ctx)
	})

	ext.RegisterCommand("warnings", sdk.CommandOptions{
		Description: "view retained warnings and diagnostic details",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			return filterCompletions(prefix, []sdk.AutocompleteItem{
				{Value: "clear", Description: "Clear current warnings"},
			}), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.cmdWarnings(ctx, args)
		},
	})

	ext.Command("cd", "change the current working directory", func(ctx sdk.Context, args string) error {
		return s.cmdCd(ctx, args)
	})

	ext.Command("pwd", "show the current working directory", func(ctx sdk.Context, _ string) error {
		return s.cmdPwd(ctx)
	})

	ext.Command("cwd", "show the current working directory", func(ctx sdk.Context, _ string) error {
		return s.cmdPwd(ctx)
	})

	ext.Command("debug-config", "show config layers and requirement sources for debugging", func(ctx sdk.Context, _ string) error {
		return s.cmdDebugConfig(ctx)
	})

	ext.Command("title", "configure which items appear in the terminal title", func(ctx sdk.Context, args string) error {
		return s.cmdTitle(ctx, args)
	})

	ext.Command("statusline", "configure which items appear in the status line", func(ctx sdk.Context, args string) error {
		return s.cmdStatusline(ctx, args)
	})

	ext.Command("theme", "choose a syntax highlighting theme", func(ctx sdk.Context, args string) error {
		return s.cmdTheme(ctx, args)
	})

	ext.Command("plugins", "browse plugins", func(ctx sdk.Context, _ string) error {
		return s.cmdPlugins(ctx)
	})

	ext.Command("quit", "exit Codex", func(ctx sdk.Context, _ string) error {
		return s.cmdExit(ctx)
	})

	ext.Command("exit", "exit Codex", func(ctx sdk.Context, _ string) error {
		return s.cmdExit(ctx)
	})

	ext.Command("rollout", "print the rollout file path", func(ctx sdk.Context, _ string) error {
		return s.cmdRollout(ctx)
	})

	ext.Command("ps", "list background terminals", func(ctx sdk.Context, _ string) error {
		return s.cmdPS(ctx)
	})

	ext.Command("stop", "stop all background terminals", func(ctx sdk.Context, args string) error {
		return s.cmdStop(ctx, args)
	})

	ext.Command("clean", "stop all background terminals", func(ctx sdk.Context, args string) error {
		return s.cmdStop(ctx, args)
	})

	ext.Command("clear", "clear the terminal and start a new chat", func(ctx sdk.Context, _ string) error {
		return s.cmdClear(ctx)
	})

	ext.Command("config", "configure Codex preferences", func(ctx sdk.Context, args string) error {
		return s.cmdConfig(ctx, args)
	})

	// Codex slash commands whose underlying subsystems are host-blocked or require
	// external ChatGPT/daemon APIs unavailable in PiG: register them so typing
	// them prints an honest notice instead of sending raw text to the model.
	for _, unsupported := range []struct {
		name string
		desc string
		msg  string
	}{
		{"keymap", "remap TUI shortcuts", "pig-codex does not provide /keymap (PiG host TUI owns keybindings; sdk.Context exposes no keymap remapping API)."},
		{"memories", "configure memory use and generation", "pig-codex does not provide /memories (server-side memories are not supported)."},
		{"feedback", "send logs to maintainers", "pig-codex does not provide /feedback (OpenAI feedback uploads are not supported; use /debug-config or /warnings locally)."},
		{"vim", "toggle Vim mode for the composer", "pig-codex does not provide /vim (PiG host TUI owns composer editing mode; sdk.Context exposes no Vim toggle)."},
		{"usage", "view account usage or use a usage limit reset", "pig-codex does not provide /usage (OpenAI ChatGPT account usage API is not supported)."},
		{"apps", "manage apps", "pig-codex does not provide /apps (OpenAI ChatGPT apps/connectors are not supported)."},
		{"daemon", "Manage the local background server", "pig-codex does not provide /daemon (app-server background daemon is not supported; PiG hosts sessions in-process)."},
		{"voice", "start or stop voice; use /voice settings to choose a voice", "pig-codex does not provide /voice (realtime voice audio is not supported by PiG SDK)."},
	} {
		u := unsupported
		ext.Command(u.name, u.desc, func(ctx sdk.Context, _ string) error {
			return sendCommandOutput(ctx, u.msg)
		})
	}

	// PiG-Codex compatibility commands retained for existing workflows/tests.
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

	ext.RegisterCommand("takeover", sdk.CommandOptions{
		Description: "Take over a Codex session (with live write-back), switch to a PiG session, or start 'new'",
		GetArgumentCompletions: func(prefix string) ([]sdk.AutocompleteItem, error) {
			s.mu.RLock()
			sessCopy := slices.Clone(s.sessions)
			s.mu.RUnlock()
			items := []sdk.AutocompleteItem{
				{Value: "new", Description: "Start a fresh session"},
			}
			for _, sess := range sessCopy {
				items = append(items, sdk.AutocompleteItem{
					Value:       sess.ID,
					Description: fmt.Sprintf("[%s] %s", sess.Source, sess.Title),
				})
			}
			return filterCompletions(prefix, items), nil
		},
		Handler: func(ctx sdk.Context, args string) error {
			return s.takeoverSession(ctx, args)
		},
	})

	ext.Command("sessions", "List discovered Codex and PiG sessions and active write-back status", func(ctx sdk.Context, _ string) error {
		return s.cmdSessions(ctx)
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

	warnings := make([]string, 0, len(s.cfg.Warnings)+len(s.agentsWarn)+1)
	warnings = append(warnings, s.cfg.Warnings...)
	warnings = append(warnings, s.agentsWarn...)
	if s.monthlySpendWarning != "" && !slices.Contains(warnings, s.monthlySpendWarning) {
		warnings = append(warnings, s.monthlySpendWarning)
	}

	var activeProcs []ProcSummary
	if s.execMgr != nil {
		sessions := s.execMgr.list()
		if len(sessions) > 0 {
			activeProcs = make([]ProcSummary, 0, len(sessions))
			for _, info := range sessions {
				activeProcs = append(activeProcs, ProcSummary{
					ID:      info.ID,
					Command: info.Command,
					Running: info.Running,
				})
			}
		}
	}

	return CodexState{
		Model:                s.cfg.Model,
		Effort:               string(s.cfg.Effort),
		ApprovalPolicy:       string(s.cfg.ApprovalPolicy),
		ApprovalsReviewer:    string(s.cfg.EffectiveApprovalsReviewer()),
		SandboxMode:          string(s.cfg.SandboxMode),
		SandboxLabel:         SandboxDisplayLabel(s.cfg.SandboxMode, s.cfg.ApprovalPolicy),
		OSSandbox:            string(DetectOSSandboxBackend()),
		PlanMode:             s.planMode,
		Plan:                 plan,
		Profile:              s.cfg.Profile,
		Cwd:                  s.cwd,
		GitBranch:            s.gitBranch,
		GitDirty:             s.gitDirty,
		Statusline:           statusline,
		Version:              codexVersion,
		CodexHome:            s.cfg.CodexHome,
		Permissions:          PermissionsLabel(s.cfg.ApprovalPolicy, s.cfg.SandboxMode),
		Goal:                 s.goal,
		GoalAwaiting:         s.goalAwaiting,
		Persistent:           s.persistent,
		Verbosity:            string(s.cfg.Verbosity),
		ReasoningSummary:     string(s.cfg.ReasoningSummary),
		MonthlySpendUSD:      s.monthlySpendUSD,
		MonthlySpendLimitUSD: s.monthlySpendLimit,
		MonthlySpendResetAt:  s.monthlySpendReset,
		MonthlySpendWarning:  s.monthlySpendWarning,
		Warnings:             warnings,
		ActiveProcs:          activeProcs,
		Sessions:             slices.Clone(s.sessions),
	}
}

func (s *codexRuntime) publishState(ctx sdk.Context) {
	if os.Getenv("PIG_CODEX_STOCK_TUI") == "1" {
		return
	}
	if ctx.Mode() != "tui" {
		return
	}
	st := s.snapshotState()
	// Note: PiG SDK v0.9.6 does not expose GetSteeringMessages / GetFollowUpMessages on sdk.Context.
	raw, err := json.Marshal(st)
	if err != nil {
		return
	}
	ctx.SetStatus(statusKey, statusPrefix+string(raw))
}

// syncCodexMCPServers registers Codex-configured `[mcp_servers.<name>]` entries
// with PiG's built-in MCP host. Stdio servers pass Codex's filtered environment
// via Env; McpServerConfig.InheritEnv awaits PiG#612 + feat/piglet-lock on
// PiG SDK v0.9.6, so host-side stdio launch inherits parent environment
// variables until that SDK field lands.
func (s *codexRuntime) syncCodexMCPServers(ctx sdk.Context, servers map[string]MCPServerConfig) {
	s.mu.Lock()
	prev := s.registeredMCP
	next := make(map[string]struct{}, len(servers))
	s.mu.Unlock()

	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	slices.Sort(names)

	environ := os.Environ()
	isWin := runtime.GOOS == "windows"
	for _, name := range names {
		sdkCfg, ok := BuildSDKMcpServerConfig(servers[name], environ, isWin)
		if !ok {
			continue
		}
		if err := ctx.RegisterMcpServer(name, sdkCfg); err != nil {
			s.mu.Lock()
			s.cfg.Warnings = append(s.cfg.Warnings, fmt.Sprintf("mcp_servers.%s: %v", name, err))
			s.mu.Unlock()
			continue
		}
		if sdkCfg.Type == "stdio" {
			s.mu.Lock()
			s.cfg.Warnings = append(s.cfg.Warnings, fmt.Sprintf("mcp_servers.%s: PiG SDK v0.9.6 lacks McpServerConfig.InheritEnv (awaits PiG#612 + feat/piglet-lock); host stdio transport may inherit parent env vars alongside filtered Env", name))
			s.mu.Unlock()
		}
		next[name] = struct{}{}
	}
	for oldName := range prev {
		if _, kept := next[oldName]; !kept {
			ctx.UnregisterMcpServer(oldName)
		}
	}
	s.mu.Lock()
	s.registeredMCP = next
	s.mu.Unlock()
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
	effort := s.cfg.Effort
	verbosity := s.cfg.Verbosity
	reasoningSummary := s.cfg.ReasoningSummary
	approval := s.cfg.ApprovalPolicy
	approvalsReviewer := s.cfg.ApprovalsReviewer
	sandbox := s.cfg.SandboxMode
	profile := s.cfg.Profile
	statusline := slices.Clone(s.cfg.Statusline)
	features := make(map[string]bool, len(s.cfg.Features))
	for k, v := range s.cfg.Features {
		features[k] = v
	}
	presets := make(map[string]string, len(s.cfg.Presets))
	for k, v := range s.cfg.Presets {
		presets[k] = v
	}
	archived := slices.Clone(s.cfg.ArchivedSessions)
	s.mu.RUnlock()
	if path == "" {
		return nil
	}

	// Preserve any previously saved Pig-owned model so saving unrelated settings
	// (like /permissions or /effort) never overwrites it with the host model.
	var existing PigConfigFile
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &existing)
	}
	pf := PigConfigFile{
		Model:             existing.Model,
		Effort:            effort,
		Verbosity:         verbosity,
		ReasoningSummary:  reasoningSummary,
		ApprovalPolicy:    approval,
		ApprovalsReviewer: approvalsReviewer,
		SandboxMode:       sandbox,
		Profile:           profile,
		TitleItems:        existing.TitleItems,
		Statusline:        statusline,
		ProjectsTrust:     existing.ProjectsTrust,
		Features:          features,
		Presets:           presets,
		ArchivedSessions:  archived,
	}
	return SavePigConfig(path, codexHome, pf)
}

// saveProjectTrustDecision persists a project trust_level ("trusted" or "untrusted")
// into the Pig-owned config.json (never ~/.codex/config.toml).
func saveProjectTrustDecision(pigPath, codexHome, trustTarget, level string) error {
	if pigPath == "" || strings.TrimSpace(trustTarget) == "" {
		return nil
	}
	var existing PigConfigFile
	if raw, err := os.ReadFile(pigPath); err == nil {
		_ = json.Unmarshal(raw, &existing)
	}
	if existing.ProjectsTrust == nil {
		existing.ProjectsTrust = map[string]string{}
	}
	existing.ProjectsTrust[trustTarget] = strings.ToLower(strings.TrimSpace(level))
	return SavePigConfig(pigPath, codexHome, existing)
}

// buildFolderTrustPromptTitle formats the folder trust prompt header using
// Codex's exact disclosure wording (codex-rs/tui/src/onboarding/trust_directory.rs:70-75,156-205).
func buildFolderTrustPromptTitle(cwd, trustTarget string) string {
	var lines []string
	lines = append(lines, "Folder access")
	if cwd != "" {
		lines = append(lines, cwd)
	}
	canonCwd := cwd
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		canonCwd = resolved
	}
	if trustTarget != "" && trustTarget != cwd && trustTarget != canonCwd {
		lines = append(lines,
			"",
			"Note: You’re in a subdirectory of a Git project. Trusting will apply to the repository root:",
			trustTarget,
		)
	}
	lines = append(lines,
		"",
		"Trust this folder? Codex can read, edit, and run files here, subject to your permission settings. Folder settings can run code automatically, even without a model request. Continue only if you trust these files. Your trust decision will be saved.",
	)
	return strings.Join(lines, "\n")
}

// isAbortedTurnEnd detects whether a turn_end payload represents a user-interrupted
// (aborted) turn so the submitted prompt can be restored to the composer.
func isAbortedTurnEnd(data map[string]any) bool {
	if data == nil {
		return false
	}
	if msg, ok := data["message"].(map[string]any); ok {
		if sr, _ := msg["stopReason"].(string); strings.EqualFold(sr, "aborted") {
			return true
		}
		if em, _ := msg["errorMessage"].(string); strings.Contains(strings.ToLower(em), "abort") {
			return true
		}
	}
	if trs, ok := data["toolResults"].([]any); ok {
		for _, tr := range trs {
			m, ok := tr.(map[string]any)
			if !ok {
				continue
			}
			if isErr, _ := m["isError"].(bool); isErr {
				if content, ok := m["content"].([]any); ok {
					for _, block := range content {
						if bm, ok := block.(map[string]any); ok {
							if txt, _ := bm["text"].(string); strings.Contains(strings.ToLower(txt), "abort") {
								return true
							}
						}
					}
				}
			}
		}
	}
	return false
}
func (s *codexRuntime) syncInjectedAgentsFromBranch(ctx sdk.Context) {
	branch, err := ctx.GetBranch()
	if err != nil || len(branch) == 0 {
		return
	}
	var latest string
	for _, entry := range branch {
		if entry.Type == "custom_message" && strings.HasPrefix(entry.Content, "# AGENTS.md instructions") {
			latest = entry.Content
		}
	}
	if latest != "" {
		s.mu.Lock()
		s.lastInjectedAgents = latest
		s.mu.Unlock()
	}
}

func (s *codexRuntime) nextAgentsUserInstructionsDiff() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	agentsText := s.agentsText
	if agentsText == "" && len(s.cfg.AgentsFiles) > 0 {
		agentsText, _ = LoadAgentsInstructions(s.cfg.AgentsFiles, s.cfg.ProjectDocMaxBytes)
	}
	rendered := RenderAgentsUserInstructions(s.cwd, agentsText)
	if rendered == "" {
		s.lastInjectedAgents = ""
		return ""
	}
	if rendered == s.lastInjectedAgents {
		return ""
	}
	s.lastInjectedAgents = rendered
	return rendered
}

// reloadWorkingDirectory updates cwd and reloads trust-gated project config,
// AGENTS.md instructions, and project execpolicy rules for target while keeping
// explicit session overrides permitted by requirements.toml.
func (s *codexRuntime) reloadWorkingDirectory(ctx sdk.Context, target string) {
	home, _ := os.UserHomeDir()
	nextCfg := LoadConfig(target, home)

	s.mu.Lock()
	prevCfg := s.cfg
	if prevCfg.Model != "" && nextCfg.Model == "" {
		nextCfg.Model = prevCfg.Model
	}
	if nextCfg.IsApprovalPolicyAllowed(prevCfg.ApprovalPolicy) {
		nextCfg.ApprovalPolicy = prevCfg.ApprovalPolicy
	}
	if nextCfg.IsSandboxModeAllowed(prevCfg.SandboxMode) {
		nextCfg.SandboxMode = prevCfg.SandboxMode
	}
	if prevCfg.Effort != "" {
		nextCfg.Effort = prevCfg.Effort
	}
	agentsText, agentsWarn := LoadAgentsInstructions(nextCfg.AgentsFiles, nextCfg.ProjectDocMaxBytes)
	s.cfg = nextCfg
	s.cwd = target
	s.agentsText = agentsText
	s.agentsWarn = agentsWarn
	s.mu.Unlock()

	if s.approvals != nil {
		rulesPath := DefaultPigRulesPath(nextCfg.PigConfigPath)
		s.approvals.resetSession()
		s.approvals.setRulesFilePath(rulesPath)
		if nextCfg.CodexHome != "" {
			s.approvals.loadRulesFromFile(filepath.Join(nextCfg.CodexHome, "rules", "default.rules"))
		}
		if nextCfg.ProjectTrusted && target != "" {
			if entries, err := filepath.Glob(filepath.Join(target, ".codex", "rules", "*.rules")); err == nil {
				slices.Sort(entries)
				for _, ep := range entries {
					s.approvals.loadRulesFromFile(ep)
				}
			}
		}
		s.approvals.loadRulesFromFile(rulesPath)
	}
	s.syncCodexMCPServers(ctx, nextCfg.MCPServers)
}

func (s *codexRuntime) buildPromptSection() string {
	st := s.snapshotState()
	s.mu.RLock()
	cfg := s.cfg
	instructions := strings.TrimSpace(s.cfg.Instructions)
	devInstructions := strings.TrimSpace(s.cfg.DeveloperInstructions)
	managedDevInstructions := strings.TrimSpace(s.cfg.ManagedDeveloperInstructions)
	reqDevInstructions := strings.TrimSpace(s.cfg.Requirements.AdditionalDeveloperInstructions)
	cwd := s.cwd
	s.mu.RUnlock()

	var approvedPrefixes [][]string
	if s.approvals != nil {
		approvedPrefixes = s.approvals.allowedPrefixesSnapshot()
	}

	var writableRoots []string
	if cfg.SandboxMode == SandboxWorkspaceWrite {
		if cwd != "" {
			writableRoots = append(writableRoots, cwd)
		}
		writableRoots = append(writableRoots, cfg.SandboxWorkspaceWrite.WritableRoots...)
	}
	netAccess := "restricted"
	if cfg.SandboxMode == SandboxDangerFullAccess || (cfg.SandboxMode == SandboxWorkspaceWrite && cfg.SandboxWorkspaceWrite.NetworkAccess) {
		netAccess = "enabled"
	}

	var parts []string

	// 1. Upstream base model instructions (or model_instructions_file).
	baseInstr := ResolveBaseModelInstructions(cfg, true)
	if baseInstr != "" {
		parts = append(parts, strings.TrimSpace(baseInstr))
	}

	// 2. Upstream <permissions instructions> developer block.
	parts = append(parts, RenderPermissionsInstructions(PermissionsPromptOptions{
		SandboxMode:                   cfg.SandboxMode,
		ApprovalPolicy:                cfg.ApprovalPolicy,
		NetworkAccess:                 netAccess,
		WritableRoots:                 writableRoots,
		ApprovedCommandPrefixes:       approvedPrefixes,
		RequestPermissionsToolEnabled: true,
	}))

	// 3. Upstream <collaboration_mode> developer block (Plan or Default).
	parts = append(parts, RenderCollaborationModeFragment(st.PlanMode, true))

	// 4. Managed/enterprise developer instructions, then user/project developer_instructions & instructions.
	if managedBlock := RenderManagedDeveloperInstructions(managedDevInstructions, reqDevInstructions); managedBlock != "" {
		parts = append(parts, managedBlock)
	}
	if devBlock := RenderDeveloperInstructions(devInstructions); devBlock != "" {
		parts = append(parts, devBlock)
	}
	if instructions != "" {
		parts = append(parts, instructions)
	}

	// 5. Upstream <environment_context> XML block.
	curDate, tz := currentDateAndTimezone()
	parts = append(parts, RenderEnvironmentContext(EnvironmentContextOptions{
		Cwd:           cwd,
		CurrentDate:   curDate,
		Timezone:      tz,
		SandboxMode:   cfg.SandboxMode,
		NetworkAccess: netAccess,
	}))

	if len(st.Plan) > 0 {
		var pb strings.Builder
		pb.WriteString("Current plan:\n")
		for _, step := range st.Plan {
			fmt.Fprintf(&pb, "- [%s] %s\n", step.Status, step.Step)
		}
		parts = append(parts, strings.TrimSpace(pb.String()))
	}

	if st.Goal != "" {
		parts = append(parts, "Current goal:\n"+st.Goal)
	}
	if st.Persistent {
		parts = append(parts, "Persistent mode is enabled for this session: keep working toward the current goal across turns until it is complete.")
	}

	if pluginSkills := s.pluginSkillsSummary(); pluginSkills != "" {
		parts = append(parts, strings.TrimSpace(pluginSkills))
	}

	return strings.Join(parts, "\n\n")
}

func (s *codexRuntime) enforceToolApproval(ctx sdk.Context, root, toolCallID, toolName string, input map[string]any, verdict PolicyVerdict) (bool, string) {
	switch verdict.Decision {
	case DecisionAllow:
		return false, ""
	case DecisionDeny:
		return true, verdict.Reason
	case DecisionPrompt:
		// approvals_reviewer may resolve to auto_review for eligible
		// workspace-write sessions, but PiG exposes no Guardian reviewer model
		// backend. Without a reviewer to run, prompts fail closed to the user.
		switch toolName {
		case "exec_command", "shell_command", "bash", "exec":
			cmd := stringParam(input, "cmd")
			if cmd == "" {
				cmd = stringParam(input, "command")
			}
			prefixRule := stringSliceParam(input["prefix_rule"])
			key := BuildExecApprovalKey(root, cmd, input)
			return s.promptExecApproval(ctx, key, cmd, verdict.Reason, prefixRule, input["additional_permissions"] != nil)
		case "apply_patch":
			patchText := stringParam(input, "input")
			if strings.TrimSpace(patchText) == "" {
				patchText = stringParam(input, "patch")
			}
			return s.promptPatchApproval(ctx, root, toolCallID, patchText, summarizeToolCallDetail(toolName, input), verdict.Reason)
		case "edit", "write":
			return s.promptPatchApproval(ctx, root, toolCallID, "", summarizeToolCallDetail(toolName, input), verdict.Reason)
		default:
			return enforcePolicyOnContext(ctx, toolName, verdict, summarizeToolCallDetail(toolName, input))
		}
	default:
		return false, ""
	}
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

	// Fixed read-only git probe for statusline branch/dirty indicator (not model-supplied).
	helperEnv := ScrubHelperEnv(DefaultShellEnvironmentPolicy())
	brCmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "rev-parse", "--abbrev-ref", "HEAD")
	brCmd.Dir = cwd
	brCmd.Env = helperEnv
	brOut, err := brCmd.Output()
	if err != nil {
		return "", false
	}
	branch = strings.TrimSpace(string(brOut))

	// Fixed read-only git status probe for statusline dirty indicator (not model-supplied).
	stCmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "status", "--porcelain")
	stCmd.Dir = cwd
	stCmd.Env = helperEnv
	stOut, err := stCmd.Output()
	if err != nil {
		return branch, false
	}
	dirty = len(bytes.TrimSpace(stOut)) > 0
	return branch, dirty
}

func (s *codexRuntime) shellEnvPolicy() ShellEnvironmentPolicy {
	s.mu.RLock()
	p := s.cfg.ShellEnvironmentPolicy
	s.mu.RUnlock()
	return p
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
		presetAskForApproval = "1. Ask for approval  Read and edit workspace files and run commands, with approval required for internet access or edits outside the workspace"
		presetFullAccess     = "2. Full Access       Use with caution: Codex can edit files outside this workspace and access the internet without approval"
		presetReadOnly       = "3. Read Only         Read workspace files, with approval required for edits or internet access"
	)

	applyPreset := func(pol ApprovalPolicy, sb SandboxMode, label string) error {
		s.mu.Lock()
		if !s.cfg.IsApprovalPolicyAllowed(pol) {
			s.mu.Unlock()
			return sendCommandOutput(ctx, fmt.Sprintf("approval_policy '%s' is not permitted by requirements.toml.", pol))
		}
		if !s.cfg.IsSandboxModeAllowed(sb) {
			s.mu.Unlock()
			return sendCommandOutput(ctx, fmt.Sprintf("sandbox_mode '%s' is not permitted by requirements.toml.", sb))
		}
		s.cfg.ApprovalPolicy = pol
		s.cfg.SandboxMode = sb
		s.mu.Unlock()
		_ = s.persistPigConfig()
		s.saveSessionState(ctx)
		s.publishState(ctx)
		return sendCommandOutput(ctx, fmt.Sprintf("Permissions: %s (%s / %s, saved)", label, pol, sb))
	}

	if arg == "" {
		if !ctx.HasUI() {
			st := s.snapshotState()
			return sendCommandOutput(ctx, fmt.Sprintf("Current permissions: %s (approval_policy=%s, sandbox_mode=%s). Usage: /permissions [read-only|auto|full-access]", st.Permissions, st.ApprovalPolicy, st.SandboxMode))
		}
		choice, ok, err := ctx.Select("Update Model Permissions", []string{
			presetAskForApproval,
			presetFullAccess,
			presetReadOnly,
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
		case presetAskForApproval:
			return applyPreset(ApprovalOnRequest, SandboxWorkspaceWrite, "Ask for approval")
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

// ExecReviewOverrides holds the Codex 0.180 --effort/--verbosity/
// --reasoning-summary overrides shared by exec and review entry points.
type ExecReviewOverrides struct {
	Effort           *ReasoningEffort
	Verbosity        *Verbosity
	ReasoningSummary *ReasoningSummary
}

// ParseExecReviewFlags parses Codex 0.180 flags from an exec/review argument
// string, returning the overrides and the remaining non-flag arguments.
func ParseExecReviewFlags(raw string) (ExecReviewOverrides, string, error) {
	var overrides ExecReviewOverrides
	fields := strings.Fields(raw)
	rest := make([]string, 0, len(fields))
	for i := 0; i < len(fields); i++ {
		field := fields[i]
		name, val, hasEq := strings.Cut(field, "=")
		nextVal := func() (string, error) {
			if hasEq {
				return val, nil
			}
			if i+1 >= len(fields) {
				return "", fmt.Errorf("%s requires a value", name)
			}
			i++
			return fields[i], nil
		}
		switch name {
		case "--effort":
			v, err := nextVal()
			if err != nil {
				return overrides, "", err
			}
			eff, ok := ParseReasoningEffort(v)
			if !ok {
				return overrides, "", fmt.Errorf("invalid --effort value %q (valid: none, minimal, low, medium, high, xhigh, max)", v)
			}
			overrides.Effort = &eff
		case "--verbosity":
			v, err := nextVal()
			if err != nil {
				return overrides, "", err
			}
			verb, ok := ParseVerbosity(v)
			if !ok {
				return overrides, "", fmt.Errorf("invalid --verbosity value %q (valid: low, medium, high)", v)
			}
			overrides.Verbosity = &verb
		case "--reasoning-summary":
			v, err := nextVal()
			if err != nil {
				return overrides, "", err
			}
			rs, ok := ParseReasoningSummary(v)
			if !ok {
				return overrides, "", fmt.Errorf("invalid --reasoning-summary value %q (valid: auto, concise, detailed, none)", v)
			}
			overrides.ReasoningSummary = &rs
		default:
			rest = append(rest, field)
		}
	}
	return overrides, strings.Join(rest, " "), nil
}

func (s *codexRuntime) applyExecReviewOverrides(ctx sdk.Context, overrides ExecReviewOverrides) bool {
	if overrides.Effort == nil && overrides.Verbosity == nil && overrides.ReasoningSummary == nil {
		return false
	}
	s.mu.Lock()
	if overrides.Effort != nil {
		s.cfg.Effort = *overrides.Effort
		s.cfg.EffortExplicit = true
	}
	if overrides.Verbosity != nil {
		s.cfg.Verbosity = *overrides.Verbosity
	}
	if overrides.ReasoningSummary != nil {
		s.cfg.ReasoningSummary = *overrides.ReasoningSummary
	}
	s.mu.Unlock()
	if overrides.Effort != nil {
		ctx.SetThinkingLevel(string(*overrides.Effort))
	}
	_ = s.persistPigConfig()
	s.publishState(ctx)
	return true
}

func (s *codexRuntime) cmdGoal(ctx sdk.Context, args string) error {
	arg := strings.TrimSpace(args)
	lower := strings.ToLower(arg)
	switch lower {
	case "status":
		st := s.snapshotState()
		if st.Goal == "" {
			if st.GoalAwaiting {
				return sendCommandOutput(ctx, "Goal mode is waiting for your task. Send it as your next message.")
			}
			return sendCommandOutput(ctx, "No goal is set. Run /goal and then send your task as the next message.")
		}
		return sendCommandOutput(ctx, "Current goal: "+st.Goal)
	case "clear", "stop", "cancel", "off":
		s.mu.Lock()
		s.goal = ""
		s.goalAwaiting = false
		s.mu.Unlock()
		s.saveSessionState(ctx)
		s.publishState(ctx)
		return sendCommandOutput(ctx, "Goal cleared.")
	case "":
		s.mu.Lock()
		if s.goal != "" && !s.goalAwaiting {
			goal := s.goal
			s.mu.Unlock()
			return sendCommandOutput(ctx, "Current goal: "+goal+" (run /goal clear to remove it)")
		}
		s.goalAwaiting = true
		s.persistent = true
		s.mu.Unlock()
		s.saveSessionState(ctx)
		s.publishState(ctx)
		return sendCommandOutput(ctx, "Goal mode enabled. Send the task as your next message. Persistent mode is on; use /persistent off to disable it.")
	default:
		if strings.HasPrefix(lower, "edit ") || strings.HasPrefix(lower, "resume ") {
			arg = strings.TrimSpace(arg[strings.IndexByte(arg, ' ')+1:])
			lower = strings.ToLower(arg)
		}
		s.mu.Lock()
		s.goal = arg
		s.goalAwaiting = false
		s.persistent = true
		s.mu.Unlock()
		s.saveSessionState(ctx)
		s.publishState(ctx)
		return sendCommandOutput(ctx, "Goal set: "+arg)
	}
}

func (s *codexRuntime) cmdPersistent(ctx sdk.Context, args string) error {
	arg := strings.ToLower(strings.TrimSpace(args))
	s.mu.Lock()
	var next bool
	switch arg {
	case "", "toggle":
		next = !s.persistent
	case "on", "true", "enable", "1":
		next = true
	case "off", "false", "disable", "0":
		next = false
	default:
		s.mu.Unlock()
		return sendCommandOutput(ctx, fmt.Sprintf("Invalid /persistent value %q. Usage: /persistent [on|off|toggle]", arg))
	}
	s.persistent = next
	s.mu.Unlock()
	s.saveSessionState(ctx)
	s.publishState(ctx)
	if next {
		return sendCommandOutput(ctx, "Persistent mode enabled.")
	}
	return sendCommandOutput(ctx, "Persistent mode disabled.")
}

func (s *codexRuntime) captureGoalPrompt(prompt string) bool {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.goalAwaiting {
		return false
	}
	s.goal = prompt
	s.goalAwaiting = false
	return true
}

func (s *codexRuntime) cmdReview(ctx sdk.Context, args string) error {
	overrides, rest, err := ParseExecReviewFlags(args)
	if err != nil {
		return sendCommandOutput(ctx, err.Error())
	}
	if s.applyExecReviewOverrides(ctx, overrides) {
		s.saveSessionState(ctx)
	}
	args = rest
	trimmed := strings.TrimSpace(args)
	_, _, cwd := s.policyAndRoot(ctx)

	const (
		uncommittedPrompt = "Review the current code changes (staged, unstaged, and untracked files) and provide prioritized findings."
		presetBaseBranch  = "1. Review against a base branch  (PR Style)"
		presetUncommitted = "2. Review uncommitted changes"
		presetCommit      = "3. Review a commit"
		presetCustom      = "4. Custom review instructions"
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
		// Fixed read-only git merge-base lookup for user-invoked /review base (not model-supplied).
		mbCmd := exec.CommandContext(runCtx, "git", "--no-optional-locks", "merge-base", "HEAD", branch)
		mbCmd.Dir = cwd
		mbCmd.Env = ScrubHelperEnv(s.shellEnvPolicy())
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
		return sendCommandOutput(ctx, "/ps\n\nBackground terminals\n\n  • No background terminals running.")
	}
	var b strings.Builder
	b.WriteString("/ps\n\nBackground terminals\n")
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
		s.publishState(ctx)
		if count == 0 {
			return sendCommandOutput(ctx, "Stopping all background terminals.")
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
	s.publishState(ctx)
	return sendCommandOutput(ctx, fmt.Sprintf("Stopped exec_command session #%d.", id))
}

func (s *codexRuntime) cmdSkills(ctx sdk.Context) error {
	collectSkills := func() []string {
		var lines []string
		seen := map[string]bool{}

		if cmds, err := ctx.GetCommands(); err == nil {
			for _, cmd := range cmds {
				if cmd.Source != "skill" || seen[cmd.Name] {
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
		s.mu.RLock()
		codexHome := s.cfg.CodexHome
		cwd := s.cwd
		projectTrusted := s.cfg.ProjectTrusted
		s.mu.RUnlock()
		skillDirs := []string{filepath.Join(codexHome, "skills")}
		if projectTrusted && cwd != "" {
			skillDirs = append(skillDirs, filepath.Join(cwd, ".codex", "skills"))
		}
		for _, dir := range skillDirs {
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
		for _, p := range s.discoverPlugins() {
			for _, sk := range p.Skills {
				key := p.Name + "/" + sk.Name
				if seen[key] || seen[sk.Name] {
					continue
				}
				seen[key] = true
				if sk.Description != "" {
					lines = append(lines, fmt.Sprintf("  - %s: %s [plugin: %s] (%s)", sk.Name, sk.Description, p.Name, sk.Path))
				} else {
					lines = append(lines, fmt.Sprintf("  - %s [plugin: %s] (%s)", sk.Name, p.Name, sk.Path))
				}
			}
		}
		sort.Strings(lines)
		return lines
	}

	// Upstream /skills opens a 2-choice action menu in interactive UI:
	// "1. List skills" / "2. Enable/Disable Skills".
	if ctx.HasUI() {
		const (
			optList   = "1. List skills            Tip: press $ to open this list directly"
			optToggle = "2. Enable/Disable Skills  Enable or disable skills"
		)
		choice, ok, err := ctx.Select("Skills\nChoose an action", []string{optList, optToggle})
		if err != nil || !ok {
			return nil
		}
		if fmt.Sprint(choice) == optToggle {
			lines := collectSkills()
			if len(lines) == 0 {
				return sendCommandOutput(ctx, "No skills discovered.")
			}
			return sendCommandOutput(ctx, "Skills (configured in ~/.codex/config.toml [[skills.config]]):\n"+strings.Join(lines, "\n"))
		}
	}

	lines := collectSkills()
	if len(lines) == 0 {
		return sendCommandOutput(ctx, "No skills discovered.")
	}
	return sendCommandOutput(ctx, "Discovered Skills:\n"+strings.Join(lines, "\n"))
}

func (s *codexRuntime) cmdStatus(ctx sdk.Context) error {
	s.refreshMonthlySpend(ctx)
	st := s.snapshotState()
	spendSummary := formatMonthlySpendSummary(st.MonthlySpendUSD, st.MonthlySpendLimitUSD, st.MonthlySpendResetAt)
	s.mu.RLock()
	agentsFiles := slices.Clone(s.cfg.AgentsFiles)
	s.mu.RUnlock()

	agentsLabel := "<none>"
	if len(agentsFiles) > 0 {
		names := make([]string, len(agentsFiles))
		for i, p := range agentsFiles {
			names[i] = filepath.Base(p)
		}
		agentsLabel = strings.Join(names, ", ")
	}

	tokensUsed := 0
	contextWin := "100% left (0 used)"
	if usage, err := ctx.GetContextUsage(); err == nil && usage != nil && usage.Tokens != nil {
		tokensUsed = *usage.Tokens
		if usage.Percent != nil {
			leftPct := max(0, int(100.0-*usage.Percent+0.5))
			contextWin = fmt.Sprintf("%d%% left (%d used)", leftPct, *usage.Tokens)
		} else {
			contextWin = fmt.Sprintf("%d used", *usage.Tokens)
		}
	}

	if ctx.HasUI() {
		sbDisp := st.SandboxLabel
		if sbDisp == "" {
			sbDisp = st.SandboxMode
		}
		statusLines := []string{
			"Session status",
			fmt.Sprintf("Version: v%s", st.Version),
			fmt.Sprintf("Model: %s (reasoning %s)", st.Model, st.Effort),
			fmt.Sprintf("Directory: %s", st.Cwd),
			fmt.Sprintf("Permissions: %s (%s / %s)", st.Permissions, st.ApprovalPolicy, sbDisp),
			fmt.Sprintf("Reviewer: %s", st.ApprovalsReviewer),
			fmt.Sprintf("Agents.md: %s", agentsLabel),
			fmt.Sprintf("Token usage: %d total  (%d input + 0 output)", tokensUsed, tokensUsed),
			fmt.Sprintf("Context window: %s", contextWin),
			fmt.Sprintf("Monthly spend: %s", spendSummary),
		}
		if st.MonthlySpendWarning != "" {
			statusLines = append(statusLines, "Spend warning: "+st.MonthlySpendWarning)
		}
		if st.Verbosity != "" {
			statusLines = append(statusLines, "Verbosity: "+st.Verbosity)
		}
		if st.ReasoningSummary != "" {
			statusLines = append(statusLines, "Reasoning summary: "+st.ReasoningSummary)
		}
		if st.Goal != "" {
			statusLines = append(statusLines, "Goal: "+st.Goal)
		}
		if st.Persistent {
			statusLines = append(statusLines, "Persistent: on")
		}
		title := strings.Join(statusLines, "\n")
		// Match upstream codex-rs/tui/src/status/card.rs:810-839: omit Server row
		// when not connected to a remote/background daemon.
		_, _, _ = ctx.Select(title, []string{
			fmt.Sprintf("Model:               %s (reasoning %s)", st.Model, st.Effort),
			fmt.Sprintf("Token usage:         %d total  (%d input + 0 output)", tokensUsed, tokensUsed),
			fmt.Sprintf("Monthly spend:       %s", spendSummary),
			"Limits:              data not available yet",
		})
		return nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, ">_ PiG-Codex (v%s)\n\n", st.Version)
	b.WriteString("Overview\n")
	fmt.Fprintf(&b, "  Model:           %s (reasoning %s)\n", st.Model, st.Effort)
	fmt.Fprintf(&b, "  Directory:       %s\n", st.Cwd)
	if st.GitBranch != "" {
		dirtyMark := ""
		if st.GitDirty {
			dirtyMark = " (dirty)"
		}
		fmt.Fprintf(&b, "  Git branch:      %s%s\n", st.GitBranch, dirtyMark)
	}

	b.WriteString("\nConfiguration\n")
	sbDisp := st.SandboxLabel
	if sbDisp == "" {
		sbDisp = st.SandboxMode
	}
	fmt.Fprintf(&b, "  Permissions:     %s (%s / %s)\n", st.Permissions, st.ApprovalPolicy, sbDisp)
	fmt.Fprintf(&b, "  Agents.md:       %s\n", agentsLabel)
	if st.Profile != "" {
		fmt.Fprintf(&b, "  Profile:         %s\n", st.Profile)
	}

	b.WriteString("\nSession\n")
	fmt.Fprintf(&b, "  Plan mode:       %v\n", st.PlanMode)
	fmt.Fprintf(&b, "  Context window:  %s\n", contextWin)
	fmt.Fprintf(&b, "  Monthly spend:   %s\n", spendSummary)
	if st.MonthlySpendWarning != "" {
		fmt.Fprintf(&b, "  Spend warning:   %s\n", st.MonthlySpendWarning)
	}
	if st.Verbosity != "" {
		fmt.Fprintf(&b, "  Verbosity:       %s\n", st.Verbosity)
	}
	if st.ReasoningSummary != "" {
		fmt.Fprintf(&b, "  Reasoning summary: %s\n", st.ReasoningSummary)
	}
	if st.Goal != "" {
		fmt.Fprintf(&b, "  Goal:            %s\n", st.Goal)
	}
	if st.Persistent {
		fmt.Fprintf(&b, "  Persistent:      on\n")
	}
	if running := len(s.execMgr.list()); running > 0 {
		fmt.Fprintf(&b, "  Processes:       %d active (see /ps)\n", running)
	}
	if len(st.Warnings) > 0 {
		fmt.Fprintf(&b, "  Warnings:        %d\n", len(st.Warnings))
	}
	return sendCommandOutput(ctx, strings.TrimRight(b.String(), "\n"))
}

func (s *codexRuntime) cmdDiff(ctx sdk.Context, args string) error {
	_, _, cwd := s.policyAndRoot(ctx)
	runCtx, cancel := context.WithTimeout(context.Background(), gitDiffTimeout)
	defer cancel()

	// Fixed read-only git probes for user-invoked /diff (not model-supplied).
	helperEnv := ScrubHelperEnv(s.shellEnvPolicy())
	checkCmd := exec.CommandContext(runCtx, "git", "--no-optional-locks", "rev-parse", "--is-inside-work-tree")
	checkCmd.Dir = cwd
	checkCmd.Env = helperEnv
	if out, err := checkCmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "true" {
		if !ctx.HasUI() {
			return sendCommandOutput(ctx, "Not a git repository.")
		}
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = "fatal: not a git repository (or any of the parent directories): .git"
		}
		bodyLines := []string{"Failed to compute diff: git rev-parse failed (exit 128)."}
		bodyLines = append(bodyLines, strings.Split(msg, "\n")...)
		_, _, _ = ctx.Select("Diff", bodyLines)
		return nil
	}

	statusCmd := exec.CommandContext(runCtx, "git", "--no-optional-locks", "status", "--short")
	statusCmd.Dir = cwd
	statusCmd.Env = helperEnv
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
	diffCmd.Env = helperEnv
	buf := &cappedBuffer{limit: maxGitDiffBytes}
	diffCmd.Stdout = buf
	diffCmd.Stderr = buf
	_ = diffCmd.Run()

	diffText := strings.TrimSpace(buf.buf.String())
	if diffText == "" && len(untracked) == 0 {
		if ctx.HasUI() {
			_, _, _ = ctx.Select("Diff", []string{"No changes."})
			return nil
		}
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
	outStr := strings.TrimRight(b.String(), "\n")
	if ctx.HasUI() {
		_, _, _ = ctx.Select("Diff", strings.Split(outStr, "\n"))
		return nil
	}
	return sendCommandOutput(ctx, outStr)
}

func (s *codexRuntime) cmdPlan(ctx sdk.Context, args string) error {
	arg := strings.ToLower(strings.TrimSpace(args))
	switch arg {
	case "toggle":
		s.mu.Lock()
		s.planMode = !s.planMode
		enabled := s.planMode
		model := s.cfg.Model
		effort := string(s.cfg.Effort)
		s.mu.Unlock()
		s.publishState(ctx)
		return sendCommandOutput(ctx, formatCollaborationModeChangeMessage(model, effort, enabled))
	case "on":
		s.mu.Lock()
		s.planMode = true
		model := s.cfg.Model
		effort := string(s.cfg.Effort)
		s.mu.Unlock()
		s.publishState(ctx)
		return sendCommandOutput(ctx, formatCollaborationModeChangeMessage(model, effort, true))
	case "off":
		s.mu.Lock()
		s.planMode = false
		model := s.cfg.Model
		effort := string(s.cfg.Effort)
		s.mu.Unlock()
		s.publishState(ctx)
		return sendCommandOutput(ctx, formatCollaborationModeChangeMessage(model, effort, false))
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
		// Upstream `/plan <prompt>`: enter Plan collaboration mode and submit inline prompt.
		s.mu.Lock()
		s.planMode = true
		s.mu.Unlock()
		s.publishState(ctx)
		if err := ctx.SendUserMessage(strings.TrimSpace(args), ""); err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Plan mode enabled, but failed to submit prompt: %v", err))
		}
		return nil
	}
}

// formatCollaborationModeChangeMessage mirrors codex-rs/tui/src/chatwidget/settings.rs:809-821:
// "Model changed to <model> <effort> for Plan mode." / "Model changed to <model> <effort> for Default mode."
func formatCollaborationModeChangeMessage(model, effort string, planMode bool) string {
	m := strings.TrimSpace(model)
	if idx := strings.LastIndex(m, "/"); idx >= 0 && idx+1 < len(m) {
		m = m[idx+1:]
	}
	modeName := "Default"
	if planMode {
		modeName = "Plan"
	}
	if m == "" {
		if planMode {
			return "Plan mode enabled."
		}
		return "Plan mode disabled."
	}
	eff := strings.TrimSpace(effort)
	if eff == "" || eff == string(EffortNone) {
		eff = "default"
	}
	return fmt.Sprintf("Model changed to %s %s for %s mode.", m, eff, modeName)
}

func (s *codexRuntime) cmdWarnings(ctx sdk.Context, args string) error {
	arg := strings.ToLower(strings.TrimSpace(args))
	if arg == "clear" {
		s.mu.Lock()
		count := len(s.cfg.Warnings) + len(s.agentsWarn)
		s.cfg.Warnings = nil
		s.agentsWarn = nil
		s.mu.Unlock()
		s.publishState(ctx)
		if count == 0 {
			return sendCommandOutput(ctx, "No warnings to clear.")
		}
		return sendCommandOutput(ctx, fmt.Sprintf("Cleared %d warning(s).", count))
	}
	st := s.snapshotState()
	if ctx.HasUI() {
		opts := make([]string, 0, max(1, len(st.Warnings)))
		if len(st.Warnings) == 0 {
			opts = append(opts, "No warnings")
		} else {
			opts = append(opts, st.Warnings...)
		}
		_, _, _ = ctx.Select("Warnings", opts)
		return nil
	}
	if len(st.Warnings) == 0 {
		return sendCommandOutput(ctx, "No active warnings.")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Active warnings (%d):\n", len(st.Warnings))
	for _, w := range st.Warnings {
		fmt.Fprintf(&b, "  - %s\n", w)
	}
	b.WriteString("Run /warnings clear to dismiss.")
	return sendCommandOutput(ctx, b.String())
}

func (s *codexRuntime) cmdClear(ctx sdk.Context) error {
	res, err := ctx.NewSession(nil)
	if err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Unable to start a new session: %v", err))
	}
	if res.Cancelled {
		return sendCommandOutput(ctx, "Session clear cancelled.")
	}
	s.mu.Lock()
	s.plan = nil
	s.planMode = false
	s.linkedCodex = nil
	s.lastInjectedAgents = ""
	s.mu.Unlock()
	if s.approvals != nil {
		s.approvals.resetSession()
	}
	// Do not call ctx methods after ctx.NewSession() because the session ctx is replaced;
	// EventSessionStart on the new session refreshes sessions and publishes state.
	return nil
}

func (s *codexRuntime) cmdExit(ctx sdk.Context) error {
	ctx.Shutdown()
	return nil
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
	if !s.cfg.IsApprovalPolicyAllowed(pol) {
		s.mu.Unlock()
		return sendCommandOutput(ctx, fmt.Sprintf("approval_policy '%s' is not permitted by requirements.toml.", pol))
	}
	s.cfg.ApprovalPolicy = pol
	s.mu.Unlock()
	_ = s.persistPigConfig()
	s.saveSessionState(ctx)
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
	if !s.cfg.IsSandboxModeAllowed(sb) {
		s.mu.Unlock()
		return sendCommandOutput(ctx, fmt.Sprintf("sandbox_mode '%s' is not permitted by requirements.toml.", sb))
	}
	s.cfg.SandboxMode = sb
	s.mu.Unlock()
	_ = s.persistPigConfig()
	s.saveSessionState(ctx)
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
	s.saveSessionState(ctx)
	s.publishState(ctx)
	return sendCommandOutput(ctx, fmt.Sprintf("Reasoning effort set to %s.", eff))
}

func (s *codexRuntime) cmdStatusline(ctx sdk.Context, args string) error {
	fields := strings.Fields(strings.ReplaceAll(args, ",", " "))
	if len(fields) == 0 {
		st := s.snapshotState()
		if ctx.HasUI() {
			active := make(map[string]bool, len(st.Statusline))
			for _, f := range st.Statusline {
				active[f] = true
			}
			type slItem struct {
				id   string
				desc string
			}
			catalog := []slItem{
				{"model-with-reasoning", "Current model name with reasoning level"},
				{"current-dir", "Current working directory"},
				{"thread-name", "Current thread name (omitted when unnamed)"},
				{"model", "Current model name"},
				{"reasoning", "Current reasoning level"},
				{"project-name", "Project name (omitted when unavailable)"},
				{"git-branch", "Current git branch name"},
				{"permissions", "Active permission profile or sandbox summary"},
				{"context-remaining", "Percentage of context window remaining"},
				{"codex-version", "Codex application version"},
				{"default", "Default status line"},
			}
			for _, mcpItem := range s.statuslineMCPItems() {
				catalog = append(catalog, slItem{id: mcpItem.id, desc: mcpItem.desc})
			}
			opts := make([]string, 0, len(catalog)+1)
			opts = append(opts, "[x] Use theme colors      Apply colors from the active /theme")
			for _, item := range catalog {
				mark := "[ ]"
				if active[item.id] {
					mark = "[x]"
				}
				opts = append(opts, fmt.Sprintf("%s %-20s  %s", mark, item.id, item.desc))
			}
			choice, ok, err := ctx.Select("Configure Status Line\nSelect which items to display in the status line.", opts)
			if err != nil || !ok {
				return nil
			}
			picked := strings.TrimSpace(fmt.Sprint(choice))
			for _, item := range catalog {
				if strings.Contains(picked, " "+item.id+" ") || strings.HasSuffix(picked, " "+item.id) {
					var next []string
					switch {
					case item.id == "default":
						next = DefaultStatusline()
					case active[item.id]:
						for _, f := range st.Statusline {
							if f != item.id {
								next = append(next, f)
							}
						}
					default:
						next = append(slices.Clone(st.Statusline), item.id)
					}
					if len(next) == 0 {
						next = DefaultStatusline()
					}
					s.mu.Lock()
					s.cfg.Statusline = next
					s.mu.Unlock()
					_ = s.persistPigConfig()
					s.saveSessionState(ctx)
					s.publishState(ctx)
					return sendCommandOutput(ctx, "Statusline updated: "+strings.Join(next, ", "))
				}
			}
			return nil
		}
		return sendCommandOutput(ctx, "Current statusline items: "+strings.Join(st.Statusline, ", "))
	}
	if len(fields) == 1 && strings.EqualFold(fields[0], "reset") {
		fields = DefaultStatusline()
	}
	validated, errMsg := validateStatuslineItems(fields)
	if errMsg != "" {
		return sendCommandOutput(ctx, "Invalid statusline: "+errMsg)
	}
	fields = validated
	s.mu.Lock()
	s.cfg.Statusline = fields
	s.mu.Unlock()
	_ = s.persistPigConfig()
	s.saveSessionState(ctx)
	s.publishState(ctx)
	return sendCommandOutput(ctx, "Statusline updated: "+strings.Join(fields, ", "))
}

func (s *codexRuntime) cmdTitle(ctx sdk.Context, args string) error {
	// Port of codex-rs/tui/src/bottom_pane/title_setup.rs:29-140.
	defaultTitle := []string{"activity", "thread-name", "project-name"}
	s.mu.RLock()
	cur := slices.Clone(s.cfg.TitleItems)
	s.mu.RUnlock()
	if len(cur) == 0 {
		cur = defaultTitle
	}
	fields := strings.Fields(strings.ReplaceAll(args, ",", " "))
	if len(fields) > 0 {
		if len(fields) == 1 && strings.EqualFold(fields[0], "reset") {
			fields = defaultTitle
		}
		s.mu.Lock()
		s.cfg.TitleItems = fields
		s.mu.Unlock()
		_ = s.persistPigConfig()
		return sendCommandOutput(ctx, "Terminal title updated: "+strings.Join(fields, ", "))
	}
	if !ctx.HasUI() {
		return sendCommandOutput(ctx, "Current terminal title items: "+strings.Join(cur, ", "))
	}
	active := make(map[string]bool, len(cur))
	for _, f := range cur {
		active[f] = true
	}
	catalog := []struct{ id, desc string }{
		{"activity", "Spinner while working, action-required message while blocked"},
		{"thread-name", "Current thread name (omitted when unnamed)"},
		{"project-name", "Project name (falls back to current directory name)"},
		{"app-name", "Codex app name"},
		{"current-dir", "Current working directory"},
		{"run-state", "Compact session run-state text (Ready, Working, Thinking)"},
		{"thread-title", "Current thread title, or thread identifier when unnamed"},
		{"git-branch", "Current Git branch (omitted when unavailable)"},
		{"context-remaining", "Percentage of context window remaining (omitted when unknown)"},
		{"context-used", "Percentage of context window used (omitted when unknown)"},
		{"codex-version", "Codex application version"},
		{"model", "Current model name"},
		{"model-with-reasoning", "Current model name with reasoning level"},
		{"reasoning", "Current reasoning level"},
	}
	opts := make([]string, 0, len(catalog))
	for _, item := range catalog {
		mark := "[ ]"
		if active[item.id] {
			mark = "[x]"
		}
		opts = append(opts, fmt.Sprintf("%s %-12s  %s", mark, item.id, item.desc))
	}
	choice, ok, err := ctx.Select("Configure Terminal Title\nSelect which items to display in the terminal title.", opts)
	if err != nil || !ok {
		return nil
	}
	picked := strings.TrimSpace(fmt.Sprint(choice))
	for _, item := range catalog {
		if strings.Contains(picked, " "+item.id+" ") || strings.HasSuffix(picked, " "+item.id) {
			var next []string
			if active[item.id] {
				for _, f := range cur {
					if f != item.id {
						next = append(next, f)
					}
				}
			} else {
				next = append(slices.Clone(cur), item.id)
			}
			if len(next) == 0 {
				next = defaultTitle
			}
			s.mu.Lock()
			s.cfg.TitleItems = next
			s.mu.Unlock()
			_ = s.persistPigConfig()
			return sendCommandOutput(ctx, "Terminal title updated: "+strings.Join(next, ", "))
		}
	}
	return nil
}

func (s *codexRuntime) cmdDebugConfig(ctx sdk.Context) error {
	s.mu.RLock()
	cfg := s.cfg
	s.mu.RUnlock()

	// Format mirrors codex-rs/tui/src/debug_config.rs:122-157, 390-396.
	var b strings.Builder
	b.WriteString("/debug-config\n\n")
	b.WriteString("Config layer stack (lowest precedence first):\n")
	if len(cfg.Layers) == 0 {
		b.WriteString("  <none>\n")
	} else {
		idx := 1
		for _, l := range cfg.Layers {
			if !l.Exists {
				continue
			}
			name := l.Name
			switch name {
			case "user-codex":
				name = "user"
			case "project-codex":
				name = "project"
			case "managed-codex":
				name = "legacy managed_config.toml"
			}
			state := "enabled"
			if l.Disabled {
				state = "disabled"
			}
			fmt.Fprintf(&b, "   %d. %s (%s) (%s)\n", idx, name, l.Path, state)
			if l.Warning != "" {
				fmt.Fprintf(&b, "      reason: %s\n", l.Warning)
			}
			idx++
		}
		if idx == 1 {
			b.WriteString("  <none>\n")
		}
	}
	b.WriteString("\nRequirements:\n")
	req := cfg.Requirements
	var reqLines []string
	if len(req.AllowedApprovalPolicies) > 0 {
		reqLines = append(reqLines, "  allowed_approval_policies: "+strings.Join(req.AllowedApprovalPolicies, ", "))
	}
	if len(req.AllowedSandboxModes) > 0 {
		reqLines = append(reqLines, "  allowed_sandbox_modes: "+strings.Join(req.AllowedSandboxModes, ", "))
	}
	if len(req.AllowedWebSearchModes) > 0 {
		reqLines = append(reqLines, "  allowed_web_search_modes: "+strings.Join(req.AllowedWebSearchModes, ", "))
	}
	if strings.TrimSpace(req.AdditionalDeveloperInstructions) != "" {
		reqLines = append(reqLines, "  additional_developer_instructions: present")
	}
	if req.EnforceResidency != "" {
		reqLines = append(reqLines, "  enforce_residency: "+req.EnforceResidency)
	}
	if req.HasRules {
		reqLines = append(reqLines, "  rules: configured")
	}
	if len(reqLines) == 0 {
		if req.Source != "" {
			fmt.Fprintf(&b, "  source: %s (no active restrictions)\n", req.Source)
		} else {
			b.WriteString("  <none>\n")
		}
	} else {
		if req.Source != "" {
			fmt.Fprintf(&b, "  source: %s\n", req.Source)
		}
		for _, rl := range reqLines {
			b.WriteString(rl)
			b.WriteByte('\n')
		}
	}
	if len(cfg.AgentsFiles) > 0 {
		b.WriteString("\nAGENTS.md files:\n")
		for _, f := range cfg.AgentsFiles {
			fmt.Fprintf(&b, "  - %s\n", f)
		}
	}
	return sendCommandOutput(ctx, strings.TrimRight(b.String(), "\n"))
}

// cmdConfig opens Codex's interactive Configuration panel
// (codex-rs/tui/src/config_panel/mod.rs:293-346, render.rs:424-464), backed by
// real sub-editors (/theme, /statusline, /title).
func (s *codexRuntime) cmdConfig(ctx sdk.Context, _ string) error {
	if !ctx.HasUI() {
		st := s.snapshotState()
		return sendCommandOutput(ctx, fmt.Sprintf("Configuration: model=%s effort=%s permissions=%s statusline=%s", st.Model, st.Effort, st.Permissions, strings.Join(st.Statusline, ",")))
	}
	themeLabel := "Automatic"
	opts := []string{
		fmt.Sprintf("%-22s  %-19s  %s", "Theme", themeLabel+" ›", "Choose a syntax color palette with a live preview"),
		fmt.Sprintf("%-22s  %-19s  %s", "Status line display", "Configure ›", "Choose and reorder the information below the composer"),
		fmt.Sprintf("%-22s  %-19s  %s", "Terminal title display", "Configure ›", "Choose and reorder the information in your terminal tab or window title"),
	}
	choice, ok, err := ctx.Select("Configuration\nChanges save automatically", opts)
	if err != nil || !ok {
		return nil
	}
	picked := strings.TrimSpace(fmt.Sprint(choice))
	switch {
	case strings.HasPrefix(picked, "Theme"):
		return s.cmdTheme(ctx, "")
	case strings.HasPrefix(picked, "Status line display"):
		return s.cmdStatusline(ctx, "")
	case strings.HasPrefix(picked, "Terminal title display"):
		return s.cmdTitle(ctx, "")
	}
	return nil
}

func (s *codexRuntime) cmdHelp(ctx sdk.Context) error {
	help := strings.Join([]string{
		"PiG-Codex Slash Commands:",
		"  /model                      Choose model and provider (built-in)",
		"  /presets [save|run|delete]  Run or save reusable prompt presets",
		"  /permissions [preset]       Choose permission preset (read-only | auto | full-access)",
		"  /experimental [enable|...]  Inspect or toggle experimental feature flags",
		"  /skills                     List discovered skills (including Codex plugin skills)",
		"  /hooks                      Inspect discovered hooks.json files (trust-gated)",
		"  /review [--effort E] [--verbosity V] [--reasoning-summary S] [target]",
		"                              Review changes (uncommitted | base <branch> | commit <sha> | custom)",
		"  /rename [name]              Rename the current thread",
		"  /new                        Start a new chat during a conversation",
		"  /archive [list|unarchive]   Archive the current session and start a new chat",
		"  /resume [id|new]            Alias for /takeover",
		"  /fork [prompt]              Fork the current chat",
		"  /worktree [list|switch|add] Inspect, switch, or create git worktrees",
		"  /init                       Generate an AGENTS.md contributor guide for this repository",
		"  /compact [instructions]     Summarize conversation to prevent hitting the context limit",
		"  /recap                      Summarize the current conversation now",
		"  /plan [toggle|on|off|clear] Toggle plan mode or show current plan steps",
		"  /goal [objective|clear]     Set or clear the persistent goal objective",
		"  /persistent [on|off|toggle] Toggle Persistent reasoning for this session",
		"  /agents                     Open the agent command center",
		"  /btw <question>             Ask an ephemeral side question (/side alias)",
		"  /copy                       Copy the last assistant response to clipboard",
		"  /export [path]              Export the conversation as markdown",
		"  /diff [git-diff-args]       Show untracked files and bounded git diff",
		"  /mention [path]             Insert @ or mention a workspace file",
		"  /status                     Show overview, configuration, and session status",
		"  /warnings [clear]           Show or clear active configuration/runtime warnings",
		"  /cd <path>                  Change working directory",
		"  /pwd                        Show current working directory (/cwd alias)",
		"  /debug-config               Show resolved config layers and provenance",
		"  /config                     Configure Codex preferences",
		"  /title [items|reset]        Configure terminal title items",
		"  /statusline [items|reset]   Configure statusline items",
		"  /theme [name]               Choose a syntax highlighting theme",
		"  /mcp                        Manage and inspect MCP servers (built-in)",
		"  /plugins                    List installed Codex plugins, skills, MCP servers, and commands",
		"  /rollout                    Print active rollout or session file path",
		"  /ps                         List running exec_command background sessions",
		"  /stop <id|all>              Terminate running exec_command session(s) (/clean alias)",
		"  /clear                      Start a fresh session",
		"  /quit                       Exit PiG-Codex cleanly (/exit alias)",
		"  /sessions                   List discovered Codex and PiG sessions + live write-back status",
		"  /takeover [id|new]          Take over a Codex session (with write-back) or switch PiG session",
		"  /approvals <policy>         Set approval policy (untrusted|on-failure|on-request|never)",
		"  /sandbox <mode>             Set sandbox mode (read-only|workspace-write|danger-full-access)",
		"  /effort <level>             Get or set reasoning effort (none|minimal|low|medium|high|xhigh|max)",
		"  /help                       Show this command reference",
	}, "\n")
	return sendCommandOutput(ctx, help)
}

func sendCommandOutput(ctx sdk.Context, text string) error {
	if ctx.HasUI() && !strings.Contains(text, "\n") {
		ctx.Notify(text, "info")
		return nil
	}
	_ = ctx.SendMessage("codex-output", text, true, sdk.SendMessageOptions{TriggerTurn: sdk.Bool(false)})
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
