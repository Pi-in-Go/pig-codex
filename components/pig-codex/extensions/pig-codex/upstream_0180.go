package pigcodex

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Pi-in-Go/PiG/extensions/sdk"
)

// codexSessionStateCustomType is the persisted custom entry that carries a
// chat's permissions, workspace folders and goal/persistent state across
// switch/resume/fork (codex 0.178).
const codexSessionStateCustomType = "codex-session-state"

type sessionStateSnapshot struct {
	ApprovalPolicy    string   `json:"approvalPolicy,omitempty"`
	ApprovalsReviewer string   `json:"approvalsReviewer,omitempty"`
	SandboxMode       string   `json:"sandboxMode,omitempty"`
	WritableRoots     []string `json:"writableRoots,omitempty"`
	Cwd               string   `json:"cwd,omitempty"`
	Goal              string   `json:"goal,omitempty"`
	GoalAwaiting      bool     `json:"goalAwaiting,omitempty"`
	Persistent        bool     `json:"persistent,omitempty"`
	Verbosity         string   `json:"verbosity,omitempty"`
	ReasoningSummary  string   `json:"reasoningSummary,omitempty"`
}

func (s *codexRuntime) sessionStateSnapshotLocked() sessionStateSnapshot {
	snap := sessionStateSnapshot{
		ApprovalPolicy:   string(s.cfg.ApprovalPolicy),
		SandboxMode:      string(s.cfg.SandboxMode),
		WritableRoots:    slices.Clone(s.cfg.SandboxWorkspaceWrite.WritableRoots),
		Cwd:              s.cwd,
		Goal:             s.goal,
		GoalAwaiting:     s.goalAwaiting,
		Persistent:       s.persistent,
		Verbosity:        string(s.cfg.Verbosity),
		ReasoningSummary: string(s.cfg.ReasoningSummary),
	}
	if s.cfg.ApprovalsReviewerExplicit {
		snap.ApprovalsReviewer = string(s.cfg.ApprovalsReviewer)
	}
	return snap
}

// saveSessionState persists the active chat's session-scoped state as a custom
// session entry so /resume, /fork and chat switches restore it.
func (s *codexRuntime) saveSessionState(ctx sdk.Context) {
	s.mu.RLock()
	snap := s.sessionStateSnapshotLocked()
	s.mu.RUnlock()
	_ = ctx.AppendEntry(codexSessionStateCustomType, snap)
}

// restoreSessionState reads the latest codex-session-state custom entry from
// the current session and applies it to cfg/cwd. It returns false when the
// session carries no saved snapshot (fresh chat).
func (s *codexRuntime) restoreSessionState(ctx sdk.Context, cfg *CodexConfig, cwd *string) bool {
	entries, err := ctx.GetEntries()
	if err != nil {
		return false
	}
	var snap sessionStateSnapshot
	found := false
	for _, raw := range entries {
		var rec struct {
			Type       string          `json:"type"`
			CustomType string          `json:"customType"`
			Data       json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &rec); err != nil {
			continue
		}
		if rec.Type == "custom" && rec.CustomType == codexSessionStateCustomType {
			var candidate sessionStateSnapshot
			if err := json.Unmarshal(rec.Data, &candidate); err == nil {
				snap = candidate
				found = true
			}
		}
	}
	if !found {
		return false
	}
	if pol, ok := ParseApprovalPolicy(snap.ApprovalPolicy); ok && cfg.IsApprovalPolicyAllowed(pol) {
		cfg.ApprovalPolicy = pol
	}
	if sb, ok := ParseSandboxMode(snap.SandboxMode); ok && cfg.IsSandboxModeAllowed(sb) {
		cfg.SandboxMode = sb
	}
	if snap.ApprovalsReviewer != "" {
		if reviewer, ok := ParseApprovalsReviewer(snap.ApprovalsReviewer); ok {
			cfg.ApprovalsReviewer = reviewer
			cfg.ApprovalsReviewerExplicit = true
		}
	}
	if len(snap.WritableRoots) > 0 {
		cfg.SandboxWorkspaceWrite.WritableRoots = slices.Clone(snap.WritableRoots)
	}
	if verb, ok := ParseVerbosity(snap.Verbosity); ok {
		cfg.Verbosity = verb
	}
	if rs, ok := ParseReasoningSummary(snap.ReasoningSummary); ok {
		cfg.ReasoningSummary = rs
	}
	if snap.Cwd != "" && cwd != nil {
		*cwd = snap.Cwd
	}
	s.mu.Lock()
	s.goal = snap.Goal
	s.goalAwaiting = snap.GoalAwaiting
	s.persistent = snap.Persistent
	s.mu.Unlock()
	return true
}

// ShouldCompactForIncomingPrompt reports whether pre-turn automatic compaction
// should run, accounting for the pending user prompt text without letting an
// oversized prompt alone cause repeated summarization (#68618).
func ShouldCompactForIncomingPrompt(currentTokens, contextWindow, pendingPromptTokens, reserveTokens int) bool {
	if contextWindow <= 0 || reserveTokens >= contextWindow {
		return false
	}
	softLimit := contextWindow - reserveTokens
	if pendingPromptTokens >= softLimit {
		return false
	}
	return currentTokens >= 0 && currentTokens+pendingPromptTokens > softLimit
}

// computeBranchSpend estimates session spend in USD from branch usage and the
// active model's per-million-token prices.
func computeBranchSpend(branch []sdk.BranchEntry, info *sdk.ModelInfo) float64 {
	if info == nil {
		return 0
	}
	total := 0.0
	for _, entry := range branch {
		u := entry.Usage
		if u == nil {
			continue
		}
		total += float64(u.Input) / 1e6 * info.InputCostPer1M
		total += float64(u.Output) / 1e6 * info.OutputCostPer1M
		total += float64(u.CacheRead) / 1e6 * info.CacheReadCostPer1M
		total += float64(u.CacheWrite) / 1e6 * info.CacheWriteCostPer1M
	}
	return total
}

// MonthlySpendWarningFor returns the applicable 70%/85% warning level (0 when
// below 70% or no finite limit) and its user-facing message.
func MonthlySpendWarningFor(spend, limit float64) (int, string) {
	if limit <= 0 || spend < 0 {
		return 0, ""
	}
	pct := spend / limit * 100
	switch {
	case pct >= float64(MonthlySpendWarnPercent85):
		return MonthlySpendWarnPercent85, fmt.Sprintf("Monthly spend is at 85%% of its $%.2f limit ($%.2f used).", limit, spend)
	case pct >= float64(MonthlySpendWarnPercent70):
		return MonthlySpendWarnPercent70, fmt.Sprintf("Monthly spend is at 70%% of its $%.2f limit ($%.2f used).", limit, spend)
	default:
		return 0, ""
	}
}

// nextMonthlyReset formats the next monthly billing reset time in UTC.
func nextMonthlyReset(now time.Time) string {
	firstOfNext := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	return firstOfNext.Format(time.RFC3339)
}

func formatMonthlySpendSummary(spend, limit float64, resetAt string) string {
	if limit <= 0 {
		return fmt.Sprintf("$%.2f (uncapped)", spend)
	}
	pct := spend / limit * 100
	sum := fmt.Sprintf("$%.2f of $%.2f (%.0f%%)", spend, limit, pct)
	if resetAt != "" {
		sum += " · resets " + resetAt
	}
	return sum
}

// refreshMonthlySpend recomputes the active session's spend estimate from the
// branch usage and model pricing and updates the 70%/85% warning.
func (s *codexRuntime) refreshMonthlySpend(ctx sdk.Context) {
	s.mu.RLock()
	limit := s.cfg.MonthlySpendLimitUSD
	s.mu.RUnlock()
	info, _ := ctx.GetModelInfo()
	branch, _ := ctx.GetBranch()
	spend := computeBranchSpend(branch, info)
	_, warning := MonthlySpendWarningFor(spend, limit)
	reset := nextMonthlyReset(time.Now())
	s.mu.Lock()
	s.monthlySpendUSD = spend
	s.monthlySpendLimit = limit
	s.monthlySpendReset = reset
	s.monthlySpendWarning = warning
	s.mu.Unlock()
}

// HistoryEntriesComplete reports whether raw session entries form a closed
// parent chain. /export uses it to refuse exporting a partially loaded history
// (codex 0.180 #68976) instead of silently omitting messages or replacing a
// good export file with a partial one.
func HistoryEntriesComplete(entries []json.RawMessage) bool {
	if len(entries) == 0 {
		return true
	}
	ids := make(map[string]bool, len(entries))
	parents := make([]string, 0, len(entries))
	for _, raw := range entries {
		var rec struct {
			ID       string `json:"id"`
			ParentID string `json:"parentId"`
		}
		if err := json.Unmarshal(raw, &rec); err != nil {
			continue
		}
		if rec.ID != "" {
			ids[rec.ID] = true
		}
		if rec.ParentID != "" {
			parents = append(parents, rec.ParentID)
		}
	}
	for _, parent := range parents {
		if !ids[parent] {
			return false
		}
	}
	return true
}

// statuslineMCPItems returns "mcp:<server>" statusline entries for configured
// MCP servers, enabling custom MCP footers from /statusline (codex 0.178).
func (s *codexRuntime) statuslineMCPItems() []struct{ id, desc string } {
	s.mu.RLock()
	names := make([]string, 0, len(s.cfg.MCPServers))
	for name := range s.cfg.MCPServers {
		names = append(names, name)
	}
	s.mu.RUnlock()
	slices.Sort(names)
	out := make([]struct{ id, desc string }, 0, len(names))
	for _, name := range names {
		out = append(out, struct{ id, desc string }{
			id:   "mcp:" + name,
			desc: "Custom status line from MCP server " + name,
		})
	}
	return out
}

// validateStatuslineItems normalizes /statusline items and accepts custom
// mcp:<server> providers.
func validateStatuslineItems(items []string) ([]string, string) {
	out := make([]string, 0, len(items))
	for _, raw := range items {
		item := strings.ToLower(strings.TrimSpace(raw))
		if item == "" {
			continue
		}
		if item == "default" || item == "reset" {
			return DefaultStatusline(), ""
		}
		if strings.HasPrefix(item, "mcp:") {
			name := strings.TrimSpace(strings.TrimPrefix(item, "mcp:"))
			if name == "" {
				return nil, "mcp statusline item requires a server name (mcp:<server>)"
			}
			out = append(out, "mcp:"+name)
			continue
		}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil, "statusline requires at least one item"
	}
	return out, ""
}
