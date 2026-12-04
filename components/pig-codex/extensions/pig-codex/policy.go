package pigcodex

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/MichaelKinsy/PiG/extensions/sdk"
)

// PolicyDecision is the outcome of evaluating a tool call or command against
// Codex's approval policy and sandbox mode.
type PolicyDecision string

const (
	DecisionAllow  PolicyDecision = "allow"
	DecisionPrompt PolicyDecision = "prompt"
	DecisionDeny   PolicyDecision = "deny"
)

// PolicyVerdict explains why a tool call was allowed, prompted, or denied.
type PolicyVerdict struct {
	Decision  PolicyDecision `json:"decision"`
	Reason    string         `json:"reason,omitempty"`
	Dangerous bool           `json:"dangerous,omitempty"`
	Mutating  bool           `json:"mutating,omitempty"`
}

var dangerousPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\brm\s+-[a-z]*r[a-z]*f\b|\brm\s+-[a-z]*f[a-z]*r\b|\brm\s+--recursive\s+--force\b`),
	regexp.MustCompile(`(?i)\bmkfs(\.[a-z0-9]+)?\b`),
	regexp.MustCompile(`(?i)\bdd\s+.*\bof=/dev/`),
	regexp.MustCompile(`(?i)\b(curl|wget)\b[^|]*\|\s*(sh|bash|zsh|dash)\b`),
	regexp.MustCompile(`(?i):\s*\(\s*\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`),
	regexp.MustCompile(`(?i)\b(shutdown|reboot|halt|poweroff)\b`),
	regexp.MustCompile(`(?i)\bchmod\s+-R\s+777\s+/`),
	regexp.MustCompile(`(?i)\bchown\s+-R\b.*\s+/`),
	regexp.MustCompile(`(?i)\bgit\s+push\b.*(--force|-f)\b`),
	regexp.MustCompile(`(?i)\bgit\s+reset\s+--hard\b`),
	regexp.MustCompile(`(?i)>\s*/dev/(sd[a-z]|nvme|disk)`),
}

// IsDangerousCommand reports whether a shell command matches known destructive
// or remote-code-execution patterns and returns the matched reason.
func IsDangerousCommand(cmd string) (bool, string) {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return false, ""
	}
	for _, pat := range dangerousPatterns {
		if m := pat.FindString(trimmed); m != "" {
			return true, fmt.Sprintf("dangerous command pattern detected (%q)", m)
		}
	}
	return false, ""
}

// IsReadOnlyCommand heuristically checks whether a shell command is strictly read-only.
func IsReadOnlyCommand(cmd string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return true
	}
	// Output redirections or command chaining with mutating operators are not read-only.
	if strings.ContainsAny(trimmed, ">") {
		return false
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return true
	}
	head := fields[0]
	switch head {
	case "ls", "pwd", "cat", "head", "tail", "wc", "stat", "file", "which", "echo", "printf", "env", "printenv", "date", "uname", "id", "whoami", "rg", "grep", "find", "fd", "tree":
		if head == "find" && (strings.Contains(trimmed, "-delete") || strings.Contains(trimmed, "-exec")) {
			return false
		}
		return true
	case "git":
		if len(fields) < 2 {
			return true
		}
		sub := fields[1]
		if sub == "--no-optional-locks" && len(fields) >= 3 {
			sub = fields[2]
		}
		switch sub {
		case "status", "diff", "log", "show", "branch", "rev-parse", "ls-files", "blame", "grep":
			return true
		}
	}
	return false
}

// EvaluateShellCommand evaluates a shell command against approvalPolicy and sandboxMode.
func EvaluateShellCommand(policy ApprovalPolicy, sandbox SandboxMode, cmd string) PolicyVerdict {
	dangerous, dangerReason := IsDangerousCommand(cmd)
	readOnly := !dangerous && IsReadOnlyCommand(cmd)
	mutating := !readOnly

	// Read-only sandbox forbids mutating or dangerous shell commands.
	if sandbox == SandboxReadOnly && (dangerous || mutating) {
		reason := "sandbox mode 'read-only' forbids mutating shell commands"
		if dangerous {
			reason = fmt.Sprintf("sandbox mode 'read-only' blocks command: %s", dangerReason)
		}
		return PolicyVerdict{
			Decision:  DecisionDeny,
			Reason:    reason,
			Dangerous: dangerous,
			Mutating:  mutating,
		}
	}

	if dangerous {
		if policy == ApprovalNever && sandbox == SandboxDangerFullAccess {
			return PolicyVerdict{Decision: DecisionAllow, Dangerous: true, Mutating: true}
		}
		if policy == ApprovalNever {
			return PolicyVerdict{
				Decision:  DecisionDeny,
				Reason:    fmt.Sprintf("blocked under %s sandbox: %s", sandbox, dangerReason),
				Dangerous: true,
				Mutating:  true,
			}
		}
		return PolicyVerdict{
			Decision:  DecisionPrompt,
			Reason:    dangerReason,
			Dangerous: true,
			Mutating:  true,
		}
	}

	switch policy {
	case ApprovalNever:
		return PolicyVerdict{Decision: DecisionAllow, Mutating: mutating}
	case ApprovalOnFailure:
		return PolicyVerdict{Decision: DecisionAllow, Mutating: mutating}
	case ApprovalOnRequest:
		if readOnly {
			return PolicyVerdict{Decision: DecisionAllow, Mutating: false}
		}
		if sandbox == SandboxWorkspaceWrite || sandbox == SandboxDangerFullAccess {
			return PolicyVerdict{Decision: DecisionAllow, Mutating: true}
		}
		return PolicyVerdict{
			Decision: DecisionPrompt,
			Reason:   "mutating command requires approval under 'on-request'",
			Mutating: true,
		}
	case ApprovalUntrusted:
		if readOnly {
			return PolicyVerdict{Decision: DecisionAllow, Mutating: false}
		}
		return PolicyVerdict{
			Decision: DecisionPrompt,
			Reason:   "untrusted approval policy requires confirmation for non-read-only commands",
			Mutating: true,
		}
	default:
		return PolicyVerdict{Decision: DecisionAllow, Mutating: mutating}
	}
}

// EvaluateToolCall evaluates any PiG/Codex tool call against policy + sandbox.
func EvaluateToolCall(policy ApprovalPolicy, sandbox SandboxMode, toolName string, input map[string]any) PolicyVerdict {
	switch toolName {
	case "shell_command", "bash", "exec":
		cmd := stringParam(input, "command")
		if cmd == "" {
			cmd = stringParam(input, "cmd")
		}
		return EvaluateShellCommand(policy, sandbox, cmd)

	case "apply_patch", "edit", "write":
		if sandbox == SandboxReadOnly {
			return PolicyVerdict{
				Decision: DecisionDeny,
				Reason:   fmt.Sprintf("sandbox mode 'read-only' forbids %s", toolName),
				Mutating: true,
			}
		}
		if policy == ApprovalUntrusted {
			return PolicyVerdict{
				Decision: DecisionPrompt,
				Reason:   fmt.Sprintf("approval policy 'untrusted' requires confirmation for %s", toolName),
				Mutating: true,
			}
		}
		return PolicyVerdict{Decision: DecisionAllow, Mutating: true}

	case "view_image", "read", "grep", "glob", "update_plan", "request_user_input":
		return PolicyVerdict{Decision: DecisionAllow, Mutating: false}

	default:
		if policy == ApprovalUntrusted {
			return PolicyVerdict{
				Decision: DecisionPrompt,
				Reason:   fmt.Sprintf("approval policy 'untrusted' requires confirmation for tool %q", toolName),
			}
		}
		return PolicyVerdict{Decision: DecisionAllow}
	}
}

// enforcePolicyOnContext applies a PolicyVerdict during EventToolCall or tool execution.
// Returns (blocked, reason).
func enforcePolicyOnContext(ctx sdk.Context, toolName string, verdict PolicyVerdict) (bool, string) {
	switch verdict.Decision {
	case DecisionAllow:
		return false, ""
	case DecisionDeny:
		return true, verdict.Reason
	case DecisionPrompt:
		if !ctx.HasUI() {
			return true, fmt.Sprintf("approval required for %s (%s), but no interactive UI is available", toolName, verdict.Reason)
		}
		confirmed, err := ctx.Confirm(
			fmt.Sprintf("Approve %s?", toolName),
			verdict.Reason,
		)
		if err != nil {
			return true, fmt.Sprintf("approval dialog failed: %v", err)
		}
		if b, ok := confirmed.(bool); ok && b {
			return false, ""
		}
		return true, fmt.Sprintf("user denied %s (%s)", toolName, verdict.Reason)
	default:
		return false, ""
	}
}

func stringParam(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func PermissionsLabel(policy ApprovalPolicy, sandbox SandboxMode) string {
	switch {
	case sandbox == SandboxReadOnly:
		return "read-only"
	case sandbox == SandboxDangerFullAccess && policy == ApprovalNever:
		return "full-access"
	case sandbox == SandboxWorkspaceWrite && policy == ApprovalNever:
		return "full-auto"
	default:
		return fmt.Sprintf("%s / %s", sandbox, policy)
	}
}
