package pigcodex

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"mime"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Pi-in-Go/PiG/extensions/sdk"
)

const (
	maxImageBytes = 10 * 1024 * 1024
)

// PlanStep represents a single step in Codex's live task plan.
type PlanStep struct {
	Step   string `json:"step"`
	Status string `json:"status"` // pending | in_progress | completed
}

// cappedBuffer captures up to limit bytes and tracks truncation.
type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	if c.limit <= 0 {
		return origLen, nil
	}
	remain := c.limit - c.buf.Len()
	if remain <= 0 {
		c.truncated = true
		return origLen, nil
	}
	if len(p) > remain {
		_, _ = c.buf.Write(p[:remain])
		c.truncated = true
		return origLen, nil
	}
	_, _ = c.buf.Write(p)
	return origLen, nil
}

func unifiedExecOutputSchema() sdk.Schema {
	return sdk.Schema{
		"type": "object",
		"properties": map[string]any{
			"chunk_id": map[string]any{
				"type":        "string",
				"description": "Chunk identifier included when the response reports one.",
			},
			"wall_time_seconds": map[string]any{
				"type":        "number",
				"description": "Elapsed wall time spent waiting for output in seconds.",
			},
			"exit_code": map[string]any{
				"type":        "number",
				"description": "Process exit code when the command finished during this call.",
			},
			"session_id": map[string]any{
				"type":        "number",
				"description": "Session identifier to pass to write_stdin when the process is still running.",
			},
			"original_token_count": map[string]any{
				"type":        "number",
				"description": "Approximate token count before output truncation.",
			},
			"output": map[string]any{
				"type":        "string",
				"description": "Command output text, possibly truncated.",
			},
		},
		"required":             []string{"wall_time_seconds", "output"},
		"additionalProperties": false,
	}
}

func permissionProfileSchema() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": "Filesystem or network access request.",
		"properties": map[string]any{
			"network": map[string]any{
				"type":        "object",
				"description": "Network access request.",
				"properties": map[string]any{
					"enabled": map[string]any{
						"type":        "boolean",
						"description": "True requests network access; false or omitted requests none.",
					},
				},
				"additionalProperties": false,
			},
			"file_system": map[string]any{
				"type":        "object",
				"description": "Filesystem access request.",
				"properties": map[string]any{
					"read": map[string]any{
						"type":        "array",
						"description": "Absolute paths to grant read access; omit when none are needed.",
						"items":       map[string]any{"type": "string"},
					},
					"write": map[string]any{
						"type":        "array",
						"description": "Absolute paths to grant write access; omit when none are needed.",
						"items":       map[string]any{"type": "string"},
					},
				},
				"additionalProperties": false,
			},
		},
		"additionalProperties": false,
	}
}

// DefaultToolDefinitions returns the exact upstream Codex tool definitions in
// upstream spec_plan.rs registration order for the default model family.
func (s *codexRuntime) DefaultToolDefinitions() []sdk.ToolDefinition {
	yieldTimeDesc := "Wait before yielding output. Defaults to 10000 ms; effective range is 250-30000 ms."
	if runtime.GOOS == "windows" {
		yieldTimeDesc = "Maximum time to wait before returning a session ID for a still-running command. Commands that finish sooner return immediately. For ordinary commands, omit this parameter to use the 10000 ms default. Effective range on Windows is 10000-30000 ms."
	}

	return []sdk.ToolDefinition{
		{
			Name:        "exec_command",
			Description: "Runs a command in a PTY, returning output or a session ID for ongoing interaction.",
			Parameters: sdk.Schema{
				"type": "object",
				"properties": map[string]any{
					"cmd": map[string]any{
						"type":        "string",
						"description": "Shell command to execute.",
					},
					"workdir": map[string]any{
						"type":        "string",
						"description": "Working directory for the command. Defaults to the turn cwd.",
					},
					"tty": map[string]any{
						"type":        "boolean",
						"description": "True allocates a PTY for the command; false or omitted uses plain pipes.",
					},
					"yield_time_ms": map[string]any{
						"type":        "number",
						"description": yieldTimeDesc,
					},
					"max_output_tokens": map[string]any{
						"type":        "number",
						"description": "Output token budget. Defaults to 10000 tokens; larger requests may be capped by policy.",
					},
					"shell": map[string]any{
						"type":        "string",
						"description": "Shell binary to launch. Defaults to the user's default shell.",
					},
					"login": map[string]any{
						"type":        "boolean",
						"description": "Request login-shell startup. Omit to inherit.",
					},
					"sandbox_permissions": map[string]any{
						"type":        "string",
						"enum":        []string{"use_default", "require_escalated"},
						"description": "Per-command sandbox override. Defaults to `use_default`; use `require_escalated` for unsandboxed execution.",
					},
					"justification": map[string]any{
						"type":        "string",
						"description": "User-facing approval question for `require_escalated`; omit otherwise.",
					},
					"prefix_rule": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": `Reusable approval prefix for ` + "`cmd`" + `, only with ` + "`sandbox_permissions: \"require_escalated\"`" + `; for example ["git", "pull"].`,
					},
				},
				"required":             []string{"cmd"},
				"additionalProperties": false,
			},
			OutputSchema: unifiedExecOutputSchema(),
			Execute:      s.execCommandTool,
		},
		{
			Name:        "write_stdin",
			Description: "Writes characters to an existing unified exec session and returns recent output.",
			Parameters: sdk.Schema{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{
						"type":        "number",
						"description": "Identifier of the running unified exec session.",
					},
					"chars": map[string]any{
						"type":        "string",
						"description": "Bytes to write to stdin. Defaults to empty, which polls without writing.",
					},
					"yield_time_ms": map[string]any{
						"type":        "number",
						"description": "Wait before yielding output. Non-empty writes default to 250 ms and cap at 30000 ms; empty polls wait 5000-300000 ms by default.",
					},
					"max_output_tokens": map[string]any{
						"type":        "number",
						"description": "Output token budget. Defaults to 10000 tokens; larger requests may be capped by policy.",
					},
				},
				"required":             []string{"session_id"},
				"additionalProperties": false,
			},
			OutputSchema: unifiedExecOutputSchema(),
			Execute:      s.writeStdinTool,
		},
		{
			Name:        "list_mcp_resources",
			Description: "Lists resources provided by MCP servers. Resources allow servers to share data that provides context to language models, such as files, database schemas, or application-specific information. Prefer resources over web search when possible.",
			Parameters: sdk.Schema{
				"type": "object",
				"properties": map[string]any{
					"server": map[string]any{
						"type":        "string",
						"description": "MCP server name. Omit to list resources from every configured server.",
					},
					"cursor": map[string]any{
						"type":        "string",
						"description": "Opaque cursor from a previous list_mcp_resources call; omit for the first page.",
					},
				},
				"additionalProperties": false,
			},
			Execute: s.listMcpResourcesTool,
		},
		{
			Name:        "list_mcp_resource_templates",
			Description: "Lists resource templates provided by MCP servers. Parameterized resource templates allow servers to share data that takes parameters and provides context to language models, such as files, database schemas, or application-specific information. Prefer resource templates over web search when possible.",
			Parameters: sdk.Schema{
				"type": "object",
				"properties": map[string]any{
					"server": map[string]any{
						"type":        "string",
						"description": "MCP server name. Omit to list resource templates from every configured server.",
					},
					"cursor": map[string]any{
						"type":        "string",
						"description": "Opaque cursor from a previous list_mcp_resource_templates call; omit for the first page.",
					},
				},
				"additionalProperties": false,
			},
			Execute: s.listMcpResourceTemplatesTool,
		},
		{
			Name:        "read_mcp_resource",
			Description: "Read a specific resource from an MCP server given the server name and resource URI.",
			Parameters: sdk.Schema{
				"type": "object",
				"properties": map[string]any{
					"server": map[string]any{
						"type":        "string",
						"description": "MCP server name exactly as configured. Must match the 'server' field returned by list_mcp_resources.",
					},
					"uri": map[string]any{
						"type":        "string",
						"description": "Resource URI to read. Must be one of the URIs returned by list_mcp_resources.",
					},
				},
				"required":             []string{"server", "uri"},
				"additionalProperties": false,
			},
			Execute: s.readMcpResourceTool,
		},
		{
			Name: "update_plan",
			Description: "Updates the task plan.\n" +
				"Provide an optional explanation and a list of plan items, each with a step and status.\n" +
				"At most one step can be in_progress at a time.\n",
			Parameters: sdk.Schema{
				"type": "object",
				"properties": map[string]any{
					"explanation": map[string]any{
						"type":        "string",
						"description": "Optional explanation for this plan update.",
					},
					"plan": map[string]any{
						"type":        "array",
						"description": "The list of steps",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"step": map[string]any{
									"type":        "string",
									"description": "Task step text.",
								},
								"status": map[string]any{
									"type":        "string",
									"enum":        []string{"pending", "in_progress", "completed"},
									"description": "Step status.",
								},
							},
							"required":             []string{"step", "status"},
							"additionalProperties": false,
						},
					},
				},
				"required":             []string{"plan"},
				"additionalProperties": false,
			},
			Execute: s.updatePlanTool,
		},
		{
			Name:        "request_user_input",
			Description: "Request user input for one to three short questions and wait for the response. This tool is only available in Plan mode.",
			Exposure:    sdk.ToolExposureModelOnly,
			Parameters: sdk.Schema{
				"type": "object",
				"properties": map[string]any{
					"questions": map[string]any{
						"type":        "array",
						"description": "Questions to show the user. Prefer 1 and do not exceed 3",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"id": map[string]any{
									"type":        "string",
									"description": "Stable identifier for mapping answers (snake_case).",
								},
								"header": map[string]any{
									"type":        "string",
									"description": "Short header label shown in the UI (12 or fewer chars).",
								},
								"question": map[string]any{
									"type":        "string",
									"description": "Single-sentence prompt shown to the user.",
								},
								"options": map[string]any{
									"type":        "array",
									"description": `Provide 2-3 mutually exclusive choices. Put the recommended option first and suffix its label with "(Recommended)". Do not include an "Other" option in this list; the client will add a free-form "Other" option automatically.`,
									"items": map[string]any{
										"type": "object",
										"properties": map[string]any{
											"label": map[string]any{
												"type":        "string",
												"description": "User-facing label (1-5 words).",
											},
											"description": map[string]any{
												"type":        "string",
												"description": "One short sentence explaining impact/tradeoff if selected.",
											},
										},
										"required":             []string{"label", "description"},
										"additionalProperties": false,
									},
								},
							},
							"required":             []string{"id", "header", "question", "options"},
							"additionalProperties": false,
						},
					},
				},
				"required":             []string{"questions"},
				"additionalProperties": false,
			},
			Execute: s.requestUserInputTool,
		},
		{
			Name:        "request_permissions",
			Description: "Request additional filesystem or network permissions from the user and wait for the client to grant a subset of the requested permission profile. Use environment_id to target a specific attached environment; omit it to use the primary environment. Relative filesystem paths resolve against the selected environment cwd. Granted permissions apply automatically to later shell-like commands in the current turn, or for the rest of the session if the client approves them at session scope.",
			Parameters: sdk.Schema{
				"type": "object",
				"properties": map[string]any{
					"reason": map[string]any{
						"type":        "string",
						"description": "Optional short explanation for why additional permissions are needed.",
					},
					"environment_id": map[string]any{
						"type":        "string",
						"description": "Environment id from <environment_context>. Omit to use the primary environment.",
					},
					"permissions": permissionProfileSchema(),
				},
				"required":             []string{"permissions"},
				"additionalProperties": false,
			},
			Execute: s.requestPermissionsTool,
		},
		{
			Name:        "apply_patch",
			Description: "The `apply_patch` tool can be used to edit files. This is a FREEFORM tool, so do not wrap the patch in JSON.",
			Parameters: sdk.Schema{
				"type": "object",
				"properties": map[string]any{
					"input": map[string]any{
						"type":        "string",
						"description": "Freeform V4A patch text.",
					},
				},
				"required": []string{"input"},
			},
			ConstrainedSampling: sdk.ConstrainedSampling{
				Type: "grammar",
				Variants: map[string]string{
					"openai_lark": ApplyPatchLarkGrammar,
				},
			},
			LenientValidation: true,
			Execute:           s.applyPatchTool,
		},
		{
			Name:        "view_image",
			Description: "View a local image file from the filesystem when visual inspection is needed. Use this for images already available on disk.",
			Parameters: sdk.Schema{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"description": "Local filesystem path to an image file.",
					},
				},
				"required":             []string{"path"},
				"additionalProperties": false,
			},
			OutputSchema: sdk.Schema{
				"type": "object",
				"properties": map[string]any{
					"image_url": map[string]any{
						"type":        "string",
						"description": "Data URL for the loaded image.",
					},
				},
				"required":             []string{"image_url"},
				"additionalProperties": false,
			},
			Execute: s.viewImageTool,
		},
	}
}

func (s *codexRuntime) registerTools(ext *sdk.Extension) {
	for _, def := range s.DefaultToolDefinitions() {
		ext.RegisterTool(def)
	}
}

func (s *codexRuntime) execCommandTool(ctx sdk.Context, params map[string]any) (any, error) {
	cmdStr := stringParam(params, "cmd")
	if strings.TrimSpace(cmdStr) == "" {
		cmdStr = stringParam(params, "command")
	}
	if strings.TrimSpace(cmdStr) == "" {
		return sdk.ToolResult{Content: "error: cmd is required", IsError: true}, nil
	}

	pol, sb, root := s.policyAndRoot(ctx)
	sandboxPerms := strings.TrimSpace(stringParam(params, "sandbox_permissions"))
	if sandboxPerms == "require_escalated" && pol == ApprovalNever {
		return sdk.ToolResult{Content: "blocked: approval_policy is never; sandbox_permissions require_escalated is rejected", IsError: true}, nil
	}

	verdict := EvaluateShellCommand(pol, sb, cmdStr)
	// Enforce loaded .rules (forbidden > prompt > allow) before sandbox/approval
	// evaluation, mirroring codex-rs/core/src/exec_policy.rs:423-516.
	if s.approvals != nil {
		if ruleDec, ruleJust := s.approvals.evaluateCommandRules(cmdStr); ruleDec != ExecRuleNone {
			switch ruleDec {
			case ExecRuleForbidden:
				reason := "blocked by execpolicy forbidden rule"
				if ruleJust != "" {
					reason = ruleJust
				}
				return sdk.ToolResult{Content: "blocked: " + reason, IsError: true}, nil
			case ExecRulePrompt:
				if pol == ApprovalNever {
					return sdk.ToolResult{Content: "blocked: approval required by policy rule, but approval_policy is never", IsError: true}, nil
				}
				reason := "approval required by execpolicy rule"
				if ruleJust != "" {
					reason = ruleJust
				}
				verdict = PolicyVerdict{Decision: DecisionPrompt, Reason: reason, Mutating: true}
			case ExecRuleAllow:
				if verdict.Decision == DecisionPrompt && !verdict.Dangerous {
					verdict = PolicyVerdict{Decision: DecisionAllow}
				}
			}
		}
	}
	execKey := BuildExecApprovalKey(root, cmdStr, params)
	if sandboxPerms == "require_escalated" {
		if s.approvals != nil && s.approvals.isCommandApproved(execKey) {
			verdict = PolicyVerdict{Decision: DecisionAllow}
		} else {
			justification := strings.TrimSpace(stringParam(params, "justification"))
			if justification == "" {
				justification = "Escalated command execution requested"
			}
			prefixRule := stringSliceParam(params["prefix_rule"])
			if blocked, reason := s.promptExecApproval(ctx, execKey, cmdStr, justification, prefixRule, params["additional_permissions"] != nil); blocked {
				return sdk.ToolResult{Content: "blocked: " + reason, IsError: true}, nil
			}
			verdict = PolicyVerdict{Decision: DecisionAllow}
		}
	} else if verdict.Decision == DecisionDeny {
		return sdk.ToolResult{Content: "blocked: " + verdict.Reason, IsError: true}, nil
	} else if verdict.Decision == DecisionPrompt {
		prefixRule := stringSliceParam(params["prefix_rule"])
		if blocked, reason := s.promptExecApproval(ctx, execKey, cmdStr, verdict.Reason, prefixRule, params["additional_permissions"] != nil); blocked {
			return sdk.ToolResult{Content: "blocked: " + reason, IsError: true}, nil
		}
	}

	workdir := root
	if sub := strings.TrimSpace(stringParam(params, "workdir")); sub != "" {
		resolved, err := resolveContainedPath(root, sub, sb == SandboxDangerFullAccess || sandboxPerms == "require_escalated")
		if err != nil {
			return sdk.ToolResult{Content: "error: " + err.Error(), IsError: true}, nil
		}
		workdir = resolved
	}

	yieldMs, _ := intParam(params, "yield_time_ms")
	maxTokens, _ := intParam(params, "max_output_tokens")
	ttyFlag, _ := params["tty"].(bool)
	s.mu.RLock()
	wwCfg := s.cfg.SandboxWorkspaceWrite
	envPolicy := s.cfg.ShellEnvironmentPolicy
	s.mu.RUnlock()
	bypassSandbox := sb == SandboxDangerFullAccess || sandboxPerms == "require_escalated"
	netAccess := sb == SandboxDangerFullAccess ||
		(sb == SandboxWorkspaceWrite && wwCfg.NetworkAccess) ||
		(s.approvals != nil && s.approvals.hasGrantedPermission("network:enabled"))
	sbCfg := &ExecSandboxConfig{
		Mode:                sb,
		WorkspaceRoot:       root,
		Workdir:             workdir,
		WritableRoots:       wwCfg.WritableRoots,
		ExcludeTmpdirEnvVar: wwCfg.ExcludeTmpdirEnvVar,
		ExcludeSlashTmp:     wwCfg.ExcludeSlashTmp,
		NetworkAccess:       netAccess,
		Bypass:              bypassSandbox,
	}
	startOpts := ExecStartOptions{
		Shell:     stringParam(params, "shell"),
		TTY:       ttyFlag,
		Sandbox:   sbCfg,
		EnvPolicy: &envPolicy,
	}
	if rawLogin, ok := params["login"].(bool); ok {
		startOpts.Login = &rawLogin
	}
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-ctx.Done():
			cancel()
		case <-runCtx.Done():
		}
	}()

	res, err := s.execMgr.start(runCtx, workdir, cmdStr, yieldMs, maxTokens, startOpts)
	if err != nil {
		return sdk.ToolResult{Content: "error running exec_command: " + err.Error(), IsError: true}, nil
	}
	// Upstream on-failure escalation path (codex-rs/core/src/tools/orchestrator.rs:367-516,
	// build_denial_reason_from_output:581-585):
	// if a sandboxed command fails with a sandbox denial under approval_policy = on-failure,
	// prompt the user with "command failed; retry without sandbox?" and retry outside the sandbox
	// if approved. Cache the retry decision under SandboxPermissions="require_escalated" so
	// session approval covers future escalated retries of this command.
	if !bypassSandbox && HasOSSandbox() && pol == ApprovalOnFailure && !res.Running && looksLikeSandboxDenial(res.ExitCode, res.Output) {
		prefixRule := stringSliceParam(params["prefix_rule"])
		retryReason := "command failed; retry without sandbox?"
		retryKey := BuildSandboxRetryApprovalKey(root, cmdStr, params)
		if blocked, _ := s.promptExecApprovalWithOptions(ctx, retryKey, cmdStr, retryReason, prefixRule, params["additional_permissions"] != nil, true); !blocked {
			retryOpts := startOpts
			retryCfg := *sbCfg
			retryCfg.Bypass = true
			retryOpts.Sandbox = &retryCfg
			if retryRes, retryErr := s.execMgr.start(runCtx, workdir, cmdStr, yieldMs, maxTokens, retryOpts); retryErr == nil {
				res = retryRes
			}
		}
	}
	s.publishState(ctx)
	return formatExecToolResult(res), nil
}

func (s *codexRuntime) writeStdinTool(ctx sdk.Context, params map[string]any) (any, error) {
	sessionID, ok := intParam(params, "session_id")
	if !ok || sessionID <= 0 {
		return sdk.ToolResult{Content: "error: valid session_id is required", IsError: true}, nil
	}
	chars := stringParam(params, "chars")

	pol, sb, _ := s.policyAndRoot(ctx)
	verdict := EvaluateToolCall(pol, sb, "write_stdin", params)
	if verdict.Decision == DecisionDeny {
		return sdk.ToolResult{Content: "blocked: " + verdict.Reason, IsError: true}, nil
	}

	yieldMs, _ := intParam(params, "yield_time_ms")
	maxTokens, _ := intParam(params, "max_output_tokens")

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-ctx.Done():
			cancel()
		case <-runCtx.Done():
		}
	}()

	res, err := s.execMgr.writeStdin(runCtx, sessionID, chars, yieldMs, maxTokens)
	if err != nil {
		return sdk.ToolResult{Content: "error in write_stdin: " + err.Error(), IsError: true}, nil
	}
	s.publishState(ctx)
	return formatExecToolResult(res), nil
}

func (s *codexRuntime) listMcpResourcesTool(ctx sdk.Context, params map[string]any) (any, error) {
	server := strings.TrimSpace(stringParam(params, "server"))
	cursor := strings.TrimSpace(stringParam(params, "cursor"))
	res, err := ctx.ListMcpResources(server, cursor)
	if err != nil {
		return sdk.ToolResult{Content: fmt.Sprintf("error listing MCP resources: %v", err), IsError: true}, nil
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return sdk.ToolResult{Content: fmt.Sprintf("error encoding MCP resources: %v", err), IsError: true}, nil
	}
	return sdk.ToolResult{Content: string(raw), Details: res}, nil
}

func (s *codexRuntime) listMcpResourceTemplatesTool(ctx sdk.Context, params map[string]any) (any, error) {
	server := strings.TrimSpace(stringParam(params, "server"))
	cursor := strings.TrimSpace(stringParam(params, "cursor"))
	res, err := ctx.ListMcpResourceTemplates(server, cursor)
	if err != nil {
		return sdk.ToolResult{Content: fmt.Sprintf("error listing MCP resource templates: %v", err), IsError: true}, nil
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return sdk.ToolResult{Content: fmt.Sprintf("error encoding MCP resource templates: %v", err), IsError: true}, nil
	}
	return sdk.ToolResult{Content: string(raw), Details: res}, nil
}

func (s *codexRuntime) readMcpResourceTool(ctx sdk.Context, params map[string]any) (any, error) {
	server := strings.TrimSpace(stringParam(params, "server"))
	uri := strings.TrimSpace(stringParam(params, "uri"))
	if server == "" || uri == "" {
		return sdk.ToolResult{Content: "error: server and uri are required", IsError: true}, nil
	}
	res, err := ctx.ReadMcpResource(server, uri)
	if err != nil {
		return sdk.ToolResult{Content: fmt.Sprintf("error reading MCP resource %s from %s: %v", uri, server, err), IsError: true}, nil
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return sdk.ToolResult{Content: fmt.Sprintf("error encoding MCP resource: %v", err), IsError: true}, nil
	}
	return sdk.ToolResult{Content: string(raw), Details: res}, nil
}

func (s *codexRuntime) updatePlanTool(ctx sdk.Context, params map[string]any) (any, error) {
	s.mu.RLock()
	inPlanMode := s.planMode
	s.mu.RUnlock()
	if inPlanMode {
		return sdk.ToolResult{
			Content: "update_plan is unavailable in Plan mode. Plan Mode is a collaboration mode that ends with a <proposed_plan> block; do not call update_plan while in Plan mode.",
			IsError: true,
		}, nil
	}

	steps, err := parsePlanSteps(params["plan"])
	if err != nil {
		return sdk.ToolResult{Content: "invalid plan: " + err.Error(), IsError: true}, nil
	}
	s.setPlan(steps)
	s.publishState(ctx)

	var b strings.Builder
	b.WriteString("Plan updated:")
	for _, st := range steps {
		fmt.Fprintf(&b, "\n- [%s] %s", st.Status, st.Step)
	}
	return sdk.ToolResult{
		Content: b.String(),
		Details: map[string]any{
			"explanation": stringParam(params, "explanation"),
			"plan":        steps,
		},
	}, nil
}

func (s *codexRuntime) requestUserInputTool(ctx sdk.Context, params map[string]any) (any, error) {
	s.mu.RLock()
	inPlanMode := s.planMode
	s.mu.RUnlock()
	if !inPlanMode {
		return sdk.ToolResult{
			Content: "request_user_input is unavailable in Default mode",
			IsError: true,
		}, nil
	}
	if !ctx.HasUI() {
		return sdk.ToolResult{Content: "error: interactive UI is unavailable in this mode", IsError: true}, nil
	}

	rawQuestions, hasQuestions := params["questions"]
	if !hasQuestions || rawQuestions == nil {
		return sdk.ToolResult{Content: "error: questions is required", IsError: true}, nil
	}
	return handleStructuredUserInput(ctx, rawQuestions)
}

func (s *codexRuntime) requestPermissionsTool(ctx sdk.Context, params map[string]any) (any, error) {
	perms, ok := params["permissions"].(map[string]any)
	if !ok || len(perms) == 0 {
		return sdk.ToolResult{Content: "error: permissions object is required", IsError: true}, nil
	}
	reason := strings.TrimSpace(stringParam(params, "reason"))
	if !ctx.HasUI() {
		payload := map[string]any{"permissions": map[string]any{}, "scope": "turn"}
		raw, _ := json.Marshal(payload)
		return sdk.ToolResult{Content: string(raw), Details: payload}, nil
	}

	title := "Grant additional permissions?"
	if reason != "" {
		title = "Grant additional permissions: " + truncateForTitle(reason, 80)
	}
	choice, okSel, err := ctx.Select(title, []string{
		ApprovalOptPermGrantTurn,
		ApprovalOptPermGrantTurnAutoRev,
		ApprovalOptPermGrantSession,
		ApprovalOptPermDeny,
	})
	if err != nil {
		return sdk.ToolResult{Content: fmt.Sprintf("error: permissions prompt failed: %v", err), IsError: true}, nil
	}
	granted := map[string]any{}
	scope := "turn"
	if okSel {
		switch fmt.Sprint(choice) {
		case ApprovalOptPermGrantTurn, ApprovalOptPermGrantTurnAutoRev:
			granted = perms
			scope = "turn"
			if s.approvals != nil {
				s.approvals.grantPermissions("turn", perms)
			}
		case ApprovalOptPermGrantSession:
			granted = perms
			scope = "session"
			if s.approvals != nil {
				s.approvals.grantPermissions("session", perms)
			}
		}
	}
	payload := map[string]any{"permissions": granted, "scope": scope}
	raw, _ := json.Marshal(payload)
	return sdk.ToolResult{Content: string(raw), Details: payload}, nil
}

func (s *codexRuntime) applyPatchTool(ctx sdk.Context, params map[string]any) (any, error) {
	patchText := stringParam(params, "input")
	if strings.TrimSpace(patchText) == "" {
		patchText = stringParam(params, "patch")
	}
	if strings.TrimSpace(patchText) == "" {
		return sdk.ToolResult{Content: "error: input patch text is required", IsError: true}, nil
	}
	pol, sb, root := s.policyAndRoot(ctx)
	verdict := EvaluateToolCallInRoot(pol, sb, root, "apply_patch", params)
	if verdict.Decision == DecisionDeny {
		return sdk.ToolResult{Content: "blocked: " + verdict.Reason, IsError: true}, nil
	}
	// Upgrade sandbox only when EventToolCall recorded an explicit single-use
	// grant or per-file session approval covering every file touched by this
	// patch (read-only -> workspace-write for in-workspace patches, or
	// danger-full-access when the approved patch targets outside-workspace paths).
	effectiveSB := sb
	if verdict.Decision == DecisionPrompt || sb == SandboxReadOnly {
		targetPaths, pathErr := ExtractPatchTargetPathsUncontained(root, patchText)
		if pathErr == nil && s.approvals != nil && s.approvals.consumePatchGrant(ctx.ToolCallID(), patchText, targetPaths) {
			effectiveSB = SandboxDangerFullAccess
		}
	}
	res, err := ApplyPatch(root, effectiveSB, patchText)
	if err != nil {
		if res.HasChanges() {
			s.triggerGitProbe(ctx)
			return sdk.ToolResult{
				Content: fmt.Sprintf("apply_patch failed partway through: %v\n\n%s", err, res.PartialSummary()),
				Details: map[string]any{
					"partial": true,
					"added":   res.Added,
					"updated": res.Updated,
					"moved":   res.Moved,
					"deleted": res.Deleted,
					"error":   err.Error(),
				},
				IsError: true,
			}, nil
		}
		return sdk.ToolResult{Content: "apply_patch failed: " + err.Error(), IsError: true}, nil
	}
	s.triggerGitProbe(ctx)
	return sdk.ToolResult{
		Content: res.Summary(),
		Details: map[string]any{
			"added":   res.Added,
			"updated": res.Updated,
			"moved":   res.Moved,
			"deleted": res.Deleted,
			"patch":   patchText,
		},
	}, nil
}

func (s *codexRuntime) viewImageTool(ctx sdk.Context, params map[string]any) (any, error) {
	rawPath := strings.TrimSpace(stringParam(params, "path"))
	if rawPath == "" {
		return sdk.ToolResult{Content: "error: path is required", IsError: true}, nil
	}
	detail := strings.ToLower(strings.TrimSpace(stringParam(params, "detail")))
	if detail != "" && detail != "high" && detail != "original" {
		return sdk.ToolResult{Content: fmt.Sprintf("error: invalid detail %q (must be 'high' or 'original')", detail), IsError: true}, nil
	}
	_, sb, root := s.policyAndRoot(ctx)
	target, err := resolveContainedPath(root, rawPath, sb == SandboxDangerFullAccess)
	if err != nil {
		return sdk.ToolResult{Content: "error: " + err.Error(), IsError: true}, nil
	}
	info, err := os.Stat(target)
	if err != nil {
		return sdk.ToolResult{Content: fmt.Sprintf("error: cannot stat %s: %v", rawPath, err), IsError: true}, nil
	}
	if info.IsDir() {
		return sdk.ToolResult{Content: fmt.Sprintf("error: %s is a directory", rawPath), IsError: true}, nil
	}
	if info.Size() > maxImageBytes {
		return sdk.ToolResult{Content: fmt.Sprintf("error: image %s exceeds %d byte limit", rawPath, maxImageBytes), IsError: true}, nil
	}

	data, err := os.ReadFile(target)
	if err != nil {
		return sdk.ToolResult{Content: fmt.Sprintf("error reading %s: %v", rawPath, err), IsError: true}, nil
	}

	mimeType := detectImageMIME(target, data)
	if mimeType == "" {
		return sdk.ToolResult{Content: fmt.Sprintf("error: %s is not a supported image format", rawPath), IsError: true}, nil
	}

	w, h := 0, 0
	if cfg, _, decErr := image.DecodeConfig(bytes.NewReader(data)); decErr == nil {
		w, h = cfg.Width, cfg.Height
	}

	encoded := base64.StdEncoding.EncodeToString(data)
	dataURL := fmt.Sprintf("data:%s;base64,%s", mimeType, encoded)

	summary := fmt.Sprintf("Attached image %s (%s, %d bytes", rawPath, mimeType, len(data))
	if w > 0 && h > 0 {
		summary += fmt.Sprintf(", %dx%d", w, h)
	}
	if detail != "" {
		summary += fmt.Sprintf(", detail=%s", detail)
	}
	summary += ")"

	details := map[string]any{
		"path":      rawPath,
		"mimeType":  mimeType,
		"bytes":     len(data),
		"width":     w,
		"height":    h,
		"image_url": dataURL,
	}
	if detail != "" {
		details["detail"] = detail
	}

	return sdk.ToolResult{
		Content: summary,
		Images: []sdk.ImageContent{
			{
				Data:     encoded,
				MimeType: mimeType,
			},
		},
		Details: details,
	}, nil
}

func formatExecToolResult(res ExecOutputResult) sdk.ToolResult {
	var b strings.Builder
	if res.Running {
		fmt.Fprintf(&b, "Process running with session ID %d\n", res.SessionID)
	} else {
		fmt.Fprintf(&b, "Process exited with code %d\n", res.ExitCode)
	}
	if res.Output != "" {
		b.WriteString("Output:\n")
		b.WriteString(res.Output)
	}
	if res.Truncated {
		if !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
		b.WriteString("[output truncated]")
	}
	return sdk.ToolResult{
		Content: strings.TrimRight(b.String(), "\n"),
		Details: res,
		IsError: !res.Running && res.ExitCode != 0,
	}
}

type userInputOption struct {
	Label       string
	Description string
}

type userInputQuestion struct {
	ID       string
	Header   string
	Question string
	Options  []userInputOption
}

func handleStructuredUserInput(ctx sdk.Context, raw any) (sdk.ToolResult, error) {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return sdk.ToolResult{Content: "error: questions must be a non-empty array", IsError: true}, nil
	}

	questions := make([]userInputQuestion, 0, len(items))
	for i, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return sdk.ToolResult{Content: fmt.Sprintf("error: questions[%d] must be an object", i), IsError: true}, nil
		}
		id := strings.TrimSpace(stringParam(m, "id"))
		header := strings.TrimSpace(stringParam(m, "header"))
		qText := strings.TrimSpace(stringParam(m, "question"))
		if id == "" {
			return sdk.ToolResult{Content: fmt.Sprintf("error: questions[%d].id is required", i), IsError: true}, nil
		}
		if qText == "" {
			return sdk.ToolResult{Content: fmt.Sprintf("error: questions[%d].question is required", i), IsError: true}, nil
		}
		q := userInputQuestion{
			ID:       id,
			Header:   header,
			Question: qText,
		}
		if rawOpts, ok := m["options"].([]any); ok {
			for _, ro := range rawOpts {
				switch opt := ro.(type) {
				case string:
					if lbl := strings.TrimSpace(opt); lbl != "" {
						q.Options = append(q.Options, userInputOption{Label: lbl})
					}
				case map[string]any:
					lbl := strings.TrimSpace(stringParam(opt, "label"))
					if lbl != "" {
						q.Options = append(q.Options, userInputOption{
							Label:       lbl,
							Description: strings.TrimSpace(stringParam(opt, "description")),
						})
					}
				}
			}
		}
		if len(q.Options) == 0 {
			return sdk.ToolResult{Content: "request_user_input requires non-empty options for every question", IsError: true}, nil
		}
		questions = append(questions, q)
	}

	answers := make(map[string]map[string][]string, len(questions))
	for _, q := range questions {
		title := q.Question
		if q.Header != "" {
			title = fmt.Sprintf("[%s] %s", q.Header, q.Question)
		}
		labels := make([]string, len(q.Options)+1)
		displayToLabel := make(map[string]string, len(q.Options))
		for i, opt := range q.Options {
			display := opt.Label
			if opt.Description != "" {
				display = fmt.Sprintf("%s — %s", opt.Label, opt.Description)
			}
			labels[i] = display
			displayToLabel[display] = opt.Label
		}
		const otherLabel = "Other (type custom answer)"
		labels[len(q.Options)] = otherLabel
		val, ok, err := ctx.Select(title, labels)
		if err != nil {
			return sdk.ToolResult{Content: fmt.Sprintf("error: select failed for %s: %v", q.ID, err), IsError: true}, nil
		}
		if !ok {
			answers[q.ID] = map[string][]string{"answers": {}}
			continue
		}
		chosen := fmt.Sprint(val)
		if chosen == otherLabel {
			freeVal, freeOK, freeErr := ctx.Input(title, "")
			if freeErr != nil || !freeOK {
				answers[q.ID] = map[string][]string{"answers": {}}
				continue
			}
			answers[q.ID] = map[string][]string{"answers": {fmt.Sprint(freeVal)}}
			continue
		}
		if orig, exists := displayToLabel[chosen]; exists {
			chosen = orig
		}
		answers[q.ID] = map[string][]string{"answers": {chosen}}
	}

	payload := map[string]any{"answers": answers}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return sdk.ToolResult{Content: fmt.Sprintf("error encoding answers: %v", err), IsError: true}, nil
	}
	return sdk.ToolResult{
		Content: string(encoded),
		Details: payload,
	}, nil
}

func parsePlanSteps(raw any) ([]PlanStep, error) {
	items, ok := raw.([]any)
	if !ok {
		return nil, errors.New("plan must be an array")
	}
	steps := make([]PlanStep, 0, len(items))
	inProgressCount := 0
	for i, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("plan[%d] must be an object", i)
		}
		stepText := strings.TrimSpace(stringParam(m, "step"))
		status := strings.TrimSpace(stringParam(m, "status"))
		if stepText == "" {
			return nil, fmt.Errorf("plan[%d].step must not be empty", i)
		}
		switch status {
		case "pending", "completed":
		case "in_progress":
			inProgressCount++
		default:
			return nil, fmt.Errorf("plan[%d].status %q must be pending, in_progress, or completed", i, status)
		}
		steps = append(steps, PlanStep{Step: stepText, Status: status})
	}
	if inProgressCount > 1 {
		return nil, errors.New("at most one plan step may be in_progress")
	}
	return steps, nil
}

func intParam(m map[string]any, key string) (int, bool) {
	if m == nil {
		return 0, false
	}
	v, ok := m[key]
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

func stringSliceParam(raw any) []string {
	arr, ok := raw.([]any)
	if !ok {
		if ss, ok2 := raw.([]string); ok2 {
			return ss
		}
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, el := range arr {
		if s := strings.TrimSpace(fmt.Sprint(el)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func detectImageMIME(path string, data []byte) string {
	// Check magic bytes first.
	switch {
	case len(data) >= 8 && string(data[:8]) == "\x89PNG\r\n\x1a\n":
		return "image/png"
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return "image/jpeg"
	case len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a"):
		return "image/gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	}
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		if mt := mime.TypeByExtension(ext); mt != "" {
			return mt
		}
	}
	return ""
}
