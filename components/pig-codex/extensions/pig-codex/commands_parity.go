package pigcodex

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/Pi-in-Go/PiG/extensions/sdk"
)

func (s *codexRuntime) cmdRename(ctx sdk.Context, args string) error {
	name := strings.TrimSpace(args)
	if name == "" {
		if !ctx.HasUI() {
			return sendCommandOutput(ctx, "Usage: /rename <name>")
		}
		cur := strings.TrimSpace(ctx.SessionName())
		val, ok, err := ctx.Input("Rename thread", cur)
		if err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Failed to open rename prompt: %v", err))
		}
		if !ok {
			return nil
		}
		name = strings.TrimSpace(fmt.Sprint(val))
	}
	if name == "" {
		return sendCommandOutput(ctx, "Thread name cannot be empty.")
	}
	if err := ctx.SetSessionName(name); err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Unable to rename thread: %v", err))
	}
	s.mu.RLock()
	codexHome := s.cfg.CodexHome
	link := s.linkedCodex
	s.mu.RUnlock()
	if link != nil && link.CodexID != "" {
		_ = appendCodexSessionIndexTitle(codexHome, link.CodexID, name)
	}
	s.refreshSessions(ctx)
	s.publishState(ctx)
	return sendCommandOutput(ctx, fmt.Sprintf("Renamed thread to %q.", name))
}

func (s *codexRuntime) cmdNew(ctx sdk.Context, args string) error {
	res, err := ctx.NewSession(nil)
	if err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Unable to start a new chat: %v", err))
	}
	if res.Cancelled {
		return sendCommandOutput(ctx, "New chat cancelled.")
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
	// Do not use ctx after ctx.NewSession(); EventSessionStart publishes state.
	return nil
}

func (s *codexRuntime) cmdFork(ctx sdk.Context, args string) error {
	leafID, err := ctx.GetLeafID()
	if err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Unable to determine current session entry: %v", err))
	}
	entryID := ""
	if leafID != nil {
		entryID = *leafID
	}
	res, err := ctx.Fork(entryID, nil)
	if err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Unable to fork chat: %v", err))
	}
	if res.Cancelled {
		return sendCommandOutput(ctx, "Fork cancelled.")
	}
	s.refreshSessions(ctx)
	s.publishState(ctx)
	if prompt := strings.TrimSpace(args); prompt != "" {
		if err := ctx.SendUserMessage(prompt, ""); err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Forked chat, but failed to send prompt: %v", err))
		}
		return nil
	}
	return sendCommandOutput(ctx, "Forked the current chat.")
}

func (s *codexRuntime) cmdCompact(ctx sdk.Context, args string) error {
	s.mu.RLock()
	compactOverride := strings.TrimSpace(s.cfg.CompactPrompt)
	s.mu.RUnlock()

	instructions := strings.TrimSpace(args)
	if instructions == "" {
		if compactOverride != "" {
			instructions = compactOverride
		} else {
			instructions = CompactSummarizationPromptTemplate
		}
	}
	ctx.Compact(map[string]any{
		"customInstructions": instructions,
	})
	return sendCommandOutput(ctx, "Compacting conversation...")
}

func (s *codexRuntime) cmdAgents(ctx sdk.Context) error {
	s.publishState(ctx)
	return sendCommandOutput(ctx, "Agent Command Center: press Ctrl+X a (or Left on empty composer) to open.")
}

func (s *codexRuntime) cmdCopy(ctx sdk.Context) error {
	branch, err := ctx.GetBranch()
	if err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Unable to read conversation history: %v", err))
	}
	var lastAssistant string
	for i := len(branch) - 1; i >= 0; i-- {
		if branch[i].Type != "message" || branch[i].Role != "assistant" {
			continue
		}
		if txt := strings.TrimSpace(branch[i].Content); txt != "" {
			lastAssistant = txt
			break
		}
	}
	if lastAssistant == "" {
		return sendCommandOutput(ctx, "No assistant response available to copy.")
	}
	if err := writeClipboardText(lastAssistant); err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Could not copy to clipboard: %v", err))
	}
	return sendCommandOutput(ctx, fmt.Sprintf("Copied last response (%d chars) to clipboard.", len(lastAssistant)))
}

func (s *codexRuntime) cmdExport(ctx sdk.Context, args string) error {
	branch, err := ctx.GetBranch()
	if err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Unable to read conversation history: %v", err))
	}
	// Codex 0.180 #68976: refuse to export a partially loaded history rather
	// than silently omitting messages or overwriting an existing export.
	if entries, err := ctx.GetEntries(); err == nil && !HistoryEntriesComplete(entries) {
		return sendCommandOutput(ctx, "Conversation history is only partially loaded; retry /export before saving.")
	}
	var b strings.Builder
	b.WriteString("# Codex Conversation Export\n\n")
	count := 0
	for _, entry := range branch {
		if entry.Type != "message" {
			continue
		}
		role := entry.Role
		if role != "user" && role != "assistant" {
			continue
		}
		txt := strings.TrimSpace(entry.Content)
		if txt == "" {
			continue
		}
		count++
		if role == "user" {
			b.WriteString("## User\n\n")
		} else {
			b.WriteString("## Assistant\n\n")
		}
		b.WriteString(txt)
		b.WriteString("\n\n")
	}
	if count == 0 {
		return sendCommandOutput(ctx, "No conversation messages to export.")
	}
	outPath := strings.TrimSpace(args)
	_, _, cwd := s.policyAndRoot(ctx)
	if outPath == "" {
		outPath = filepath.Join(cwd, "codex-export.md")
	} else if !filepath.IsAbs(outPath) {
		outPath = filepath.Join(cwd, outPath)
	}
	if err := os.WriteFile(outPath, []byte(b.String()), 0o644); err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Failed to export conversation to %s: %v", outPath, err))
	}
	return sendCommandOutput(ctx, fmt.Sprintf("Exported conversation (%d messages) to %s", count, outPath))
}

func (s *codexRuntime) cmdCd(ctx sdk.Context, args string) error {
	target := strings.TrimSpace(args)
	_, _, cwd := s.policyAndRoot(ctx)
	if target == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return sendCommandOutput(ctx, "Usage: /cd <path>")
		}
		target = home
	} else if strings.HasPrefix(target, "~/") || target == "~" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if target == "~" {
				target = home
			} else {
				target = filepath.Join(home, target[2:])
			}
		}
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(cwd, target)
	}
	target = filepath.Clean(target)
	info, err := os.Stat(target)
	if err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Cannot change directory to %s: %v", target, err))
	}
	if !info.IsDir() {
		return sendCommandOutput(ctx, fmt.Sprintf("Not a directory: %s", target))
	}
	s.reloadWorkingDirectory(ctx, target)
	s.publishState(ctx)
	s.triggerGitProbe(ctx)
	return sendCommandOutput(ctx, fmt.Sprintf("Changed working directory to %s", target))
}

func (s *codexRuntime) cmdPwd(ctx sdk.Context) error {
	_, _, cwd := s.policyAndRoot(ctx)
	return sendCommandOutput(ctx, "Current working directory: "+cwd)
}

func (s *codexRuntime) cmdTheme(ctx sdk.Context, args string) error {
	name := strings.TrimSpace(args)
	if name == "" {
		themes, err := ctx.GetAllThemes()
		if err != nil || len(themes) == 0 {
			return sendCommandOutput(ctx, "No themes available.")
		}
		names := make([]string, len(themes))
		for i, th := range themes {
			names[i] = th.Name
		}
		if !ctx.HasUI() {
			return sendCommandOutput(ctx, "Available themes: "+strings.Join(names, ", "))
		}
		choice, ok, err := ctx.Select("Select Syntax Theme\nMove up/down to live preview themes", names)
		if err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Failed to open theme picker: %v", err))
		}
		if !ok {
			return nil
		}
		name = strings.TrimSpace(fmt.Sprint(choice))
	}
	if name == "" {
		return nil
	}
	ok, msg := ctx.SetTheme(name)
	if !ok {
		if msg == "" {
			msg = fmt.Sprintf("failed to set theme %q", name)
		}
		return sendCommandOutput(ctx, msg)
	}
	return sendCommandOutput(ctx, fmt.Sprintf("Theme set to %s.", name))
}

func (s *codexRuntime) cmdRollout(ctx sdk.Context) error {
	s.mu.RLock()
	link := s.linkedCodex
	s.mu.RUnlock()
	if link != nil && link.CodexPath != "" {
		return sendCommandOutput(ctx, link.CodexPath)
	}
	if sf, err := ctx.GetSessionFile(); err == nil && sf != nil && *sf != "" {
		return sendCommandOutput(ctx, *sf)
	}
	return sendCommandOutput(ctx, "No rollout file path for this session.")
}

// writeClipboardText invokes a fixed OS clipboard helper (pbcopy / wl-copy / xclip / clip)
// with user-initiated /copy text on stdin; outside the agent sandbox because it does not
// execute model-supplied commands.
func writeClipboardText(text string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("pbcopy")
	case "linux":
		if _, err := exec.LookPath("wl-copy"); err == nil {
			cmd = exec.Command("wl-copy")
		} else {
			cmd = exec.Command("xclip", "-selection", "clipboard")
		}
	case "windows":
		cmd = exec.Command("clip")
	default:
		return fmt.Errorf("clipboard unsupported on %s", runtime.GOOS)
	}
	cmd.Env = BuildShellEnv(ShellEnvironmentPolicy{Inherit: ShellEnvInheritCore})
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

func (s *codexRuntime) cmdMention(ctx sdk.Context, args string) error {
	target := strings.TrimSpace(args)
	target = strings.TrimPrefix(target, "@")
	if target == "" {
		if ctx.HasUI() {
			cur, _ := ctx.GetEditorText()
			if !strings.HasSuffix(cur, "@") {
				ctx.PasteToEditor("@")
			}
			return nil
		}
		return sendCommandOutput(ctx, "Usage: /mention <file-path> (or type @ in the composer to mention files).")
	}
	_, _, cwd := s.policyAndRoot(ctx)
	resolved, err := resolveContainedPath(cwd, target, false)
	if err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Cannot mention %q: %v", target, err))
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Cannot mention %q: %v", target, err))
	}
	relBase := cwd
	if evalCwd, evalErr := filepath.EvalSymlinks(cwd); evalErr == nil && evalCwd != "" {
		relBase = evalCwd
	}
	rel, err := filepath.Rel(relBase, resolved)
	if err != nil || rel == "." {
		rel = target
	}
	if ctx.HasUI() {
		cur, _ := ctx.GetEditorText()
		if strings.HasSuffix(cur, "@") {
			ctx.PasteToEditor(rel + " ")
		} else {
			ctx.PasteToEditor("@" + rel + " ")
		}
		return nil
	}
	kind := "file"
	if info.IsDir() {
		kind = "directory"
	}
	return sendCommandOutput(ctx, fmt.Sprintf("Mentioned @%s (%s, %d bytes)", rel, kind, info.Size()))
}

func (s *codexRuntime) cmdRecap(ctx sdk.Context) error {
	branch, err := ctx.GetBranch()
	if err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Unable to read conversation history: %v", err))
	}
	var userMsgs, assistantMsgs []string
	for _, entry := range branch {
		if entry.Type != "message" {
			continue
		}
		txt := strings.TrimSpace(entry.Content)
		if txt == "" {
			continue
		}
		switch entry.Role {
		case "user":
			userMsgs = append(userMsgs, txt)
		case "assistant":
			assistantMsgs = append(assistantMsgs, txt)
		}
	}
	st := s.snapshotState()
	if len(userMsgs) == 0 && len(assistantMsgs) == 0 && len(st.Plan) == 0 {
		return sendCommandOutput(ctx, "No conversation messages to recap yet.")
	}
	if answer, ok := s.completeWithBranch(ctx,
		"Summarize the conversation concisely: main goal, key decisions/changes, current status, and next steps.",
		"Provide a concise recap of this conversation so far.",
		branch,
	); ok && answer != "" {
		return sendCommandOutput(ctx, "Recap\n\n"+answer)
	}

	var b strings.Builder
	b.WriteString("Recap\n\n")
	fmt.Fprintf(&b, "  Turns:      %d user, %d assistant\n", len(userMsgs), len(assistantMsgs))
	if len(userMsgs) > 0 {
		fmt.Fprintf(&b, "  Latest ask: %s\n", truncateSingleLine(userMsgs[len(userMsgs)-1], 140))
	}
	if len(assistantMsgs) > 0 {
		fmt.Fprintf(&b, "  Latest reply: %s\n", truncateSingleLine(assistantMsgs[len(assistantMsgs)-1], 140))
	}
	if len(st.Plan) > 0 {
		b.WriteString("  Plan:\n")
		for _, step := range st.Plan {
			fmt.Fprintf(&b, "    - [%s] %s\n", step.Status, step.Step)
		}
	}
	if len(st.ActiveProcs) > 0 {
		fmt.Fprintf(&b, "  Processes:  %d active (see /ps)\n", len(st.ActiveProcs))
	}
	return sendCommandOutput(ctx, strings.TrimRight(b.String(), "\n"))
}

func (s *codexRuntime) cmdBtw(ctx sdk.Context, cmdName, args string) error {
	question := strings.TrimSpace(args)
	if question == "" {
		if !ctx.HasUI() {
			return sendCommandOutput(ctx, fmt.Sprintf("Usage: /%s <question>", cmdName))
		}
		val, ok, err := ctx.Input(fmt.Sprintf("Side question (/%s)", cmdName), "")
		if err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Failed to open /%s prompt: %v", cmdName, err))
		}
		if !ok {
			return nil
		}
		question = strings.TrimSpace(fmt.Sprint(val))
	}
	if question == "" {
		return sendCommandOutput(ctx, fmt.Sprintf("Usage: /%s <question>", cmdName))
	}
	branch, _ := ctx.GetBranch()
	answer, ok := s.completeWithBranch(ctx,
		"You are Codex answering a brief side question without using tools or modifying the workspace or main thread.",
		"[Side question]\n"+question,
		branch,
	)
	if !ok {
		return sendCommandOutput(ctx, fmt.Sprintf("/%s unavailable: active model completion is not configured.", cmdName))
	}
	if answer == "" {
		return sendCommandOutput(ctx, fmt.Sprintf("/%s: (empty response)", cmdName))
	}
	return sendCommandOutput(ctx, fmt.Sprintf("/%s — %s\n\n%s", cmdName, truncateSingleLine(question, 80), answer))
}

func (s *codexRuntime) completeWithBranch(ctx sdk.Context, systemPrompt, userPrompt string, branch []sdk.BranchEntry) (string, bool) {
	info, err := ctx.GetModelInfo()
	if err != nil || info == nil || strings.TrimSpace(info.ID) == "" {
		return "", false
	}
	modelObj := map[string]any{"id": info.ID}
	if info.Provider != "" {
		modelObj["provider"] = info.Provider
	}
	var authObj map[string]any
	if info.Provider != "" {
		if rawAuth, authErr := ctx.GetModelAuth(info.Provider, info.ID); authErr == nil && len(rawAuth) > 0 {
			_ = json.Unmarshal(rawAuth, &authObj)
		}
	}
	msgs := make([]map[string]any, 0, len(branch)+1)
	for _, entry := range branch {
		if entry.Type != "message" || (entry.Role != "user" && entry.Role != "assistant") {
			continue
		}
		if txt := strings.TrimSpace(entry.Content); txt != "" {
			msgs = append(msgs, map[string]any{"role": entry.Role, "content": txt})
		}
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": userPrompt})
	rawResp, err := ctx.Complete(modelObj, map[string]any{
		"systemPrompt": systemPrompt,
		"messages":     msgs,
	}, authObj)
	if err != nil {
		return "", false
	}
	return extractCodexCompletionText(rawResp), true
}

func extractCodexCompletionText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return strings.TrimSpace(string(raw))
	}
	if t, ok := obj["text"].(string); ok && strings.TrimSpace(t) != "" {
		return strings.TrimSpace(t)
	}
	for _, container := range []any{obj["content"], nil} {
		if container == nil {
			if msg, ok := obj["message"].(map[string]any); ok {
				container = msg["content"]
			}
		}
		switch c := container.(type) {
		case string:
			if strings.TrimSpace(c) != "" {
				return strings.TrimSpace(c)
			}
		case []any:
			var parts []string
			for _, item := range c {
				if m, ok := item.(map[string]any); ok {
					if txt, ok := m["text"].(string); ok && strings.TrimSpace(txt) != "" {
						parts = append(parts, strings.TrimSpace(txt))
					}
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "\n")
			}
		}
	}
	return ""
}

type gitWorktreeEntry struct {
	Path   string
	Head   string
	Branch string
}

func parseGitWorktreePorcelain(out string) []gitWorktreeEntry {
	var entries []gitWorktreeEntry
	var cur *gitWorktreeEntry
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			if cur != nil && cur.Path != "" {
				entries = append(entries, *cur)
				cur = nil
			}
			continue
		}
		if strings.HasPrefix(line, "worktree ") {
			if cur != nil && cur.Path != "" {
				entries = append(entries, *cur)
			}
			cur = &gitWorktreeEntry{Path: strings.TrimSpace(strings.TrimPrefix(line, "worktree "))}
			continue
		}
		if cur == nil {
			continue
		}
		if strings.HasPrefix(line, "HEAD ") {
			cur.Head = strings.TrimSpace(strings.TrimPrefix(line, "HEAD "))
		} else if strings.HasPrefix(line, "branch ") {
			br := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			cur.Branch = strings.TrimPrefix(br, "refs/heads/")
		}
	}
	if cur != nil && cur.Path != "" {
		entries = append(entries, *cur)
	}
	return entries
}

func (s *codexRuntime) cmdWorktree(ctx sdk.Context, args string) error {
	_, sb, cwd := s.policyAndRoot(ctx)
	runCtx, cancel := context.WithTimeout(context.Background(), gitDiffTimeout)
	defer cancel()
	helperEnv := ScrubHelperEnv(s.shellEnvPolicy())

	listCmd := exec.CommandContext(runCtx, "git", "--no-optional-locks", "worktree", "list", "--porcelain")
	listCmd.Dir = cwd
	listCmd.Env = helperEnv
	rawOut, err := listCmd.CombinedOutput()
	if err != nil {
		return sendCommandOutput(ctx, "Not a git repository (git worktree list failed).")
	}
	entries := parseGitWorktreePorcelain(string(rawOut))
	fields := strings.Fields(strings.TrimSpace(args))

	switchTo := func(targetPath string) error {
		s.reloadWorkingDirectory(ctx, targetPath)
		s.publishState(ctx)
		s.triggerGitProbe(ctx)
		return sendCommandOutput(ctx, fmt.Sprintf("Switched worktree directory to %s", targetPath))
	}

	if len(fields) == 0 {
		if ctx.HasUI() && len(entries) > 0 {
			opts := make([]string, 0, len(entries))
			for _, wt := range entries {
				label := wt.Branch
				if label == "" {
					label = "detached"
				}
				marker := " "
				if filepath.Clean(wt.Path) == filepath.Clean(cwd) {
					marker = "*"
				}
				opts = append(opts, fmt.Sprintf("%s [%s] %s", marker, label, wt.Path))
			}
			choice, ok, selErr := ctx.Select("Git Worktrees\nSelect a worktree to switch directory", opts)
			if selErr != nil || !ok {
				return nil
			}
			picked := fmt.Sprint(choice)
			for _, wt := range entries {
				if strings.HasSuffix(picked, " "+wt.Path) {
					return switchTo(wt.Path)
				}
			}
			return nil
		}
		fields = []string{"list"}
	}

	switch strings.ToLower(fields[0]) {
	case "list", "ls":
		if len(entries) == 0 {
			return sendCommandOutput(ctx, "No git worktrees found.")
		}
		var b strings.Builder
		b.WriteString("Git worktrees:\n")
		for _, wt := range entries {
			marker := " "
			if filepath.Clean(wt.Path) == filepath.Clean(cwd) {
				marker = "*"
			}
			label := wt.Branch
			if label == "" {
				label = "detached"
			}
			shortHead := wt.Head
			if len(shortHead) > 8 {
				shortHead = shortHead[:8]
			}
			fmt.Fprintf(&b, "  %s %-18s %s (%s)\n", marker, label, wt.Path, shortHead)
		}
		return sendCommandOutput(ctx, strings.TrimRight(b.String(), "\n"))
	case "switch":
		if len(fields) < 2 {
			return sendCommandOutput(ctx, "Usage: /worktree switch <path|branch>")
		}
		q := strings.Join(fields[1:], " ")
		for _, wt := range entries {
			if filepath.Clean(wt.Path) == filepath.Clean(q) || wt.Branch == q {
				return switchTo(wt.Path)
			}
		}
		return sendCommandOutput(ctx, fmt.Sprintf("Worktree %q not found.", q))
	case "add":
		if sb == SandboxReadOnly {
			return sendCommandOutput(ctx, "blocked: /worktree add is disabled in read-only sandbox mode.")
		}
		if len(fields) < 2 {
			return sendCommandOutput(ctx, "Usage: /worktree add <path> [branch]")
		}
		baseRoot := resolveMainGitRepoRoot(cwd)
		if baseRoot == "" {
			baseRoot = cwd
		}
		destPath, rErr := resolveContainedPath(baseRoot, fields[1], sb == SandboxDangerFullAccess)
		if rErr != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("blocked: %v", rErr))
		}
		gitArgs := []string{"--no-optional-locks", "worktree", "add"}
		if len(fields) >= 3 {
			gitArgs = append(gitArgs, "-b", fields[2], destPath)
		} else {
			gitArgs = append(gitArgs, destPath)
		}
		addCmd := exec.CommandContext(runCtx, "git", gitArgs...)
		addCmd.Dir = cwd
		addCmd.Env = helperEnv
		if addOut, addErr := addCmd.CombinedOutput(); addErr != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("git worktree add failed: %s (%v)", strings.TrimSpace(string(addOut)), addErr))
		}
		return switchTo(destPath)
	default:
		return sendCommandOutput(ctx, "Usage: /worktree [list | switch <path|branch> | add <path> [branch]]")
	}
}

func (s *codexRuntime) cmdArchive(ctx sdk.Context, args string) error {
	fields := strings.Fields(strings.TrimSpace(args))
	if len(fields) > 0 {
		switch strings.ToLower(fields[0]) {
		case "list":
			s.mu.RLock()
			archived := slices.Clone(s.cfg.ArchivedSessions)
			s.mu.RUnlock()
			if len(archived) == 0 {
				return sendCommandOutput(ctx, "No archived sessions.")
			}
			return sendCommandOutput(ctx, "Archived sessions:\n  - "+strings.Join(archived, "\n  - "))
		case "unarchive":
			if len(fields) < 2 {
				return sendCommandOutput(ctx, "Usage: /archive unarchive <session-id>")
			}
			target := fields[1]
			s.mu.Lock()
			next := make([]string, 0, len(s.cfg.ArchivedSessions))
			removed := false
			for _, id := range s.cfg.ArchivedSessions {
				if id == target {
					removed = true
					continue
				}
				next = append(next, id)
			}
			s.cfg.ArchivedSessions = next
			s.mu.Unlock()
			if !removed {
				return sendCommandOutput(ctx, fmt.Sprintf("Session %q is not archived.", target))
			}
			if err := s.persistPigConfig(); err != nil {
				return sendCommandOutput(ctx, fmt.Sprintf("Failed to save archive state: %v", err))
			}
			s.refreshSessions(ctx)
			s.publishState(ctx)
			return sendCommandOutput(ctx, fmt.Sprintf("Unarchived session %s.", target))
		default:
			return sendCommandOutput(ctx, "Usage: /archive [list | unarchive <session-id>]")
		}
	}

	if ctx.HasUI() {
		choice, ok, err := ctx.Select("Archive this session?", []string{
			"No, don't archive",
			"Yes, archive",
		})
		if err != nil || !ok || fmt.Sprint(choice) != "Yes, archive" {
			return nil
		}
	}

	sessID, _ := ctx.GetSessionID()
	sessID = strings.TrimSpace(sessID)
	if sessID == "" {
		return sendCommandOutput(ctx, "No active session ID to archive.")
	}
	s.mu.Lock()
	if !slices.Contains(s.cfg.ArchivedSessions, sessID) {
		s.cfg.ArchivedSessions = append(s.cfg.ArchivedSessions, sessID)
	}
	s.mu.Unlock()
	if err := s.persistPigConfig(); err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Failed to persist archive state: %v", err))
	}
	res, newErr := ctx.NewSession(nil)
	if newErr != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Archived session %s (failed to start new session: %v).", sessID, newErr))
	}
	if res.Cancelled {
		s.refreshSessions(ctx)
		s.publishState(ctx)
		return sendCommandOutput(ctx, fmt.Sprintf("Archived session %s.", sessID))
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
	return nil
}

func (s *codexRuntime) cmdPresets(ctx sdk.Context, args string) error {
	trimmed := strings.TrimSpace(args)
	if trimmed == "" {
		s.mu.RLock()
		presetsCopy := make(map[string]string, len(s.cfg.Presets))
		for k, v := range s.cfg.Presets {
			presetsCopy[k] = v
		}
		s.mu.RUnlock()
		keys := make([]string, 0, len(presetsCopy))
		for k := range presetsCopy {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if ctx.HasUI() {
			if len(keys) == 0 {
				return sendCommandOutput(ctx, "No presets saved. Usage: /presets save <slot> <prompt>")
			}
			opts := make([]string, 0, len(keys))
			for _, k := range keys {
				opts = append(opts, fmt.Sprintf("%s  %s", k, truncateSingleLine(presetsCopy[k], 72)))
			}
			choice, ok, err := ctx.Select("Presets\nSelect a reusable prompt to run", opts)
			if err != nil || !ok {
				return nil
			}
			picked := fmt.Sprint(choice)
			slot := strings.Fields(picked)[0]
			if prompt, exists := presetsCopy[slot]; exists {
				return ctx.SendUserMessage(prompt, "")
			}
			return nil
		}
		if len(keys) == 0 {
			return sendCommandOutput(ctx, "No presets saved. Usage: /presets save <slot> <prompt> | /presets run <slot> | /presets delete <slot>")
		}
		var b strings.Builder
		b.WriteString("Saved presets:\n")
		for _, k := range keys {
			fmt.Fprintf(&b, "  %-8s %s\n", k, truncateSingleLine(presetsCopy[k], 80))
		}
		return sendCommandOutput(ctx, strings.TrimRight(b.String(), "\n"))
	}

	parts := strings.SplitN(trimmed, " ", 3)
	sub := strings.ToLower(parts[0])
	switch sub {
	case "list", "ls":
		return s.cmdPresets(ctx, "")
	case "save":
		if len(parts) < 3 || strings.TrimSpace(parts[1]) == "" || strings.TrimSpace(parts[2]) == "" {
			return sendCommandOutput(ctx, "Usage: /presets save <slot> <prompt>")
		}
		slot := strings.TrimSpace(parts[1])
		prompt := strings.TrimSpace(parts[2])
		s.mu.Lock()
		if s.cfg.Presets == nil {
			s.cfg.Presets = map[string]string{}
		}
		s.cfg.Presets[slot] = prompt
		s.mu.Unlock()
		if err := s.persistPigConfig(); err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Failed to save preset %q: %v", slot, err))
		}
		return sendCommandOutput(ctx, fmt.Sprintf("Saved preset %q.", slot))
	case "run":
		if len(parts) < 2 {
			return sendCommandOutput(ctx, "Usage: /presets run <slot>")
		}
		slot := strings.TrimSpace(parts[1])
		s.mu.RLock()
		prompt, ok := s.cfg.Presets[slot]
		s.mu.RUnlock()
		if !ok || strings.TrimSpace(prompt) == "" {
			return sendCommandOutput(ctx, fmt.Sprintf("Preset %q not found.", slot))
		}
		if err := ctx.SendUserMessage(prompt, ""); err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Failed to run preset %q: %v", slot, err))
		}
		return nil
	case "delete", "rm":
		if len(parts) < 2 {
			return sendCommandOutput(ctx, "Usage: /presets delete <slot>")
		}
		slot := strings.TrimSpace(parts[1])
		s.mu.Lock()
		_, existed := s.cfg.Presets[slot]
		delete(s.cfg.Presets, slot)
		s.mu.Unlock()
		if !existed {
			return sendCommandOutput(ctx, fmt.Sprintf("Preset %q not found.", slot))
		}
		if err := s.persistPigConfig(); err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Failed to delete preset %q: %v", slot, err))
		}
		return sendCommandOutput(ctx, fmt.Sprintf("Deleted preset %q.", slot))
	default:
		return sendCommandOutput(ctx, "Usage: /presets [list | save <slot> <prompt> | run <slot> | delete <slot>]")
	}
}

var knownExperimentalFeatures = []struct {
	Key  string
	Desc string
}{
	{"codex_hooks", "Enable lifecycle hooks loaded from hooks.json"},
	{"multi_agent_v2", "Multi-agent v2 orchestration tools"},
	{"unified_exec", "Unified PTY exec_command and write_stdin"},
	{"shell_snapshot", "Snapshot shell environment across commands"},
	{"js_repl", "JavaScript REPL tool"},
	{"apps", "Codex app connectors"},
}

func (s *codexRuntime) cmdExperimental(ctx sdk.Context, args string) error {
	fields := strings.Fields(strings.TrimSpace(args))
	if len(fields) == 0 {
		s.mu.RLock()
		featMap := make(map[string]bool, len(s.cfg.Features))
		for k, v := range s.cfg.Features {
			featMap[k] = v
		}
		s.mu.RUnlock()
		for _, kf := range knownExperimentalFeatures {
			if _, ok := featMap[kf.Key]; !ok {
				featMap[kf.Key] = false
			}
		}
		keys := make([]string, 0, len(featMap))
		for k := range featMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if ctx.HasUI() {
			descByKey := map[string]string{}
			for _, kf := range knownExperimentalFeatures {
				descByKey[kf.Key] = kf.Desc
			}
			opts := make([]string, 0, len(keys))
			for _, k := range keys {
				mark := "[ ]"
				if featMap[k] {
					mark = "[x]"
				}
				opts = append(opts, fmt.Sprintf("%s %-20s %s", mark, k, descByKey[k]))
			}
			choice, ok, err := ctx.Select("Experimental Features\nToggle a feature (saved to Pig config)", opts)
			if err != nil || !ok {
				return nil
			}
			picked := fmt.Sprint(choice)
			for _, k := range keys {
				if strings.Contains(picked, " "+k+" ") || strings.HasSuffix(picked, " "+k) {
					nextVal := !featMap[k]
					s.mu.Lock()
					if s.cfg.Features == nil {
						s.cfg.Features = map[string]bool{}
					}
					s.cfg.Features[k] = nextVal
					s.mu.Unlock()
					_ = s.persistPigConfig()
					return sendCommandOutput(ctx, fmt.Sprintf("Experimental feature %s set to %v.", k, nextVal))
				}
			}
			return nil
		}
		var b strings.Builder
		b.WriteString("Experimental features:\n")
		for _, k := range keys {
			state := "off"
			if featMap[k] {
				state = "on"
			}
			fmt.Fprintf(&b, "  %-22s %s\n", k, state)
		}
		return sendCommandOutput(ctx, strings.TrimRight(b.String(), "\n"))
	}

	sub := strings.ToLower(fields[0])
	switch sub {
	case "list":
		return s.cmdExperimental(ctx, "")
	case "enable", "on":
		if len(fields) < 2 {
			return sendCommandOutput(ctx, "Usage: /experimental enable <feature>")
		}
		key := fields[1]
		s.mu.Lock()
		if s.cfg.Features == nil {
			s.cfg.Features = map[string]bool{}
		}
		s.cfg.Features[key] = true
		s.mu.Unlock()
		if err := s.persistPigConfig(); err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Failed to save feature %q: %v", key, err))
		}
		return sendCommandOutput(ctx, fmt.Sprintf("Experimental feature %s set to true.", key))
	case "disable", "off":
		if len(fields) < 2 {
			return sendCommandOutput(ctx, "Usage: /experimental disable <feature>")
		}
		key := fields[1]
		s.mu.Lock()
		if s.cfg.Features == nil {
			s.cfg.Features = map[string]bool{}
		}
		s.cfg.Features[key] = false
		s.mu.Unlock()
		if err := s.persistPigConfig(); err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Failed to save feature %q: %v", key, err))
		}
		return sendCommandOutput(ctx, fmt.Sprintf("Experimental feature %s set to false.", key))
	default:
		return sendCommandOutput(ctx, "Usage: /experimental [list | enable <feature> | disable <feature>]")
	}
}

func (s *codexRuntime) cmdHooks(ctx sdk.Context) error {
	s.mu.RLock()
	codexHome := s.cfg.CodexHome
	cwd := s.cwd
	trusted := s.cfg.ProjectTrusted
	s.mu.RUnlock()

	type hookSource struct {
		label   string
		path    string
		ignored bool
	}
	var sources []hookSource
	if codexHome != "" {
		p := filepath.Join(codexHome, "hooks.json")
		if _, err := os.Stat(p); err == nil {
			sources = append(sources, hookSource{label: "user", path: p})
		}
	}
	if cwd != "" {
		p := filepath.Join(cwd, ".codex", "hooks.json")
		if _, err := os.Stat(p); err == nil {
			sources = append(sources, hookSource{label: "project", path: p, ignored: !trusted})
		}
	}
	if len(sources) == 0 {
		return sendCommandOutput(ctx, "No hooks.json files found in ~/.codex or trusted project .codex.")
	}
	var b strings.Builder
	b.WriteString("Codex Hooks (read-only discovery):\n")
	for _, src := range sources {
		if src.ignored {
			fmt.Fprintf(&b, "  - [%s] %s (ignored: project not trusted)\n", src.label, src.path)
			continue
		}
		raw, err := os.ReadFile(src.path)
		if err != nil {
			fmt.Fprintf(&b, "  - [%s] %s (read error: %v)\n", src.label, src.path, err)
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			fmt.Fprintf(&b, "  - [%s] %s (invalid JSON: %v)\n", src.label, src.path, err)
			continue
		}
		hooksTbl, _ := doc["hooks"].(map[string]any)
		if hooksTbl == nil {
			hooksTbl = doc
		}
		events := make([]string, 0, len(hooksTbl))
		for ev := range hooksTbl {
			events = append(events, ev)
		}
		sort.Strings(events)
		fmt.Fprintf(&b, "  - [%s] %s (%d event(s): %s)\n", src.label, src.path, len(events), strings.Join(events, ", "))
	}
	return sendCommandOutput(ctx, strings.TrimRight(b.String(), "\n"))
}

func truncateSingleLine(s string, maxRunes int) string {
	s = strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(s), "\r", " "), "\n", " ")
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}
