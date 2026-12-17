package pigcodex

import (
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

//go:embed assets/prompts/*
var embeddedPromptFS embed.FS

func mustReadPromptAsset(name string) string {
	raw, err := embeddedPromptFS.ReadFile("assets/prompts/" + name)
	if err != nil {
		panic(fmt.Sprintf("pig-codex: missing embedded prompt asset %q: %v", name, err))
	}
	return string(raw)
}

var (
	BaseInstructionsDefaultTemplate    = mustReadPromptAsset("base_instructions_default.md")
	PlanModeTemplate                   = mustReadPromptAsset("plan.md")
	DefaultModeTemplate                = mustReadPromptAsset("default.md")
	SandboxReadOnlyTemplate            = mustReadPromptAsset("sandbox_read_only.md")
	SandboxWorkspaceWriteTemplate      = mustReadPromptAsset("sandbox_workspace_write.md")
	SandboxDangerFullAccessTemplate    = mustReadPromptAsset("sandbox_danger_full_access.md")
	ApprovalOnRequestTemplate          = mustReadPromptAsset("approval_on_request.md")
	ApprovalOnRequestPermRuleTemplate  = mustReadPromptAsset("approval_on_request_rule_request_permission.md")
	ApprovalUnlessTrustedTemplate      = mustReadPromptAsset("approval_unless_trusted.md")
	ApprovalNeverTemplate              = mustReadPromptAsset("approval_never.md")
	ApprovalNeverFullAccessTemplate    = mustReadPromptAsset("approval_never_full_access.md")
	ApprovedPrefixesTemplate           = mustReadPromptAsset("approved_prefixes.md")
	CompactSummarizationPromptTemplate = mustReadPromptAsset("compact_prompt.md")
	CompactSummaryPrefixTemplate       = mustReadPromptAsset("compact_summary_prefix.md")
	ReviewRubricTemplate               = mustReadPromptAsset("review_rubric.md")
	ApplyPatchLarkGrammar              = mustReadPromptAsset("apply_patch.lark")
)

const (
	writableRootTemplate    = " The writable root is {{ roots }}."
	writableRootsTemplate   = " The writable roots are {{ roots }}."
	deniedReadsPolicyText   = "The active permission profile denies reading these paths/globs. Do not request escalation or additional permissions to read them; these denials are policy restrictions."
	omittedPermissionPaths  = "Additional permission paths/globs are omitted. All restrictions still apply; do not use escalation or additional permissions to bypass omitted read denials."
	requestPermissionsIntro = "# request_permissions Tool\n\nThe built-in `request_permissions` tool is available in this session. Invoke it when you need to request additional `network` or `file_system` permissions before later shell-like commands need them. Request only the specific permissions required for the task."
	autoReviewSuffix        = "`approvals_reviewer` is `auto_review`: Sandbox escalations with require_escalated will be reviewed for compliance with the policy. If a rejection happens, you should proceed only with a materially safer alternative, or inform the user of the risk and send a final message to ask for approval."
)

// PermissionsPromptOptions configures rendering of the upstream
// <permissions instructions>...</permissions instructions> developer fragment.
type PermissionsPromptOptions struct {
	SandboxMode                    SandboxMode
	ApprovalPolicy                 ApprovalPolicy
	NetworkAccess                  string // "restricted" or "enabled"
	WritableRoots                  []string
	DeniedReadPaths                []string
	DeniedReadGlobs                []string
	ApprovedCommandPrefixes        [][]string
	ExecPermissionApprovalsEnabled bool
	RequestPermissionsToolEnabled  bool
	AutoReview                     bool
}

// RenderPermissionsInstructions renders the upstream <permissions instructions>
// developer block matching codex-rs/prompts/src/permissions_instructions.rs.
func RenderPermissionsInstructions(opts PermissionsPromptOptions) string {
	networkAccess := strings.TrimSpace(opts.NetworkAccess)
	if networkAccess == "" {
		if opts.SandboxMode == SandboxDangerFullAccess {
			networkAccess = "enabled"
		} else {
			networkAccess = "restricted"
		}
	}

	var sandboxTemplate string
	switch opts.SandboxMode {
	case SandboxReadOnly:
		sandboxTemplate = SandboxReadOnlyTemplate
	case SandboxDangerFullAccess:
		sandboxTemplate = SandboxDangerFullAccessTemplate
	default:
		sandboxTemplate = SandboxWorkspaceWriteTemplate
	}
	sandboxText := strings.ReplaceAll(sandboxTemplate, "{{ network_access }}", networkAccess)

	var body strings.Builder
	appendSection := func(section string) {
		if section == "" {
			return
		}
		if body.Len() > 0 && !strings.HasSuffix(body.String(), "\n") {
			body.WriteByte('\n')
		}
		body.WriteString(section)
	}

	appendSection(sandboxText)
	appendSection(renderApprovalInstructions(opts))

	if len(opts.WritableRoots) > 0 && opts.SandboxMode == SandboxWorkspaceWrite {
		roots := make([]string, len(opts.WritableRoots))
		for i, r := range opts.WritableRoots {
			roots[i] = "`" + r + "`"
		}
		rootsList := strings.Join(roots, ", ")
		if len(roots) == 1 {
			appendSection(strings.ReplaceAll(writableRootTemplate, "{{ roots }}", rootsList))
		} else {
			appendSection(strings.ReplaceAll(writableRootsTemplate, "{{ roots }}", rootsList))
		}
	}

	if len(opts.DeniedReadPaths) > 0 || len(opts.DeniedReadGlobs) > 0 {
		var entries []string
		for _, p := range opts.DeniedReadPaths {
			entries = append(entries, "- path `"+p+"`")
		}
		for _, g := range opts.DeniedReadGlobs {
			entries = append(entries, "- glob `"+g+"`")
		}
		appendSection("## Denied filesystem reads\n" + deniedReadsPolicyText + "\n" + strings.Join(entries, "\n"))
	}

	text := body.String()
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return "<permissions instructions>\n" + text + "</permissions instructions>"
}

func renderApprovalInstructions(opts PermissionsPromptOptions) string {
	var sections []string
	switch opts.ApprovalPolicy {
	case ApprovalNever:
		// codex-rs/prompts/src/permissions_instructions.rs (#66456, #66514):
		// omit sandbox_permissions escalation guidance only when both disk and
		// network access are unrestricted.
		if opts.SandboxMode == SandboxDangerFullAccess && strings.TrimSpace(opts.NetworkAccess) == "enabled" {
			return ApprovalNeverFullAccessTemplate
		}
		return ApprovalNeverTemplate
	case ApprovalUntrusted:
		sections = append(sections, ApprovalUnlessTrustedTemplate)
		if opts.RequestPermissionsToolEnabled {
			sections = append(sections, requestPermissionsIntro)
		}
	default: // ApprovalOnRequest, ApprovalOnFailure
		if opts.ExecPermissionApprovalsEnabled {
			sections = append(sections, ApprovalOnRequestPermRuleTemplate)
		} else {
			sections = append(sections, ApprovalOnRequestTemplate)
		}
		if opts.RequestPermissionsToolEnabled {
			sections = append(sections, requestPermissionsIntro)
		}
		if prefixText := formatApprovedCommandPrefixes(opts.ApprovedCommandPrefixes); prefixText != "" {
			sections = append(sections, prefixText)
		}
	}
	out := strings.Join(sections, "\n\n")
	if opts.AutoReview {
		out += "\n\n" + autoReviewSuffix
	}
	return out
}

func formatApprovedCommandPrefixes(prefixes [][]string) string {
	if len(prefixes) == 0 {
		return ""
	}
	formatted := make([]string, 0, len(prefixes))
	for _, p := range prefixes {
		if len(p) == 0 {
			continue
		}
		raw, err := json.Marshal(p)
		if err != nil {
			continue
		}
		formatted = append(formatted, string(raw))
	}
	if len(formatted) == 0 {
		return ""
	}
	slices.Sort(formatted)
	formatted = slices.Compact(formatted)
	tmpl := strings.TrimRight(ApprovedPrefixesTemplate, "\n")
	return strings.ReplaceAll(tmpl, "{{ approved_prefixes }}", strings.Join(formatted, ", "))
}

// RenderCollaborationModeFragment renders the upstream <collaboration_mode>...</collaboration_mode>
// developer fragment for Plan or Default mode.
func RenderCollaborationModeFragment(planMode bool, updatePlanEnabled bool) string {
	var body string
	if planMode {
		body = PlanModeTemplate
	} else {
		body = DefaultModeTemplate
	}
	if !updatePlanEnabled {
		body = StripUpdatePlanInstructions(body)
	}
	return "<collaboration_mode>" + body + "</collaboration_mode>"
}

// StripUpdatePlanInstructions ports codex-rs/prompts/src/update_plan_instructions.rs:
// removes Codex-owned checklist/update_plan guidance sections when update_plan is disabled.
func StripUpdatePlanInstructions(instructions string) string {
	if instructions == "" {
		return ""
	}
	lines := splitInclusiveLines(instructions)
	var b strings.Builder
	b.Grow(len(instructions))
	for i := 0; i < len(lines); {
		trimmed := strings.TrimRight(lines[i], "\r\n")
		if trimmed == "## Planning" ||
			trimmed == "## `update_plan`" ||
			trimmed == "## Plan tool" ||
			trimmed == "## Plan Mode vs update_plan tool" {
			end := len(lines)
			for next := i + 1; next < len(lines); next++ {
				if strings.HasPrefix(lines[next], "# ") || strings.HasPrefix(lines[next], "## ") {
					end = next
					break
				}
			}
			isChecklist := trimmed != "## Planning"
			if !isChecklist {
				for k := i; k < end; k++ {
					if strings.HasPrefix(lines[k], "You have access to an `update_plan` tool") ||
						strings.HasPrefix(lines[k], "When `update_plan` is available, follow this section") {
						isChecklist = true
						break
					}
				}
			}
			if isChecklist {
				i = end
				continue
			}
		}

		if trimmed == "Progress visibility:" &&
			i+1 < len(lines) &&
			strings.HasPrefix(lines[i+1], "If update_plan is available") {
			i += 2
			if i < len(lines) && strings.TrimSpace(lines[i]) == "" {
				i++
			}
			continue
		}

		if strings.HasPrefix(trimmed, "- Use the plan tool ") ||
			strings.HasPrefix(trimmed, "- If you create a checklist or task list,") {
			i++
			for i < len(lines) && (strings.HasPrefix(lines[i], " ") || strings.HasPrefix(lines[i], "\t")) {
				i++
			}
			continue
		}

		b.WriteString(lines[i])
		i++
	}
	return b.String()
}

func splitInclusiveLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i+1])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// EnvironmentContextOptions configures rendering of the upstream
// <environment_context>...</environment_context> XML fragment.
type EnvironmentContextOptions struct {
	Cwd           string
	Shell         string
	CurrentDate   string
	Timezone      string
	SandboxMode   SandboxMode
	NetworkAccess string
}

// RenderEnvironmentContext renders the upstream <environment_context> XML block
// matching codex-rs/core/src/context/world_state/environment.rs.
func RenderEnvironmentContext(opts EnvironmentContextOptions) string {
	var b strings.Builder
	b.WriteString("<environment_context>\n")
	if opts.Cwd != "" {
		b.WriteString("  <cwd>")
		writeXMLEscaped(&b, opts.Cwd)
		b.WriteString("</cwd>\n")
	}
	shellName := opts.Shell
	if shellName == "" {
		shellName = detectUserShellName()
	}
	if shellName != "" {
		b.WriteString("  <shell>")
		writeXMLEscaped(&b, shellName)
		b.WriteString("</shell>\n")
	}
	if opts.CurrentDate != "" {
		b.WriteString("  <current_date>")
		writeXMLEscaped(&b, opts.CurrentDate)
		b.WriteString("</current_date>\n")
	}
	if opts.Timezone != "" {
		b.WriteString("  <timezone>")
		writeXMLEscaped(&b, opts.Timezone)
		b.WriteString("</timezone>\n")
	}
	if opts.NetworkAccess != "" {
		b.WriteString("  <network access=\"")
		writeXMLEscaped(&b, opts.NetworkAccess)
		b.WriteString("\" />\n")
	}
	if opts.Cwd != "" {
		b.WriteString("  <filesystem><workspace_roots><root>")
		writeXMLEscaped(&b, opts.Cwd)
		b.WriteString("</root></workspace_roots>")
		switch opts.SandboxMode {
		case SandboxDangerFullAccess:
			b.WriteString("<permission_profile type=\"disabled\"><file_system type=\"unrestricted\" /></permission_profile>")
		case SandboxReadOnly:
			b.WriteString("<permission_profile type=\"managed\"><file_system type=\"restricted\" /></permission_profile>")
		default:
			b.WriteString("<permission_profile type=\"managed\"><file_system type=\"restricted\"><entry path=\"")
			writeXMLEscaped(&b, opts.Cwd)
			b.WriteString("\" access=\"write\" /></file_system></permission_profile>")
		}
		b.WriteString("</filesystem>\n")
	}
	b.WriteString("</environment_context>")
	return b.String()
}

func detectUserShellName() string {
	if sh := strings.TrimSpace(os.Getenv("SHELL")); sh != "" {
		return filepath.Base(sh)
	}
	if runtime.GOOS == "windows" {
		return "powershell"
	}
	return "sh"
}

func currentDateAndTimezone() (string, string) {
	now := time.Now()
	tz, _ := now.Zone()
	return now.Format("2006-01-02"), tz
}

func writeXMLEscaped(b *strings.Builder, s string) {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\'':
			b.WriteString("&apos;")
		default:
			b.WriteByte(s[i])
		}
	}
}

// RenderDeveloperInstructions wraps user/project developer_instructions in
// upstream's <developer_instructions>...</developer_instructions> block.
func RenderDeveloperInstructions(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}
	return "<developer_instructions>\n" + trimmed + "\n</developer_instructions>"
}

// RenderManagedDeveloperInstructions wraps enterprise managed_config.toml
// developer_instructions and requirements.toml additional_developer_instructions
// in upstream's <managed_developer_instructions>...</managed_developer_instructions> block.
func RenderManagedDeveloperInstructions(managedDev, additionalReqDev string) string {
	var parts []string
	if t := strings.TrimSpace(managedDev); t != "" {
		parts = append(parts, t)
	}
	if t := strings.TrimSpace(additionalReqDev); t != "" {
		parts = append(parts, t)
	}
	if len(parts) == 0 {
		return ""
	}
	return "<managed_developer_instructions>\n" + strings.Join(parts, "\n\n") + "\n</managed_developer_instructions>"
}

// RenderAgentsUserInstructions wraps AGENTS.md content in upstream's
// `# AGENTS.md instructions for <dir>\n\n<INSTRUCTIONS>\n...\n</INSTRUCTIONS>` format.
func RenderAgentsUserInstructions(dir, text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	header := "# AGENTS.md instructions"
	if dir != "" {
		header += " for " + dir
	}
	return header + "\n\n<INSTRUCTIONS>\n" + text + "\n</INSTRUCTIONS>"
}

// ResolveBaseModelInstructions resolves model_instructions_file (if configured),
// otherwise the bundled upstream default model catalog base instructions template.
func ResolveBaseModelInstructions(cfg CodexConfig, updatePlanEnabled bool) string {
	var text string
	if path := strings.TrimSpace(cfg.ModelInstructionsFile); path != "" {
		if raw, err := os.ReadFile(path); err == nil {
			text = string(raw)
		}
	}
	if text == "" {
		text = BaseInstructionsDefaultTemplate
	}
	if !updatePlanEnabled {
		text = StripUpdatePlanInstructions(text)
	}
	return text
}
