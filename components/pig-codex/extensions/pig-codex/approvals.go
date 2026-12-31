package pigcodex

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/Pi-in-Go/PiG/extensions/sdk"
)

// Upstream approval option labels from codex-rs/tui/src/bottom_pane/approval_overlay.rs.
const (
	ApprovalOptYesProceed                 = "Yes, proceed"
	ApprovalOptYesDontAskSessionCmd       = "Yes, and don't ask again for this command in this session"
	ApprovalOptYesDontAskSessionFiles     = "Yes, and don't ask again for these files"
	ApprovalOptYesAllowPermissionsSession = "Yes, and allow these permissions for this session"
	ApprovalOptNoTellCodexDifferently     = "No, and tell Codex what to do differently"

	ApprovalOptPermGrantTurn        = "Yes, grant these permissions for this turn"
	ApprovalOptPermGrantTurnAutoRev = "Yes, grant for this turn with strict auto review"
	ApprovalOptPermGrantSession     = "Yes, grant these permissions for this session"
	ApprovalOptPermDeny             = "No, continue without permissions"
)

// ApprovalPrefixOptionLabel formats upstream's prefix-rule persistence label.
func ApprovalPrefixOptionLabel(prefix []string) string {
	return fmt.Sprintf("Yes, and don't ask again for commands that start with `%s`", strings.Join(prefix, " "))
}

// ApprovalOutcome represents the user's decision from an approval dialog.
type ApprovalOutcome int

const (
	ApprovalOutcomeDeny ApprovalOutcome = iota
	ApprovalOutcomeAccept
	ApprovalOutcomeAcceptForSession
	ApprovalOutcomeAcceptWithPrefixRule
	ApprovalOutcomeCancel
)

// approvalStore manages in-session approval grants and persistent prefix rules
// written to Pig-owned rules files (never mutating ~/.codex/config.toml).
type approvalStore struct {
	mu                sync.RWMutex
	sessionCommands   map[string]bool
	sessionPatchFiles map[string]bool
	patchGrants       map[string]int
	sessionPerms      map[string]bool
	turnPerms         map[string]bool
	allowedPrefixes   [][]string
	ruleSet           *ExecPolicyRuleSet
	rulesFilePath     string
}

func newApprovalStore() *approvalStore {
	return &approvalStore{
		sessionCommands:   map[string]bool{},
		sessionPatchFiles: map[string]bool{},
		patchGrants:       map[string]int{},
		sessionPerms:      map[string]bool{},
		turnPerms:         map[string]bool{},
		ruleSet:           &ExecPolicyRuleSet{},
	}
}

func (a *approvalStore) setRulesFilePath(path string) {
	a.mu.Lock()
	a.rulesFilePath = path
	a.mu.Unlock()
}

func (a *approvalStore) resetSession() {
	a.mu.Lock()
	a.sessionCommands = map[string]bool{}
	a.sessionPatchFiles = map[string]bool{}
	a.patchGrants = map[string]int{}
	a.sessionPerms = map[string]bool{}
	a.turnPerms = map[string]bool{}
	a.mu.Unlock()
}

func (a *approvalStore) resetTurn() {
	a.mu.Lock()
	a.turnPerms = map[string]bool{}
	a.mu.Unlock()
}

func (a *approvalStore) grantPermissions(scope string, perms map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	dst := a.turnPerms
	if scope == "session" {
		dst = a.sessionPerms
	}
	if netMap, ok := perms["network"].(map[string]any); ok {
		if enabled, ok := netMap["enabled"].(bool); ok && enabled {
			dst["network:enabled"] = true
		}
	}
	if fsMap, ok := perms["file_system"].(map[string]any); ok {
		for _, p := range stringSliceParam(fsMap["read"]) {
			dst["fs:read:"+p] = true
		}
		for _, p := range stringSliceParam(fsMap["write"]) {
			dst["fs:write:"+p] = true
		}
	}
}

func (a *approvalStore) hasGrantedPermission(key string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.sessionPerms[key] || a.turnPerms[key]
}

// loadRulesFromFile loads Codex Starlark `.rules` files (prefix_rule with
// pattern/alternatives, decision allow|prompt|forbidden, match/not_match,
// justification, canonical_matching) per codex-rs/execpolicy/src/parser.rs:334-396.
// Any parse error is recorded on ruleSet so evaluation fails closed instead of
// silently skipping a forbidden/prompt rule.
func (a *approvalStore) loadRulesFromFile(path string) {
	if path == "" {
		return
	}
	rs, _ := loadExecPolicyFile(path)
	if rs == nil {
		return
	}
	a.mu.Lock()
	if a.ruleSet == nil {
		a.ruleSet = &ExecPolicyRuleSet{}
	}
	a.ruleSet.Merge(rs)
	for _, r := range rs.Rules {
		if r.Decision == ExecRuleAllow {
			var flat []string
			ok := true
			for _, pt := range r.Pattern {
				if len(pt.Alts) != 1 {
					ok = false
					break
				}
				flat = append(flat, pt.Alts[0])
			}
			if ok && len(flat) > 0 && !containsPrefix(a.allowedPrefixes, flat) {
				a.allowedPrefixes = append(a.allowedPrefixes, flat)
			}
		}
	}
	a.mu.Unlock()
}

// evaluateCommandRules returns the strictest matching execpolicy rule decision
// for cmd (Forbidden > Prompt > Allow > None).
func (a *approvalStore) evaluateCommandRules(cmd string) (ExecRuleDecision, string) {
	if a == nil {
		return ExecRuleNone, ""
	}
	a.mu.RLock()
	rs := a.ruleSet
	a.mu.RUnlock()
	return rs.Evaluate(cmd)
}

// parseAllowPrefixRuleLine parses `prefix_rule(pattern=["git", "pull"], decision="allow")`.
func parseAllowPrefixRuleLine(line string) ([]string, bool) {
	if !strings.HasPrefix(line, "prefix_rule(") || !strings.HasSuffix(line, ")") {
		return nil, false
	}
	if !strings.Contains(line, `decision="allow"`) {
		return nil, false
	}
	idx := strings.Index(line, "pattern=")
	if idx < 0 {
		return nil, false
	}
	rest := line[idx+len("pattern="):]
	if !strings.HasPrefix(rest, "[") {
		return nil, false
	}
	end := strings.Index(rest, "]")
	if end < 0 {
		return nil, false
	}
	var tokens []string
	if err := json.Unmarshal([]byte(rest[:end+1]), &tokens); err != nil || len(tokens) == 0 {
		return nil, false
	}
	return tokens, true
}

// FormatAllowPrefixRule formats a Starlark prefix_rule line byte-identical to
// codex-rs/execpolicy/src/amend.rs:78-79.
func FormatAllowPrefixRule(prefix []string) (string, error) {
	if len(prefix) == 0 {
		return "", errors.New("prefix rule requires at least one token")
	}
	parts := make([]string, len(prefix))
	for i, tok := range prefix {
		raw, err := json.Marshal(tok)
		if err != nil {
			return "", err
		}
		parts[i] = string(raw)
	}
	return fmt.Sprintf(`prefix_rule(pattern=[%s], decision="allow")`, strings.Join(parts, ", ")), nil
}

// AppendAllowPrefixRule appends a Starlark allow prefix_rule to policyPath
// (creating parent directories if needed), matching codex-rs/execpolicy/src/amend.rs.
func AppendAllowPrefixRule(policyPath string, prefix []string) error {
	rule, err := FormatAllowPrefixRule(prefix)
	if err != nil {
		return err
	}
	if policyPath == "" {
		return errors.New("policy path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(policyPath), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(policyPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.WriteString(rule + "\n"); err != nil {
		return err
	}
	return nil
}

// ExecApprovalKey mirrors upstream codex-rs/core/src/tools/approvals.rs:287-303
// (UnifiedExecApprovalKey): session exec approvals are scoped to canonicalized
// command, resolved cwd, tty, sandbox_permissions, and additional_permissions.
type ExecApprovalKey struct {
	Command               string `json:"command"`
	Cwd                   string `json:"cwd"`
	TTY                   bool   `json:"tty"`
	SandboxPermissions    string `json:"sandbox_permissions"`
	AdditionalPermissions string `json:"additional_permissions,omitempty"`
}

// BuildExecApprovalKey constructs the canonical session approval cache key for an
// exec_command / shell tool invocation.
func BuildExecApprovalKey(root, cmd string, params map[string]any) ExecApprovalKey {
	canon := canonicalizeCommandForApproval(cmd)
	cwd := strings.TrimSpace(root)
	if params != nil {
		if sub := strings.TrimSpace(stringParam(params, "workdir")); sub != "" {
			if filepath.IsAbs(sub) {
				cwd = filepath.Clean(sub)
			} else if cwd != "" {
				cwd = filepath.Clean(filepath.Join(cwd, sub))
			} else {
				cwd = filepath.Clean(sub)
			}
		}
	}
	if cwd != "" {
		if abs, err := filepath.Abs(cwd); err == nil {
			cwd = abs
		}
		if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
			cwd = resolved
		}
	}
	tty, _ := params["tty"].(bool)
	sbPerms := strings.TrimSpace(stringParam(params, "sandbox_permissions"))
	if sbPerms == "" {
		sbPerms = "use_default"
	}
	addPerms := ""
	if params != nil && params["additional_permissions"] != nil {
		if raw, err := json.Marshal(params["additional_permissions"]); err == nil {
			addPerms = string(raw)
		}
	}
	return ExecApprovalKey{
		Command:               canon,
		Cwd:                   cwd,
		TTY:                   tty,
		SandboxPermissions:    sbPerms,
		AdditionalPermissions: addPerms,
	}
}

// BuildSandboxRetryApprovalKey builds the distinct approval key for retrying a
// sandboxed command without sandbox restrictions (codex 0.179 #67933): it
// always requests escalated permissions and never reuses the sandboxed
// command's approval scope.
func BuildSandboxRetryApprovalKey(root, cmd string, params map[string]any) ExecApprovalKey {
	key := BuildExecApprovalKey(root, cmd, params)
	key.SandboxPermissions = "require_escalated"
	return key
}

func (k ExecApprovalKey) cacheKey() string {
	raw, _ := json.Marshal(k)
	return string(raw)
}

// canonicalizeCommandForApproval collapses outer whitespace and normalizes simple
// shell wrapper paths (e.g. "/bin/bash -lc 'foo'" -> "bash -lc 'foo'").
func canonicalizeCommandForApproval(cmd string) string {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return ""
	}
	fields := strings.Fields(trimmed)
	if len(fields) >= 3 && (fields[1] == "-c" || fields[1] == "-lc") {
		base := filepath.Base(fields[0])
		if base == "sh" || base == "bash" || base == "zsh" || base == "dash" {
			fields[0] = base
			return strings.Join(fields, " ")
		}
	}
	return strings.Join(fields, " ")
}

func (a *approvalStore) isCommandApproved(key ExecApprovalKey) bool {
	if key.Command == "" {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	// A forbidden/prompt rule or a broken rules file (fail-closed) overrides allow cache.
	if d, _ := a.ruleSet.Evaluate(key.Command); d == ExecRuleForbidden || d == ExecRulePrompt {
		return false
	} else if d == ExecRuleAllow {
		return true
	}
	if a.sessionCommands[key.cacheKey()] {
		return true
	}
	segments := splitShellSegmentsForPrefixCheck(key.Command)
	if len(segments) == 0 {
		return false
	}
	for _, seg := range segments {
		segMatched := false
		for _, prefix := range a.allowedPrefixes {
			if matchesPrefix(seg, prefix) {
				segMatched = true
				break
			}
		}
		if !segMatched {
			return false
		}
	}
	return true
}

// isPatchApprovedForSession returns true iff paths is non-empty and EVERY
// resolved path touched by the patch has been approved for this session,
// matching upstream codex-rs/core/src/tools/sandboxing.rs:with_cached_approval.
func (a *approvalStore) isPatchApprovedForSession(paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, p := range paths {
		if !a.sessionPatchFiles[p] {
			return false
		}
	}
	return true
}

func (a *approvalStore) approveCommandForSession(key ExecApprovalKey) {
	if key.Command == "" {
		return
	}
	a.mu.Lock()
	a.sessionCommands[key.cacheKey()] = true
	a.mu.Unlock()
}

// approvePatchFilesForSession records per-file session approval for each
// resolved workspace path touched by an approved patch.
func (a *approvalStore) approvePatchFilesForSession(paths []string) {
	if len(paths) == 0 {
		return
	}
	a.mu.Lock()
	if a.sessionPatchFiles == nil {
		a.sessionPatchFiles = map[string]bool{}
	}
	for _, p := range paths {
		if p != "" {
			a.sessionPatchFiles[p] = true
		}
	}
	a.mu.Unlock()
}

// patchGrantKey returns a stable key for a single-use patch approval grant:
// the toolCallID when available, otherwise "sha256:<hex>" of the patch text.
func patchGrantKey(toolCallID, patchText string) string {
	if id := strings.TrimSpace(toolCallID); id != "" {
		return "call:" + id
	}
	sum := sha256.Sum256([]byte(patchText))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// grantPatchOnce records a single-use approval grant for a specific apply_patch call.
func (a *approvalStore) grantPatchOnce(toolCallID, patchText string) {
	key := patchGrantKey(toolCallID, patchText)
	a.mu.Lock()
	if a.patchGrants == nil {
		a.patchGrants = map[string]int{}
	}
	a.patchGrants[key]++
	a.mu.Unlock()
}

// consumePatchGrant returns true if patch execution is explicitly authorized:
// either every resolved file in paths is approved for this session, or a
// single-use grant recorded by the EventToolCall approval gate is consumed.
func (a *approvalStore) consumePatchGrant(toolCallID, patchText string, paths []string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(paths) > 0 {
		allApproved := true
		for _, p := range paths {
			if !a.sessionPatchFiles[p] {
				allApproved = false
				break
			}
		}
		if allApproved {
			return true
		}
	}
	for _, key := range []string{
		patchGrantKey(toolCallID, ""),
		patchGrantKey("", patchText),
	} {
		if toolCallID == "" && strings.HasPrefix(key, "call:") {
			continue
		}
		if n := a.patchGrants[key]; n > 0 {
			if n == 1 {
				delete(a.patchGrants, key)
			} else {
				a.patchGrants[key] = n - 1
			}
			return true
		}
	}
	return false
}

func (a *approvalStore) approvePrefixRule(prefix []string) error {
	if len(prefix) == 0 {
		return errors.New("empty prefix rule")
	}
	cp := slices.Clone(prefix)
	a.mu.Lock()
	if !containsPrefix(a.allowedPrefixes, cp) {
		a.allowedPrefixes = append(a.allowedPrefixes, cp)
	}
	path := a.rulesFilePath
	a.mu.Unlock()

	if path != "" {
		return AppendAllowPrefixRule(path, cp)
	}
	return nil
}

func (a *approvalStore) allowedPrefixesSnapshot() [][]string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([][]string, len(a.allowedPrefixes))
	for i, p := range a.allowedPrefixes {
		out[i] = slices.Clone(p)
	}
	return out
}

func matchesPrefix(tokens, prefix []string) bool {
	if len(prefix) == 0 || len(tokens) < len(prefix) {
		return false
	}
	for i := range prefix {
		if tokens[i] != prefix[i] {
			return false
		}
	}
	return true
}

func containsPrefix(list [][]string, target []string) bool {
	for _, item := range list {
		if slices.Equal(item, target) {
			return true
		}
	}
	return false
}

// bannedPrefixSuggestions mirrors codex-rs/core/src/exec_policy.rs:64-153
// (BANNED_PREFIX_SUGGESTIONS): shells, script interpreters, and broad
// launchers that must never be offered or persisted as a reusable allow prefix.
var bannedPrefixSuggestions = [][]string{
	{"/bin/bash"}, {"/bin/bash", "-c"}, {"/bin/bash", "-lc"},
	{"/bin/sh"}, {"/bin/sh", "-c"}, {"/bin/sh", "-lc"},
	{"/bin/zsh"}, {"/bin/zsh", "-c"}, {"/bin/zsh", "-lc"},
	{"Rscript"},
	{"bash"}, {"bash", "-c"}, {"bash", "-lc"},
	{"bun"}, {"bun", "-e"}, {"bun", "run"},
	{"cmd"}, {"cmd", "/c"}, {"cmd", "/k"},
	{"cmd.exe"}, {"cmd.exe", "/c"}, {"cmd.exe", "/k"},
	{"dash"}, {"dash", "-c"},
	{"deno"}, {"deno", "eval"},
	{"env"},
	{"fish"}, {"fish", "-c"},
	{"git"},
	{"julia"}, {"julia", "-e"},
	{"ksh"}, {"ksh", "-c"},
	{"lua"}, {"lua", "-e"},
	{"node"}, {"node", "-e"},
	{"nodejs"}, {"nodejs", "-e"},
	{"npm", "run"},
	{"osascript"},
	{"perl"}, {"perl", "-e"},
	{"php"}, {"php", "-r"},
	{"pnpm", "run"},
	{"powershell"}, {"powershell", "-Command"}, {"powershell", "-EncodedCommand"}, {"powershell", "-File"}, {"powershell", "-c"},
	{"powershell.exe"}, {"powershell.exe", "-Command"}, {"powershell.exe", "-EncodedCommand"}, {"powershell.exe", "-File"}, {"powershell.exe", "-c"},
	{"pwsh"}, {"pwsh", "-Command"}, {"pwsh", "-EncodedCommand"}, {"pwsh", "-File"}, {"pwsh", "-c"}, {"pwsh", "-e"}, {"pwsh", "-ec"}, {"pwsh", "-f"},
	{"py"}, {"py", "-3"}, {"pypy"}, {"pypy3"},
	{"python"}, {"python", "-"}, {"python", "-c"},
	{"python3"}, {"python3", "-"}, {"python3", "-c"},
	{"pythonw"}, {"pyw"},
	{"rm"},
	{"ruby"}, {"ruby", "-e"},
	{"sh"}, {"sh", "-c"}, {"sh", "-lc"},
	{"sudo"},
	{"yarn", "run"},
	{"zsh"}, {"zsh", "-c"}, {"zsh", "-lc"},
}

// IsBannedPrefixSuggestion reports whether prefix matches upstream's
// BANNED_PREFIX_SUGGESTIONS (codex-rs/core/src/exec_policy.rs:64-153,1080-1088).
func IsBannedPrefixSuggestion(prefix []string) bool {
	if len(prefix) == 0 {
		return true
	}
	for _, banned := range bannedPrefixSuggestions {
		if slices.Equal(prefix, banned) {
			return true
		}
	}
	return false
}

// IsValidPrefixRuleForCommand mirrors codex-rs/core/src/exec_policy.rs:1068-1130:
// a prefix rule is offered only when non-empty, not in BANNED_PREFIX_SUGGESTIONS,
// and every plain command segment in cmd matches the prefix (rejecting compound
// commands whose other segments are not covered by the prefix).
func IsValidPrefixRuleForCommand(prefix []string, cmd string) bool {
	if IsBannedPrefixSuggestion(prefix) {
		return false
	}
	segments := splitShellSegmentsForPrefixCheck(cmd)
	if len(segments) == 0 {
		return false
	}
	for _, seg := range segments {
		if !matchesPrefix(seg, prefix) {
			return false
		}
	}
	return true
}

// splitShellSegmentsForPrefixCheck splits a shell command into plain argv segments
// at unquoted &&, ||, ;, |, or newline operators. Unparseable shell constructs
// (subshells, backticks, command substitution) return nil so a prefix rule cannot
// bypass them (matching parse_shell_lc_plain_commands).
func splitShellSegmentsForPrefixCheck(cmd string) [][]string {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return nil
	}
	if strings.Contains(trimmed, "$(") || strings.Contains(trimmed, "`") {
		return nil
	}
	fields := strings.Fields(trimmed)
	if len(fields) >= 3 && (fields[1] == "-c" || fields[1] == "-lc") {
		base := filepath.Base(fields[0])
		if base == "sh" || base == "bash" || base == "zsh" || base == "dash" {
			if idx := strings.Index(trimmed, fields[1]); idx >= 0 {
				inner := strings.TrimSpace(trimmed[idx+len(fields[1]):])
				if len(inner) >= 2 && ((inner[0] == '\'' && inner[len(inner)-1] == '\'') || (inner[0] == '"' && inner[len(inner)-1] == '"')) {
					trimmed = inner[1 : len(inner)-1]
				}
			}
		}
	}
	var segments [][]string
	var cur []string
	var tok strings.Builder
	inSingle := false
	inDouble := false
	flushTok := func() {
		if tok.Len() > 0 {
			cur = append(cur, tok.String())
			tok.Reset()
		}
	}
	flushSeg := func() {
		flushTok()
		if len(cur) > 0 {
			segments = append(segments, cur)
			cur = nil
		}
	}
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			} else {
				tok.WriteByte(ch)
			}
			continue
		}
		if inDouble {
			if ch == '\\' && i+1 < len(trimmed) {
				i++
				tok.WriteByte(trimmed[i])
				continue
			}
			if ch == '"' {
				inDouble = false
			} else {
				tok.WriteByte(ch)
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case ' ', '\t':
			flushTok()
		case ';', '\n':
			flushSeg()
		case '&':
			if i+1 < len(trimmed) && trimmed[i+1] == '&' {
				i++
			}
			flushSeg()
		case '|':
			if i+1 < len(trimmed) && trimmed[i+1] == '|' {
				i++
			}
			flushSeg()
		default:
			tok.WriteByte(ch)
		}
	}
	if inSingle || inDouble {
		return nil
	}
	flushSeg()
	return segments
}

// DefaultPigRulesPath derives the Pig-owned execpolicy rules path next to PigConfigPath
// (never writing under ~/.codex/config.toml).
func DefaultPigRulesPath(pigConfigPath string) string {
	if pigConfigPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(pigConfigPath), "rules", "default.rules")
}

// promptExecApproval presents upstream's multi-choice approval dialog for command execution
// (replacing the previous yes/no Confirm) and persists session or prefix-rule approvals.
func (s *codexRuntime) promptExecApproval(
	ctx sdk.Context,
	key ExecApprovalKey,
	cmd string,
	reason string,
	prefixRule []string,
	hasAdditionalPermissions bool,
) (bool, string) {
	return s.promptExecApprovalWithOptions(ctx, key, cmd, reason, prefixRule, hasAdditionalPermissions, false)
}

// promptExecApprovalWithOptions lets a sandbox retry require a fresh decision
// even when the same command was approved for the session under another scope
// (codex 0.179 #67933).
func (s *codexRuntime) promptExecApprovalWithOptions(
	ctx sdk.Context,
	key ExecApprovalKey,
	cmd string,
	reason string,
	prefixRule []string,
	hasAdditionalPermissions bool,
	ignoreCache bool,
) (bool, string) {
	if !ignoreCache && s.approvals != nil && s.approvals.isCommandApproved(key) {
		return false, ""
	}
	if !ctx.HasUI() {
		return true, fmt.Sprintf("approval required for exec_command (%s), but no interactive UI is available", reason)
	}

	type choiceEntry struct {
		label    string
		shortcut string
		kind     string // "accept", "prefix", "session", "cancel"
	}
	var entries []choiceEntry
	entries = append(entries, choiceEntry{label: ApprovalOptYesProceed, shortcut: "(y)", kind: "accept"})
	hasPrefix := false
	if len(prefixRule) > 0 && IsValidPrefixRuleForCommand(prefixRule, cmd) {
		prefixLabel := ApprovalPrefixOptionLabel(prefixRule)
		if !strings.ContainsAny(prefixLabel, "\r\n") {
			entries = append(entries, choiceEntry{label: prefixLabel, shortcut: "(p)", kind: "prefix"})
			hasPrefix = true
		}
	}
	if !hasPrefix {
		sessionLabel := ApprovalOptYesDontAskSessionCmd
		if hasAdditionalPermissions {
			sessionLabel = ApprovalOptYesAllowPermissionsSession
		}
		entries = append(entries, choiceEntry{label: sessionLabel, shortcut: "(a)", kind: "session"})
	}
	// Upstream omits Decline for ordinary command approvals
	// (protocol/src/approvals.rs:411-418); Decline is only included for
	// managed-policy `NeedsHumanApproval` / `ExecApprovalKind::HumanCommand`
	// (core/src/tools/approvals.rs:845-851, core/src/exec_policy.rs:471).
	entries = append(entries, choiceEntry{label: ApprovalOptNoTellCodexDifferently, shortcut: "(esc)", kind: "cancel"})
	options := make([]string, len(entries))
	kindByLabel := make(map[string]string, len(entries)*3)
	for i, e := range entries {
		numbered := fmt.Sprintf("%d. %s %s", i+1, e.label, e.shortcut)
		plainNum := fmt.Sprintf("%d. %s", i+1, e.label)
		options[i] = numbered
		kindByLabel[numbered] = e.kind
		kindByLabel[plainNum] = e.kind
		kindByLabel[e.label] = e.kind
	}
	title := BuildExecApprovalTitle(cmd, reason)
	choice, ok, err := ctx.SelectWithOptions(title, options, sdk.DialogOptions{BlockedKind: "permission"})
	if err != nil {
		return true, fmt.Sprintf("approval dialog failed: %v", err)
	}
	if !ok {
		return true, fmt.Sprintf("user cancelled exec_command (%s)", reason)
	}
	selected := fmt.Sprint(choice)
	switch kindByLabel[selected] {
	case "accept":
		emitApprovalNotice(ctx, FormatExecApprovalNotice(cmd, ApprovalOutcomeAccept, nil))
		return false, ""
	case "prefix":
		if s.approvals != nil {
			_ = s.approvals.approvePrefixRule(prefixRule)
		}
		emitApprovalNotice(ctx, FormatExecApprovalNotice(cmd, ApprovalOutcomeAcceptWithPrefixRule, prefixRule))
		return false, ""
	case "session":
		if s.approvals != nil {
			s.approvals.approveCommandForSession(key)
		}
		emitApprovalNotice(ctx, FormatExecApprovalNotice(cmd, ApprovalOutcomeAcceptForSession, nil))
		return false, ""
	case "cancel":
		return true, fmt.Sprintf("user cancelled exec_command (%s)", reason)
	default:
		return true, fmt.Sprintf("user denied exec_command (%s)", reason)
	}
}

// BuildExecApprovalTitle formats the upstream Codex exec approval prompt header
// ("Would you like to run the following command?" + Environment: local + optional Reason + "$ <cmd>").
func BuildExecApprovalTitle(cmd, reason string) string {
	var parts []string
	parts = append(parts, "Would you like to run the following command?")
	parts = append(parts, "Environment: local")
	if r := strings.TrimSpace(reason); r != "" {
		parts = append(parts, "Reason: "+r)
	}
	if c := strings.TrimSpace(cmd); c != "" {
		parts = append(parts, "$ "+truncateForTitle(c, 120))
	}
	return strings.Join(parts, "\n")
}

// BuildPatchApprovalTitle formats the upstream Codex patch approval prompt header
// matching codex-rs/tui/src/bottom_pane/apply_patch_header.rs:11-73
// ("Would you like to make the following edits?" + Description + Destination(s)).
func BuildPatchApprovalTitle(destinations []string, reason string) string {
	var parts []string
	parts = append(parts, "Would you like to make the following edits?")
	desc := "Apply proposed file edits"
	if r := strings.TrimSpace(reason); r != "" && !strings.Contains(strings.ToLower(r), "requires") {
		desc = r
	}
	parts = append(parts, "Description: "+desc)
	seen := map[string]bool{}
	var clean []string
	for _, d := range destinations {
		d = strings.TrimSpace(d)
		d = strings.TrimPrefix(d, "Destination:")
		d = strings.TrimSpace(d)
		if d != "" && !seen[d] {
			seen[d] = true
			clean = append(clean, d)
		}
	}
	slices.Sort(clean)
	if len(clean) == 0 {
		parts = append(parts, "Destination: unavailable")
	} else {
		for _, d := range clean {
			parts = append(parts, "Destination: "+d)
		}
	}
	return strings.Join(parts, "\n")
}

func truncateMultilinePreview(s string, maxLines, maxLineChars int) string {
	rawLines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if len(rawLines) > maxLines {
		extra := len(rawLines) - maxLines
		rawLines = append(rawLines[:maxLines], fmt.Sprintf("… (+%d more lines)", extra))
	}
	for i, line := range rawLines {
		if len(line) > maxLineChars {
			rawLines[i] = line[:maxLineChars-3] + "..."
		}
	}
	return strings.Join(rawLines, "\n")
}

// FormatExecApprovalNotice formats upstream's post-approval history notice from
// codex-rs/tui/src/history_cell/approvals.rs (new_approval_decision_cell).
func FormatExecApprovalNotice(cmd string, outcome ApprovalOutcome, prefixRule []string) string {
	snippet := strings.TrimSpace(cmd)
	switch outcome {
	case ApprovalOutcomeAcceptWithPrefixRule:
		if len(prefixRule) > 0 {
			return fmt.Sprintf("✔ You approved codex to always run commands that start with %s", strings.Join(prefixRule, " "))
		}
		if snippet != "" {
			return fmt.Sprintf("✔ You approved codex to run %s this time", snippet)
		}
		return "✔ You approved this request this time"
	case ApprovalOutcomeAcceptForSession:
		if snippet != "" {
			return fmt.Sprintf("✔ You approved codex to run %s every time this session", snippet)
		}
		return "✔ You approved this request every time this session"
	default:
		if snippet != "" {
			return fmt.Sprintf("✔ You approved codex to run %s this time", snippet)
		}
		return "✔ You approved this request this time"
	}
}

func emitApprovalNotice(ctx sdk.Context, msg string) {
	if msg == "" || !ctx.HasUI() {
		return
	}
	ctx.Notify(msg, "info")
}

// promptPatchApproval presents upstream's 3-choice numbered patch approval dialog.
// When the user approves once, it records an explicit single-use grant keyed to
// toolCallID (or patchText hash) in s.approvals so applyPatchTool only upgrades
// a read-only sandbox when an explicit grant is present.
func (s *codexRuntime) promptPatchApproval(ctx sdk.Context, root, toolCallID, patchText, detail, reason string) (bool, string) {
	var targetPaths []string
	if strings.TrimSpace(patchText) != "" && strings.TrimSpace(root) != "" {
		if paths, err := ExtractPatchTargetPathsUncontained(root, patchText); err == nil {
			targetPaths = paths
		}
	}
	if s.approvals != nil && len(targetPaths) > 0 && s.approvals.isPatchApprovedForSession(targetPaths) {
		return false, ""
	}
	if !ctx.HasUI() {
		return true, fmt.Sprintf("approval required for apply_patch (%s), but no interactive UI is available", reason)
	}
	rawOpts := []struct {
		label    string
		shortcut string
		kind     string
	}{
		{ApprovalOptYesProceed, "(y)", "accept"},
		{ApprovalOptYesDontAskSessionFiles, "(a)", "session"},
		{ApprovalOptNoTellCodexDifferently, "(esc)", "cancel"},
	}
	options := make([]string, len(rawOpts))
	kindByLabel := make(map[string]string, len(rawOpts)*3)
	for i, o := range rawOpts {
		numbered := fmt.Sprintf("%d. %s %s", i+1, o.label, o.shortcut)
		plainNum := fmt.Sprintf("%d. %s", i+1, o.label)
		options[i] = numbered
		kindByLabel[numbered] = o.kind
		kindByLabel[plainNum] = o.kind
		kindByLabel[o.label] = o.kind
	}

	dests := targetPaths
	if len(dests) == 0 {
		if d := strings.TrimSpace(detail); d != "" && filepath.IsAbs(d) {
			dests = []string{d}
		} else if cwd := strings.TrimSpace(ctx.Cwd()); cwd != "" {
			dests = []string{cwd}
		}
	}
	title := BuildPatchApprovalTitle(dests, reason)
	choice, ok, err := ctx.SelectWithOptions(title, options, sdk.DialogOptions{BlockedKind: "permission"})
	if err != nil {
		return true, fmt.Sprintf("approval dialog failed: %v", err)
	}
	if !ok {
		return true, fmt.Sprintf("user cancelled apply_patch (%s)", reason)
	}
	switch kindByLabel[fmt.Sprint(choice)] {
	case "accept":
		if s.approvals != nil {
			s.approvals.grantPatchOnce(toolCallID, patchText)
		}
		return false, ""
	case "session":
		if s.approvals != nil {
			if len(targetPaths) > 0 {
				s.approvals.approvePatchFilesForSession(targetPaths)
			} else {
				s.approvals.grantPatchOnce(toolCallID, patchText)
			}
		}
		return false, ""
	default:
		return true, fmt.Sprintf("user cancelled apply_patch (%s)", reason)
	}
}
func truncateForTitle(s string, max int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(s) <= max {
		return s
	}
	return s[:max-3] + "..."
}
