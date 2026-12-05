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
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/MichaelKinsy/PiG/extensions/sdk"
)

const (
	defaultShellTimeout = 30 * time.Second
	maxShellTimeout     = 10 * time.Minute
	maxShellOutputBytes = 256 * 1024 // 256 KiB cap
	maxImageBytes       = 10 * 1024 * 1024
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

// ShellExecResult is the structured result of RunShellCommand.
type ShellExecResult struct {
	Output    string `json:"output"`
	ExitCode  int    `json:"exit_code"`
	TimedOut  bool   `json:"timed_out,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// RunShellCommand executes a command with context timeout, 256 KiB output cap,
// and Unix process-group cleanup.
func RunShellCommand(parent context.Context, workdir, command string, timeout time.Duration) (ShellExecResult, error) {
	if strings.TrimSpace(command) == "" {
		return ShellExecResult{}, errors.New("command must not be empty")
	}
	if timeout <= 0 {
		timeout = defaultShellTimeout
	}
	if timeout > maxShellTimeout {
		timeout = maxShellTimeout
	}
	if parent == nil {
		parent = context.Background()
	}

	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd.exe", "/C", command)
	} else {
		shell := "/bin/sh"
		if _, err := os.Stat("/bin/bash"); err == nil {
			shell = "/bin/bash"
		}
		cmd = exec.CommandContext(ctx, shell, "-lc", command)
	}
	if workdir != "" {
		cmd.Dir = workdir
	}
	configureProcGroup(cmd)
	cmd.WaitDelay = 2 * time.Second

	out := &cappedBuffer{limit: maxShellOutputBytes}
	cmd.Stdout = out
	cmd.Stderr = out

	err := cmd.Run()
	res := ShellExecResult{
		Output:    out.buf.String(),
		Truncated: out.truncated,
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		res.TimedOut = true
		res.ExitCode = 124
		if res.Output != "" && !strings.HasSuffix(res.Output, "\n") {
			res.Output += "\n"
		}
		res.Output += fmt.Sprintf("[command timed out after %s]", timeout)
		return res, nil
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return res, err
	}
	return res, nil
}

func (s *codexRuntime) registerTools(ext *sdk.Extension) {
	// 1. shell_command
	ext.Tool(
		"shell_command",
		"Execute a shell command in the workspace with timeout, 256 KiB output cap, and Codex sandbox/approval enforcement.",
		sdk.Schema{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{
					"type":        "string",
					"description": "Shell command to execute.",
				},
				"workdir": map[string]any{
					"type":        "string",
					"description": "Optional working directory relative to workspace root.",
				},
				"timeout_ms": map[string]any{
					"type":        "integer",
					"description": "Optional timeout in milliseconds (default 30000, max 600000).",
				},
			},
			"required": []string{"command"},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
			command := stringParam(params, "command")
			if strings.TrimSpace(command) == "" {
				return sdk.ToolResult{Content: "error: command is required", IsError: true}, nil
			}
			pol, sb, root := s.policyAndRoot(ctx)
			verdict := EvaluateShellCommand(pol, sb, command)
			if verdict.Decision == DecisionDeny {
				return sdk.ToolResult{Content: "blocked: " + verdict.Reason, IsError: true}, nil
			}

			workdir := root
			if sub := strings.TrimSpace(stringParam(params, "workdir")); sub != "" {
				resolved, err := resolveContainedPath(root, sub, sb == SandboxDangerFullAccess)
				if err != nil {
					return sdk.ToolResult{Content: "error: " + err.Error(), IsError: true}, nil
				}
				workdir = resolved
			}

			timeout := defaultShellTimeout
			if ms, ok := intParam(params, "timeout_ms"); ok && ms > 0 {
				timeout = time.Duration(ms) * time.Millisecond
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

			res, err := RunShellCommand(runCtx, workdir, command, timeout)
			if err != nil {
				return sdk.ToolResult{Content: fmt.Sprintf("error running shell_command: %v", err), IsError: true}, nil
			}
			text := res.Output
			if res.Truncated {
				text += "\n[output truncated at 256 KiB]"
			}
			if text == "" {
				text = fmt.Sprintf("(exit code %d)", res.ExitCode)
			} else if res.ExitCode != 0 && !res.TimedOut {
				if !strings.HasSuffix(text, "\n") {
					text += "\n"
				}
				text += fmt.Sprintf("(exit code %d)", res.ExitCode)
			}
			return sdk.ToolResult{
				Content: text,
				Details: res,
				IsError: res.ExitCode != 0,
			}, nil
		},
	)

	// 2. apply_patch
	ext.Tool(
		"apply_patch",
		"Apply a Codex V4A patch (*** Begin Patch ... *** End Patch) to add, update, move, or delete files within the workspace.",
		sdk.Schema{
			"type": "object",
			"properties": map[string]any{
				"input": map[string]any{
					"type":        "string",
					"description": "Full V4A patch text starting with '*** Begin Patch' and ending with '*** End Patch'.",
				},
			},
			"required": []string{"input"},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
			patchText := stringParam(params, "input")
			if strings.TrimSpace(patchText) == "" {
				patchText = stringParam(params, "patch")
			}
			if strings.TrimSpace(patchText) == "" {
				return sdk.ToolResult{Content: "error: input patch text is required", IsError: true}, nil
			}
			pol, sb, root := s.policyAndRoot(ctx)
			verdict := EvaluateToolCall(pol, sb, "apply_patch", params)
			if verdict.Decision == DecisionDeny {
				return sdk.ToolResult{Content: "blocked: " + verdict.Reason, IsError: true}, nil
			}

			res, err := ApplyPatch(root, sb, patchText)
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
		},
	)

	// 3. update_plan
	ext.Tool(
		"update_plan",
		"Update the current task plan steps (pending, in_progress, completed) and publish live status to the Codex TUI.",
		sdk.Schema{
			"type": "object",
			"properties": map[string]any{
				"explanation": map[string]any{
					"type":        "string",
					"description": "Optional brief explanation of the plan update.",
				},
				"plan": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"step":   map[string]any{"type": "string"},
							"status": map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "completed"}},
						},
						"required": []string{"step", "status"},
					},
				},
			},
			"required": []string{"plan"},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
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
		},
	)

	// 4. view_image
	ext.Tool(
		"view_image",
		"Attach a local image file inside the workspace for visual inspection.",
		sdk.Schema{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{
					"type":        "string",
					"description": "Path to an image file inside the workspace.",
				},
				"detail": map[string]any{
					"type":        "string",
					"enum":        []string{"high", "original"},
					"description": "Optional image detail level ('high' or 'original').",
				},
			},
			"required": []string{"path"},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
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

			summary := fmt.Sprintf("Attached image %s (%s, %d bytes", rawPath, mimeType, len(data))
			if w > 0 && h > 0 {
				summary += fmt.Sprintf(", %dx%d", w, h)
			}
			if detail != "" {
				summary += fmt.Sprintf(", detail=%s", detail)
			}
			summary += ")"

			details := map[string]any{
				"path":     rawPath,
				"mimeType": mimeType,
				"bytes":    len(data),
				"width":    w,
				"height":   h,
			}
			if detail != "" {
				details["detail"] = detail
			}

			return sdk.ToolResult{
				Content: summary,
				Images: []sdk.ImageContent{
					{
						Data:     base64.StdEncoding.EncodeToString(data),
						MimeType: mimeType,
					},
				},
				Details: details,
			}, nil
		},
	)

	// 5. request_user_input
	ext.Tool(
		"request_user_input",
		"Prompt the user interactively in the TUI with structured questions (each with optional choices) or a single question.",
		sdk.Schema{
			"type": "object",
			"properties": map[string]any{
				"questions": map[string]any{
					"type":        "array",
					"description": "Structured list of questions to ask the user.",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"id":       map[string]any{"type": "string", "description": "Stable identifier for this question."},
							"header":   map[string]any{"type": "string", "description": "Short header label for the question."},
							"question": map[string]any{"type": "string", "description": "Question prompt text."},
							"options": map[string]any{
								"type":        "array",
								"description": "Optional selectable choices.",
								"items": map[string]any{
									"type": "object",
									"properties": map[string]any{
										"label":       map[string]any{"type": "string"},
										"description": map[string]any{"type": "string"},
									},
									"required": []string{"label"},
								},
							},
						},
						"required": []string{"id", "question"},
					},
				},
				"question": map[string]any{
					"type":        "string",
					"description": "Fallback single question prompt title.",
				},
				"options": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "Fallback selectable choices for single question mode.",
				},
				"placeholder": map[string]any{
					"type":        "string",
					"description": "Optional placeholder text for free-text input.",
				},
			},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
			if !ctx.HasUI() {
				return sdk.ToolResult{Content: "error: interactive UI is unavailable in this mode", IsError: true}, nil
			}

			// Upstream Codex structured schema: questions: [{id, header, question, options: [{label, description}]}]
			if rawQuestions, hasQuestions := params["questions"]; hasQuestions && rawQuestions != nil {
				return handleStructuredUserInput(ctx, rawQuestions)
			}

			// Fallback flat schema: {question, options, placeholder}
			question := strings.TrimSpace(stringParam(params, "question"))
			if question == "" {
				return sdk.ToolResult{Content: "error: questions or question is required", IsError: true}, nil
			}

			options := stringSliceParam(params["options"])
			if len(options) > 0 {
				val, ok, err := ctx.Select(question, options)
				if err != nil {
					return sdk.ToolResult{Content: fmt.Sprintf("error: select failed: %v", err), IsError: true}, nil
				}
				if !ok {
					return sdk.ToolResult{Content: "User cancelled selection."}, nil
				}
				ans := fmt.Sprint(val)
				return sdk.ToolResult{
					Content: ans,
					Details: map[string]any{"question": question, "answer": ans},
				}, nil
			}

			placeholder := stringParam(params, "placeholder")
			val, ok, err := ctx.Input(question, placeholder)
			if err != nil {
				return sdk.ToolResult{Content: fmt.Sprintf("error: input failed: %v", err), IsError: true}, nil
			}
			if !ok {
				return sdk.ToolResult{Content: "User cancelled input."}, nil
			}
			ans := fmt.Sprint(val)
			return sdk.ToolResult{
				Content: ans,
				Details: map[string]any{"question": question, "answer": ans},
			}, nil
		},
	)

	// 6. exec_command
	ext.Tool(
		"exec_command",
		"Run a shell command in a managed session, returning output immediately or a session_id to continue via write_stdin.",
		sdk.Schema{
			"type": "object",
			"properties": map[string]any{
				"cmd": map[string]any{
					"type":        "string",
					"description": "Shell command to execute.",
				},
				"workdir": map[string]any{
					"type":        "string",
					"description": "Optional working directory relative to workspace root.",
				},
				"yield_time_ms": map[string]any{
					"type":        "integer",
					"description": "How long in milliseconds to wait for output before yielding (default 10000, max 60000).",
				},
				"max_output_tokens": map[string]any{
					"type":        "integer",
					"description": "Optional approximate output token cap for this call.",
				},
			},
			"required": []string{"cmd"},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
			cmdStr := stringParam(params, "cmd")
			if strings.TrimSpace(cmdStr) == "" {
				cmdStr = stringParam(params, "command")
			}
			if strings.TrimSpace(cmdStr) == "" {
				return sdk.ToolResult{Content: "error: cmd is required", IsError: true}, nil
			}

			pol, sb, root := s.policyAndRoot(ctx)
			verdict := EvaluateShellCommand(pol, sb, cmdStr)
			if verdict.Decision == DecisionDeny {
				return sdk.ToolResult{Content: "blocked: " + verdict.Reason, IsError: true}, nil
			}

			workdir := root
			if sub := strings.TrimSpace(stringParam(params, "workdir")); sub != "" {
				resolved, err := resolveContainedPath(root, sub, sb == SandboxDangerFullAccess)
				if err != nil {
					return sdk.ToolResult{Content: "error: " + err.Error(), IsError: true}, nil
				}
				workdir = resolved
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

			res, err := s.execMgr.start(runCtx, workdir, cmdStr, yieldMs, maxTokens)
			if err != nil {
				return sdk.ToolResult{Content: "error running exec_command: " + err.Error(), IsError: true}, nil
			}
			s.publishState(ctx)
			return formatExecToolResult(res), nil
		},
	)

	// 7. write_stdin
	ext.Tool(
		"write_stdin",
		"Write characters to a running exec_command session's stdin (or poll with empty chars) and return newly available output.",
		sdk.Schema{
			"type": "object",
			"properties": map[string]any{
				"session_id": map[string]any{
					"type":        "integer",
					"description": "Session ID returned by exec_command.",
				},
				"chars": map[string]any{
					"type":        "string",
					"description": "Characters to write to stdin (empty string polls for output).",
				},
				"yield_time_ms": map[string]any{
					"type":        "integer",
					"description": "How long in milliseconds to wait for output before yielding (default 10000, max 60000).",
				},
				"max_output_tokens": map[string]any{
					"type":        "integer",
					"description": "Optional approximate output token cap for this call.",
				},
			},
			"required": []string{"session_id"},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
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
		},
	)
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
		qText := strings.TrimSpace(stringParam(m, "question"))
		if id == "" {
			id = fmt.Sprintf("q%d", i+1)
		}
		if qText == "" {
			return sdk.ToolResult{Content: fmt.Sprintf("error: questions[%d].question is required", i), IsError: true}, nil
		}
		q := userInputQuestion{
			ID:       id,
			Header:   strings.TrimSpace(stringParam(m, "header")),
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
		questions = append(questions, q)
	}

	answers := make(map[string]map[string][]string, len(questions))
	for _, q := range questions {
		title := q.Question
		if q.Header != "" {
			title = fmt.Sprintf("[%s] %s", q.Header, q.Question)
		}
		if len(q.Options) > 0 {
			labels := make([]string, len(q.Options))
			displayToLabel := make(map[string]string, len(q.Options))
			for i, opt := range q.Options {
				display := opt.Label
				if opt.Description != "" {
					display = fmt.Sprintf("%s — %s", opt.Label, opt.Description)
				}
				labels[i] = display
				displayToLabel[display] = opt.Label
			}
			val, ok, err := ctx.Select(title, labels)
			if err != nil {
				return sdk.ToolResult{Content: fmt.Sprintf("error: select failed for %s: %v", q.ID, err), IsError: true}, nil
			}
			if !ok {
				answers[q.ID] = map[string][]string{"answers": {}}
				continue
			}
			chosen := fmt.Sprint(val)
			if orig, exists := displayToLabel[chosen]; exists {
				chosen = orig
			}
			answers[q.ID] = map[string][]string{"answers": {chosen}}
		} else {
			val, ok, err := ctx.Input(title, "")
			if err != nil {
				return sdk.ToolResult{Content: fmt.Sprintf("error: input failed for %s: %v", q.ID, err), IsError: true}, nil
			}
			if !ok {
				answers[q.ID] = map[string][]string{"answers": {}}
				continue
			}
			answers[q.ID] = map[string][]string{"answers": {fmt.Sprint(val)}}
		}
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
