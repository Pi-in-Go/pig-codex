package pigcodex

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/MichaelKinsy/PiG/extensions/sdk"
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
	s.mu.Unlock()
	if s.approvals != nil {
		s.approvals.resetSession()
	}
	s.refreshSessions(ctx)
	s.publishState(ctx)
	if prompt := strings.TrimSpace(args); prompt != "" {
		if err := ctx.SendUserMessage(prompt, ""); err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Started new chat, but failed to send prompt: %v", err))
		}
		return nil
	}
	return sendCommandOutput(ctx, "Started a new chat.")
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
	s.mu.Lock()
	s.cwd = target
	s.mu.Unlock()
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
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}
