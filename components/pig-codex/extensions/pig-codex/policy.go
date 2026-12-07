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
	// Forced rm (matching upstream codex-rs/shell-command/src/command_safety/is_dangerous_command.rs):
	// any rm (including /bin/rm, sudo rm, env ... rm, nested in shell syntax) with -f / --force / -rf / -fr / -r -f.
	regexp.MustCompile(`(?i)(?:^|[\s|;&` + "`" + `($'"{\n])(?:/[^\s'"]*/)?rm\s+(?:[^|;&\n]*\s)?(?:-[a-z]*f[a-z]*|--force)\b`),
	regexp.MustCompile(`(?i)\bmkfs(\.[a-z0-9]+)?\b`),
	regexp.MustCompile(`(?i)\bdd\s+.*\bof=/dev/`),
	regexp.MustCompile(`(?i)\b(curl|wget)\b[^|]*\|\s*(sh|bash|zsh|dash)\b`),
	regexp.MustCompile(`(?i):\s*\(\s*\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`),
	regexp.MustCompile(`(?i)(?:^|&&|\|\||;|\|)\s*(?:sudo\s+)?(shutdown|reboot|halt|poweroff)\b`),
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
	// Reject shell metacharacters, chaining, pipes, command substitution, and redirections.
	if strings.ContainsAny(trimmed, ">|;&`\n\r") || strings.Contains(trimmed, "$(") {
		return false
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return true
	}
	head := fields[0]
	switch head {
	case "ls", "pwd", "cat", "head", "tail", "wc", "stat", "file", "which", "echo", "printf", "printenv", "date", "uname", "id", "whoami", "rg", "grep", "find", "fd", "tree":
		if head == "find" {
			for _, f := range fields[1:] {
				switch f {
				case "-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls":
					return false
				}
			}
		}
		return true
	case "git":
		if len(fields) < 2 {
			return true
		}
		idx := 1
		for idx < len(fields) && strings.HasPrefix(fields[idx], "-") {
			if fields[idx] == "-C" || fields[idx] == "--git-dir" || fields[idx] == "--work-tree" || fields[idx] == "-c" {
				idx += 2
				continue
			}
			idx++
		}
		if idx >= len(fields) {
			return true
		}
		sub := fields[idx]
		subArgs := fields[idx+1:]
		switch sub {
		case "status", "diff", "log", "show", "rev-parse", "ls-files", "blame", "grep":
			return true
		case "branch":
			// Only allow read-only branch listing flags; reject mutations like -d/-D/-m/-M/-c/-C/--delete/--move/--copy.
			for _, a := range subArgs {
				switch a {
				case "-d", "-D", "-m", "-M", "-c", "-C", "--delete", "--move", "--copy", "--set-upstream-to", "--unset-upstream", "-u", "-f", "--force":
					return false
				}
				if !strings.HasPrefix(a, "-") {
					// Positional argument creates a branch.
					return false
				}
			}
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
	case ApprovalOnFailure, ApprovalOnRequest:
		if readOnly {
			return PolicyVerdict{Decision: DecisionAllow, Mutating: false}
		}
		if sandbox == SandboxWorkspaceWrite || sandbox == SandboxDangerFullAccess {
			return PolicyVerdict{Decision: DecisionAllow, Mutating: true}
		}
		return PolicyVerdict{
			Decision: DecisionPrompt,
			Reason:   fmt.Sprintf("mutating command requires approval under '%s'", policy),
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
	case "shell_command", "exec_command", "bash", "exec":
		cmd := stringParam(input, "command")
		if cmd == "" {
			cmd = stringParam(input, "cmd")
		}
		return EvaluateShellCommand(policy, sandbox, cmd)

	case "write_stdin":
		if chars := stringParam(input, "chars"); chars != "" {
			if sandbox == SandboxReadOnly {
				return PolicyVerdict{
					Decision: DecisionDeny,
					Reason:   "sandbox mode 'read-only' forbids sending stdin input to exec sessions",
					Mutating: true,
				}
			}
		}
		return PolicyVerdict{Decision: DecisionAllow, Mutating: false}

	case "apply_patch":
		if sandbox == SandboxReadOnly {
			if policy == ApprovalNever {
				return PolicyVerdict{
					Decision: DecisionDeny,
					Reason:   "sandbox mode 'read-only' forbids apply_patch",
					Mutating: true,
				}
			}
			return PolicyVerdict{
				Decision: DecisionPrompt,
				Reason:   "sandbox mode 'read-only' requires approval for apply_patch",
				Mutating: true,
			}
		}
		if policy == ApprovalUntrusted {
			return PolicyVerdict{
				Decision: DecisionPrompt,
				Reason:   "approval policy 'untrusted' requires confirmation for apply_patch",
				Mutating: true,
			}
		}
		return PolicyVerdict{Decision: DecisionAllow, Mutating: true}

	case "edit", "write":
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
func enforcePolicyOnContext(ctx sdk.Context, toolName string, verdict PolicyVerdict, detail string) (bool, string) {
	switch verdict.Decision {
	case DecisionAllow:
		return false, ""
	case DecisionDeny:
		return true, verdict.Reason
	case DecisionPrompt:
		if !ctx.HasUI() {
			return true, fmt.Sprintf("approval required for %s (%s), but no interactive UI is available", toolName, verdict.Reason)
		}
		body := verdict.Reason
		if trimmed := strings.TrimSpace(detail); trimmed != "" {
			if len(trimmed) > 300 {
				trimmed = trimmed[:300] + "..."
			}
			body = fmt.Sprintf("%s\n\n%s", trimmed, verdict.Reason)
		}
		confirmed, err := ctx.Confirm(
			fmt.Sprintf("Approve %s?", toolName),
			body,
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

func summarizeToolCallDetail(toolName string, input map[string]any) string {
	switch toolName {
	case "shell_command", "exec_command", "bash", "exec":
		cmd := stringParam(input, "command")
		if cmd == "" {
			cmd = stringParam(input, "cmd")
		}
		if cmd != "" {
			return "Command: " + cmd
		}
	case "apply_patch":
		patchText := stringParam(input, "input")
		if patchText == "" {
			patchText = stringParam(input, "patch")
		}
		if hunks, err := ParsePatch(patchText); err == nil && len(hunks) > 0 {
			parts := make([]string, 0, len(hunks))
			for _, h := range hunks {
				switch h.Kind {
				case HunkAdd:
					parts = append(parts, "A "+h.Path)
				case HunkDelete:
					parts = append(parts, "D "+h.Path)
				case HunkUpdate:
					if h.MovePath != "" {
						parts = append(parts, "R "+h.Path+" -> "+h.MovePath)
					} else {
						parts = append(parts, "M "+h.Path)
					}
				}
			}
			return "Patch: " + strings.Join(parts, ", ")
		}
	case "write_stdin":
		if chars := stringParam(input, "chars"); chars != "" {
			return fmt.Sprintf("Stdin: %q", chars)
		}
	default:
		if p := stringParam(input, "path"); p != "" {
			return "Path: " + p
		}
	}
	return ""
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
