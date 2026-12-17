package pigcodex

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pi-in-Go/PiG/extensions/sdk"
)

func canonicalJSON(t *testing.T, v any) []byte {
	t.Helper()
	// Go's encoding/json marshals map keys in deterministic lexicographical order.
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	out, err := json.MarshalIndent(generic, "", "  ")
	if err != nil {
		t.Fatalf("json.MarshalIndent: %v", err)
	}
	return out
}

// TestDeclaredToolsMatchPinnedUpstreamFixture verifies byte-for-byte after
// canonical JSON ordering that the extension's registered tool list, names,
// descriptions, exposures, constrained-sampling grammars, parameter schemas,
// and output schemas match the pinned upstream openai/codex@b5f14a17b3 fixture.
func TestDeclaredToolsMatchPinnedUpstreamFixture(t *testing.T) {
	rawFixture, err := os.ReadFile(filepath.Join("testdata", "upstream", "tools_default_family.json"))
	if err != nil {
		t.Fatalf("read pinned tools fixture: %v", err)
	}
	var fixture struct {
		UpstreamCommit string           `json:"upstream_commit"`
		Tools          []map[string]any `json:"tools"`
	}
	if err := json.Unmarshal(rawFixture, &fixture); err != nil {
		t.Fatalf("parse pinned tools fixture: %v", err)
	}

	rt := newCodexRuntime()
	defs := rt.DefaultToolDefinitions()

	gotTools := make([]map[string]any, 0, len(defs))
	for _, d := range defs {
		entry := map[string]any{
			"name":        d.Name,
			"description": d.Description,
		}
		if d.Exposure != "" && d.Exposure != sdk.ToolExposureDirect {
			entry["exposure"] = string(d.Exposure)
		}
		if cs, ok := d.ConstrainedSampling.(sdk.ConstrainedSampling); ok && cs.Type == "grammar" {
			entry["kind"] = "freeform"
			entry["constrained_sampling"] = map[string]any{
				"type":     cs.Type,
				"variants": cs.Variants,
			}
		} else {
			entry["kind"] = "function"
			entry["parameters"] = d.Parameters
			if d.OutputSchema != nil {
				entry["output_schema"] = d.OutputSchema
			}
		}
		gotTools = append(gotTools, entry)
	}

	if len(gotTools) != len(fixture.Tools) {
		t.Fatalf("tool count mismatch: got %d, want %d", len(gotTools), len(fixture.Tools))
	}

	wantBytes := canonicalJSON(t, fixture.Tools)
	gotBytes := canonicalJSON(t, gotTools)
	if !bytes.Equal(gotBytes, wantBytes) {
		for i := range fixture.Tools {
			w := canonicalJSON(t, fixture.Tools[i])
			g := canonicalJSON(t, gotTools[i])
			if !bytes.Equal(g, w) {
				t.Errorf("tool[%d] (%v) schema mismatch:\nGOT:\n%s\nWANT:\n%s", i, fixture.Tools[i]["name"], string(g), string(w))
			}
		}
		t.Fatalf("declared tools differ from pinned upstream fixture (%s)", fixture.UpstreamCommit)
	}
}

// TestPromptTemplatesMatchPinnedUpstreamFixtures compares every embedded Codex
// prompt template byte-for-byte against the pinned upstream source fixtures.
func TestPromptTemplatesMatchPinnedUpstreamFixtures(t *testing.T) {
	cases := []struct {
		name    string
		got     string
		fixture string
	}{
		{"base_instructions_default", BaseInstructionsDefaultTemplate, "base_instructions_default.md"},
		{"plan_mode", PlanModeTemplate, "plan.md"},
		{"default_mode", DefaultModeTemplate, "default.md"},
		{"sandbox_read_only", SandboxReadOnlyTemplate, "sandbox_read_only.md"},
		{"sandbox_workspace_write", SandboxWorkspaceWriteTemplate, "sandbox_workspace_write.md"},
		{"sandbox_danger_full_access", SandboxDangerFullAccessTemplate, "sandbox_danger_full_access.md"},
		{"approval_on_request", ApprovalOnRequestTemplate, "approval_on_request.md"},
		{"approval_on_request_rule_request_permission", ApprovalOnRequestPermRuleTemplate, "approval_on_request_rule_request_permission.md"},
		{"approval_unless_trusted", ApprovalUnlessTrustedTemplate, "approval_unless_trusted.md"},
		{"approval_never", ApprovalNeverTemplate, "approval_never.md"},
		{"approval_never_full_access", ApprovalNeverFullAccessTemplate, "approval_never_full_access.md"},
		{"approved_prefixes", ApprovedPrefixesTemplate, "approved_prefixes.md"},
		{"compact_prompt", CompactSummarizationPromptTemplate, "compact_prompt.md"},
		{"compact_summary_prefix", CompactSummaryPrefixTemplate, "compact_summary_prefix.md"},
		{"review_rubric", ReviewRubricTemplate, "review_rubric.md"},
		{"apply_patch_lark", ApplyPatchLarkGrammar, "apply_patch.lark"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join("testdata", "upstream", "prompts", tc.fixture))
			if err != nil {
				t.Fatalf("read fixture %s: %v", tc.fixture, err)
			}
			if tc.got != string(want) {
				t.Fatalf("prompt template %s differs from pinned upstream fixture (got %d bytes, want %d bytes)", tc.name, len(tc.got), len(want))
			}
		})
	}
}

func TestPromptAssemblyAndPlanModeContradictionFixed(t *testing.T) {
	rt := newCodexRuntime()
	rt.cwd = "/workspace/demo"
	rt.cfg.SandboxMode = SandboxWorkspaceWrite
	rt.cfg.ApprovalPolicy = ApprovalOnRequest
	rt.cfg.DeveloperInstructions = "Custom developer rule."
	rt.cfg.ManagedDeveloperInstructions = "Enterprise policy rule."
	rt.cfg.Requirements.AdditionalDeveloperInstructions = "Extra compliance rule."
	rt.agentsText = "Follow repo tests."

	// Default mode prompt assembly
	defaultPrompt := rt.buildPromptSection()
	for _, want := range []string{
		"You are Codex, an agent based on GPT-6.",
		"<permissions instructions>",
		"`sandbox_mode` is `workspace-write`",
		"# Escalation Requests",
		"The writable root is `/workspace/demo`.",
		"</permissions instructions>",
		"<collaboration_mode># Collaboration Mode: Default",
		"<managed_developer_instructions>",
		"Enterprise policy rule.",
		"Extra compliance rule.",
		"</managed_developer_instructions>",
		"<developer_instructions>\nCustom developer rule.\n</developer_instructions>",
		"<environment_context>",
		"<cwd>/workspace/demo</cwd>",
		"<filesystem><workspace_roots><root>/workspace/demo</root></workspace_roots>",
	} {
		if !strings.Contains(defaultPrompt, want) {
			t.Errorf("default prompt missing %q", want)
		}
	}
	// AGENTS.md is injected via user-role WorldState diff (before_agent_start message),
	// NOT in the system prompt section.
	if strings.Contains(defaultPrompt, "# AGENTS.md instructions") || strings.Contains(defaultPrompt, "Follow repo tests.") {
		t.Errorf("system prompt must not embed AGENTS.md user instructions")
	}
	agentsDiff1 := rt.nextAgentsUserInstructionsDiff()
	if !strings.Contains(agentsDiff1, "# AGENTS.md instructions for /workspace/demo") || !strings.Contains(agentsDiff1, "<INSTRUCTIONS>\nFollow repo tests.\n</INSTRUCTIONS>") {
		t.Fatalf("unexpected initial AGENTS.md WorldState diff: %q", agentsDiff1)
	}
	if agentsDiff2 := rt.nextAgentsUserInstructionsDiff(); agentsDiff2 != "" {
		t.Fatalf("expected empty AGENTS.md diff when unchanged, got %q", agentsDiff2)
	}

	// Plan mode prompt assembly — must match upstream Plan Mode and forbid update_plan.
	rt.planMode = true
	planPrompt := rt.buildPromptSection()
	if !strings.Contains(planPrompt, "<collaboration_mode># Plan Mode (Conversational)") {
		t.Fatalf("plan mode prompt missing upstream Plan Mode header")
	}
	if !strings.Contains(planPrompt, "<proposed_plan>") {
		t.Fatalf("plan mode prompt missing <proposed_plan> guidance")
	}
	if strings.Contains(planPrompt, "outline and update the plan via update_plan") {
		t.Fatalf("plan mode prompt still contains contradictory update_plan guidance")
	}

	// StripUpdatePlanInstructions removes checklist sections cleanly.
	stripped := StripUpdatePlanInstructions(PlanModeTemplate)
	if strings.Contains(stripped, "## Plan Mode vs update_plan tool") {
		t.Fatalf("StripUpdatePlanInstructions did not strip Plan Mode vs update_plan tool section")
	}
}

func TestUpdatePlanRejectedInPlanModeAndRequestUserInputModeGated(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home, ".pig", "agent"))
	ws := t.TempDir()
	h, cleanup := startExtensionHarness(t, ws)
	defer cleanup()
	h.sendRequest("ev-start", map[string]any{
		"method":     "event",
		"event":      "session_start",
		"handler_id": h.handlers["session_start"],
		"args":       map[string]any{},
	})

	// In Default mode: request_user_input must be rejected.
	ruiDefault := h.sendRequest("tool-rui-default", map[string]any{
		"method":       "tool_call",
		"tool":         "request_user_input",
		"tool_call_id": "tc-rui-def",
		"args": map[string]any{
			"questions": []map[string]any{{
				"id": "q1", "header": "H", "question": "Q?",
				"options": []map[string]any{{"label": "A", "description": "desc A"}},
			}},
		},
	})
	if isErr, _ := ruiDefault["is_error"].(bool); !isErr {
		t.Fatalf("expected request_user_input error in Default mode, got %+v", ruiDefault)
	}
	if content, _ := ruiDefault["content"].(string); !strings.Contains(content, "unavailable in Default mode") {
		t.Fatalf("unexpected Default mode error: %q", content)
	}

	// Enter Plan mode: update_plan must be rejected.
	h.sendRequest("cmd-plan-on", map[string]any{"method": "command", "tool": "plan", "args": "on"})
	upPlan := h.sendRequest("tool-update-plan", map[string]any{
		"method":       "tool_call",
		"tool":         "update_plan",
		"tool_call_id": "tc-up-plan",
		"args": map[string]any{
			"plan": []map[string]any{{"step": "x", "status": "pending"}},
		},
	})
	if isErr, _ := upPlan["is_error"].(bool); !isErr {
		t.Fatalf("expected update_plan error in Plan mode, got %+v", upPlan)
	}
}

func TestApprovalsChoicesSessionAndPrefixRulePersistence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home, ".pig", "agent"))
	ws := t.TempDir()
	h, cleanup := startExtensionHarness(t, ws)
	defer cleanup()
	h.sendRequest("ev-start", map[string]any{
		"method":     "event",
		"event":      "session_start",
		"handler_id": h.handlers["session_start"],
		"args":       map[string]any{},
	})

	// Switch to untrusted so non-read-only commands trigger approval.
	h.sendRequest("cmd-appr", map[string]any{"method": "command", "tool": "approvals", "args": "untrusted"})

	prefix := []string{"git", "pull"}
	prefixLabel := ApprovalPrefixOptionLabel(prefix)

	// 1. Choose prefix-rule persistence option via EventToolCall.
	h.mu.Lock()
	h.selectQueue = []any{prefixLabel}
	h.mu.Unlock()

	ev1 := h.sendRequest("ev-tc-1", map[string]any{
		"method":     "event",
		"event":      "tool_call",
		"handler_id": h.handlers["tool_call"],
		"args": map[string]any{
			"toolName": "exec_command",
			"input": map[string]any{
				"cmd":         "git pull origin main",
				"prefix_rule": []any{"git", "pull"},
			},
		},
	})
	if blocked, _ := ev1["block"].(bool); blocked {
		t.Fatalf("expected prefix-rule approval to allow command, got %+v", ev1)
	}

	// Verify rules file was written with upstream Starlark format (not ~/.codex/config.toml).
	rulesPath := DefaultPigRulesPath(ResolvePigConfigPath(home))
	rawRules, err := os.ReadFile(rulesPath)
	if err != nil {
		t.Fatalf("expected rules file at %s: %v", rulesPath, err)
	}
	wantRule := `prefix_rule(pattern=["git", "pull"], decision="allow")`
	if !strings.Contains(string(rawRules), wantRule) {
		t.Fatalf("rules file %q does not contain %q", string(rawRules), wantRule)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "config.toml")); err == nil {
		t.Fatalf("approvals must never create or mutate ~/.codex/config.toml")
	}

	// 2. Subsequent matching command is auto-approved without prompting (empty selectQueue).
	ev2 := h.sendRequest("ev-tc-2", map[string]any{
		"method":     "event",
		"event":      "tool_call",
		"handler_id": h.handlers["tool_call"],
		"args": map[string]any{
			"toolName": "exec_command",
			"input":    map[string]any{"cmd": "git pull --rebase"},
		},
	})
	if blocked, _ := ev2["block"].(bool); blocked {
		t.Fatalf("expected persisted prefix rule to auto-approve matching command, got %+v", ev2)
	}

	// 3. Session-scoped approval option ("Yes, and don't ask again for this command in this session").
	h.mu.Lock()
	h.selectQueue = []any{ApprovalOptYesDontAskSessionCmd}
	h.mu.Unlock()
	ev3 := h.sendRequest("ev-tc-3", map[string]any{
		"method":     "event",
		"event":      "tool_call",
		"handler_id": h.handlers["tool_call"],
		"args": map[string]any{
			"toolName": "exec_command",
			"input":    map[string]any{"cmd": "mkdir -p build"},
		},
	})
	if blocked, _ := ev3["block"].(bool); blocked {
		t.Fatalf("expected session approval to allow command, got %+v", ev3)
	}
	ev4 := h.sendRequest("ev-tc-4", map[string]any{
		"method":     "event",
		"event":      "tool_call",
		"handler_id": h.handlers["tool_call"],
		"args": map[string]any{
			"toolName": "exec_command",
			"input":    map[string]any{"cmd": "mkdir -p build"},
		},
	})
	if blocked, _ := ev4["block"].(bool); blocked {
		t.Fatalf("expected cached session approval to allow repeat command, got %+v", ev4)
	}

	// 4. Cancel option blocks execution.
	h.mu.Lock()
	h.selectQueue = []any{ApprovalOptNoTellCodexDifferently}
	h.mu.Unlock()
	ev5 := h.sendRequest("ev-tc-5", map[string]any{
		"method":     "event",
		"event":      "tool_call",
		"handler_id": h.handlers["tool_call"],
		"args": map[string]any{
			"toolName": "exec_command",
			"input":    map[string]any{"cmd": "touch denied.txt"},
		},
	})
	tcr, _ := ev5["_pigToolCallResult"].(map[string]any)
	if blocked, _ := tcr["block"].(bool); !blocked {
		t.Fatalf("expected cancel option to block command, got %+v", ev5)
	}
	if reason, _ := tcr["reason"].(string); !strings.Contains(reason, "user cancelled exec_command") {
		t.Fatalf("expected cancel reason, got %q", reason)
	}

	// 5. Patch approval with numbered "Yes, and don't ask again for these files" caches for session.
	h.mu.Lock()
	h.selectQueue = []any{"2. " + ApprovalOptYesDontAskSessionFiles}
	h.mu.Unlock()
	ev6 := h.sendRequest("ev-tc-6", map[string]any{
		"method":     "event",
		"event":      "tool_call",
		"handler_id": h.handlers["tool_call"],
		"args": map[string]any{
			"toolName": "apply_patch",
			"input":    map[string]any{"input": "*** Begin Patch\n*** Add File: a.txt\n+hi\n*** End Patch"},
		},
	})
	if tcr6, _ := ev6["_pigToolCallResult"].(map[string]any); tcr6 != nil {
		if blocked, _ := tcr6["block"].(bool); blocked {
			t.Fatalf("expected patch session approval to allow apply_patch, got %+v", ev6)
		}
	}
	// Subsequent apply_patch succeeds without prompting (empty selectQueue).
	ev7 := h.sendRequest("ev-tc-7", map[string]any{
		"method":     "event",
		"event":      "tool_call",
		"handler_id": h.handlers["tool_call"],
		"args": map[string]any{
			"toolName": "apply_patch",
			"input":    map[string]any{"input": "*** Begin Patch\n*** Add File: b.txt\n+hi\n*** End Patch"},
		},
	})
	if tcr7, _ := ev7["_pigToolCallResult"].(map[string]any); tcr7 != nil {
		if blocked, _ := tcr7["block"].(bool); blocked {
			t.Fatalf("expected cached patch approval to allow apply_patch, got %+v", ev7)
		}
	}
}

func TestSlashCommandsUpstreamOrderAndParityCommands(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home, ".pig", "agent"))
	ws := t.TempDir()
	subDir := filepath.Join(ws, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	h, cleanup := startExtensionHarness(t, ws)
	defer cleanup()
	h.sendRequest("ev-start", map[string]any{
		"method":     "event",
		"event":      "session_start",
		"handler_id": h.handlers["session_start"],
		"args":       map[string]any{},
	})

	// Check upstream presentation order for core commands.
	wantOrder := []string{
		"permissions", "skills", "review", "rename", "new", "resume", "fork",
		"init", "compact", "plan", "agents", "copy", "export", "diff", "status",
		"warnings", "cd", "pwd", "cwd", "debug-config", "statusline", "theme",
		"plugins", "quit", "exit", "rollout", "ps", "stop", "clean", "clear",
	}
	lastIdx := -1
	for _, want := range wantOrder {
		idx := -1
		for i, got := range h.commands {
			if got == want {
				idx = i
				break
			}
		}
		if idx < 0 {
			t.Fatalf("missing registered slash command /%s (have %v)", want, h.commands)
		}
		if idx <= lastIdx {
			t.Fatalf("command /%s at index %d violates upstream order (prev index %d)", want, idx, lastIdx)
		}
		lastIdx = idx
	}

	// /pwd and /cwd
	h.sendRequest("cmd-pwd", map[string]any{"method": "command", "tool": "pwd", "args": ""})
	if got := strings.TrimSpace(h.lastOutput()); got != "Current working directory: "+ws {
		t.Fatalf("expected /pwd=%q, got %q", "Current working directory: "+ws, got)
	}
	h.sendRequest("cmd-cd", map[string]any{"method": "command", "tool": "cd", "args": "sub"})
	h.sendRequest("cmd-cwd", map[string]any{"method": "command", "tool": "cwd", "args": ""})
	if got := strings.TrimSpace(h.lastOutput()); got != "Current working directory: "+subDir {
		t.Fatalf("expected /cwd=%q after /cd sub, got %q", "Current working directory: "+subDir, got)
	}

	// /clean alias for /stop
	h.sendRequest("cmd-clean", map[string]any{"method": "command", "tool": "clean", "args": ""})
	if !strings.Contains(h.lastOutput(), "Stopping all background terminals.") {
		t.Fatalf("unexpected /clean output: %q", h.lastOutput())
	}

	// /rollout
	h.sendRequest("cmd-rollout", map[string]any{"method": "command", "tool": "rollout", "args": ""})
	if strings.TrimSpace(h.lastOutput()) == "" {
		t.Fatalf("expected non-empty /rollout output")
	}

	// /agents
	h.sendRequest("cmd-agents", map[string]any{"method": "command", "tool": "agents", "args": ""})
	if !strings.Contains(h.lastOutput(), "Agent Command Center") {
		t.Fatalf("unexpected /agents output: %q", h.lastOutput())
	}
}

// TestAllTenDeclaredToolsEndToEnd exercises every one of the 10 declared tools
// through the registered tool_call RPC path, including real PTY allocation for
// exec_command(tty:true) + write_stdin, MCP resource tools through the SDK RPCs,
// request_permissions, request_user_input, apply_patch, update_plan, and view_image.
func TestAllTenDeclaredToolsEndToEnd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home, ".pig", "agent"))
	ws := t.TempDir()

	// Write a tiny valid 1x1 PNG for view_image.
	pngPath := filepath.Join(ws, "dot.png")
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
		0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
		0x42, 0x60, 0x82,
	}
	if err := os.WriteFile(pngPath, pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	h, cleanup := startExtensionHarness(t, ws)
	defer cleanup()

	h.sendRequest("ev-start", map[string]any{
		"method":     "event",
		"event":      "session_start",
		"handler_id": h.handlers["session_start"],
		"args":       map[string]any{},
	})

	// 1 & 2. exec_command with tty: true + write_stdin over a real PTY.
	// Follow upstream unified_exec protocol: poll with write_stdin(chars:"") until output/exit.
	ttyRes := h.sendRequest("t-exec-tty", map[string]any{
		"method":       "tool_call",
		"tool":         "exec_command",
		"tool_call_id": "tc-tty-1",
		"args": map[string]any{
			"cmd":           `test -t 0 && echo "IS_TTY=yes" || echo "IS_TTY=no"; read line; echo "PTY_GOT:$line"`,
			"shell":         "/bin/sh",
			"login":         false,
			"tty":           true,
			"yield_time_ms": 1000,
		},
	})
	if isErr, _ := ttyRes["is_error"].(bool); isErr {
		t.Fatalf("exec_command(tty:true) failed: %+v", ttyRes)
	}
	ttyDetails, _ := ttyRes["details"].(map[string]any)
	sidFloat, _ := ttyDetails["session_id"].(float64)
	if sidFloat <= 0 {
		t.Fatalf("expected running PTY session_id, got %+v", ttyDetails)
	}
	sid := int(sidFloat)
	ttyCombined, _ := ttyRes["content"].(string)
	pollDeadline := time.Now().Add(10 * time.Second)
	for i := 0; !strings.Contains(ttyCombined, "IS_TTY=yes") && time.Now().Before(pollDeadline); i++ {
		pr := h.sendRequest(fmt.Sprintf("t-tty-poll-%d", i), map[string]any{
			"method":       "tool_call",
			"tool":         "write_stdin",
			"tool_call_id": fmt.Sprintf("tc-tty-poll-%d", i),
			"args": map[string]any{
				"session_id":    sid,
				"chars":         "",
				"yield_time_ms": 1000,
			},
		})
		if c, _ := pr["content"].(string); c != "" {
			ttyCombined += "\n" + c
		}
	}
	if !strings.Contains(ttyCombined, "IS_TTY=yes") {
		t.Fatalf("expected real PTY (IS_TTY=yes), got %q", ttyCombined)
	}
	wsRes := h.sendRequest("t-write-stdin-tty", map[string]any{
		"method":       "tool_call",
		"tool":         "write_stdin",
		"tool_call_id": "tc-tty-2",
		"args": map[string]any{
			"session_id":    sid,
			"chars":         "hello-pty\n",
			"yield_time_ms": 1000,
		},
	})
	wsCombined, _ := wsRes["content"].(string)
	pollDeadline2 := time.Now().Add(10 * time.Second)
	for i := 0; !strings.Contains(wsCombined, "PTY_GOT:hello-pty") && time.Now().Before(pollDeadline2); i++ {
		pr := h.sendRequest(fmt.Sprintf("t-tty-poll2-%d", i), map[string]any{
			"method":       "tool_call",
			"tool":         "write_stdin",
			"tool_call_id": fmt.Sprintf("tc-tty-poll2-%d", i),
			"args": map[string]any{
				"session_id":    sid,
				"chars":         "",
				"yield_time_ms": 1000,
			},
		})
		if c, _ := pr["content"].(string); c != "" {
			wsCombined += "\n" + c
		}
		if d, _ := pr["details"].(map[string]any); d != nil {
			if running, ok := d["running"].(bool); ok && !running {
				break
			}
		}
	}
	if !strings.Contains(wsCombined, "PTY_GOT:hello-pty") {
		t.Fatalf("expected PTY_GOT:hello-pty from write_stdin, got %q", wsCombined)
	}
	// 3. list_mcp_resources (reaches PiG MCP host RPC mcp.listResources)
	lmr := h.sendRequest("t-lmr", map[string]any{
		"method":       "tool_call",
		"tool":         "list_mcp_resources",
		"tool_call_id": "tc-lmr",
		"args":         map[string]any{"server": "docs"},
	})
	if isErr, _ := lmr["is_error"].(bool); isErr {
		t.Fatalf("list_mcp_resources failed: %+v", lmr)
	}
	if c, _ := lmr["content"].(string); !strings.Contains(c, "docs://readme") {
		t.Fatalf("unexpected list_mcp_resources output: %q", c)
	}

	// 4. list_mcp_resource_templates (reaches mcp.listResourceTemplates)
	lmrt := h.sendRequest("t-lmrt", map[string]any{
		"method":       "tool_call",
		"tool":         "list_mcp_resource_templates",
		"tool_call_id": "tc-lmrt",
		"args":         map[string]any{"server": "docs"},
	})
	if isErr, _ := lmrt["is_error"].(bool); isErr {
		t.Fatalf("list_mcp_resource_templates failed: %+v", lmrt)
	}
	if c, _ := lmrt["content"].(string); !strings.Contains(c, "docs://{slug}") {
		t.Fatalf("unexpected list_mcp_resource_templates output: %q", c)
	}

	// 5. read_mcp_resource (reaches mcp.readResource)
	rmr := h.sendRequest("t-rmr", map[string]any{
		"method":       "tool_call",
		"tool":         "read_mcp_resource",
		"tool_call_id": "tc-rmr",
		"args":         map[string]any{"server": "docs", "uri": "docs://readme"},
	})
	if isErr, _ := rmr["is_error"].(bool); isErr {
		t.Fatalf("read_mcp_resource failed: %+v", rmr)
	}
	if c, _ := rmr["content"].(string); !strings.Contains(c, "hello from mcp resource") {
		t.Fatalf("unexpected read_mcp_resource output: %q", c)
	}

	// 6. update_plan (in Default mode)
	up := h.sendRequest("t-up", map[string]any{
		"method":       "tool_call",
		"tool":         "update_plan",
		"tool_call_id": "tc-up",
		"args": map[string]any{
			"plan": []map[string]any{{"step": "Verify tools", "status": "in_progress"}},
		},
	})
	if isErr, _ := up["is_error"].(bool); isErr {
		t.Fatalf("update_plan failed: %+v", up)
	}

	// 7. request_user_input (in Plan mode)
	h.sendRequest("cmd-plan-on", map[string]any{"method": "command", "tool": "plan", "args": "on"})
	h.mu.Lock()
	h.selectQueue = []any{"Yes (Recommended) — Proceed with test"}
	h.mu.Unlock()
	rui := h.sendRequest("t-rui", map[string]any{
		"method":       "tool_call",
		"tool":         "request_user_input",
		"tool_call_id": "tc-rui",
		"args": map[string]any{
			"questions": []map[string]any{{
				"id":       "confirm",
				"header":   "Confirm",
				"question": "Proceed?",
				"options": []map[string]any{
					{"label": "Yes (Recommended)", "description": "Proceed with test"},
					{"label": "No", "description": "Skip"},
				},
			}},
		},
	})
	if isErr, _ := rui["is_error"].(bool); isErr {
		t.Fatalf("request_user_input failed: %+v", rui)
	}
	if c, _ := rui["content"].(string); !strings.Contains(c, "Yes (Recommended)") {
		t.Fatalf("unexpected request_user_input output: %q", c)
	}
	h.sendRequest("cmd-plan-off", map[string]any{"method": "command", "tool": "plan", "args": "off"})

	// 8. request_permissions
	h.mu.Lock()
	h.selectQueue = []any{ApprovalOptPermGrantSession}
	h.mu.Unlock()
	rp := h.sendRequest("t-rp", map[string]any{
		"method":       "tool_call",
		"tool":         "request_permissions",
		"tool_call_id": "tc-rp",
		"args": map[string]any{
			"reason": "Need network access for package install",
			"permissions": map[string]any{
				"network": map[string]any{"enabled": true},
			},
		},
	})
	if isErr, _ := rp["is_error"].(bool); isErr {
		t.Fatalf("request_permissions failed: %+v", rp)
	}
	if c, _ := rp["content"].(string); !strings.Contains(c, `"scope":"session"`) || !strings.Contains(c, `"enabled":true`) {
		t.Fatalf("unexpected request_permissions output: %q", c)
	}

	// 9. apply_patch
	ap := h.sendRequest("t-ap", map[string]any{
		"method":       "tool_call",
		"tool":         "apply_patch",
		"tool_call_id": "tc-ap",
		"args": map[string]any{
			"input": "*** Begin Patch\n*** Add File: hello.txt\n+hello world\n*** End Patch",
		},
	})
	if isErr, _ := ap["is_error"].(bool); isErr {
		t.Fatalf("apply_patch failed: %+v", ap)
	}
	if raw, err := os.ReadFile(filepath.Join(ws, "hello.txt")); err != nil || string(raw) != "hello world\n" {
		t.Fatalf("apply_patch did not write file: err=%v got=%q", err, string(raw))
	}

	// 10. view_image
	vi := h.sendRequest("t-vi", map[string]any{
		"method":       "tool_call",
		"tool":         "view_image",
		"tool_call_id": "tc-vi",
		"args":         map[string]any{"path": "dot.png"},
	})
	if isErr, _ := vi["is_error"].(bool); isErr {
		t.Fatalf("view_image failed: %+v", vi)
	}
	if d, _ := vi["details"].(map[string]any); !strings.HasPrefix(fmt.Sprint(d["image_url"]), "data:image/png;base64,") {
		t.Fatalf("expected data:image/png;base64,... in view_image details, got %+v", d)
	}
}

// TestApplyPatchReadOnlyExplicitGrantSafety verifies that apply_patch under
// read-only + on-request ONLY upgrades to workspace-write when EventToolCall
// recorded an explicit approval grant, consumes single-use grants, honors
// session grants, blocks direct un-gated tool invocations, blocks on decline
// or missing UI, refuses outside-workspace paths even when approved, and
// keeps edit/write denied under read-only.
func TestApplyPatchReadOnlyExplicitGrantSafety(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home, ".pig", "agent"))
	ws := t.TempDir()

	h, cleanup := startExtensionHarness(t, ws)
	defer cleanup()

	// Set read-only + on-request via /permissions read-only.
	h.sendRequest("cmd-ro", map[string]any{
		"method": "command",
		"tool":   "permissions",
		"args":   "read-only",
	})

	addPatch := "*** Begin Patch\n*** Add File: inside.txt\n+ok\n*** End Patch"
	outsidePatch := "*** Begin Patch\n*** Add File: ../escape.txt\n+bad\n*** End Patch"
	toolCallHandlerID := h.handlers[sdk.EventToolCall]
	unwrapBlock := func(res map[string]any) (bool, string) {
		if inner, ok := res["_pigToolCallResult"].(map[string]any); ok {
			b, _ := inner["block"].(bool)
			return b, fmt.Sprint(inner["reason"])
		}
		b, _ := res["block"].(bool)
		return b, fmt.Sprint(res["reason"])
	}

	// 1. Direct tool invocation without EventToolCall gate MUST be blocked by read-only.
	direct := h.sendRequest("direct-ro", map[string]any{
		"method":       "tool_call",
		"tool":         "apply_patch",
		"tool_call_id": "tc-direct",
		"args":         map[string]any{"input": addPatch},
	})
	if isErr, _ := direct["is_error"].(bool); !isErr || !strings.Contains(fmt.Sprint(direct["content"]), "read-only") {
		t.Fatalf("expected direct un-gated apply_patch in read-only to fail, got %+v", direct)
	}
	if _, err := os.Stat(filepath.Join(ws, "inside.txt")); !os.IsNotExist(err) {
		t.Fatalf("inside.txt must not exist after un-gated read-only call")
	}

	// 2. edit / write remain denied under read-only.
	for _, toolName := range []string{"edit", "write"} {
		v := EvaluateToolCall(ApprovalOnRequest, SandboxReadOnly, toolName, map[string]any{"path": "a.txt"})
		if v.Decision != DecisionDeny {
			t.Fatalf("expected %s under read-only to be DecisionDeny, got %+v", toolName, v)
		}
	}

	// 3. No UI -> EventToolCall blocks in headless mode (hasUI=false).
	hHeadless, cleanupHeadless := startExtensionHarnessMode(t, ws, "rpc", false)
	defer cleanupHeadless()
	hHeadless.sendRequest("cmd-ro-hl", map[string]any{
		"method": "command",
		"tool":   "permissions",
		"args":   "read-only",
	})
	noUI := hHeadless.sendRequest("ev-noui", map[string]any{
		"method":     "event",
		"event":      sdk.EventToolCall,
		"handler_id": hHeadless.handlers[sdk.EventToolCall],
		"args": map[string]any{
			"toolName":   "apply_patch",
			"toolCallId": "tc-noui",
			"input":      map[string]any{"input": addPatch},
		},
	})
	if blocked, reason := unwrapBlock(noUI); !blocked || !strings.Contains(reason, "no interactive UI") {
		t.Fatalf("expected apply_patch in read-only without UI to block, got %+v", noUI)
	}
	// 4. Declined -> EventToolCall blocks and no grant is recorded.
	h.mu.Lock()
	h.selectQueue = []any{"3. " + ApprovalOptNoTellCodexDifferently + " (esc)"}
	h.mu.Unlock()
	declined := h.sendRequest("ev-decline", map[string]any{
		"method":     "event",
		"event":      sdk.EventToolCall,
		"handler_id": toolCallHandlerID,
		"args": map[string]any{
			"toolName":   "apply_patch",
			"toolCallId": "tc-decline",
			"input":      map[string]any{"input": addPatch},
		},
	})
	if blocked, _ := unwrapBlock(declined); !blocked {
		t.Fatalf("expected declined apply_patch to block, got %+v", declined)
	}

	// 5. Approved once -> applies inside workspace, then grant is consumed so a second direct call is blocked.
	h.mu.Lock()
	h.selectQueue = []any{"1. " + ApprovalOptYesProceed + " (y)"}
	h.mu.Unlock()
	approved := h.sendRequest("ev-ok-1", map[string]any{
		"method":     "event",
		"event":      sdk.EventToolCall,
		"handler_id": toolCallHandlerID,
		"args": map[string]any{
			"toolName":   "apply_patch",
			"toolCallId": "tc-ok-1",
			"input":      map[string]any{"input": addPatch},
		},
	})
	if blocked, _ := unwrapBlock(approved); blocked {
		t.Fatalf("expected approved apply_patch gate to allow, got %+v", approved)
	}
	applied := h.sendRequest("apply-ok-1", map[string]any{
		"method":       "tool_call",
		"tool":         "apply_patch",
		"tool_call_id": "tc-ok-1",
		"args":         map[string]any{"input": addPatch},
	})
	if isErr, _ := applied["is_error"].(bool); isErr {
		t.Fatalf("expected approved apply_patch to succeed inside workspace, got %+v", applied)
	}
	if raw, err := os.ReadFile(filepath.Join(ws, "inside.txt")); err != nil || string(raw) != "ok\n" {
		t.Fatalf("inside.txt missing or wrong content: err=%v got=%q", err, string(raw))
	}
	// Second direct call with same patch and no new gate MUST be blocked (grant consumed).
	second := h.sendRequest("apply-ok-2", map[string]any{
		"method":       "tool_call",
		"tool":         "apply_patch",
		"tool_call_id": "tc-ok-2",
		"args":         map[string]any{"input": addPatch},
	})
	if isErr, _ := second["is_error"].(bool); !isErr || !strings.Contains(fmt.Sprint(second["content"]), "read-only") {
		t.Fatalf("expected second un-gated apply_patch to be blocked after single-use grant consumption, got %+v", second)
	}

	// 6. Outside-workspace path requires approval, and once explicitly approved, applies
	// (matching upstream codex-rs/core/src/safety.rs:123 + tools/runtimes/apply_patch.rs).
	h.mu.Lock()
	h.selectQueue = []any{"1. " + ApprovalOptYesProceed + " (y)"}
	h.mu.Unlock()
	approvedOut := h.sendRequest("ev-out", map[string]any{
		"method":     "event",
		"event":      sdk.EventToolCall,
		"handler_id": toolCallHandlerID,
		"args": map[string]any{
			"toolName":   "apply_patch",
			"toolCallId": "tc-out",
			"input":      map[string]any{"input": outsidePatch},
		},
	})
	if blocked, _ := unwrapBlock(approvedOut); blocked {
		t.Fatalf("expected gate to allow explicitly approved outside-workspace patch, got %+v", approvedOut)
	}
	outsideRes := h.sendRequest("apply-out", map[string]any{
		"method":       "tool_call",
		"tool":         "apply_patch",
		"tool_call_id": "tc-out",
		"args":         map[string]any{"input": outsidePatch},
	})
	if isErr, _ := outsideRes["is_error"].(bool); isErr {
		t.Fatalf("expected explicitly approved outside-workspace patch to apply, got %+v", outsideRes)
	}
	outsideDisk := filepath.Clean(filepath.Join(ws, "../escape.txt"))
	if _, err := os.Stat(outsideDisk); err != nil {
		t.Fatalf("expected approved outside-workspace file %s to exist on disk: %v", outsideDisk, err)
	}
	_ = os.Remove(outsideDisk)
	// 7. Per-file session grant ("Yes, and don't ask again for these files"):
	// approve a.txt for session -> subsequent patch to a.txt passes without prompting;
	// patch to a.txt + b.txt prompts; direct un-gated patch to b.txt is refused;
	// move from approved a.txt to unapproved c.txt prompts.
	addA := "*** Begin Patch\n*** Add File: a.txt\n+one\n*** End Patch"
	updateA := "*** Begin Patch\n*** Update File: a.txt\n@@\n-one\n+two\n*** End Patch"
	patchAB := "*** Begin Patch\n*** Update File: a.txt\n@@\n-two\n+three\n*** Add File: b.txt\n+bee\n*** End Patch"
	addB := "*** Begin Patch\n*** Add File: b.txt\n+bee\n*** End Patch"
	moveAC := "*** Begin Patch\n*** Update File: a.txt\n*** Move to: c.txt\n@@\n-two\n+moved\n*** End Patch"

	h.mu.Lock()
	h.selectQueue = []any{"2. " + ApprovalOptYesDontAskSessionFiles + " (a)"}
	h.mu.Unlock()
	sessApprovedA := h.sendRequest("ev-sess-a", map[string]any{
		"method":     "event",
		"event":      sdk.EventToolCall,
		"handler_id": toolCallHandlerID,
		"args": map[string]any{
			"toolName":   "apply_patch",
			"toolCallId": "tc-sess-a",
			"input":      map[string]any{"input": addA},
		},
	})
	if blocked, _ := unwrapBlock(sessApprovedA); blocked {
		t.Fatalf("expected session approval on a.txt to allow, got %+v", sessApprovedA)
	}
	resA1 := h.sendRequest("apply-sess-a1", map[string]any{
		"method":       "tool_call",
		"tool":         "apply_patch",
		"tool_call_id": "tc-sess-a",
		"args":         map[string]any{"input": addA},
	})
	if isErr, _ := resA1["is_error"].(bool); isErr {
		t.Fatalf("expected session-approved a.txt apply_patch to succeed, got %+v", resA1)
	}

	// Subsequent patch to a.txt passes WITHOUT prompting (queue a cancel to prove no prompt fires).
	h.mu.Lock()
	h.selectQueue = []any{"3. " + ApprovalOptNoTellCodexDifferently + " (esc)"}
	h.mu.Unlock()
	sessA2 := h.sendRequest("ev-sess-a2", map[string]any{
		"method":     "event",
		"event":      sdk.EventToolCall,
		"handler_id": toolCallHandlerID,
		"args": map[string]any{
			"toolName":   "apply_patch",
			"toolCallId": "tc-sess-a2",
			"input":      map[string]any{"input": updateA},
		},
	})
	if blocked, _ := unwrapBlock(sessA2); blocked {
		t.Fatalf("expected second patch to approved a.txt to skip prompt, got %+v", sessA2)
	}
	resA2 := h.sendRequest("apply-sess-a2", map[string]any{
		"method":       "tool_call",
		"tool":         "apply_patch",
		"tool_call_id": "tc-sess-a2",
		"args":         map[string]any{"input": updateA},
	})
	if isErr, _ := resA2["is_error"].(bool); isErr {
		t.Fatalf("expected second patch to approved a.txt to succeed, got %+v", resA2)
	}

	// Patch touching a.txt AND unapproved b.txt MUST prompt (consumes the queued cancel -> blocked).
	abRes := h.sendRequest("ev-sess-ab", map[string]any{
		"method":     "event",
		"event":      sdk.EventToolCall,
		"handler_id": toolCallHandlerID,
		"args": map[string]any{
			"toolName":   "apply_patch",
			"toolCallId": "tc-sess-ab",
			"input":      map[string]any{"input": patchAB},
		},
	})
	if blocked, _ := unwrapBlock(abRes); !blocked {
		t.Fatalf("expected patch touching a.txt + unapproved b.txt to prompt and block on cancel, got %+v", abRes)
	}

	// Direct un-gated patch to unapproved b.txt under read-only MUST be refused.
	directB := h.sendRequest("apply-direct-b", map[string]any{
		"method":       "tool_call",
		"tool":         "apply_patch",
		"tool_call_id": "tc-direct-b",
		"args":         map[string]any{"input": addB},
	})
	if isErr, _ := directB["is_error"].(bool); !isErr || !strings.Contains(fmt.Sprint(directB["content"]), "read-only") {
		t.Fatalf("expected direct un-gated patch to unapproved b.txt to be refused, got %+v", directB)
	}

	// Move from approved a.txt to unapproved c.txt MUST prompt (blocked on cancel).
	h.mu.Lock()
	h.selectQueue = []any{"3. " + ApprovalOptNoTellCodexDifferently + " (esc)"}
	h.mu.Unlock()
	moveRes := h.sendRequest("ev-move-ac", map[string]any{
		"method":     "event",
		"event":      sdk.EventToolCall,
		"handler_id": toolCallHandlerID,
		"args": map[string]any{
			"toolName":   "apply_patch",
			"toolCallId": "tc-move-ac",
			"input":      map[string]any{"input": moveAC},
		},
	})
	if blocked, _ := unwrapBlock(moveRes); !blocked {
		t.Fatalf("expected move from approved a.txt to unapproved c.txt to prompt and block on cancel, got %+v", moveRes)
	}

	// 8. /new and EventSessionBeforeSwitch clear per-file session patch approvals.
	h.sendRequest("cmd-new-reset", map[string]any{
		"method": "command",
		"tool":   "new",
		"args":   "",
	})
	afterNew := h.sendRequest("apply-after-new", map[string]any{
		"method":       "tool_call",
		"tool":         "apply_patch",
		"tool_call_id": "tc-after-new",
		"args":         map[string]any{"input": updateA},
	})
	if isErr, _ := afterNew["is_error"].(bool); !isErr || !strings.Contains(fmt.Sprint(afterNew["content"]), "read-only") {
		t.Fatalf("expected /new to clear per-file session patch approval, got %+v", afterNew)
	}
	// Re-grant session patch approval on a.txt, then fire EventSessionBeforeSwitch and verify it clears.
	h.mu.Lock()
	h.selectQueue = []any{"2. " + ApprovalOptYesDontAskSessionFiles + " (a)"}
	h.mu.Unlock()
	_ = h.sendRequest("ev-sess-regrant", map[string]any{
		"method":     "event",
		"event":      sdk.EventToolCall,
		"handler_id": toolCallHandlerID,
		"args": map[string]any{
			"toolName":   "apply_patch",
			"toolCallId": "tc-sess-regrant",
			"input":      map[string]any{"input": updateA},
		},
	})
	_ = h.sendRequest("ev-before-switch", map[string]any{
		"method":     "event",
		"event":      sdk.EventSessionBeforeSwitch,
		"handler_id": h.handlers[sdk.EventSessionBeforeSwitch],
		"args":       map[string]any{},
	})
	afterSwitch := h.sendRequest("apply-after-switch", map[string]any{
		"method":       "tool_call",
		"tool":         "apply_patch",
		"tool_call_id": "tc-after-switch",
		"args":         map[string]any{"input": updateA},
	})
	if isErr, _ := afterSwitch["is_error"].(bool); !isErr || !strings.Contains(fmt.Sprint(afterSwitch["content"]), "read-only") {
		t.Fatalf("expected EventSessionBeforeSwitch to clear per-file session patch approval, got %+v", afterSwitch)
	}
}

// TestExecSessionApprovalKeyScoping verifies that session exec approvals are
// scoped to UnifiedExecApprovalKey (canonicalized command, resolved cwd, tty,
// sandbox_permissions, additional_permissions) matching upstream approvals.rs:287-303.
func TestExecSessionApprovalKeyScoping(t *testing.T) {
	ws := t.TempDir()
	dirA := filepath.Join(ws, "dirA")
	dirB := filepath.Join(ws, "dirB")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirB, 0o755); err != nil {
		t.Fatal(err)
	}

	store := newApprovalStore()
	cmd := "rm -rf build"

	keyA := BuildExecApprovalKey(dirA, cmd, map[string]any{"cmd": cmd, "tty": false})
	store.approveCommandForSession(keyA)

	// 1. Identical request in dirA -> approved.
	if !store.isCommandApproved(BuildExecApprovalKey(dirA, "  rm   -rf   build ", map[string]any{"cmd": cmd, "tty": false})) {
		t.Fatalf("expected identical canonical request in same cwd to be approved")
	}
	// 2. Same command in another cwd (dirB) -> MUST prompt (not approved).
	if store.isCommandApproved(BuildExecApprovalKey(dirB, cmd, map[string]any{"cmd": cmd, "tty": false})) {
		t.Fatalf("expected same command in different cwd to NOT be approved")
	}
	// 3. Same command in dirA with sandbox_permissions=require_escalated -> MUST prompt.
	if store.isCommandApproved(BuildExecApprovalKey(dirA, cmd, map[string]any{"cmd": cmd, "sandbox_permissions": "require_escalated"})) {
		t.Fatalf("expected same command with require_escalated to NOT be approved")
	}
	// 4. Same command in dirA with tty=true -> MUST prompt.
	if store.isCommandApproved(BuildExecApprovalKey(dirA, cmd, map[string]any{"cmd": cmd, "tty": true})) {
		t.Fatalf("expected same command with tty=true to NOT be approved")
	}
	// 5. Same command in dirA with additional_permissions -> MUST prompt.
	if store.isCommandApproved(BuildExecApprovalKey(dirA, cmd, map[string]any{"cmd": cmd, "additional_permissions": map[string]any{"network": map[string]any{"enabled": true}}})) {
		t.Fatalf("expected same command with additional_permissions to NOT be approved")
	}

	// 6. End-to-end through EventToolCall gate under untrusted policy:
	// approve for session in dirA, verify identical dirA skips prompt, dirB prompts, require_escalated prompts.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home, ".pig", "agent"))
	h, cleanup := startExtensionHarness(t, ws)
	defer cleanup()
	h.sendRequest("cmd-untrusted", map[string]any{"method": "command", "tool": "approvals", "args": "untrusted"})
	toolCallHandlerID := h.handlers[sdk.EventToolCall]
	unwrapBlock := func(res map[string]any) bool {
		if inner, ok := res["_pigToolCallResult"].(map[string]any); ok {
			b, _ := inner["block"].(bool)
			return b
		}
		b, _ := res["block"].(bool)
		return b
	}

	// Approve for session in dirA.
	h.mu.Lock()
	h.selectQueue = []any{"2. " + ApprovalOptYesDontAskSessionCmd + " (a)"}
	h.mu.Unlock()
	ev1 := h.sendRequest("ev-exec-a1", map[string]any{
		"method":     "event",
		"event":      sdk.EventToolCall,
		"handler_id": toolCallHandlerID,
		"args": map[string]any{
			"toolName": "exec_command",
			"input":    map[string]any{"cmd": "touch build.out", "workdir": "dirA"},
		},
	})
	if unwrapBlock(ev1) {
		t.Fatalf("expected session approval in dirA to allow, got %+v", ev1)
	}

	// Identical request in dirA skips prompt (queue cancel to prove no prompt fires).
	h.mu.Lock()
	h.selectQueue = []any{"3. " + ApprovalOptNoTellCodexDifferently + " (esc)"}
	h.mu.Unlock()
	ev2 := h.sendRequest("ev-exec-a2", map[string]any{
		"method":     "event",
		"event":      sdk.EventToolCall,
		"handler_id": toolCallHandlerID,
		"args": map[string]any{
			"toolName": "exec_command",
			"input":    map[string]any{"cmd": "touch build.out", "workdir": "dirA"},
		},
	})
	if unwrapBlock(ev2) {
		t.Fatalf("expected identical request in dirA to skip prompt, got %+v", ev2)
	}

	// Same command in dirB MUST prompt (consumes queued cancel -> blocked).
	ev3 := h.sendRequest("ev-exec-b", map[string]any{
		"method":     "event",
		"event":      sdk.EventToolCall,
		"handler_id": toolCallHandlerID,
		"args": map[string]any{
			"toolName": "exec_command",
			"input":    map[string]any{"cmd": "touch build.out", "workdir": "dirB"},
		},
	})
	if !unwrapBlock(ev3) {
		t.Fatalf("expected same command in dirB to prompt and block on cancel, got %+v", ev3)
	}

	// Same command in dirA with require_escalated MUST prompt (queue cancel -> blocked).
	h.mu.Lock()
	h.selectQueue = []any{"3. " + ApprovalOptNoTellCodexDifferently + " (esc)"}
	h.mu.Unlock()
	ev4 := h.sendRequest("ev-exec-esc", map[string]any{
		"method":     "event",
		"event":      sdk.EventToolCall,
		"handler_id": toolCallHandlerID,
		"args": map[string]any{
			"toolName": "exec_command",
			"input":    map[string]any{"cmd": "touch build.out", "workdir": "dirA", "sandbox_permissions": "require_escalated"},
		},
	})
	if !unwrapBlock(ev4) {
		t.Fatalf("expected same command with require_escalated to prompt and block on cancel, got %+v", ev4)
	}
}

// TestUpstreamSafetyAndPolicyCorpus runs upstream's dangerous-command corpus from
// codex-rs/shell-command/src/command_safety/is_dangerous_command.rs, quoting/wrapper
// spellings, and the safe/read-only auto-approve table through IsDangerousCommand,
// IsReadOnlyCommand, and EvaluateShellCommand.
func TestUpstreamSafetyAndPolicyCorpus(t *testing.T) {
	// 1. Upstream dangerous corpus (29 cases: 15 upstream is_dangerous_command.rs + 7 wrapper/destructive + 7 non-forced/quoted false).
	dangerousCases := []struct {
		cmd  string
		want bool
	}{
		// Upstream is_dangerous_command.rs: forced rm & wrappers (15 true)
		{"rm -rf /", true},
		{"rm -f /", true},
		{"/bin/rm -fr /tmp/example", true},
		{"rm -r -f /tmp/example", true},
		{"rm --force /tmp/example", true},
		{"rm /tmp/example -f", true},
		{"sudo rm -rf /tmp/example", true},
		{"env TARGET=/tmp/example rm -rf /tmp/example", true},
		{"printf x | rm -rf /tmp/example", true},
		{"if test -d /tmp/example; then rm --force /tmp/example; fi", true},
		{`rm -rf "$TARGET" >/dev/null`, true},
		{`for target in /tmp/a /tmp/b; do rm -r -f "$target"; done`, true},
		{`echo "$(rm -rf /tmp/example)"`, true},
		{`bash -c 'rm -rf /tmp/example'`, true},
		{`trap 'rm -rf /tmp/example' EXIT`, true},
		// Wrapper/quoting/destructive spellings that regexes miss
		{`\rm -rf /tmp/example`, true},
		{`command rm -f /tmp/example`, true},
		{`xargs rm -f`, true},
		{`find . -delete`, true},
		{`find . -exec rm -rf {} +`, true},
		{`git clean -fdx`, true},
		{`env env env env env env env env env rm -rf /tmp/example`, true},
		// Upstream is_dangerous_command.rs: non-forced or quoted literal strings (7 false)
		{"rm -r /tmp/example", false},
		{"rm -- -f", false},
		{"bash -lc \"echo 'rm -rf /tmp/example'\"", false},
		{"echo 'rm -rf /tmp/example'", false},
		{"cmd=rm; $cmd -rf /tmp/example", false},
		{"env TARGET=/tmp/example rm -r /tmp/example", false},
		{"trap 'echo rm -rf /tmp/example' EXIT", false},
	}
	for _, tc := range dangerousCases {
		got, reason := IsDangerousCommand(tc.cmd)
		if got != tc.want {
			t.Errorf("IsDangerousCommand(%q) = (%v, %q), want %v", tc.cmd, got, reason, tc.want)
		}
		if tc.want {
			v := EvaluateShellCommand(ApprovalOnRequest, SandboxWorkspaceWrite, tc.cmd)
			if v.Decision != DecisionPrompt {
				t.Errorf("EvaluateShellCommand(on-request, workspace-write, %q) = %+v, want DecisionPrompt", tc.cmd, v)
			}
			vRO := EvaluateShellCommand(ApprovalOnRequest, SandboxReadOnly, tc.cmd)
			if vRO.Decision != DecisionDeny {
				t.Errorf("EvaluateShellCommand(on-request, read-only, %q) = %+v, want DecisionDeny", tc.cmd, vRO)
			}
		}
	}

	// 2. Safe / read-only auto-approve table (30 cases: 13 safe + 17 unsafe flags/mutations).
	safeCases := []struct {
		cmd  string
		want bool
	}{
		// Safe read-only commands
		{"ls -la", true},
		{"pwd", true},
		{"cat README.md", true},
		{"head -n 20 main.go", true},
		{"rg foo src/", true},
		{"fd main", true},
		{"find . -name '*.go'", true},
		{"sed -n '1,10p' README.md", true},
		{"git status", true},
		{"git diff", true},
		{"git log -n 5", true},
		{"git branch -a", true},
		{"git -C /tmp status", true},
		// Unsafe flags on otherwise-safe programs
		{"rg --pre=sh pattern file", false},
		{"rg --pre sh pattern file", false},
		{"rg --pre{=,=sh} pattern file", false},
		{"fd -x rm {}", false},
		{"fd --exec rm {}", false},
		{"find . -delete", false},
		{"find . -exec rm {} +", false},
		{"find . -execdir sh -c true {} +", false},
		{"sed -i 's/a/b/' file.txt", false},
		{"sed --in-place 's/a/b/' file.txt", false},
		{"git -c core.pager=sh log", false},
		{"git branch -D feat", false},
		{"git branch new-branch", false},
		{"git checkout main", false},
		{"echo hi > out.txt", false},
		{"ls && rm -f a", false},
		{"truncate -s 0 file.txt", false},
	}
	for _, tc := range safeCases {
		got := IsReadOnlyCommand(tc.cmd)
		if got != tc.want {
			t.Errorf("IsReadOnlyCommand(%q) = %v, want %v", tc.cmd, got, tc.want)
		}
		// Upstream exec_policy.rs:913-917 prompts for ALL unmatched commands under untrusted.
		v := EvaluateShellCommand(ApprovalUntrusted, SandboxWorkspaceWrite, tc.cmd)
		if v.Decision != DecisionPrompt {
			t.Errorf("EvaluateShellCommand(untrusted, workspace-write, %q) = %+v, want prompt", tc.cmd, v)
		}
	}
}

// TestCodexHomeReadOnlyDuringApprovals verifies that running exec prefix-rule
// approvals and config saves with CODEX_HOME pointed at a temp directory NEVER
// creates or modifies any file under CODEX_HOME.
func TestCodexHomeReadOnlyDuringApprovals(t *testing.T) {
	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	if err := os.MkdirAll(filepath.Join(codexHome, "rules"), 0o755); err != nil {
		t.Fatal(err)
	}
	origRule := "prefix_rule(pattern=[\"git\", \"status\"], decision=\"allow\")\n"
	if err := os.WriteFile(filepath.Join(codexHome, "rules", "default.rules"), []byte(origRule), 0o600); err != nil {
		t.Fatal(err)
	}
	origCfg := "approval_policy = \"untrusted\"\n"
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(origCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	snapshotTree := func(root string) map[string]string {
		out := map[string]string{}
		_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			if info.IsDir() {
				out[rel] = "<dir>"
			} else {
				raw, _ := os.ReadFile(p)
				out[rel] = string(raw)
			}
			return nil
		})
		return out
	}
	before := snapshotTree(codexHome)

	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home, ".pig", "agent"))
	ws := t.TempDir()
	h, cleanup := startExtensionHarness(t, ws)
	defer cleanup()

	h.sendRequest("ev-start-ro", map[string]any{
		"method":     "event",
		"event":      sdk.EventSessionStart,
		"handler_id": h.handlers[sdk.EventSessionStart],
		"args":       map[string]any{},
	})
	// Trigger prefix-rule persistence via EventToolCall under untrusted policy.
	h.mu.Lock()
	h.selectQueue = []any{"2. " + ApprovalPrefixOptionLabel([]string{"cargo", "test"}) + " (p)"}
	h.mu.Unlock()
	_ = h.sendRequest("ev-prefix-save", map[string]any{
		"method":     "event",
		"event":      sdk.EventToolCall,
		"handler_id": h.handlers[sdk.EventToolCall],
		"args": map[string]any{
			"toolName": "exec_command",
			"input":    map[string]any{"cmd": "cargo test --all", "prefix_rule": []any{"cargo", "test"}},
		},
	})
	// Also mutate settings via /effort and /permissions.
	h.sendRequest("cmd-eff", map[string]any{"method": "command", "tool": "effort", "args": "high"})
	h.sendRequest("cmd-perm", map[string]any{"method": "command", "tool": "permissions", "args": "full-auto"})

	after := snapshotTree(codexHome)
	if len(before) != len(after) {
		t.Fatalf("CODEX_HOME entry count changed: before=%v after=%v", before, after)
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("CODEX_HOME entry %q mutated: before=%q after=%q", k, v, after[k])
		}
	}
	// Verify the new prefix rule WAS written to Pig's own rules file.
	pigRules := DefaultPigRulesPath(ResolvePigConfigPath(home))
	rawPig, err := os.ReadFile(pigRules)
	if err != nil || !strings.Contains(string(rawPig), `prefix_rule(pattern=["cargo", "test"], decision="allow")`) {
		t.Fatalf("expected Pig rules file %s to contain persisted cargo test rule, err=%v content=%q", pigRules, err, string(rawPig))
	}
}

func TestPatchApprovalMatrixChecksDisk(t *testing.T) {
	type tc struct {
		name           string
		policy         ApprovalPolicy
		sandbox        SandboxMode
		relPath        string
		approve        bool
		wantPrompt     bool
		wantBlocked    bool
		wantFileExists bool
	}
	cases := []tc{
		{
			name:           "on-request_workspace-write_inside_auto_applies",
			policy:         ApprovalOnRequest,
			sandbox:        SandboxWorkspaceWrite,
			relPath:        "inside.txt",
			wantPrompt:     !HasOSSandbox(),
			approve:        !HasOSSandbox(),
			wantFileExists: true,
		},
		{
			name:           "on-request_workspace-write_outside_prompts_and_applies_when_approved",
			policy:         ApprovalOnRequest,
			sandbox:        SandboxWorkspaceWrite,
			relPath:        "../outside-approved.txt",
			wantPrompt:     true,
			approve:        true,
			wantFileExists: true,
		},
		{
			name:           "on-request_workspace-write_outside_prompts_and_blocks_when_cancelled",
			policy:         ApprovalOnRequest,
			sandbox:        SandboxWorkspaceWrite,
			relPath:        "../outside-cancelled.txt",
			wantPrompt:     true,
			approve:        false,
			wantBlocked:    true,
			wantFileExists: false,
		},
		{
			name:           "never_workspace-write_outside_rejects",
			policy:         ApprovalNever,
			sandbox:        SandboxWorkspaceWrite,
			relPath:        "../outside-never.txt",
			wantPrompt:     false,
			wantBlocked:    true,
			wantFileExists: false,
		},
		{
			name:           "on-request_workspace-write_protected_git_prompts",
			policy:         ApprovalOnRequest,
			sandbox:        SandboxWorkspaceWrite,
			relPath:        ".git/pwn.txt",
			wantPrompt:     true,
			approve:        false,
			wantBlocked:    true,
			wantFileExists: false,
		},
		{
			name:           "on-request_read-only_prompts_and_applies_when_approved",
			policy:         ApprovalOnRequest,
			sandbox:        SandboxReadOnly,
			relPath:        "ro-approved.txt",
			wantPrompt:     true,
			approve:        true,
			wantFileExists: true,
		},
		{
			name:           "on-request_read-only_prompts_and_blocks_when_cancelled",
			policy:         ApprovalOnRequest,
			sandbox:        SandboxReadOnly,
			relPath:        "ro-cancelled.txt",
			wantPrompt:     true,
			approve:        false,
			wantBlocked:    true,
			wantFileExists: false,
		},
		{
			name:           "never_read-only_rejects",
			policy:         ApprovalNever,
			sandbox:        SandboxReadOnly,
			relPath:        "ro-never.txt",
			wantPrompt:     false,
			wantBlocked:    true,
			wantFileExists: false,
		},
		{
			name:           "untrusted_workspace-write_inside_prompts",
			policy:         ApprovalUntrusted,
			sandbox:        SandboxWorkspaceWrite,
			relPath:        "untrusted.txt",
			wantPrompt:     true,
			approve:        false,
			wantBlocked:    true,
			wantFileExists: false,
		},
		{
			name:           "on-request_danger-full-access_outside_auto_applies",
			policy:         ApprovalOnRequest,
			sandbox:        SandboxDangerFullAccess,
			relPath:        "../full-access.txt",
			wantPrompt:     false,
			wantFileExists: true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := t.TempDir()
			home := filepath.Join(base, "home")
			ws := filepath.Join(base, "ws")
			if err := os.MkdirAll(filepath.Join(ws, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(home, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
			t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home, ".pig", "agent"))

			h, cleanup := startExtensionHarness(t, ws)
			defer cleanup()
			h.sendRequest("ev-start", map[string]any{
				"method":     "event",
				"event":      sdk.EventSessionStart,
				"handler_id": h.handlers[sdk.EventSessionStart],
				"args":       map[string]any{},
			})
			h.sendRequest("cmd-ap", map[string]any{"method": "command", "tool": "approvals", "args": string(c.policy)})
			h.sendRequest("cmd-sb", map[string]any{"method": "command", "tool": "sandbox", "args": string(c.sandbox)})

			patchText := fmt.Sprintf("*** Begin Patch\n*** Add File: %s\n+payload\n*** End Patch\n", c.relPath)
			h.mu.Lock()
			h.selectCalls = 0
			if c.wantPrompt {
				if c.approve {
					h.selectQueue = []any{"1. " + ApprovalOptYesProceed + " (y)"}
				} else {
					h.selectQueue = []any{"3. " + ApprovalOptNoTellCodexDifferently + " (esc)"}
				}
			}
			h.mu.Unlock()

			ev := h.sendRequest("ev-tc", map[string]any{
				"method":     "event",
				"event":      sdk.EventToolCall,
				"handler_id": h.handlers[sdk.EventToolCall],
				"args": map[string]any{
					"toolName":   "apply_patch",
					"toolCallId": "tc-1",
					"input":      map[string]any{"input": patchText},
				},
			})
			h.mu.Lock()
			prompted := h.selectCalls > 0
			h.mu.Unlock()
			if prompted != c.wantPrompt {
				t.Fatalf("prompted=%v want %v (ev=%+v)", prompted, c.wantPrompt, ev)
			}
			tcr, _ := ev["_pigToolCallResult"].(map[string]any)
			blocked, _ := tcr["block"].(bool)
			if blocked != c.wantBlocked {
				t.Fatalf("blocked=%v want %v (ev=%+v)", blocked, c.wantBlocked, ev)
			}
			if !blocked {
				res := h.sendRequest("tool-ap", map[string]any{
					"method":       "tool_call",
					"tool":         "apply_patch",
					"tool_call_id": "tc-1",
					"args":         map[string]any{"input": patchText},
				})
				if isErr, _ := res["isError"].(bool); isErr {
					t.Fatalf("expected apply_patch tool to succeed, got %+v", res)
				}
			}
			diskPath := filepath.Clean(filepath.Join(ws, c.relPath))
			_, err := os.Stat(diskPath)
			exists := err == nil
			if exists != c.wantFileExists {
				t.Fatalf("disk file %s exists=%v want %v (err=%v)", diskPath, exists, c.wantFileExists, err)
			}
		})
	}
}

func TestShellCommandApprovalMatrixRunsRealCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell matrix test")
	}
	type tc struct {
		name       string
		policy     ApprovalPolicy
		sandbox    SandboxMode
		cmd        string
		escalated  bool
		approve    bool
		wantPrompt bool
		wantBlock  bool
		wantRan    bool
		wantMarker bool
	}
	cases := []tc{
		// Read-only harmless command (`echo ok`)
		{"readonly_cmd_never_ro", ApprovalNever, SandboxReadOnly, "echo ok", false, false, false, false, true, false},
		{"readonly_cmd_on_request_ro", ApprovalOnRequest, SandboxReadOnly, "echo ok", false, false, false, false, true, false},
		{"readonly_cmd_untrusted_ws", ApprovalUntrusted, SandboxWorkspaceWrite, "echo ok", false, true, true, false, true, false},
		// Harmless mutating command (`touch ran.txt`)
		{"mutating_never_ro_denies", ApprovalNever, SandboxReadOnly, "touch ran.txt", false, false, false, true, false, false},
		{"mutating_on_request_ro_denies", ApprovalOnRequest, SandboxReadOnly, "touch ran.txt", false, false, false, true, false, false},
		{"mutating_on_request_ws_runs_in_sandbox", ApprovalOnRequest, SandboxWorkspaceWrite, "touch ran.txt", false, !HasOSSandbox(), !HasOSSandbox(), false, true, true},
		{"mutating_never_ws", ApprovalNever, SandboxWorkspaceWrite, "touch ran.txt", false, false, false, !HasOSSandbox(), HasOSSandbox(), HasOSSandbox()},
		{"mutating_on_request_full_runs", ApprovalOnRequest, SandboxDangerFullAccess, "touch ran.txt", false, false, false, false, true, true},
		{"mutating_never_full_runs", ApprovalNever, SandboxDangerFullAccess, "touch ran.txt", false, false, false, false, true, true},
		{"mutating_untrusted_ws_prompts_cancel", ApprovalUntrusted, SandboxWorkspaceWrite, "touch ran.txt", false, false, true, true, false, false},
		{"mutating_untrusted_ws_prompts_approve", ApprovalUntrusted, SandboxWorkspaceWrite, "touch ran.txt", false, true, true, false, true, true},
		// Dangerous command (`rm -rf .nonexistent-target`)
		{"dangerous_never_full_forbids", ApprovalNever, SandboxDangerFullAccess, "rm -rf .nonexistent-target", false, false, false, true, false, false},
		{"dangerous_on_request_ws_prompts_cancel", ApprovalOnRequest, SandboxWorkspaceWrite, "rm -rf .nonexistent-target", false, false, true, true, false, false},
		{"dangerous_on_request_full_prompts_cancel", ApprovalOnRequest, SandboxDangerFullAccess, "rm -rf .nonexistent-target", false, false, true, true, false, false},
		// Explicit escalation (`sandbox_permissions = require_escalated`)
		{"escalated_never_ws_forbids", ApprovalNever, SandboxWorkspaceWrite, "touch ran.txt", true, false, false, true, false, false},
		{"escalated_on_request_ws_prompts_approve", ApprovalOnRequest, SandboxWorkspaceWrite, "touch ran.txt", true, true, true, false, true, true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := t.TempDir()
			home := filepath.Join(base, "home")
			ws := filepath.Join(base, "ws")
			if err := os.MkdirAll(home, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(ws, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
			t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home, ".pig", "agent"))

			h, cleanup := startExtensionHarness(t, ws)
			defer cleanup()
			h.sendRequest("ev-start", map[string]any{
				"method":     "event",
				"event":      sdk.EventSessionStart,
				"handler_id": h.handlers[sdk.EventSessionStart],
				"args":       map[string]any{},
			})
			h.sendRequest("cmd-ap", map[string]any{"method": "command", "tool": "approvals", "args": string(c.policy)})
			h.sendRequest("cmd-sb", map[string]any{"method": "command", "tool": "sandbox", "args": string(c.sandbox)})

			args := map[string]any{"cmd": c.cmd, "login": false, "yield_time_ms": 4000}
			if c.escalated {
				args["sandbox_permissions"] = "require_escalated"
			}
			h.mu.Lock()
			h.selectCalls = 0
			if c.wantPrompt {
				if c.approve {
					h.selectQueue = []any{"1. " + ApprovalOptYesProceed + " (y)"}
				} else {
					h.selectQueue = []any{"3. " + ApprovalOptNoTellCodexDifferently + " (esc)"}
				}
			}
			h.mu.Unlock()

			ev := h.sendRequest("ev-tc", map[string]any{
				"method":     "event",
				"event":      sdk.EventToolCall,
				"handler_id": h.handlers[sdk.EventToolCall],
				"args": map[string]any{
					"toolName":   "exec_command",
					"toolCallId": "tc-sh-1",
					"input":      args,
				},
			})
			tcr, _ := ev["_pigToolCallResult"].(map[string]any)
			blocked, _ := tcr["block"].(bool)
			ran := false
			if !blocked {
				res := h.sendRequest("tool-exec", map[string]any{
					"method":       "tool_call",
					"tool":         "exec_command",
					"tool_call_id": "tc-sh-1",
					"args":         args,
				})
				isErr, _ := res["is_error"].(bool)
				if isErr {
					blocked = true
				} else {
					ran = true
				}
			}
			h.mu.Lock()
			prompted := h.selectCalls > 0
			h.mu.Unlock()
			if prompted != c.wantPrompt {
				t.Fatalf("prompted=%v want %v", prompted, c.wantPrompt)
			}
			if blocked != c.wantBlock {
				t.Fatalf("blocked=%v want %v", blocked, c.wantBlock)
			}
			if ran != c.wantRan {
				t.Fatalf("ran=%v want %v", ran, c.wantRan)
			}
			_, err := os.Stat(filepath.Join(ws, "ran.txt"))
			if (err == nil) != c.wantMarker {
				t.Fatalf("ran.txt exists=%v want %v (err=%v)", err == nil, c.wantMarker, err)
			}
		})
	}
}

// TestDangerousCommandParityWithUpstream ports the applicable cases from
// codex-rs/shell-command/src/command_safety/is_dangerous_command.rs:216-315.
func TestDangerousCommandParityWithUpstream(t *testing.T) {
	cases := []struct {
		cmd  string
		want bool
	}{
		// Upstream dangerous cases (must all be true; never weaker than Codex)
		{"rm -rf /", true},
		{"rm -f /", true},
		{"/bin/rm -fr /tmp/example", true},
		{"rm -r -f /tmp/example", true},
		{"rm --force /tmp/example", true},
		{"rm /tmp/example -f", true},
		{"sudo rm -rf /tmp/example", true},
		{"env TARGET=/tmp/example rm -rf /tmp/example", true},
		{"env env env env env env env env rm -rf /tmp/example", true},
		{"env env env env env env env env env rm -rf /tmp/example", true},
		{"printf x | rm -rf /tmp/example", true},
		{"if test -d /tmp/example; then rm --force /tmp/example; fi", true},
		{`rm -rf "$TARGET" >/dev/null`, true},
		{`for target in /tmp/a /tmp/b; do rm -r -f "$target"; done`, true},
		{`echo "$(rm -rf /tmp/example)"`, true},
		{"bash -c 'rm -rf /tmp/example'", true},
		{"trap 'rm -rf /tmp/example' EXIT", true},
		// Upstream safe cases
		{"rm -r /tmp/example", false},
		{"rm -- -f", false},
		{"echo 'rm -rf /tmp/example'", false},
		{"cmd=rm; $cmd -rf /tmp/example", false},
		{"env TARGET=/tmp/example rm -r /tmp/example", false},
		{"trap 'echo rm -rf /tmp/example' EXIT", false},
	}
	for _, tc := range cases {
		got, _ := IsDangerousCommand(tc.cmd)
		if got != tc.want {
			t.Errorf("IsDangerousCommand(%q) = %v, want %v", tc.cmd, got, tc.want)
		}
	}
}

// TestNoOSSandboxWindowsOrdinaryMutatingCommand pins the behavior when no OS
// sandbox backend is available (Windows / Linux without bwrap), matching
// codex-rs/core/src/exec_policy.rs:886-905.
func TestNoOSSandboxWindowsOrdinaryMutatingCommand(t *testing.T) {
	none := OSSandboxNone
	prev := osSandboxOverride
	osSandboxOverride = &none
	t.Cleanup(func() { osSandboxOverride = prev })

	cases := []struct {
		policy  ApprovalPolicy
		sandbox SandboxMode
		want    PolicyDecision
	}{
		{ApprovalNever, SandboxWorkspaceWrite, DecisionDeny},
		{ApprovalOnRequest, SandboxWorkspaceWrite, DecisionPrompt},
		{ApprovalOnFailure, SandboxWorkspaceWrite, DecisionPrompt},
		{ApprovalUntrusted, SandboxWorkspaceWrite, DecisionPrompt},
		{ApprovalNever, SandboxReadOnly, DecisionDeny},
		{ApprovalOnRequest, SandboxReadOnly, DecisionDeny},
		{ApprovalNever, SandboxDangerFullAccess, DecisionAllow},
		{ApprovalOnRequest, SandboxDangerFullAccess, DecisionAllow},
	}
	for _, tc := range cases {
		v := EvaluateShellCommand(tc.policy, tc.sandbox, "touch hello.txt")
		if v.Decision != tc.want {
			t.Errorf("no-OS-sandbox EvaluateShellCommand(%s, %s, touch) = %s, want %s", tc.policy, tc.sandbox, v.Decision, tc.want)
		}
	}
}

func TestPermissionsInstructionsNeverFullAccessAndRestrictedNetwork(t *testing.T) {
	// DangerFullAccess + NetworkAccess=enabled + Never omits sandbox_permissions escalation guidance (#66456).
	full := RenderPermissionsInstructions(PermissionsPromptOptions{
		SandboxMode:    SandboxDangerFullAccess,
		ApprovalPolicy: ApprovalNever,
		NetworkAccess:  "enabled",
	})
	if strings.Contains(full, "sandbox_permissions") {
		t.Fatalf("expected full-access + network-enabled + never to omit sandbox_permissions guidance, got:\n%s", full)
	}
	if !strings.Contains(full, "Approval policy is currently never.") {
		t.Fatalf("expected full-access + never text, got:\n%s", full)
	}

	// DangerFullAccess + NetworkAccess=restricted + Never keeps sandbox_permissions warning (#66514).
	restricted := RenderPermissionsInstructions(PermissionsPromptOptions{
		SandboxMode:    SandboxDangerFullAccess,
		ApprovalPolicy: ApprovalNever,
		NetworkAccess:  "restricted",
	})
	if !strings.Contains(restricted, "Do not provide the `sandbox_permissions`") {
		t.Fatalf("expected network-restricted + never to keep sandbox_permissions warning, got:\n%s", restricted)
	}
}

func TestExecShellTypeReuse(t *testing.T) {
	// Matching shell type reuses the resolved session shell path (#66442).
	argv := resolveExecArgv("linux", "bash", "echo ok", nil, func() string { return "/opt/custom/bash" })
	if len(argv) != 3 || argv[0] != "/opt/custom/bash" || argv[1] != "-lc" || argv[2] != "echo ok" {
		t.Fatalf("expected matching shell type to reuse /opt/custom/bash, got %v", argv)
	}
	// Mismatched shell type uses requested shell.
	argvZsh := resolveExecArgv("linux", "/bin/zsh", "echo ok", nil, func() string { return "/bin/bash" })
	if len(argvZsh) != 3 || argvZsh[0] != "/bin/zsh" {
		t.Fatalf("expected mismatched shell type to use /bin/zsh, got %v", argvZsh)
	}
}

func TestUnblockedSlashCommandsAndHostBlockedNotices(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	codexHome := filepath.Join(home, ".codex")
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("PIG_CODING_AGENT_DIR", filepath.Join(home, ".pig", "agent"))
	pigCfg := filepath.Join(home, ".config", "pig-codex", "config.json")
	t.Setenv("PIG_CODEX_CONFIG", pigCfg)

	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(codexHome), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Seed read-only ~/.codex/config.toml + hooks.json + untrusted project .codex/hooks.json.
	tomlBytes := []byte("[features]\nmulti_agent_v2 = true\n\n[tui.quick_dials.\"1\"]\ninput = \"summarize repo\"\n")
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), tomlBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "hooks.json"), []byte(`{"hooks":{"PreToolUse":[]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".codex", "hooks.json"), []byte(`{"hooks":{"PostToolUse":[]}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Initialize git repo for /worktree and /diff tests.
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit(ws, "init", "-b", "main")
	runGit(ws, "add", "notes.txt")
	runGit(ws, "commit", "-m", "init")

	h, cleanup := startExtensionHarness(t, ws)
	defer cleanup()
	h.sendRequest("ev-start", map[string]any{
		"method":     "event",
		"event":      "session_start",
		"handler_id": h.handlers["session_start"],
		"args":       map[string]any{},
	})

	// 1. /mention pastes @ in UI mode, and @notes.txt when given path; blocks path traversal.
	h.sendRequest("cmd-mention-bare", map[string]any{"method": "command", "tool": "mention", "args": ""})
	h.mu.Lock()
	ed1 := h.editorText
	h.mu.Unlock()
	if ed1 != "@" {
		t.Fatalf("expected /mention to paste @ into editor, got %q", ed1)
	}
	h.sendRequest("cmd-mention-file", map[string]any{"method": "command", "tool": "mention", "args": "notes.txt"})
	h.mu.Lock()
	ed2 := h.editorText
	h.mu.Unlock()
	if !strings.Contains(ed2, "@notes.txt") {
		t.Fatalf("expected /mention notes.txt to paste @notes.txt, got %q", ed2)
	}
	h.sendRequest("cmd-mention-escape", map[string]any{"method": "command", "tool": "mention", "args": "../outside.txt"})
	if !strings.Contains(h.lastOutput(), "Cannot mention") {
		t.Fatalf("expected path escape rejection, got %q", h.lastOutput())
	}

	// 2. /recap (deterministic branch summary when offline, and LLM summary when complete succeeds).
	h.mu.Lock()
	h.branchEntries = []sdk.BranchEntry{
		{Type: "message", Role: "user", Content: "Implement parser"},
		{Type: "message", Role: "assistant", Content: "Parser implemented and tested."},
	}
	h.mu.Unlock()
	h.sendRequest("cmd-recap-offline", map[string]any{"method": "command", "tool": "recap", "args": ""})
	if !strings.Contains(h.lastOutput(), "1 user, 1 assistant") {
		t.Fatalf("unexpected offline /recap output: %q", h.lastOutput())
	}
	h.mu.Lock()
	h.completeText = "LLM summary: parser done."
	h.mu.Unlock()
	h.sendRequest("cmd-recap-llm", map[string]any{"method": "command", "tool": "recap", "args": ""})
	if !strings.Contains(h.lastOutput(), "LLM summary: parser done.") {
		t.Fatalf("unexpected LLM /recap output: %q", h.lastOutput())
	}

	// 3. /btw and /side call Complete without adding user turn to main thread.
	h.mu.Lock()
	h.completeText = "Side answer: check config.go"
	userBefore := len(h.userMessages)
	h.mu.Unlock()
	h.sendRequest("cmd-btw", map[string]any{"method": "command", "tool": "btw", "args": "where is config?"})
	if !strings.Contains(h.lastOutput(), "Side answer: check config.go") {
		t.Fatalf("unexpected /btw output: %q", h.lastOutput())
	}
	h.sendRequest("cmd-side", map[string]any{"method": "command", "tool": "side", "args": "quick check"})
	if !strings.Contains(h.lastOutput(), "Side answer: check config.go") {
		t.Fatalf("unexpected /side output: %q", h.lastOutput())
	}
	h.mu.Lock()
	userAfter := len(h.userMessages)
	h.mu.Unlock()
	if userAfter != userBefore {
		t.Fatalf("/btw or /side unexpectedly sent main user message")
	}

	// 4. /presets (reads [tui.quick_dials] and saves/runs/deletes in Pig config only).
	h.sendRequest("cmd-presets-save", map[string]any{"method": "command", "tool": "presets", "args": "save 2 audit tests"})
	if !strings.Contains(h.lastOutput(), `Saved preset "2"`) {
		t.Fatalf("unexpected /presets save output: %q", h.lastOutput())
	}
	h.sendRequest("cmd-presets-run", map[string]any{"method": "command", "tool": "presets", "args": "run 2"})
	h.mu.Lock()
	gotUserMsgs := slices.Clone(h.userMessages)
	h.mu.Unlock()
	if len(gotUserMsgs) == 0 || gotUserMsgs[len(gotUserMsgs)-1] != "audit tests" {
		t.Fatalf("expected /presets run 2 to submit 'audit tests', got %v", gotUserMsgs)
	}
	h.sendRequest("cmd-presets-del", map[string]any{"method": "command", "tool": "presets", "args": "delete 2"})
	if !strings.Contains(h.lastOutput(), `Deleted preset "2"`) {
		t.Fatalf("unexpected /presets delete output: %q", h.lastOutput())
	}

	// 5. /experimental toggles feature flags in Pig config only.
	h.sendRequest("cmd-exp-enable", map[string]any{"method": "command", "tool": "experimental", "args": "enable js_repl"})
	if !strings.Contains(h.lastOutput(), "js_repl set to true") {
		t.Fatalf("unexpected /experimental enable output: %q", h.lastOutput())
	}

	// 6. /hooks respects project trust (#68): user hooks loaded, untrusted project hooks ignored.
	h.sendRequest("cmd-hooks", map[string]any{"method": "command", "tool": "hooks", "args": ""})
	if !strings.Contains(h.lastOutput(), "PreToolUse") || !strings.Contains(h.lastOutput(), "ignored: project not trusted") {
		t.Fatalf("unexpected /hooks trust-gated output: %q", h.lastOutput())
	}

	// 7. /worktree list, add, and switch.
	h.sendRequest("cmd-wt-list", map[string]any{"method": "command", "tool": "worktree", "args": "list"})
	if !strings.Contains(h.lastOutput(), "[main]") && !strings.Contains(h.lastOutput(), "main") {
		t.Fatalf("unexpected /worktree list output: %q", h.lastOutput())
	}
	h.sendRequest("cmd-wt-add", map[string]any{"method": "command", "tool": "worktree", "args": "add .wt-feat feat-wt"})
	if !strings.Contains(h.lastOutput(), "Switched worktree directory to") {
		t.Fatalf("unexpected /worktree add output: %q", h.lastOutput())
	}
	h.sendRequest("cmd-wt-switch", map[string]any{"method": "command", "tool": "worktree", "args": "switch main"})
	if !strings.Contains(h.lastOutput(), "Switched worktree directory to") {
		t.Fatalf("unexpected /worktree switch output: %q", h.lastOutput())
	}

	// 8. /archive persists archived session in Pig config, starts new session, supports list/unarchive.
	h.mu.Lock()
	h.selectQueue = append(h.selectQueue, "Yes, archive")
	beforeNew := h.newSessionCalls
	h.mu.Unlock()
	h.sendRequest("cmd-archive", map[string]any{"method": "command", "tool": "archive", "args": ""})
	h.mu.Lock()
	afterNew := h.newSessionCalls
	h.mu.Unlock()
	if afterNew != beforeNew+1 {
		t.Fatalf("expected /archive to start new session, newSessionCalls %d -> %d", beforeNew, afterNew)
	}
	h.sendRequest("cmd-archive-list", map[string]any{"method": "command", "tool": "archive", "args": "list"})
	if !strings.Contains(h.lastOutput(), "test-session-1") {
		t.Fatalf("expected archived session test-session-1 in list, got %q", h.lastOutput())
	}
	h.sendRequest("cmd-archive-unarchive", map[string]any{"method": "command", "tool": "archive", "args": "unarchive test-session-1"})
	if !strings.Contains(h.lastOutput(), "Unarchived session test-session-1") {
		t.Fatalf("expected unarchive confirmation, got %q", h.lastOutput())
	}

	// 9. /help includes new real commands; host-blocked commands emit honest notices.
	h.sendRequest("cmd-help", map[string]any{"method": "command", "tool": "help", "args": ""})
	for _, want := range []string{"/mention", "/recap", "/btw", "/worktree", "/archive", "/presets", "/experimental", "/hooks"} {
		if !strings.Contains(h.lastOutput(), want) {
			t.Fatalf("/help missing %s", want)
		}
	}
	for _, blocked := range []string{"keymap", "vim", "usage", "apps", "daemon", "voice"} {
		h.sendRequest("cmd-blocked-"+blocked, map[string]any{"method": "command", "tool": blocked, "args": ""})
		if !strings.Contains(h.lastOutput(), "does not provide /"+blocked) {
			t.Fatalf("expected honest notice for /%s, got %q", blocked, h.lastOutput())
		}
	}

	// 10. ~/.codex/config.toml remains byte-identical (strictly read-only).
	afterToml, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(afterToml) != string(tomlBytes) {
		t.Fatalf("~/.codex/config.toml was mutated!")
	}
}

func setTestSystemConfigDir(t *testing.T, dir string) {
	t.Helper()
	prev := systemConfigDirOverride
	systemConfigDirOverride = dir
	t.Cleanup(func() {
		systemConfigDirOverride = prev
	})
}

func TestAgentsMDInjectedAsUserRoleWorldStateDiff(t *testing.T) {
	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatal(err)
	}
	ws1 := t.TempDir()
	ws2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws1, "AGENTS.md"), []byte("Rule one for ws1.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws2, "AGENTS.md"), []byte("Rule two for ws2.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	canonWS1, err := filepath.EvalSymlinks(ws1)
	if err != nil {
		canonWS1 = ws1
	}
	canonWS2, err := filepath.EvalSymlinks(ws2)
	if err != nil {
		canonWS2 = ws2
	}
	userTOML := fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"\n[projects.%q]\ntrust_level = \"trusted\"\n", canonWS1, canonWS2)
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(userTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home, ".config", "pig-codex", "config.json"))
	setTestSystemConfigDir(t, t.TempDir())

	h, cleanup := startExtensionHarness(t, ws1)
	defer cleanup()
	h.sendRequest("ev-start", map[string]any{
		"method":     "event",
		"event":      "session_start",
		"handler_id": h.handlers["session_start"],
		"args":       map[string]any{},
	})

	emitBeforeAgentStart := func(id, prompt string) map[string]any {
		t.Helper()
		return h.sendRequest(id, map[string]any{
			"method":     "event",
			"event":      "before_agent_start",
			"handler_id": h.handlers["before_agent_start"],
			"args": map[string]any{
				"messageType": "user",
				"prompt":      prompt,
				"systemPromptOptions": map[string]any{
					"sections": map[string]any{"base": "base"},
				},
			},
		})
	}

	// Turn 1: injects AGENTS.md as hidden custom message (converted to user role by PiG)
	// and does NOT duplicate it in the codex system prompt section.
	r1 := emitBeforeAgentStart("bas-1", "first")
	sections1, _ := r1["_pigPromptSections"].(map[string]any)
	codexSec1, _ := sections1["codex"].(string)
	if strings.Contains(codexSec1, "Rule one for ws1.") || strings.Contains(codexSec1, "# AGENTS.md instructions") {
		t.Fatalf("system prompt section must not contain AGENTS.md: %q", codexSec1)
	}
	pr1, _ := r1["_pigPromptResult"].(map[string]any)
	msg1, _ := pr1["message"].(map[string]any)
	if msg1 == nil {
		t.Fatalf("expected user-role AGENTS.md message on turn 1, got %+v", r1)
	}
	if ct, _ := msg1["customType"].(string); ct != "codex-agents-md" {
		t.Fatalf("unexpected customType: %q", ct)
	}
	if disp, _ := msg1["display"].(bool); disp {
		t.Fatalf("expected display=false for injected AGENTS.md message")
	}
	content1, _ := msg1["content"].(string)
	if !strings.Contains(content1, "# AGENTS.md instructions for "+ws1) || !strings.Contains(content1, "Rule one for ws1.") {
		t.Fatalf("unexpected AGENTS.md content: %q", content1)
	}

	// Turn 2 (unchanged WorldState): must emit no duplicate message.
	r2 := emitBeforeAgentStart("bas-2", "second")
	if r2["_pigPromptResult"] != nil {
		t.Fatalf("expected nil _pigPromptResult on unchanged turn 2, got %+v", r2["_pigPromptResult"])
	}

	// /cd to ws2: WorldState diff triggers new user-role injection on next turn.
	h.sendRequest("cmd-cd", map[string]any{"method": "command", "tool": "cd", "args": ws2})
	r3 := emitBeforeAgentStart("bas-3", "third")
	pr3, _ := r3["_pigPromptResult"].(map[string]any)
	msg3, _ := pr3["message"].(map[string]any)
	if msg3 == nil {
		t.Fatalf("expected new AGENTS.md message after /cd to ws2, got %+v", r3)
	}
	content3, _ := msg3["content"].(string)
	if !strings.Contains(content3, "# AGENTS.md instructions for "+ws2) || !strings.Contains(content3, "Rule two for ws2.") {
		t.Fatalf("unexpected ws2 AGENTS.md content: %q", content3)
	}

	// Resuming a session whose branch already holds content1 for ws1 must suppress re-injection.
	hResume, cleanupResume := startExtensionHarness(t, ws1)
	defer cleanupResume()
	hResume.mu.Lock()
	hResume.branchEntries = []sdk.BranchEntry{{Type: "custom_message", Content: content1}}
	hResume.mu.Unlock()
	hResume.sendRequest("ev-restart", map[string]any{
		"method":     "event",
		"event":      "session_start",
		"handler_id": hResume.handlers["session_start"],
		"args":       map[string]any{},
	})
	r4 := hResume.sendRequest("bas-4", map[string]any{
		"method":     "event",
		"event":      "before_agent_start",
		"handler_id": hResume.handlers["before_agent_start"],
		"args": map[string]any{
			"messageType":         "user",
			"prompt":              "resumed",
			"systemPromptOptions": map[string]any{"sections": map[string]any{"base": "base"}},
		},
	})
	if r4["_pigPromptResult"] != nil {
		t.Fatalf("expected no duplicate AGENTS.md injection when branch already contains it, got %+v", r4["_pigPromptResult"])
	}

	// /tree rewind (session_tree) to a branch without AGENTS.md resets lastInjectedAgents so AGENTS.md re-injects cleanly.
	h.sendRequest("ev-tree-rewind", map[string]any{
		"method":     "event",
		"event":      sdk.EventSessionTree,
		"handler_id": h.handlers[sdk.EventSessionTree],
		"args":       map[string]any{},
	})
	rRewind := emitBeforeAgentStart("bas-rewind", "after rewind")
	prRewind, _ := rRewind["_pigPromptResult"].(map[string]any)
	msgRewind, _ := prRewind["message"].(map[string]any)
	if msgRewind == nil {
		t.Fatalf("expected AGENTS.md re-injection after session_tree rewind, got %+v", rRewind)
	}
	if contentRewind, _ := msgRewind["content"].(string); !strings.Contains(contentRewind, "Rule two for ws2.") {
		t.Fatalf("unexpected rewound AGENTS.md content: %q", contentRewind)
	}
}

func TestManagedConfigAndRequirementsLayerEnforcement(t *testing.T) {
	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	sysDir := t.TempDir()
	ws := t.TempDir()
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatal(err)
	}

	userTOML := "model = \"user-model\"\napproval_policy = \"never\"\nsandbox_mode = \"danger-full-access\"\ndeveloper_instructions = \"User dev guidance.\"\n"
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(userTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	managedTOML := "developer_instructions = \"Managed corp policy.\"\n"
	managedPath := filepath.Join(sysDir, "managed_config.toml")
	if err := os.WriteFile(managedPath, []byte(managedTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	reqTOML := strings.Join([]string{
		`allowed_approval_policies = ["untrusted", "on-request"]`,
		`allowed_sandbox_modes = ["read-only", "workspace-write"]`,
		`allowed_web_search_modes = ["disabled"]`,
		`additional_developer_instructions = "Follow compliance audit rules."`,
		`enforce_residency = "us"`,
	}, "\n") + "\n"
	reqPath := filepath.Join(sysDir, "requirements.toml")
	if err := os.WriteFile(reqPath, []byte(reqTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	managedHashBefore := fileSHA256(t, managedPath)
	reqHashBefore := fileSHA256(t, reqPath)

	pigCfg := filepath.Join(home, ".config", "pig-codex", "config.json")
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("PIG_CODEX_CONFIG", pigCfg)
	setTestSystemConfigDir(t, sysDir)

	// LoadConfig clamps disallowed approval_policy=never -> untrusted and
	// disallowed sandbox_mode=danger-full-access -> read-only (strictest allowed).
	cfg := LoadConfig(ws, home)
	if cfg.ApprovalPolicy != ApprovalUntrusted {
		t.Fatalf("expected approval_policy clamped to untrusted, got %q", cfg.ApprovalPolicy)
	}
	if cfg.SandboxMode != SandboxReadOnly {
		t.Fatalf("expected sandbox_mode clamped to read-only, got %q", cfg.SandboxMode)
	}
	if cfg.DeveloperInstructions != "User dev guidance." {
		t.Fatalf("unexpected user developer_instructions: %q", cfg.DeveloperInstructions)
	}
	if cfg.ManagedDeveloperInstructions != "Managed corp policy." {
		t.Fatalf("unexpected managed developer_instructions: %q", cfg.ManagedDeveloperInstructions)
	}
	if cfg.Requirements.AdditionalDeveloperInstructions != "Follow compliance audit rules." {
		t.Fatalf("unexpected requirements additional_developer_instructions: %q", cfg.Requirements.AdditionalDeveloperInstructions)
	}

	h, cleanup := startExtensionHarness(t, ws)
	defer cleanup()
	h.sendRequest("ev-start", map[string]any{
		"method":     "event",
		"event":      "session_start",
		"handler_id": h.handlers["session_start"],
		"args":       map[string]any{},
	})

	// System prompt contains <managed_developer_instructions> and <developer_instructions>.
	bas := h.sendRequest("bas-managed", map[string]any{
		"method":     "event",
		"event":      "before_agent_start",
		"handler_id": h.handlers["before_agent_start"],
		"args": map[string]any{
			"messageType":         "user",
			"prompt":              "hi",
			"systemPromptOptions": map[string]any{"sections": map[string]any{"base": "base"}},
		},
	})
	sections, _ := bas["_pigPromptSections"].(map[string]any)
	codexPrompt, _ := sections["codex"].(string)
	for _, want := range []string{
		"<managed_developer_instructions>",
		"Managed corp policy.",
		"Follow compliance audit rules.",
		"</managed_developer_instructions>",
		"<developer_instructions>\nUser dev guidance.\n</developer_instructions>",
	} {
		if !strings.Contains(codexPrompt, want) {
			t.Fatalf("system prompt missing %q", want)
		}
	}

	// /approvals, /sandbox, /permissions reject disallowed changes while allowing permitted ones.
	h.sendRequest("cmd-app-never", map[string]any{"method": "command", "tool": "approvals", "args": "never"})
	if !strings.Contains(h.lastOutput(), "not permitted by requirements.toml") || h.codexState().ApprovalPolicy != string(ApprovalUntrusted) {
		t.Fatalf("expected /approvals never rejected by requirements.toml; out=%q state=%q", h.lastOutput(), h.codexState().ApprovalPolicy)
	}
	h.sendRequest("cmd-sb-full", map[string]any{"method": "command", "tool": "sandbox", "args": "danger-full-access"})
	if !strings.Contains(h.lastOutput(), "not permitted by requirements.toml") || h.codexState().SandboxMode != string(SandboxReadOnly) {
		t.Fatalf("expected /sandbox danger-full-access rejected; out=%q state=%q", h.lastOutput(), h.codexState().SandboxMode)
	}
	h.sendRequest("cmd-perm-full", map[string]any{"method": "command", "tool": "permissions", "args": "full-access"})
	if !strings.Contains(h.lastOutput(), "not permitted by requirements.toml") {
		t.Fatalf("expected /permissions full-access rejected; out=%q", h.lastOutput())
	}
	h.sendRequest("cmd-perm-auto", map[string]any{"method": "command", "tool": "permissions", "args": "auto"})
	if h.codexState().ApprovalPolicy != string(ApprovalOnRequest) || h.codexState().SandboxMode != string(SandboxWorkspaceWrite) {
		t.Fatalf("expected permitted /permissions auto to succeed, got %+v", h.codexState())
	}

	// /debug-config shows legacy managed_config.toml and Requirements constraints.
	h.sendRequest("cmd-debug", map[string]any{"method": "command", "tool": "debug-config", "args": ""})
	dbg := h.lastOutput()
	for _, want := range []string{
		"legacy managed_config.toml",
		"allowed_approval_policies: untrusted, on-request",
		"allowed_sandbox_modes: read-only, workspace-write",
		"additional_developer_instructions: present",
		"enforce_residency: us",
	} {
		if !strings.Contains(dbg, want) {
			t.Fatalf("/debug-config missing %q in:\n%s", want, dbg)
		}
	}

	// Malformed requirements.toml fails closed to untrusted + read-only.
	badSys := t.TempDir()
	if err := os.WriteFile(filepath.Join(badSys, "requirements.toml"), []byte("broken = [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	setTestSystemConfigDir(t, badSys)
	badCfg := LoadConfig(ws, home)
	if badCfg.ApprovalPolicy != ApprovalUntrusted || badCfg.SandboxMode != SandboxReadOnly {
		t.Fatalf("malformed requirements.toml must fail closed, got approval=%q sandbox=%q", badCfg.ApprovalPolicy, badCfg.SandboxMode)
	}

	// Malformed managed_config.toml fails closed to untrusted + read-only.
	badManagedSys := t.TempDir()
	if err := os.WriteFile(filepath.Join(badManagedSys, "managed_config.toml"), []byte("broken = [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	setTestSystemConfigDir(t, badManagedSys)
	badManagedCfg := LoadConfig(ws, home)
	if badManagedCfg.ApprovalPolicy != ApprovalUntrusted || badManagedCfg.SandboxMode != SandboxReadOnly {
		t.Fatalf("malformed managed_config.toml must fail closed, got approval=%q sandbox=%q", badManagedCfg.ApprovalPolicy, badManagedCfg.SandboxMode)
	}

	// Unreadable managed_config.toml (e.g. directory) fails closed to untrusted + read-only.
	unreadableManagedSys := t.TempDir()
	if err := os.MkdirAll(filepath.Join(unreadableManagedSys, "managed_config.toml"), 0o755); err != nil {
		t.Fatal(err)
	}
	setTestSystemConfigDir(t, unreadableManagedSys)
	unreadableManagedCfg := LoadConfig(ws, home)
	if unreadableManagedCfg.ApprovalPolicy != ApprovalUntrusted || unreadableManagedCfg.SandboxMode != SandboxReadOnly {
		t.Fatalf("unreadable managed_config.toml must fail closed, got approval=%q sandbox=%q", unreadableManagedCfg.ApprovalPolicy, unreadableManagedCfg.SandboxMode)
	}

	// PIG_CODEX_SYSTEM_DIR env var cannot bypass the system config directory.
	setTestSystemConfigDir(t, "")
	t.Setenv("PIG_CODEX_SYSTEM_DIR", t.TempDir())
	if got := ResolveSystemCodexDir(); got != "/etc/codex" && !strings.HasSuffix(got, `OpenAI\Codex`) {
		t.Fatalf("PIG_CODEX_SYSTEM_DIR env var bypassed system dir: got %q", got)
	}

	if fileSHA256(t, managedPath) != managedHashBefore || fileSHA256(t, reqPath) != reqHashBefore {
		t.Fatalf("managed_config.toml or requirements.toml was mutated")
	}
}
