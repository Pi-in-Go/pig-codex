package frontend

import (
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	ternfe "github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend"
	fe "github.com/Pi-in-Go/PiG/extensions/sdk/frontend"
	"github.com/Pi-in-Go/PiG/extensions/sdk/tui"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

const (
	codexBrandName    = "pig-codex"
	codexBrandVersion = "0.1.0"
)

// codexNativeFrontend wraps ternfe.FrontendWith so that:
//   - PIG_CODEX_STOCK_TUI=1 declines both native and ANSI (falling back to PiG's stock TUI).
//   - A nil Getenv on fe.Env (used by some unit tests) declines cleanly.
type codexNativeUIState struct {
	mu             sync.Mutex
	refreshSide    func()
	planCollapsed  bool
	warningsOpen   bool
	hasPlan        bool
	hasWarnings    bool
	ctrlXPending   bool
	sidebarsHidden bool
}

func (u *codexNativeUIState) sidebarsAreHidden() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.sidebarsHidden
}

func (u *codexNativeUIState) toggleSidebars() {
	u.mu.Lock()
	u.sidebarsHidden = !u.sidebarsHidden
	refresh := u.refreshSide
	u.mu.Unlock()
	if refresh != nil {
		refresh()
	}
}

func (u *codexNativeUIState) setRefresh(fn func()) {
	u.mu.Lock()
	u.refreshSide = fn
	u.mu.Unlock()
}

func (u *codexNativeUIState) updateAvailability(hasPlan, hasWarnings bool) (planCollapsed, warningsOpen bool) {
	u.mu.Lock()
	u.hasPlan = hasPlan
	u.hasWarnings = hasWarnings
	if !hasWarnings {
		u.warningsOpen = false
	}
	planCollapsed = u.planCollapsed
	warningsOpen = u.warningsOpen
	u.mu.Unlock()
	return planCollapsed, warningsOpen
}

func (u *codexNativeUIState) handleKey(ev ternfe.KeyEvent) bool {
	// Ctrl+X o hides/restores sidebars and returns focus to the conversation
	// without disturbing the draft (codex 0.179 #68006).
	u.mu.Lock()
	if u.ctrlXPending {
		u.ctrlXPending = false
		u.mu.Unlock()
		if ev.Key.Is("o") {
			u.toggleSidebars()
			return true
		}
	} else {
		u.mu.Unlock()
	}
	if ev.Key.Is("ctrl+x") || tui.MatchesKey(ev.Raw, tui.Key.Ctrl("x")) {
		u.mu.Lock()
		u.ctrlXPending = true
		u.mu.Unlock()
		return true
	}
	// Shift+Tab cycles plan mode via /plan toggle, matching frontend.go:656.
	if ev.Key.Is("shift+tab") || isShiftTabKey(ev.Raw) {
		if ev.Send != nil {
			ev.Send("/plan toggle")
		}
		return true
	}
	// Ctrl+P collapses/expands the sidebar Plan checklist when a plan is active.
	if ev.Key.Is("ctrl+p") || tui.MatchesKey(ev.Raw, tui.Key.Ctrl("p")) {
		u.mu.Lock()
		if !u.hasPlan {
			u.mu.Unlock()
			return false
		}
		u.planCollapsed = !u.planCollapsed
		refresh := u.refreshSide
		u.mu.Unlock()
		if refresh != nil {
			refresh()
		}
		return true
	}
	// F2 toggles the sidebar warnings list when CodexState.Warnings is non-empty.
	if ev.Key.Is("f2") || isF2Key(ev.Raw) {
		u.mu.Lock()
		if !u.hasWarnings {
			u.mu.Unlock()
			return false
		}
		u.warningsOpen = !u.warningsOpen
		refresh := u.refreshSide
		u.mu.Unlock()
		if refresh != nil {
			refresh()
		}
		return true
	}
	return false
}

type codexNativeFrontend struct {
	inner fe.Frontend
}

func newCodexNativeFrontend() fe.Frontend {
	uiState := &codexNativeUIState{}
	return codexNativeFrontend{
		inner: ternfe.FrontendWith(ternfe.Options{
			Brand: &ternfe.Brand{
				Name:    codexBrandName,
				Version: codexBrandVersion,
				Welcome: codexWelcomeNode,
			},
			ToolMapper:  codexToolMapper,
			ToolGrouper: codexToolGrouper(),
			SideRegion: &ternfe.SideRegion{
				Side:       ui.SideRight,
				Variant:    ui.OverlayEdge,
				Size:       ui.SizeSM,
				Role:       "codex.sidebar",
				Head:       ui.T(">_ " + codexBrandName),
				SetRefresh: uiState.setRefresh,
				Nodes: func(ctx ternfe.SideRegionContext) []tern.Element {
					return codexSideRegionNodes(ctx, uiState)
				},
			},
			WorkingRenderer: codexWorkingRenderer,
			TurnReceipt:     codexTurnReceipt,
			DockHeader: &ternfe.DockHeader{
				Role:  "codex.dock.header",
				Nodes: codexDockHeaderNodes,
			},
			OverlayMapper: codexOverlayMapper,
			FormCardRenderer: &ternfe.FormCardRenderer{
				Build:    codexFormCardBuild,
				OnAction: codexFormCardAction,
			},
			ToastMapper:         codexToastMapper,
			AssistantTurnFooter: codexAssistantTurnFooter,
			FooterFilter:        codexFooterFilter,
			OnKey:               uiState.handleKey,
			StructuredTranscript: fe.StructuredTranscriptOptions{
				Toasts:         true,
				AssistantTurns: true,
				FormCards:      true,
			},
		}),
	}
}

func (f codexNativeFrontend) Open(env fe.Env) (fe.Session, error) {
	if env.Getenv == nil {
		return nil, nil
	}
	if env.Getenv("PIG_CODEX_STOCK_TUI") == "1" {
		return nil, nil
	}
	return f.inner.Open(env)
}

// codexWelcomeNode builds pig-codex's native Tern welcome card replacing PiG's
// startup header lines. Uses the piglet's own name and ">_" mark, never upstream's.
func codexWelcomeNode(ctx ternfe.WelcomeContext) (tern.WireNode, bool) {
	name := strings.TrimSpace(ctx.Name)
	if name == "" {
		name = codexBrandName
	}
	head := ">_ " + name
	if v := strings.TrimSpace(ctx.Version); v != "" {
		head += " (v" + strings.TrimPrefix(v, "v") + ")"
	}
	children := []tern.WireNode{
		{
			ID: ctx.ID + ".sub",
			K:  tern.KindText,
			P: map[string]any{
				"spans": []any{
					map[string]any{"t": "PiG", "s": "accent"},
					map[string]any{"t": " · ", "s": "dim"},
					map[string]any{"t": "/plan", "s": "mono"},
					map[string]any{"t": " plan · ", "s": "dim"},
					map[string]any{"t": "/approvals", "s": "mono"},
					map[string]any{"t": " policy · ", "s": "dim"},
					map[string]any{"t": "/diff", "s": "mono"},
					map[string]any{"t": " changes · ", "s": "dim"},
					map[string]any{"t": "shift+tab", "s": "mono"},
					map[string]any{"t": " plan mode", "s": "dim"},
				},
			},
		},
	}
	return tern.WireNode{
		ID: ctx.ID,
		K:  tern.KindCard,
		P: map[string]any{
			"role": "codex.welcome",
			"head": head,
		},
		C: children,
	}, true
}

// codexToolMapper maps Codex tools (exec_command, shell_command, write_stdin,
// apply_patch, update_plan, view_image, request_user_input, request_permissions,
// MCP resource tools, and stock read/edit/write/bash/grep/find/ls/task aliases)
// to native TSP kinds with upstream Codex headings and stats.
func codexToolMapper(id string, tool fe.ToolCard) (ternfe.ToolPresentation, bool) {
	name := strings.ToLower(strings.TrimSpace(tool.Name))
	argStr := func(keys ...string) string {
		if tool.Arguments == nil {
			return ""
		}
		for _, k := range keys {
			if v, ok := tool.Arguments[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}

	switch name {
	case "exec_command", "shell_command", "shell", "bash", "exec", "run_command":
		cmd := oneLine(argStr("cmd", "command"))
		if cmd == "" {
			cmd = oneLine(strings.TrimPrefix(strings.TrimSpace(tool.Header), "$ "))
		}
		title := "Ran"
		if tool.Status == fe.ToolRunning || tool.Status == fe.ToolPending {
			title = "Running"
		}
		workdir := argStr("workdir", "cwd")
		running := tool.Status == fe.ToolRunning || tool.Status == fe.ToolPending
		props := map[string]any{
			"lang": "bash",
			"presentation": map[string]any{
				"kind":    "command",
				"command": cmd,
				"running": running,
				"output":  tool.Output,
			},
			"preview":    map[string]any{"lines": 6},
			"liveOrigin": running,
		}
		if workdir != "" && workdir != "." {
			props["cwd"] = workdir
		}
		var meta []any
		if workdir != "" && workdir != "." {
			meta = append(meta, workdir)
		}
		if tool.Elapsed > 0 {
			meta = append(meta, formatElapsed(tool.Elapsed))
		}
		badges := codexToolStatusBadges(tool.Status)
		if tool.Arguments != nil {
			if tty, ok := tool.Arguments["tty"].(bool); ok && tty {
				badges = append([]any{map[string]any{"text": "pty", "tone": "info"}}, badges...)
			}
		}
		var body []tern.WireNode
		if strings.TrimSpace(tool.Output) != "" {
			body = append(body, tern.WireNode{
				ID: id + ".out",
				K:  tern.KindCode,
				P: map[string]any{
					"text": tool.Output,
					"lang": "text",
				},
			})
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindShell,
			Role:       "codex.tool.exec",
			Title:      title,
			Target:     cmd,
			TargetKind: "command",
			Badges:     badges,
			Meta:       meta,
			Props:      props,
			Body:       body,
		}, true

	case "write_stdin":
		chars := oneLine(argStr("chars", "input"))
		title := "Sent stdin"
		target := chars
		if target == "" {
			title = "Waited for"
			if sid, ok := codexArgInt(tool.Arguments, "session_id"); ok {
				target = fmt.Sprintf("session %d", sid)
			}
		}
		var body []tern.WireNode
		if strings.TrimSpace(tool.Output) != "" {
			body = append(body, tern.WireNode{
				ID: id + ".out",
				K:  tern.KindCode,
				P: map[string]any{
					"text": tool.Output,
					"lang": "text",
				},
			})
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindTool,
			Role:       "codex.tool.write_stdin",
			Title:      title,
			Target:     target,
			TargetKind: "command",
			Body:       body,
		}, true

	case "apply_patch", "patch", "edit", "write":
		return mapCodexPatchTool(id, tool, argStr), true

	case "update_plan", "plan":
		return mapCodexPlanTool(id, tool, argStr), true

	case "view_image":
		p := argStr("path", "file_path", "file", "image")
		var meta []any
		if d := argStr("detail"); d != "" {
			meta = append(meta, d)
		}
		var body []tern.WireNode
		if strings.TrimSpace(tool.Output) != "" {
			body = append(body, tern.WireNode{
				ID: id + ".out",
				K:  tern.KindText,
				P:  map[string]any{"text": tool.Output},
			})
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindTool,
			Role:       "codex.tool.view_image",
			Title:      "Viewed",
			Target:     p,
			TargetKind: "path",
			Meta:       meta,
			Body:       body,
		}, true

	case "request_user_input":
		q := oneLine(argStr("question", "prompt", "title"))
		if q == "" && tool.Arguments != nil {
			if rawQs, ok := tool.Arguments["questions"].([]any); ok && len(rawQs) > 0 {
				if first, ok := rawQs[0].(map[string]any); ok {
					if qt, ok := first["question"].(string); ok {
						q = oneLine(qt)
					}
				}
			}
		}
		var body []tern.WireNode
		if strings.TrimSpace(tool.Output) != "" {
			body = append(body, tern.WireNode{
				ID: id + ".out",
				K:  tern.KindText,
				P:  map[string]any{"text": tool.Output},
			})
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindTool,
			Role:       "codex.tool.request_user_input",
			Title:      "Asked",
			Target:     q,
			TargetKind: "text",
			Body:       body,
		}, true

	case "request_permissions":
		reason := oneLine(argStr("reason"))
		var body []tern.WireNode
		if strings.TrimSpace(tool.Output) != "" {
			body = append(body, tern.WireNode{
				ID: id + ".out",
				K:  tern.KindCode,
				P:  map[string]any{"text": tool.Output, "lang": "json"},
			})
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindTool,
			Role:       "codex.tool.request_permissions",
			Title:      "Permissions",
			Target:     reason,
			TargetKind: "text",
			Body:       body,
		}, true

	case "list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource":
		server := argStr("server")
		uri := argStr("uri")
		target := server
		if uri != "" {
			if target != "" {
				target += " " + uri
			} else {
				target = uri
			}
		}
		title := "MCP"
		switch name {
		case "list_mcp_resources":
			title = "List MCP resources"
		case "list_mcp_resource_templates":
			title = "List MCP templates"
		case "read_mcp_resource":
			title = "Read MCP resource"
		}
		var body []tern.WireNode
		if strings.TrimSpace(tool.Output) != "" {
			body = append(body, tern.WireNode{
				ID: id + ".out",
				K:  tern.KindCode,
				P:  map[string]any{"text": tool.Output, "lang": "text"},
			})
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindTool,
			Role:       "codex.tool.mcp",
			Title:      title,
			Target:     target,
			TargetKind: "text",
			Body:       body,
		}, true

	case "read", "read_file":
		p := argStr("path", "file_path", "file")
		var body []tern.WireNode
		if strings.TrimSpace(tool.Output) != "" {
			body = append(body, tern.WireNode{
				ID: id + ".out",
				K:  tern.KindCode,
				P:  map[string]any{"text": tool.Output, "lang": codexLangFromPath(p)},
			})
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindTool,
			Role:       "codex.tool.read",
			Title:      "Read",
			Target:     p,
			TargetKind: "path",
			Body:       body,
		}, true

	case "grep", "search":
		pat := argStr("pattern", "query")
		dir := argStr("path")
		var meta []any
		if dir != "" {
			meta = append(meta, "in "+dir)
		}
		var body []tern.WireNode
		if strings.TrimSpace(tool.Output) != "" {
			body = append(body, tern.WireNode{
				ID: id + ".out",
				K:  tern.KindCode,
				P:  map[string]any{"text": tool.Output, "lang": "text"},
			})
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindTool,
			Role:       "codex.tool.search",
			Title:      "Searched",
			Target:     pat,
			TargetKind: "pattern",
			Meta:       meta,
			Body:       body,
		}, true

	case "glob", "find", "ls", "list":
		target := argStr("path", "pattern")
		if target == "" {
			target = "."
		}
		var body []tern.WireNode
		if strings.TrimSpace(tool.Output) != "" {
			body = append(body, tern.WireNode{
				ID: id + ".out",
				K:  tern.KindCode,
				P:  map[string]any{"text": tool.Output, "lang": "text"},
			})
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindTool,
			Role:       "codex.tool.list",
			Title:      "Listed",
			Target:     target,
			TargetKind: "path",
			Body:       body,
		}, true

	case "agent", "subagent", "task", "spawn_agent":
		agentType := argStr("agent", "subagent_type", "type")
		if agentType == "" {
			agentType = "agent"
		}
		taskDesc := argStr("description", "prompt", "task")
		if taskDesc == "" {
			taskDesc = "Subagent"
		}
		agentStatus := "running"
		switch tool.Status {
		case fe.ToolPending:
			agentStatus = "pending"
		case fe.ToolDone:
			agentStatus = "done"
		case fe.ToolError:
			agentStatus = "error"
		case fe.ToolCancelled:
			agentStatus = "aborted"
		}
		props := map[string]any{
			"name":        agentType,
			"agent":       agentType,
			"task":        taskDesc,
			"status":      agentStatus,
			"collapsible": true,
			"collapsed":   !tool.Expanded,
		}
		if model := argStr("model"); model != "" {
			props["model"] = model
		}
		if tool.Elapsed > 0 {
			props["stats"] = map[string]any{"took": float64(tool.Elapsed.Milliseconds())}
		}
		var body []tern.WireNode
		if strings.TrimSpace(tool.Output) != "" {
			body = append(body, tern.WireNode{
				ID: id + ".out",
				K:  tern.KindMd,
				P:  map[string]any{"text": tool.Output},
			})
		}
		return ternfe.ToolPresentation{
			Kind:  tern.KindAgent,
			Role:  "codex.tool.agent",
			Props: props,
			Body:  body,
		}, true

	default:
		return ternfe.ToolPresentation{}, false
	}
}

type codexPatchFile struct {
	op    string // "Edited", "Added", "Deleted", "Moved"
	path  string
	patch string
	adds  int
	dels  int
}

func mapCodexPatchTool(id string, tool fe.ToolCard, argStr func(...string) string) ternfe.ToolPresentation {
	patchText := ""
	if tool.Diff != nil && strings.TrimSpace(tool.Diff.Text) != "" {
		patchText = tool.Diff.Text
	} else if pt := argStr("input", "patch", "patchText"); pt != "" {
		patchText = pt
	} else if strings.Contains(tool.Output, "@@") || strings.Contains(tool.Output, "*** Begin Patch") {
		patchText = tool.Output
	}

	files := parseCodexPatchFiles(patchText)
	if len(files) == 0 {
		p := argStr("path", "file_path", "file")
		if p == "" && tool.Diff != nil {
			p = tool.Diff.Path
		}
		if p != "" || patchText != "" {
			adds, dels := countDiffChanges(patchText)
			op := "Edited"
			if strings.EqualFold(tool.Name, "write") {
				op = "Added"
			}
			files = []codexPatchFile{{op: op, path: p, patch: patchText, adds: adds, dels: dels}}
		}
	}

	// Single-file patch emits a native KindDiff node directly when patch text is available,
	// or a KindTool card with per-file KindDiff children for multi-file patches.
	if len(files) == 1 && strings.TrimSpace(files[0].patch) != "" {
		f := files[0]
		title := f.op
		if title == "" {
			title = "Edited"
		}
		var meta []any
		if f.adds > 0 || f.dels > 0 {
			meta = append(meta, fmt.Sprintf("+%d -%d", f.adds, f.dels))
		}
		return ternfe.ToolPresentation{
			Kind:       tern.KindDiff,
			Role:       "codex.tool.patch",
			Title:      title,
			Target:     f.path,
			TargetKind: "path",
			Meta:       meta,
			Badges:     codexToolStatusBadges(tool.Status),
			Props: map[string]any{
				"path": f.path,
				"text": f.patch,
			},
		}
	}

	title := "Edited"
	var target string
	targetKind := "path"
	if len(files) == 1 {
		if files[0].op != "" {
			title = files[0].op
		}
		target = files[0].path
	} else if len(files) > 1 {
		target = fmt.Sprintf("%d files", len(files))
		targetKind = "text"
	}

	var totalAdds, totalDels int
	var meta []any
	var body []tern.WireNode
	for i, f := range files {
		totalAdds += f.adds
		totalDels += f.dels
		if len(files) > 1 && f.path != "" {
			meta = append(meta, fmt.Sprintf("%s (+%d -%d)", filepath.Base(f.path), f.adds, f.dels))
		}
		if strings.TrimSpace(f.patch) != "" {
			body = append(body, tern.WireNode{
				ID: fmt.Sprintf("%s.diff.%d", id, i),
				K:  tern.KindDiff,
				P: map[string]any{
					"path": f.path,
					"text": f.patch,
				},
			})
		}
	}
	if len(files) <= 1 && (totalAdds > 0 || totalDels > 0) {
		meta = append(meta, fmt.Sprintf("+%d -%d", totalAdds, totalDels))
	} else if len(files) > 1 && (totalAdds > 0 || totalDels > 0) {
		meta = append([]any{fmt.Sprintf("+%d -%d", totalAdds, totalDels)}, meta...)
	}
	if len(body) == 0 && strings.TrimSpace(tool.Output) != "" {
		body = append(body, tern.WireNode{
			ID: id + ".out",
			K:  tern.KindCode,
			P:  map[string]any{"text": tool.Output, "lang": "text"},
		})
	}
	return ternfe.ToolPresentation{
		Kind:       tern.KindTool,
		Role:       "codex.tool.patch",
		Title:      title,
		Target:     target,
		TargetKind: targetKind,
		Meta:       meta,
		Body:       body,
	}
}

// parseCodexPatchFiles splits Codex V4A patches ("*** Update File: ...") and
// standard unified diffs ("diff --git" / "--- a/..." / "+++ b/...") into
// per-file entries with exact +N -M counts.
func parseCodexPatchFiles(patchText string) []codexPatchFile {
	if strings.TrimSpace(patchText) == "" {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(patchText, "\r\n", "\n"), "\n")
	if strings.Contains(patchText, "*** Add File: ") ||
		strings.Contains(patchText, "*** Update File: ") ||
		strings.Contains(patchText, "*** Delete File: ") {
		var files []codexPatchFile
		var cur *codexPatchFile
		var buf []string
		flush := func() {
			if cur == nil {
				return
			}
			cur.patch = strings.TrimRight(strings.Join(buf, "\n"), "\n")
			cur.adds, cur.dels = countDiffChanges(cur.patch)
			files = append(files, *cur)
			cur = nil
			buf = nil
		}
		for _, line := range lines {
			switch {
			case strings.HasPrefix(line, "*** Add File: "):
				flush()
				p := strings.TrimSpace(strings.TrimPrefix(line, "*** Add File: "))
				cur = &codexPatchFile{op: "Added", path: p}
				buf = append(buf, "--- /dev/null", "+++ b/"+p)
			case strings.HasPrefix(line, "*** Update File: "):
				flush()
				p := strings.TrimSpace(strings.TrimPrefix(line, "*** Update File: "))
				cur = &codexPatchFile{op: "Edited", path: p}
				buf = append(buf, "--- a/"+p, "+++ b/"+p)
			case strings.HasPrefix(line, "*** Delete File: "):
				flush()
				p := strings.TrimSpace(strings.TrimPrefix(line, "*** Delete File: "))
				cur = &codexPatchFile{op: "Deleted", path: p}
				buf = append(buf, "--- a/"+p, "+++ /dev/null")
			case strings.HasPrefix(line, "*** Move to: "):
				if cur != nil {
					cur.op = "Moved"
					cur.path = strings.TrimSpace(strings.TrimPrefix(line, "*** Move to: "))
				}
			case line == "*** Begin Patch" || line == "*** End Patch" || line == "*** End of File":
				continue
			default:
				if cur != nil {
					buf = append(buf, line)
				}
			}
		}
		flush()
		return files
	}

	// Standard unified diff splitting on "diff --git " or "--- "/"+++ " headers.
	var files []codexPatchFile
	var cur *codexPatchFile
	var buf []string
	flush := func() {
		if cur == nil {
			return
		}
		cur.patch = strings.TrimRight(strings.Join(buf, "\n"), "\n")
		cur.adds, cur.dels = countDiffChanges(cur.patch)
		files = append(files, *cur)
		cur = nil
		buf = nil
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") {
			flush()
			parts := strings.Fields(line)
			p := ""
			if len(parts) >= 4 {
				p = strings.TrimPrefix(parts[3], "b/")
			}
			cur = &codexPatchFile{op: "Edited", path: p}
			buf = append(buf, line)
			continue
		}
		if cur == nil && strings.HasPrefix(line, "--- ") {
			cur = &codexPatchFile{op: "Edited"}
		}
		if cur != nil {
			if strings.HasPrefix(line, "+++ ") {
				p := strings.TrimSpace(strings.TrimPrefix(line, "+++ "))
				p = strings.TrimPrefix(p, "b/")
				if p != "" && p != "/dev/null" {
					cur.path = p
				} else if p == "/dev/null" {
					cur.op = "Deleted"
				}
			} else if strings.HasPrefix(line, "--- /dev/null") {
				cur.op = "Added"
			}
			buf = append(buf, line)
		}
	}
	flush()
	return files
}

func mapCodexPlanTool(_ string, tool fe.ToolCard, argStr func(...string) string) ternfe.ToolPresentation {
	steps := extractPlanStepsFromCard(tool)
	items := make([]any, 0, len(steps))
	for i, st := range steps {
		items = append(items, map[string]any{
			"id":     fmt.Sprintf("plan-%d", i),
			"text":   st.Step,
			"status": codexPlanStepTodoStatus(st.Status),
		})
	}
	if len(items) == 0 && strings.TrimSpace(tool.Output) != "" {
		for i, line := range strings.Split(strings.ReplaceAll(tool.Output, "\r\n", "\n"), "\n") {
			t := strings.TrimSpace(line)
			if !strings.HasPrefix(t, "- [") {
				continue
			}
			end := strings.IndexByte(t, ']')
			if end <= 3 {
				continue
			}
			status := t[3:end]
			step := strings.TrimSpace(t[end+1:])
			if step == "" {
				continue
			}
			items = append(items, map[string]any{
				"id":     fmt.Sprintf("plan-%d", i),
				"text":   step,
				"status": codexPlanStepTodoStatus(status),
			})
		}
	}
	phase := map[string]any{
		"id":    "plan",
		"title": "Plan",
		"items": items,
	}
	props := map[string]any{
		"mode":   "full",
		"phases": []any{phase},
	}
	if exp := argStr("explanation"); exp != "" {
		props["note"] = exp
	}
	return ternfe.ToolPresentation{
		Kind:  tern.KindChecklist,
		Role:  "codex.tool.plan",
		Title: "Plan updated",
		Props: props,
	}
}

func codexPlanStepTodoStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "done":
		return string(ui.TodoDone)
	case "in_progress", "in-progress", "active":
		return string(ui.TodoActive)
	default:
		return string(ui.TodoPending)
	}
}

// codexExplorationAction classifies a Codex tool call (either a dedicated
// read/search/list tool or a read-only exec_command/shell_command such as cat,
// head, tail, sed -n, nl, rg, grep, ag, fd, find, ls, tree) matching upstream
// codex-rs/tui/src/exec_cell/model.rs & render.rs exploration folding.
func codexExplorationAction(tool fe.ToolCard) (verb string, target string, ok bool) {
	if tool.Expanded || tool.Status == fe.ToolError {
		return "", "", false
	}
	name := strings.ToLower(strings.TrimSpace(tool.Name))
	argStr := func(keys ...string) string {
		if tool.Arguments == nil {
			return ""
		}
		for _, k := range keys {
			if v, ok := tool.Arguments[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	switch name {
	case "read", "read_file":
		return "Read", argStr("path", "file_path", "file"), true
	case "grep", "search":
		q := argStr("pattern", "query")
		if dir := argStr("path"); dir != "" && q != "" {
			return "Search", q + " in " + dir, true
		}
		return "Search", q, true
	case "glob", "find", "ls", "list":
		p := argStr("path", "pattern")
		if p == "" {
			p = "."
		}
		return "List", p, true
	case "exec_command", "shell_command", "shell", "bash", "exec":
		cmd := oneLine(argStr("cmd", "command"))
		return classifyExplorationShellCommand(cmd)
	default:
		return "", "", false
	}
}

func classifyExplorationShellCommand(cmd string) (verb string, target string, ok bool) {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return "", "", false
	}
	// Reject commands with redirections, command substitution, or write operators.
	if strings.ContainsAny(cmd, ">;`$") || strings.Contains(cmd, "&&") || strings.Contains(cmd, "||") {
		return "", "", false
	}
	// For simple pipelines (e.g. `cat foo.go | head -n 50`), classify by the leading command.
	headCmd := strings.TrimSpace(strings.Split(cmd, "|")[0])
	fields := strings.Fields(headCmd)
	if len(fields) == 0 {
		return "", "", false
	}
	bin := filepath.Base(fields[0])
	rest := fields[1:]
	switch bin {
	case "cat", "head", "tail", "nl", "bat", "less":
		return "Read", lastNonFlagArg(rest), true
	case "sed":
		// Only read-only `sed -n ...` without `-i`.
		hasN := false
		for _, a := range rest {
			if a == "-i" || strings.HasPrefix(a, "-i") {
				return "", "", false
			}
			if a == "-n" {
				hasN = true
			}
		}
		if hasN {
			return "Read", lastNonFlagArg(rest), true
		}
		return "", "", false
	case "rg", "grep", "egrep", "fgrep", "ag", "ack":
		return "Search", firstNonFlagArg(rest), true
	case "ls", "tree", "fd", "find", "exa", "eza":
		t := lastNonFlagArg(rest)
		if t == "" {
			t = "."
		}
		return "List", t, true
	default:
		return "", "", false
	}
}

func firstNonFlagArg(args []string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return strings.Trim(a, `"'`)
		}
	}
	return ""
}

func lastNonFlagArg(args []string) string {
	for i := len(args) - 1; i >= 0; i-- {
		if !strings.HasPrefix(args[i], "-") {
			return strings.Trim(args[i], `"'`)
		}
	}
	return ""
}

// codexToolGrouper folds consecutive read/search/list commands into upstream
// Codex's single "Explored" (or "Exploring" while active) cell.
func codexToolGrouper() *ternfe.ToolGrouper {
	return &ternfe.ToolGrouper{
		Match: func(tool fe.ToolCard) (string, bool) {
			if _, _, ok := codexExplorationAction(tool); ok {
				return "explored", true
			}
			return "", false
		},
		MinRun: 2,
		Build: func(leaderID, _ string, entries []ternfe.ToolGroupEntry) (tern.WireNode, bool) {
			var reads, searches, lists int
			active := false
			body := make([]tern.WireNode, 0, len(entries))
			for i, e := range entries {
				if e.Tool.Status == fe.ToolRunning || e.Tool.Status == fe.ToolPending {
					active = true
				}
				verb, target, ok := codexExplorationAction(e.Tool)
				if !ok {
					continue
				}
				switch verb {
				case "Read":
					reads++
				case "Search":
					searches++
				case "List":
					lists++
				}
				spans := []any{map[string]any{"t": verb, "s": "accent"}}
				if target != "" {
					spans = append(spans, map[string]any{"t": " " + target, "s": "mono"})
				}
				body = append(body, tern.WireNode{
					ID: fmt.Sprintf("%s.m%d", leaderID, i),
					K:  tern.KindText,
					P:  map[string]any{"spans": spans},
				})
			}
			var parts []string
			if reads > 0 {
				parts = append(parts, codexPlural(reads, "file", "files")+" read")
			}
			if searches > 0 {
				parts = append(parts, codexPlural(searches, "search", "searches"))
			}
			if lists > 0 {
				parts = append(parts, codexPlural(lists, "listing", "listings"))
			}
			if len(parts) == 0 {
				return tern.WireNode{}, false
			}
			title := "Explored"
			status := string(fe.ToolDone)
			badge := map[string]any{"text": "done", "tone": "success"}
			if active {
				title = "Exploring"
				status = string(fe.ToolRunning)
				badge = map[string]any{"text": "running", "tone": "info"}
			}
			return tern.WireNode{
				ID: leaderID,
				K:  tern.KindTool,
				P: map[string]any{
					"role":        "codex.group.explored",
					"name":        "read",
					"title":       title,
					"target":      strings.Join(parts, ", "),
					"targetKind":  "text",
					"status":      status,
					"badges":      []any{badge},
					"collapsible": true,
					"collapsed":   true,
				},
				C: body,
			}, true
		},
	}
}

// parseCodexStateFromFooter extracts CodexState from Footer.ExtensionStatuses
// ("codex-state:<json>") without requiring an ANSI session lock.
func parseCodexStateFromFooter(footer fe.Footer) (CodexState, bool) {
	for _, raw := range footer.ExtensionStatuses {
		plain := strings.TrimSpace(tui.StripTerminalSequences(raw))
		if idx := strings.Index(plain, codexStatePrefix); idx >= 0 {
			payload := strings.TrimSpace(plain[idx+len(codexStatePrefix):])
			var parsed CodexState
			if err := json.Unmarshal([]byte(payload), &parsed); err == nil {
				return parsed, true
			}
		}
	}
	return CodexState{}, false
}

// codexSideRegionNodes builds pig-codex's right-hand status region in Tern's
// layer when the pane is wide enough (>= 100 cols) and footer state is present.
// Mirrors Codex's status line (model, reasoning effort, context left,
// directory, git branch, sandbox/approval policy, active plan, processes).
func codexSideRegionNodes(ctx ternfe.SideRegionContext, uiState *codexNativeUIState) []tern.Element {
	if !ctx.HasFooter || ctx.Cols < 100 {
		return nil
	}
	if uiState != nil && uiState.sidebarsAreHidden() {
		return nil
	}
	f := ctx.Footer
	st, hasState := parseCodexStateFromFooter(f)
	var planCollapsed, warningsOpen bool
	if uiState != nil {
		planCollapsed, warningsOpen = uiState.updateAvailability(
			hasState && len(st.Plan) > 0,
			hasState && len(st.Warnings) > 0,
		)
	}
	model := strings.TrimSpace(st.Model)
	if model == "" {
		model = strings.TrimSpace(f.Model)
	}
	effort := strings.TrimSpace(st.Effort)
	if effort == "" {
		effort = strings.TrimSpace(f.ThinkingLevel)
	}
	cwd := strings.TrimSpace(st.Cwd)
	if cwd == "" {
		cwd = strings.TrimSpace(f.Cwd)
	}
	branch := strings.TrimSpace(st.GitBranch)
	if branch == "" {
		branch = strings.TrimSpace(f.GitBranch)
	}

	var pairs []ui.Pair
	if model != "" {
		pairs = append(pairs, ui.Pair{K: ui.T("Model"), V: ui.Spans(ui.Span{T: model, S: "accent"})})
	}
	if effort != "" {
		pairs = append(pairs, ui.Pair{K: ui.T("Effort"), V: ui.T(effort)})
	}
	if cwd != "" {
		pairs = append(pairs, ui.Pair{K: ui.T("Dir"), V: ui.Spans(ui.Span{T: cwd, S: "mono"})})
	}
	if branch != "" {
		br := branch
		if hasState && st.GitDirty {
			br += "*"
		}
		pairs = append(pairs, ui.Pair{K: ui.T("Branch"), V: ui.Spans(ui.Span{T: br, S: "mono"})})
	}
	if hasState && st.SandboxMode != "" {
		style := "muted"
		switch st.SandboxMode {
		case "danger-full-access":
			style = "error"
		case "workspace-write":
			style = "warning"
		case "read-only":
			style = "success"
		}
		pairs = append(pairs, ui.Pair{K: ui.T("Sandbox"), V: ui.Spans(ui.Span{T: st.SandboxMode, S: style})})
	}
	if hasState && st.ApprovalPolicy != "" {
		pairs = append(pairs, ui.Pair{K: ui.T("Approval"), V: ui.T(st.ApprovalPolicy)})
	}
	if hasState && st.ApprovalsReviewer != "" {
		pairs = append(pairs, ui.Pair{K: ui.T("Reviewer"), V: ui.T(st.ApprovalsReviewer)})
	}
	if hasState && st.PlanMode {
		pairs = append(pairs, ui.Pair{K: ui.T("Mode"), V: ui.Spans(ui.Span{T: "Plan mode", S: "accent"})})
	}
	if hasState && st.Goal != "" {
		pairs = append(pairs, ui.Pair{K: ui.T("Goal"), V: ui.Spans(ui.Span{T: oneLine(st.Goal), S: "accent"})})
	}
	if hasState && st.Persistent {
		pairs = append(pairs, ui.Pair{K: ui.T("Persistent"), V: ui.Spans(ui.Span{T: "∞ on", S: "accent"})})
	}
	if hasState && (st.MonthlySpendUSD > 0 || st.MonthlySpendLimitUSD > 0) {
		style := "muted"
		if st.MonthlySpendWarning != "" {
			style = "warning"
		}
		pairs = append(pairs, ui.Pair{
			K: ui.T("Spend"),
			V: ui.Spans(ui.Span{
				T: fmt.Sprintf("$%.2f/%s", st.MonthlySpendUSD, monthlyLimitLabel(st.MonthlySpendLimitUSD)),
				S: style,
			}),
		})
	}
	if ctx.Working {
		pairs = append(pairs, ui.Pair{K: ui.T("Status"), V: ui.Spans(ui.Span{T: "working", S: "warning"})})
	}

	els := []tern.Element{
		ui.KV{
			Common: ui.Common{Key: "status", Role: "codex.sidebar.status"},
			Items:  pairs,
		},
	}

	// Context left meter (Codex reports context remaining / used).
	if !f.ContextUsage.Unknown && f.ContextUsage.ContextWindow > 0 {
		usedPct := math.Max(0, math.Min(100, f.ContextUsage.Percent))
		leftPct := math.Max(0, 100-usedPct)
		val := usedPct / 100.0
		warnAt, badAt := 0.70, 0.90
		els = append(els, ui.Meter{
			Common:     ui.Common{Key: "context", Role: "codex.sidebar.context"},
			Value:      &val,
			Style:      ui.MeterBlocks,
			Steps:      10,
			Thresholds: &ui.Thresholds{Warn: &warnAt, Bad: &badAt},
			Label:      ui.T(fmt.Sprintf("%.0f%% context left", leftPct)),
			Total:      ui.T(fmt.Sprintf("%.0f%% used", usedPct)),
		})
	}

	// Live Plan checklist when update_plan steps are active (Ctrl+P toggles collapse).
	if hasState && len(st.Plan) > 0 {
		todos := make([]ui.Todo, 0, len(st.Plan))
		doneCount := 0
		for i, step := range st.Plan {
			ts := ui.TodoState(codexPlanStepTodoStatus(step.Status))
			if ts == ui.TodoDone {
				doneCount++
			}
			todos = append(todos, ui.Todo{
				ID:     fmt.Sprintf("step-%d", i),
				Text:   ui.T(step.Step),
				Status: ts,
			})
		}
		collapsed := planCollapsed
		els = append(els, ui.Checklist{
			Common: ui.Common{Key: "plan", Role: "codex.sidebar.plan"},
			Mode:   ui.ChecklistFull,
			Phases: []ui.Phase{{
				ID:        "plan",
				Title:     ui.T(fmt.Sprintf("Plan (%d/%d) [Ctrl+P]", doneCount, len(st.Plan))),
				Items:     todos,
				Collapsed: &collapsed,
			}},
		})
	}

	// Warnings list when CodexState.Warnings is non-empty and toggled via F2.
	if hasState && len(st.Warnings) > 0 {
		if warningsOpen {
			warnPairs := make([]ui.Pair, 0, len(st.Warnings))
			for i, w := range st.Warnings {
				warnPairs = append(warnPairs, ui.Pair{
					K: ui.T(strconv.Itoa(i + 1)),
					V: ui.Spans(ui.Span{T: oneLine(w), S: "warning"}),
				})
			}
			els = append(els, ui.KV{
				Common: ui.Common{Key: "warnings", Role: "codex.sidebar.warnings"},
				Items:  warnPairs,
			})
		} else {
			word := "warning"
			if len(st.Warnings) > 1 {
				word = "warnings"
			}
			els = append(els, ui.Text{
				Common: ui.Common{Key: "warnings", Role: "codex.sidebar.warnings.hint"},
				Spans: []ui.Span{
					{T: fmt.Sprintf("⚠ %d %s", len(st.Warnings), word), S: "warning"},
					{T: " · f2 to view", S: "dim"},
				},
			})
		}
	}

	// Active background processes table when present.
	if hasState && len(st.ActiveProcs) > 0 {
		rows := make([]ui.TableRow, 0, len(st.ActiveProcs))
		for _, p := range st.ActiveProcs {
			stateText := "exited"
			if p.Running {
				stateText = "running"
			}
			idStr := strconv.Itoa(p.ID)
			rows = append(rows, ui.TableRow{
				ID: "proc-" + idStr,
				Cells: map[string]ui.Cell{
					"id":    ui.T(idStr),
					"cmd":   ui.T(oneLine(p.Command)),
					"state": ui.T(stateText),
				},
			})
		}
		els = append(els, ui.Table{
			Common: ui.Common{Key: "procs", Role: "codex.sidebar.procs"},
			Cols: []ui.Column{
				{ID: "id", Head: ui.T("ID"), Mono: true},
				{ID: "cmd", Head: ui.T("Command"), Grow: 1},
				{ID: "state", Head: ui.T("State")},
			},
			Rows: rows,
		})
	}

	return els
}

// codexWorkingRenderer draws Codex's working row with braille spinner, elapsed
// timer, and interruptible Stop button wired to Env.Interrupt.
func codexWorkingRenderer(ctx ternfe.WorkingContext) (tern.Element, bool) {
	msg := strings.TrimSpace(ctx.Working.Message)
	if msg == "" {
		msg = "Working"
	}
	children := []tern.Element{
		ui.Spinner{
			Common: ui.Common{Key: "spin", Role: "codex.working.spinner"},
			Style:  ui.SpinnerBraille,
			Label:  ui.T(msg),
		},
	}
	if !ctx.StartedAt.IsZero() {
		children = append(children, ui.Elapsed{
			Common: ui.Common{Key: "elapsed", Role: "codex.working.elapsed"},
			Format: ui.ElapsedShort,
		})
	}
	if ctx.Interrupt != nil {
		interrupt := ctx.Interrupt
		children = append(children, ui.Button{
			Common: ui.Common{
				Key:     "stop",
				Role:    "codex.working.stop",
				Tone:    ui.ToneError,
				OnClick: func(*tern.Action) { interrupt() },
			},
			Text: "Stop",
			Keys: []string{"escape"},
		})
	}
	return ui.Row{
		Common:   ui.Common{Key: ctx.ID, Role: "codex.working"},
		Children: children,
	}, true
}

// codexTurnReceipt renders a concise post-turn receipt in the dock once idle
// (model, reasoning effort, duration, context left).
func codexTurnReceipt(ctx ternfe.TurnReceiptContext) (tern.Element, bool) {
	var spans []ui.Span
	appendSep := func() {
		if len(spans) > 0 {
			spans = append(spans, ui.Span{T: " · ", S: "dim"})
		}
	}
	var model, effort string
	if ctx.HasFooter {
		if st, ok := parseCodexStateFromFooter(ctx.Footer); ok {
			model = strings.TrimSpace(st.Model)
			effort = strings.TrimSpace(st.Effort)
		}
		if model == "" {
			model = strings.TrimSpace(ctx.Footer.Model)
		}
		if effort == "" {
			effort = strings.TrimSpace(ctx.Footer.ThinkingLevel)
		}
	}
	if model != "" {
		spans = append(spans, ui.Span{T: model, S: "accent"})
	}
	if effort != "" {
		appendSep()
		spans = append(spans, ui.Span{T: effort, S: "muted"})
	}
	if ctx.Duration > 0 {
		appendSep()
		spans = append(spans, ui.Span{T: formatCodexDuration(ctx.Duration), S: "muted"})
	}
	if ctx.HasFooter && !ctx.Footer.ContextUsage.Unknown && ctx.Footer.ContextUsage.ContextWindow > 0 {
		leftPct := math.Max(0, 100-ctx.Footer.ContextUsage.Percent)
		appendSep()
		spans = append(spans, ui.Span{T: fmt.Sprintf("%.0f%% context left", leftPct), S: "muted"})
	}
	if len(spans) == 0 {
		return nil, false
	}
	return ui.Text{
		Common: ui.Common{Key: "receipt", Role: "codex.receipt"},
		Spans:  spans,
	}, true
}

// codexDockHeaderNodes renders Codex's composer-top strip directly above the
// native editor: Plan mode indicator (from CodexState.PlanMode) and queued
// steering / follow-up messages (from Frame.QueuedMessages, falling back to
// CodexState queues only when Frame.QueuedMessages is empty).
func codexDockHeaderNodes(ctx ternfe.DockHeaderContext) []tern.Element {
	var out []tern.Element
	var state *CodexState
	if ctx.HasFooter {
		if st, ok := parseCodexStateFromFooter(ctx.Footer); ok {
			state = &st
			if st.PlanMode {
				out = append(out, ui.Row{
					Common: ui.Common{Key: "planmode", Role: "codex.dock.planmode"},
					Children: []tern.Element{
						ui.Badge{Common: ui.Common{Key: "b", Tone: ui.ToneAccent}, Text: "Plan mode"},
						ui.Text{
							Common: ui.Common{Key: "h"},
							Spans:  []ui.Span{{T: "shift+tab to exit", S: "dim"}},
						},
					},
				})
			}
			if st.GoalAwaiting {
				out = append(out, ui.Text{
					Common: ui.Common{Key: "goal.awaiting", Role: "codex.dock.goal"},
					Spans:  []ui.Span{{T: "Goal mode · send the task as your next message", S: "accent"}},
				})
			} else if st.Goal != "" {
				out = append(out, ui.Row{
					Common: ui.Common{Key: "goal", Role: "codex.dock.goal"},
					Children: []tern.Element{
						ui.Badge{Common: ui.Common{Key: "b", Tone: ui.ToneAccent}, Text: "Goal"},
						ui.Text{Common: ui.Common{Key: "t"}, Spans: []ui.Span{{T: oneLine(st.Goal)}}},
					},
				})
			}
			if st.Persistent {
				out = append(out, ui.Text{
					Common: ui.Common{Key: "persistent", Role: "codex.dock.persistent"},
					Spans:  []ui.Span{{T: "∞ Persistent", S: "accent"}},
				})
			}
		}
	}

	steering := ctx.QueuedMessages.Steering
	followUp := ctx.QueuedMessages.FollowUps
	// SDK v0.9.6 removed Frame.QueuedMessages; fall back to the extension's
	// CodexState steering/follow-up snapshot when the hook queue is empty.
	if len(steering) == 0 && len(followUp) == 0 && state != nil {
		steering = state.SteeringMessages
		followUp = state.FollowUpMessages
	}
	if len(steering) > 0 || len(followUp) > 0 {
		var qRows []tern.Element
		if len(steering) > 0 {
			qRows = append(qRows, ui.Text{
				Common: ui.Common{Key: "steer.head", Role: "codex.queue.heading"},
				Spans: []ui.Span{
					{T: "Steering", S: "accent"},
					{T: " · submitted after next tool call", S: "dim"},
				},
			})
			for i, m := range steering {
				qRows = append(qRows, ui.Text{
					Common: ui.Common{Key: fmt.Sprintf("steer.%d", i), Role: "codex.queue.item"},
					Spans: []ui.Span{
						{T: "  ↳ ", S: "accent"},
						{T: oneLine(m)},
					},
				})
			}
		}
		if len(followUp) > 0 {
			qRows = append(qRows, ui.Text{
				Common: ui.Common{Key: "follow.head", Role: "codex.queue.heading"},
				Spans: []ui.Span{
					{T: "Follow-up", S: "muted"},
					{T: " · queued for next turn", S: "dim"},
				},
			})
			for i, m := range followUp {
				qRows = append(qRows, ui.Text{
					Common: ui.Common{Key: fmt.Sprintf("follow.%d", i), Role: "codex.queue.item"},
					Spans: []ui.Span{
						{T: "  ↳ ", S: "muted"},
						{T: oneLine(m)},
					},
				})
			}
		}
		out = append(out, ui.Col{
			Common:   ui.Common{Key: "queued", Role: "codex.dock.queue"},
			Children: qRows,
		})
	}
	return out
}

func monthlyLimitLabel(limit float64) string {
	if limit <= 0 {
		return "uncapped"
	}
	return fmt.Sprintf("$%.2f", limit)
}

// codexOverlayMapper maps non-View capturing overlays in RegionOverlay to a
// native Tern card with real Confirm (Enter) and Close (Esc) buttons wired to
// OverlayContext.Confirm / OverlayContext.Dismiss (PiG >= 50547432fc).
func codexOverlayMapper(ctx ternfe.OverlayContext) (tern.Element, bool) {
	if ctx.Overlay.NonCapturing {
		return nil, false
	}
	var bodyLines []string
	for _, raw := range ctx.Overlay.Lines {
		bodyLines = append(bodyLines, tui.StripTerminalSequences(raw))
	}
	bodyText := strings.TrimSpace(strings.Join(bodyLines, "\n"))
	var children []tern.Element
	if bodyText != "" {
		children = append(children, ui.Code{
			Common: ui.Common{Key: "body", Role: "codex.overlay.body"},
			Lang:   "text",
			Text:   bodyText,
		})
	}
	var buttons []tern.Element
	if ctx.Confirm != nil {
		confirm := ctx.Confirm
		buttons = append(buttons, ui.Button{
			Common: ui.Common{
				Key:     "confirm",
				Role:    "codex.overlay.confirm",
				Tone:    ui.ToneAccent,
				OnClick: func(*tern.Action) { confirm() },
			},
			Text: "Confirm",
		})
	}
	if ctx.Dismiss != nil {
		dismiss := ctx.Dismiss
		buttons = append(buttons, ui.Button{
			Common: ui.Common{
				Key:     "close",
				Role:    "codex.overlay.close",
				OnClick: func(*tern.Action) { dismiss() },
			},
			Text:    "Close",
			Variant: ui.ButtonQuiet,
		})
	}
	if len(buttons) > 0 {
		children = append(children, ui.Row{
			Common:   ui.Common{Key: "actions", Role: "codex.overlay.actions"},
			Children: buttons,
		})
	}
	return ui.Card{
		Common:   ui.Common{Key: ctx.ID, Role: "codex.overlay"},
		Children: children,
	}, true
}

// codexFooterFilter strips the machine-readable "codex-state:" JSON entry from
// Footer.ExtensionStatuses before pig-tern renders the bottom status strip,
// mirroring codexSession.extractCodexStateLocked in frontend.go:481.
func codexFooterFilter(f fe.Footer) fe.Footer {
	if len(f.ExtensionStatuses) == 0 {
		return f
	}
	cleaned := make([]string, 0, len(f.ExtensionStatuses))
	for _, raw := range f.ExtensionStatuses {
		plain := strings.TrimSpace(tui.StripTerminalSequences(raw))
		if strings.Contains(plain, codexStatePrefix) {
			continue
		}
		if plain != "" {
			cleaned = append(cleaned, raw)
		}
	}
	f.ExtensionStatuses = cleaned
	return f
}

// codexFormCardBuild draws Codex's approval overlay with numbered choices
// (1. Yes, proceed / 2. Allow for session / 3. Deny ...) when the form is an
// approval/permission prompt (single select/radio choice field). Other forms
// fall back to pig-tern's built-in form card.
func codexFormCardBuild(ctx ternfe.FormCardContext) (tern.WireNode, bool) {
	choiceField, desc, ok := findCodexApprovalField(ctx.Card)
	if !ok {
		return tern.WireNode{}, false
	}
	title := strings.TrimSpace(ctx.Card.Title)
	if title == "" {
		title = "Approval required"
	}
	children := make([]tern.WireNode, 0, len(choiceField.Options)+2)
	if desc != "" {
		children = append(children, tern.WireNode{
			ID: ctx.ID + ".desc",
			K:  tern.KindText,
			P:  map[string]any{"spans": []any{map[string]any{"t": desc, "s": "muted"}}},
		})
	}
	for i, opt := range choiceField.Options {
		num := i + 1
		label := fmt.Sprintf("%d. %s", num, opt.Label)
		tone := ""
		lower := strings.ToLower(opt.Label)
		switch {
		case strings.HasPrefix(lower, "no") || strings.Contains(lower, "deny") || strings.Contains(lower, "cancel"):
			tone = string(ui.ToneError)
		case num == 1:
			tone = string(ui.ToneAccent)
		}
		p := map[string]any{
			"role":    "codex.approval.choice",
			"text":    label,
			"actions": map[string]any{"click": fmt.Sprintf("codex.pick.%d", i)},
			"keys":    []any{strconv.Itoa(num)},
		}
		if tone != "" {
			p["tone"] = tone
		}
		if opt.Description != "" {
			p["title"] = opt.Description
		}
		children = append(children, tern.WireNode{
			ID: fmt.Sprintf("%s.choice.%d", ctx.ID, i),
			K:  tern.KindButton,
			P:  p,
		})
	}
	children = append(children, tern.WireNode{
		ID: ctx.ID + ".cancel",
		K:  tern.KindButton,
		P: map[string]any{
			"role":    "codex.approval.cancel",
			"text":    "Esc · Cancel",
			"variant": string(ui.ButtonQuiet),
			"actions": map[string]any{"click": "form.cancel"},
			"keys":    []any{"escape"},
		},
	})
	return tern.WireNode{
		ID: ctx.ID,
		K:  tern.KindCard,
		P: map[string]any{
			"role": "codex.approval",
			"head": title,
			"tone": string(ui.ToneWarning),
		},
		C: children,
	}, true
}

func codexFormCardAction(ctx ternfe.FormCardContext, ev *tern.Action) {
	if ev == nil || !strings.HasPrefix(ev.Act, "codex.pick.") {
		return
	}
	idx, err := strconv.Atoi(strings.TrimPrefix(ev.Act, "codex.pick."))
	if err != nil || idx < 0 {
		return
	}
	choiceField, _, ok := findCodexApprovalField(ctx.Card)
	if !ok || idx >= len(choiceField.Options) {
		return
	}
	values := make(map[string]any, len(ctx.Values)+1)
	for k, v := range ctx.Values {
		values[k] = v
	}
	values[choiceField.ID] = choiceField.Options[idx].Value
	ctx.Submit(true, values, ctx.Notes)
}

func findCodexApprovalField(card fe.FormCard) (fe.FormField, string, bool) {
	var fields []fe.FormField
	var desc string
	for _, sec := range card.Sections {
		if desc == "" && strings.TrimSpace(sec.Description) != "" {
			desc = strings.TrimSpace(sec.Description)
		}
		fields = append(fields, sec.Fields...)
	}
	if len(fields) != 1 {
		return fe.FormField{}, "", false
	}
	f := fields[0]
	if (f.Kind != "select" && f.Kind != "radio") || len(f.Options) == 0 {
		return fe.FormField{}, "", false
	}
	if desc == "" {
		desc = strings.TrimSpace(f.Description)
	}
	return f, desc, true
}

// codexToastMapper renders compaction notices as a native KindRule divider
// matching upstream Codex's "Context compacted" separator, while leaving
// regular info/warning/error toasts to pig-tern's built-in KindToast.
func codexToastMapper(id string, toast fe.Toast) (tern.WireNode, bool) {
	text := strings.TrimSpace(tui.StripTerminalSequences(toast.Text))
	if text == "" && len(toast.Lines) > 0 {
		text = strings.TrimSpace(tui.StripTerminalSequences(strings.Join(toast.Lines, " ")))
	}
	lower := strings.ToLower(text)
	if strings.Contains(lower, "compact") {
		return tern.WireNode{
			ID: id,
			K:  tern.KindRule,
			P: map[string]any{
				"role":  "codex.compaction",
				"label": text,
			},
		}, true
	}
	return tern.WireNode{}, false
}

// codexAssistantTurnFooter appends a subtle Codex turn footer (model · effort ·
// duration) to settled assistant turns in RegionMain.
func codexAssistantTurnFooter(ctx ternfe.AssistantTurnContext) (tern.WireNode, bool) {
	if ctx.Turn.Streaming {
		return tern.WireNode{}, false
	}
	var spans []any
	addSep := func() {
		if len(spans) > 0 {
			spans = append(spans, map[string]any{"t": " · ", "s": "dim"})
		}
	}
	var model, effort string
	if ctx.HasFooter {
		if st, ok := parseCodexStateFromFooter(ctx.Footer); ok {
			model = strings.TrimSpace(st.Model)
			effort = strings.TrimSpace(st.Effort)
		}
		if model == "" {
			model = strings.TrimSpace(ctx.Footer.Model)
		}
		if effort == "" {
			effort = strings.TrimSpace(ctx.Footer.ThinkingLevel)
		}
	}
	if model != "" {
		spans = append(spans, map[string]any{"t": model, "s": "accent"})
	}
	if effort != "" {
		addSep()
		spans = append(spans, map[string]any{"t": effort, "s": "muted"})
	}
	if ctx.Turn.TurnUsage != nil && ctx.Turn.TurnUsage.Duration > 0 {
		addSep()
		spans = append(spans, map[string]any{"t": formatCodexDuration(ctx.Turn.TurnUsage.Duration), "s": "muted"})
	}
	if len(spans) == 0 {
		return tern.WireNode{}, false
	}
	return tern.WireNode{
		ID: ctx.ID + ".footer",
		K:  tern.KindText,
		P: map[string]any{
			"role":  "codex.turn.footer",
			"spans": spans,
		},
	}, true
}

func codexToolStatusBadges(status fe.ToolStatus) []any {
	switch status {
	case fe.ToolDone:
		return []any{map[string]any{"text": "done", "tone": "success"}}
	case fe.ToolError:
		return []any{map[string]any{"text": "error", "tone": "error"}}
	case fe.ToolCancelled:
		return []any{map[string]any{"text": "cancelled", "tone": "warning"}}
	case fe.ToolRunning, fe.ToolPending:
		return []any{map[string]any{"text": "running", "tone": "info"}}
	default:
		return nil
	}
}

func codexArgInt(args map[string]any, key string) (int, bool) {
	if args == nil {
		return 0, false
	}
	switch v := args[key].(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		return int(v), true
	default:
		return 0, false
	}
}

func codexPlural(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func codexLangFromPath(p string) string {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".go":
		return "go"
	case ".rs":
		return "rust"
	case ".ts", ".tsx":
		return "typescript"
	case ".js", ".jsx":
		return "javascript"
	case ".py":
		return "python"
	case ".sh", ".bash", ".zsh":
		return "bash"
	case ".json":
		return "json"
	case ".yaml", ".yml":
		return "yaml"
	case ".toml":
		return "toml"
	case ".md":
		return "markdown"
	default:
		return "text"
	}
}

func formatCodexDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	m := int(d / time.Minute)
	s := int((d % time.Minute) / time.Second)
	return fmt.Sprintf("%dm%02ds", m, s)
}
