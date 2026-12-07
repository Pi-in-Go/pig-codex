package pigcodex

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/MichaelKinsy/PiG/extensions/sdk"
)

// Upstream approval option labels from codex-rs/tui/src/bottom_pane/approval_overlay.rs.
const (
	ApprovalOptYesProceed                 = "Yes, proceed"
	ApprovalOptYesDontAskSessionCmd       = "Yes, and don't ask again for this command in this session"
	ApprovalOptYesDontAskSessionFiles     = "Yes, and don't ask again for these files"
	ApprovalOptYesAllowPermissionsSession = "Yes, and allow these permissions for this session"
	ApprovalOptNoContinueWithoutRunning   = "No, continue without running it"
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
	mu              sync.RWMutex
	sessionCommands map[string]bool
	sessionPatchOK  bool
	sessionPerms    map[string]bool
	turnPerms       map[string]bool
	allowedPrefixes [][]string
	rulesFilePath   string
}

func newApprovalStore() *approvalStore {
	return &approvalStore{
		sessionCommands: map[string]bool{},
		sessionPerms:    map[string]bool{},
		turnPerms:       map[string]bool{},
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
	a.sessionPatchOK = false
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

// loadRulesFromFile loads Starlark-style `prefix_rule(pattern=[...], decision="allow")`
// rules from a rules file (matching codex-rs/execpolicy/src/amend.rs format).
func (a *approvalStore) loadRulesFromFile(path string) {
	if path == "" {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	var loaded [][]string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if prefix, ok := parseAllowPrefixRuleLine(line); ok {
			loaded = append(loaded, prefix)
		}
	}
	if len(loaded) == 0 {
		return
	}
	a.mu.Lock()
	for _, p := range loaded {
		if !containsPrefix(a.allowedPrefixes, p) {
			a.allowedPrefixes = append(a.allowedPrefixes, p)
		}
	}
	a.mu.Unlock()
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

func (a *approvalStore) isCommandApproved(cmd string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.sessionCommands[trimmed] {
		return true
	}
	tokens := strings.Fields(trimmed)
	if len(tokens) == 0 {
		return false
	}
	for _, prefix := range a.allowedPrefixes {
		if matchesPrefix(tokens, prefix) {
			return true
		}
	}
	return false
}

func (a *approvalStore) isPatchApprovedForSession() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.sessionPatchOK
}

func (a *approvalStore) approveCommandForSession(cmd string) {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return
	}
	a.mu.Lock()
	a.sessionCommands[trimmed] = true
	a.mu.Unlock()
}

func (a *approvalStore) approvePatchForSession() {
	a.mu.Lock()
	a.sessionPatchOK = true
	a.mu.Unlock()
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
	cmd string,
	reason string,
	prefixRule []string,
	hasAdditionalPermissions bool,
) (bool, string) {
	if s.approvals != nil && s.approvals.isCommandApproved(cmd) {
		return false, ""
	}
	if !ctx.HasUI() {
		return true, fmt.Sprintf("approval required for exec_command (%s), but no interactive UI is available", reason)
	}

	options := []string{ApprovalOptYesProceed}
	prefixLabel := ""
	if len(prefixRule) > 0 {
		prefixLabel = ApprovalPrefixOptionLabel(prefixRule)
		if !strings.ContainsAny(prefixLabel, "\r\n") {
			options = append(options, prefixLabel)
		} else {
			prefixLabel = ""
		}
	}
	sessionLabel := ApprovalOptYesDontAskSessionCmd
	if hasAdditionalPermissions {
		sessionLabel = ApprovalOptYesAllowPermissionsSession
	}
	options = append(options, sessionLabel, ApprovalOptNoContinueWithoutRunning, ApprovalOptNoTellCodexDifferently)

	title := fmt.Sprintf("Approve command: %s", truncateForTitle(cmd, 80))
	if strings.TrimSpace(reason) != "" {
		title = fmt.Sprintf("%s — %s", strings.TrimSpace(reason), truncateForTitle(cmd, 80))
	}

	choice, ok, err := ctx.Select(title, options)
	if err != nil {
		return true, fmt.Sprintf("approval dialog failed: %v", err)
	}
	if !ok {
		return true, fmt.Sprintf("user cancelled exec_command (%s)", reason)
	}
	selected := fmt.Sprint(choice)
	switch selected {
	case ApprovalOptYesProceed:
		return false, ""
	case prefixLabel:
		if prefixLabel != "" && s.approvals != nil {
			_ = s.approvals.approvePrefixRule(prefixRule)
		}
		return false, ""
	case sessionLabel:
		if s.approvals != nil {
			s.approvals.approveCommandForSession(cmd)
		}
		return false, ""
	case ApprovalOptNoContinueWithoutRunning:
		return true, fmt.Sprintf("user declined exec_command (%s)", reason)
	case ApprovalOptNoTellCodexDifferently:
		return true, fmt.Sprintf("user cancelled exec_command (%s)", reason)
	default:
		return true, fmt.Sprintf("user denied exec_command (%s)", reason)
	}
}

// promptPatchApproval presents upstream's 3-choice patch approval dialog.
func (s *codexRuntime) promptPatchApproval(ctx sdk.Context, detail, reason string) (bool, string) {
	if s.approvals != nil && s.approvals.isPatchApprovedForSession() {
		return false, ""
	}
	if !ctx.HasUI() {
		return true, fmt.Sprintf("approval required for apply_patch (%s), but no interactive UI is available", reason)
	}

	options := []string{
		ApprovalOptYesProceed,
		ApprovalOptYesDontAskSessionFiles,
		ApprovalOptNoTellCodexDifferently,
	}
	title := "Approve file changes"
	if strings.TrimSpace(detail) != "" {
		title = fmt.Sprintf("Approve file changes: %s", truncateForTitle(detail, 80))
	}
	choice, ok, err := ctx.Select(title, options)
	if err != nil {
		return true, fmt.Sprintf("approval dialog failed: %v", err)
	}
	if !ok {
		return true, fmt.Sprintf("user cancelled apply_patch (%s)", reason)
	}
	switch fmt.Sprint(choice) {
	case ApprovalOptYesProceed:
		return false, ""
	case ApprovalOptYesDontAskSessionFiles:
		if s.approvals != nil {
			s.approvals.approvePatchForSession()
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
