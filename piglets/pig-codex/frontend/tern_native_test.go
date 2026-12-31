package frontend

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	ternfe "github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend"
	"github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend/terntest"
	fe "github.com/Pi-in-Go/PiG/extensions/sdk/frontend"
	"github.com/Pi-in-Go/PiG/extensions/sdk/tui"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

func TestTernNativeBrandWelcomeAndStructuredTranscript(t *testing.T) {
	host := terntest.NewHost(t)
	host.OpenReady(Frontend(), nil)

	// Startup header becomes pig-codex's branded welcome card (never upstream product name).
	ops := host.ApplyOps(fe.Op{
		Kind:   fe.Insert,
		Region: fe.RegionMain,
		ID:     "header",
		Index:  0,
		Node: fe.Lines{
			Lines: []string{"  pig v0.9.0", "  ctrl+o expand · esc interrupt"},
			Click: &fe.Area{Row: 0, Column: 0, Rows: 2, Columns: 6},
		},
	})
	welcomes := terntest.NodesByRole(ops, "codex.welcome")
	if len(welcomes) != 1 {
		t.Fatalf("expected 1 codex.welcome node, got %d in %#v", len(welcomes), ops)
	}
	if welcomes[0]["k"] != tern.KindCard {
		t.Fatalf("welcome kind = %v, want %q", welcomes[0]["k"], tern.KindCard)
	}
	head := terntest.StringProp(welcomes[0], "head")
	if !strings.Contains(head, ">_ pig-codex") {
		t.Fatalf("welcome head = %q, want pig-codex brand with >_ mark", head)
	}
	if strings.Contains(strings.ToLower(head), "openai") {
		t.Fatalf("welcome head %q must not contain upstream vendor name", head)
	}

	// Structured transcript options are advertised through Or().
	st, ok := host.Session().(fe.StructuredTranscriptSession)
	if !ok {
		t.Fatalf("session %T does not implement StructuredTranscriptSession", host.Session())
	}
	opts := st.StructuredTranscript()
	if !opts.Toasts || !opts.AssistantTurns || !opts.FormCards {
		t.Fatalf("StructuredTranscript = %+v, want all true", opts)
	}

	// Seed footer first so AssistantTurnFooter has model/effort context.
	_ = host.ApplyOps(fe.Op{
		Kind:   fe.Insert,
		Region: fe.RegionDock,
		ID:     "footer",
		Index:  0,
		Node: fe.Footer{
			Model:         "gpt-5.3-codex",
			ThinkingLevel: "high",
		},
	})

	// Toast, compaction divider (ToastMapper), AssistantTurn (+ AssistantTurnFooter),
	// and numbered approval FormCard (FormCardRenderer) render natively.
	ops = host.ApplyOps(
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "toast1",
			Index:  1,
			Node:   fe.Toast{Level: fe.ToastWarning, Text: "sandbox read-only", Source: "policy"},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "toast2",
			Index:  2,
			Node:   fe.Toast{Level: fe.ToastInfo, Text: "Context compacted"},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "turn1",
			Index:  3,
			Node: fe.AssistantTurn{
				Parts: []fe.AssistantPart{
					{ID: "m0", Markdown: &fe.MarkdownText{Role: fe.RoleAssistant, Text: "Patched `main.go`."}},
				},
				TurnUsage: &fe.TurnUsage{Duration: 1500 * time.Millisecond},
			},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "form1",
			Index:  4,
			Node: fe.FormCard{
				FormID: "approve-1",
				Title:  "Approve escalated command?",
				Sections: []fe.FormSection{{
					ID:          "s1",
					Description: "Command: rm -rf build/",
					Fields: []fe.FormField{{
						ID:       "decision",
						Kind:     "select",
						Label:    "Action",
						Required: true,
						Options: []fe.FormOption{
							{Value: "allow", Label: "Yes, proceed"},
							{Value: "cancel", Label: "No, and tell Codex what to do differently"},
						},
					}},
				}},
			},
		},
	)
	// In SDK v0.9.6 / pig-tern v1.0.1, fe.Toast renders as an ANSI notice
	// (chatPart "notice"), not a Tern toast kind.
	foundNotice := false
	for _, n := range terntest.NodesByKind(ops, tern.KindAnsi) {
		if terntest.StringProp(n, "chatPart") == "notice" &&
			strings.Contains(terntest.StringProp(n, "text"), "sandbox read-only") {
			foundNotice = true
		}
	}
	if !foundNotice {
		t.Fatalf("expected native notice node in %#v", ops)
	}
	if rules := terntest.NodesByRole(ops, "codex.compaction"); len(rules) != 1 || rules[0]["k"] != tern.KindRule {
		t.Fatalf("expected compaction rule via ToastMapper, got %#v", rules)
	}
	if turns := terntest.NodesByRole(ops, "pig.assistant"); len(turns) != 1 {
		t.Fatalf("expected native pig.assistant turn, got %d", len(turns))
	}
	if tf := terntest.NodesByRole(ops, "codex.turn.footer"); len(tf) != 1 || tf[0]["k"] != tern.KindText {
		t.Fatalf("expected codex.turn.footer via AssistantTurnFooter, got %#v", tf)
	}
	if forms := terntest.NodesByRole(ops, "codex.approval"); len(forms) != 1 || forms[0]["k"] != tern.KindCard {
		t.Fatalf("expected numbered codex.approval card via FormCardRenderer, got %#v", forms)
	}
	choice0 := terntest.NodeByID(ops, "n.form1.choice.0")
	if choice0 == nil || choice0["k"] != tern.KindButton || terntest.StringProp(choice0, "text") != "1. Yes, proceed" {
		t.Fatalf("approval choice 0 = %#v", choice0)
	}
	// Clicking numbered choice 1 submits the approval via Env.SubmitForm.
	host.Event(`{"ev":"action","sf":"pig","id":"n.form1.choice.0","act":"codex.pick.0"}`)
	host.Eventually("approval FormCardRenderer submit", func() bool {
		subs := host.FormSubmits()
		return len(subs) == 1 && subs[0].Submitted && subs[0].Values["decision"] == "allow"
	})
}

func TestTernNativeToolCardsAndExploredGrouping(t *testing.T) {
	host := terntest.NewHost(t)
	host.OpenReady(Frontend(), nil)

	v4aSingle := strings.Join([]string{
		"*** Begin Patch",
		"*** Update File: main.go",
		"@@ func main()",
		"-fmt.Println(\"old\")",
		"+fmt.Println(\"new\")",
		"+fmt.Println(\"more\")",
		"*** End Patch",
	}, "\n")

	v4aMulti := strings.Join([]string{
		"*** Begin Patch",
		"*** Update File: a.go",
		"@@",
		"-a",
		"+a2",
		"*** Add File: b.go",
		"+package b",
		"*** End Patch",
	}, "\n")

	ops := host.ApplyOps(
		// 1. Non-exploration exec_command -> KindShell with Ran title and command target.
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "exec1",
			Index:  0,
			Node: fe.ToolCard{
				Name:      "exec_command",
				Arguments: map[string]any{"cmd": "go test ./...", "workdir": "/repo"},
				Status:    fe.ToolDone,
				Output:    "ok  example.com/pkg 0.1s",
				Elapsed:   120 * time.Millisecond,
			},
		},
		// 2. Single-file apply_patch -> KindDiff with Edited title and +2 -1 meta.
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "patch1",
			Index:  1,
			Node: fe.ToolCard{
				Name:      "apply_patch",
				Arguments: map[string]any{"input": v4aSingle},
				Status:    fe.ToolDone,
			},
		},
		// 3. Multi-file apply_patch -> KindTool with per-file KindDiff children and +2 -1 stats.
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "patch2",
			Index:  2,
			Node: fe.ToolCard{
				Name:      "apply_patch",
				Arguments: map[string]any{"input": v4aMulti},
				Status:    fe.ToolDone,
			},
		},
		// 4. update_plan -> KindChecklist with phases/items.
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "plan1",
			Index:  3,
			Node: fe.ToolCard{
				Name: "update_plan",
				Arguments: map[string]any{
					"explanation": "Track work",
					"plan": []any{
						map[string]any{"step": "Audit frontend", "status": "completed"},
						map[string]any{"step": "Wire Tern", "status": "in_progress"},
						map[string]any{"step": "Run tests", "status": "pending"},
					},
				},
				Status: fe.ToolDone,
			},
		},
		// 5. Subagent -> KindAgent.
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "agent1",
			Index:  4,
			Node: fe.ToolCard{
				Name:      "spawn_agent",
				Arguments: map[string]any{"agent": "explorer", "task": "Inspect tests", "model": "gpt-5.3-codex"},
				Status:    fe.ToolDone,
				Output:    "Found 3 test files",
			},
		},
		// 6-8. Consecutive read/search/list exec_command calls -> folded into Explored cell.
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "exp1",
			Index:  5,
			Node: fe.ToolCard{
				Name:      "exec_command",
				Arguments: map[string]any{"cmd": "cat main.go"},
				Status:    fe.ToolDone,
				Output:    "package main",
			},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "exp2",
			Index:  6,
			Node: fe.ToolCard{
				Name:      "exec_command",
				Arguments: map[string]any{"cmd": "rg Frontend piglets/"},
				Status:    fe.ToolDone,
				Output:    "frontend.go:75",
			},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "exp3",
			Index:  7,
			Node: fe.ToolCard{
				Name:      "exec_command",
				Arguments: map[string]any{"cmd": "ls piglets/"},
				Status:    fe.ToolDone,
				Output:    "pig-codex",
			},
		},
	)

	// 1. exec_command -> KindShell
	execNode := terntest.NodeByID(ops, "n.exec1")
	if execNode == nil || execNode["k"] != tern.KindShell ||
		terntest.StringProp(execNode, "role") != "codex.tool.exec" ||
		terntest.StringProp(execNode, "title") != "Ran" ||
		terntest.StringProp(execNode, "target") != "go test ./..." ||
		terntest.StringProp(execNode, "targetKind") != "command" {
		t.Fatalf("exec_command node = %#v", execNode)
	}

	// 2. Single-file apply_patch -> KindDiff
	patch1 := terntest.NodeByID(ops, "n.patch1")
	if patch1 == nil || patch1["k"] != tern.KindDiff ||
		terntest.StringProp(patch1, "role") != "codex.tool.patch" ||
		terntest.StringProp(patch1, "title") != "Edited" ||
		terntest.StringProp(patch1, "path") != "main.go" {
		t.Fatalf("single-file patch node = %#v", patch1)
	}
	if meta, ok := terntest.Props(patch1)["meta"].([]any); !ok || len(meta) == 0 || meta[0] != "+2 -1" {
		t.Fatalf("single-file patch meta = %#v, want [+2 -1]", terntest.Props(patch1)["meta"])
	}

	// 3. Multi-file apply_patch -> KindTool with 2 KindDiff children
	patch2 := terntest.NodeByID(ops, "n.patch2")
	if patch2 == nil || patch2["k"] != tern.KindTool ||
		terntest.StringProp(patch2, "target") != "2 files" {
		t.Fatalf("multi-file patch node = %#v", patch2)
	}
	if d0 := terntest.NodeByID(ops, "n.patch2.diff.0"); d0 == nil || d0["k"] != tern.KindDiff || terntest.StringProp(d0, "path") != "a.go" {
		t.Fatalf("multi-file diff 0 = %#v", d0)
	}
	if d1 := terntest.NodeByID(ops, "n.patch2.diff.1"); d1 == nil || d1["k"] != tern.KindDiff || terntest.StringProp(d1, "path") != "b.go" {
		t.Fatalf("multi-file diff 1 = %#v", d1)
	}

	// 4. update_plan -> KindChecklist
	planNode := terntest.NodeByID(ops, "n.plan1")
	if planNode == nil || planNode["k"] != tern.KindChecklist ||
		terntest.StringProp(planNode, "role") != "codex.tool.plan" ||
		terntest.StringProp(planNode, "mode") != "full" {
		t.Fatalf("update_plan node = %#v", planNode)
	}

	// 5. spawn_agent -> KindAgent
	agentNode := terntest.NodeByID(ops, "n.agent1")
	if agentNode == nil || agentNode["k"] != tern.KindAgent ||
		terntest.StringProp(agentNode, "role") != "codex.tool.agent" ||
		terntest.StringProp(agentNode, "task") != "Inspect tests" {
		t.Fatalf("agent node = %#v", agentNode)
	}

	// 6-8. Exploration group folded under leader n.exp1 with Explored heading
	grouped := terntest.NodesByRole(ops, "codex.group.explored")
	if len(grouped) == 0 {
		t.Fatalf("expected codex.group.explored node in %#v", ops)
	}
	latestGroup := grouped[len(grouped)-1]
	if latestGroup["id"] != "n.exp1" ||
		terntest.StringProp(latestGroup, "title") != "Explored" ||
		!strings.Contains(terntest.StringProp(latestGroup, "target"), "1 file read") ||
		!strings.Contains(terntest.StringProp(latestGroup, "target"), "1 search") ||
		!strings.Contains(terntest.StringProp(latestGroup, "target"), "1 listing") {
		t.Fatalf("explored group node = %#v", latestGroup)
	}
}

func TestTernNativeSidebarWorkingStopPickersAndReceipt(t *testing.T) {
	host := terntest.NewHost(t)
	host.OpenReady(Frontend(), nil)

	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	stateJSON, err := json.Marshal(CodexState{
		Model:          "gpt-5.3-codex",
		Effort:         "high",
		ApprovalPolicy: "on-request",
		SandboxMode:    "workspace-write",
		PlanMode:       true,
		Cwd:            "~/work/repo",
		GitBranch:      "main",
		GitDirty:       true,
		Plan: []PlanStep{
			{Step: "Audit", Status: "completed"},
			{Step: "Build", Status: "in_progress"},
		},
		ActiveProcs: []ProcSummary{
			{ID: 7, Command: "go test -v ./...", Running: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ops := host.ApplyOps(
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionDock,
			ID:     "working",
			Index:  0,
			Node:   fe.Working{Message: "Working", StartedAt: start, Interruptible: true},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionDock,
			ID:     "editor",
			Index:  1,
			Node:   fe.Editor{Text: "/ap", Cursor: 3, Sendable: true},
		},
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionDock,
			ID:     "footer",
			Index:  2,
			Node: fe.Footer{
				Cwd:               "~/work/repo",
				GitBranch:         "main",
				Model:             "gpt-5.3-codex",
				ThinkingLevel:     "high",
				ContextUsage:      fe.ContextUsage{Percent: 25, Tokens: 50000, ContextWindow: 200000},
				ExtensionStatuses: []string{codexStatePrefix + string(stateJSON)},
			},
		},
		// Selector overlay -> native picker.
		fe.Op{
			Kind:   fe.Insert,
			Region: fe.RegionOverlay,
			ID:     "sel1",
			Index:  0,
			Node: fe.Selector{
				Title:    "Select model",
				Selected: "gpt-5.3-codex",
				Items: []fe.SelectorItem{
					{ID: "gpt-5.3-codex", Label: "gpt-5.3-codex", Detail: "Default Codex model"},
				},
			},
		},
	)

	// Right-docked status sidebar (width 137 >= 100).
	side := terntest.NodeByID(ops, "layer.side")
	if side == nil || side["k"] != tern.KindOverlay ||
		terntest.StringProp(side, "side") != "right" ||
		terntest.StringProp(side, "role") != "codex.sidebar" {
		t.Fatalf("side region overlay = %#v", side)
	}
	if kv := terntest.NodeByID(ops, "layer.side.status"); kv == nil || kv["k"] != tern.KindKV {
		t.Fatalf("sidebar status kv = %#v", kv)
	}
	if meter := terntest.NodeByID(ops, "layer.side.context"); meter == nil || meter["k"] != tern.KindMeter ||
		!strings.Contains(terntest.StringProp(meter, "label"), "75% context left") {
		t.Fatalf("sidebar context meter = %#v", meter)
	}
	if plan := terntest.NodeByID(ops, "layer.side.plan"); plan == nil || plan["k"] != tern.KindChecklist {
		t.Fatalf("sidebar plan checklist = %#v", plan)
	}
	if procs := terntest.NodeByID(ops, "layer.side.procs"); procs == nil || procs["k"] != tern.KindTable {
		t.Fatalf("sidebar procs table = %#v", procs)
	}
	// DockHeader above the editor shows active Plan mode from CodexState.PlanMode.
	dockHdr := terntest.NodeByID(ops, "dock.header")
	if dockHdr == nil || terntest.StringProp(dockHdr, "role") != "codex.dock.header" {
		t.Fatalf("dock header = %#v", dockHdr)
	}
	if pm := terntest.NodesByRole(ops, "codex.dock.planmode"); len(pm) != 1 {
		t.Fatalf("expected 1 codex.dock.planmode row in dock header, got %#v", pm)
	}

	// Native picker.
	if pickers := terntest.NodesByKind(ops, tern.KindPicker); len(pickers) != 1 {
		t.Fatalf("expected 1 native picker node, got %d", len(pickers))
	}

	// Working row with Stop button wired to Env.Interrupt.
	workRow := terntest.NodeByID(ops, "dock.working")
	if workRow == nil || workRow["k"] != tern.KindRow || terntest.StringProp(workRow, "role") != "codex.working" {
		t.Fatalf("working row = %#v", workRow)
	}
	stopBtn := terntest.NodeByID(ops, "dock.working.stop")
	if stopBtn == nil || stopBtn["k"] != tern.KindButton || terntest.StringProp(stopBtn, "role") != "codex.working.stop" {
		t.Fatalf("working stop button = %#v", stopBtn)
	}
	host.Event(`{"ev":"action","sf":"pig","id":"dock.working.stop","act":"click"}`)
	host.Eventually("working Stop button to invoke Env.Interrupt", func() bool {
		return host.Interrupts() == 1
	})

	// Removing working renders the turn receipt.
	ops = host.ApplyOps(
		fe.Op{
			Kind:   fe.Update,
			Region: fe.RegionDock,
			ID:     "footer",
			Index:  2,
			Node: fe.Footer{
				Model:             "gpt-5.3-codex",
				ThinkingLevel:     "high",
				ContextUsage:      fe.ContextUsage{Percent: 25, Tokens: 50000, ContextWindow: 200000},
				ExtensionStatuses: []string{codexStatePrefix + string(stateJSON)},
			},
		},
		fe.Op{
			Kind:   fe.Remove,
			Region: fe.RegionDock,
			ID:     "working",
			Index:  0,
		},
	)
	rcpt := terntest.NodeByID(ops, "dock.receipt")
	if rcpt == nil || rcpt["k"] != tern.KindText || terntest.StringProp(rcpt, "role") != "codex.receipt" {
		t.Fatalf("turn receipt = %#v", rcpt)
	}
}

func TestTernNonTernAndOptOuts(t *testing.T) {
	front := Frontend()
	tmpAgent := t.TempDir()

	// Outside Tern, Frontend opens pig-codex's ANSI session directly.
	var buf bytes.Buffer
	nonTernHost := terntest.NewHost(t)
	env := nonTernHost.NonTernEnv(map[string]string{"PIG_CODING_AGENT_DIR": tmpAgent})
	env.Out = &buf
	env.Columns = 100
	sess, err := front.Open(env)
	if err != nil || sess == nil {
		t.Fatalf("expected ANSI session outside Tern, got (%v, %v)", sess, err)
	}
	if _, ok := sess.(*codexSession); !ok {
		t.Fatalf("outside Tern expected *codexSession (ANSI), got %T", sess)
	}
	_ = sess.Close()

	// Inside Tern with PIG_TUI_NATIVE=0, native declines and ANSI opens.
	buf.Reset()
	optOutHost := terntest.NewHost(t)
	optOutEnv := optOutHost.Env(map[string]string{
		"PIG_TUI_NATIVE":       "0",
		"PIG_CODING_AGENT_DIR": tmpAgent,
	})
	optOutEnv.Out = &buf
	optOutEnv.Columns = 100
	sess, err = front.Open(optOutEnv)
	if err != nil || sess == nil {
		t.Fatalf("expected ANSI session under PIG_TUI_NATIVE=0, got (%v, %v)", sess, err)
	}
	if _, ok := sess.(*codexSession); !ok {
		t.Fatalf("under PIG_TUI_NATIVE=0 expected *codexSession (ANSI), got %T", sess)
	}
	_ = sess.Close()

	// Inside Tern with PIG_CODEX_STOCK_TUI=1, both native and ANSI decline (stock PiG TUI).
	stockHost := terntest.NewHost(t)
	sess, err = front.Open(stockHost.Env(map[string]string{"PIG_CODEX_STOCK_TUI": "1"}))
	if err != nil || sess != nil {
		t.Fatalf("under PIG_CODEX_STOCK_TUI=1 in Tern expected (nil, nil), got (%v, %v)", sess, err)
	}
}

func TestTernMidRunFallbackHandsOverToANSI(t *testing.T) {
	host := terntest.NewHost(t)
	tmpAgent := t.TempDir()
	host.OpenReady(Frontend(), map[string]string{"PIG_CODING_AGENT_DIR": tmpAgent})

	// Apply a frame natively while Tern is connected.
	_ = host.ApplyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "u1", Index: 0, Node: fe.MarkdownText{Role: fe.RoleUser, Text: "hello codex fallback"}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "draft", Sendable: true}},
	)
	host.Out().Take()

	// Simulate Tern closing the surface mid-run ("gone" on surface "pig").
	host.Event(`{"ev":"gone","ids":["pig"]}`)

	// Wait until the next owner-loop Apply switches to pig-codex's ANSI session and paints the replayed frame.
	host.Eventually("mid-run ANSI fallback output", func() bool {
		_ = host.Session().Apply(fe.Frame{
			Ops: []fe.Op{{
				Kind:   fe.Update,
				Region: fe.RegionDock,
				ID:     "editor",
				Node:   fe.Editor{Text: "draft after fallback", Sendable: true},
			}},
		})
		plain := tui.StripTerminalSequences(host.Out().Peek())
		return strings.Contains(plain, "hello codex fallback") && strings.Contains(plain, "draft after fallback")
	})

	// Original Env.Fallback must not have fired because pig-codex's ANSI fallback took over cleanly.
	if fbs := host.Fallbacks(); len(fbs) != 0 {
		t.Fatalf("unexpected outer Env.Fallback calls: %v", fbs)
	}
}

func TestTernFooterFilterStripsCodexStateJSON(t *testing.T) {
	host := terntest.NewHost(t)
	host.OpenReady(Frontend(), nil)

	stateJSON, err := json.Marshal(CodexState{
		Model:       "gpt-5.3-codex",
		Effort:      "high",
		SandboxMode: "workspace-write",
		Cwd:         "~/work/repo",
		GitBranch:   "main",
	})
	if err != nil {
		t.Fatal(err)
	}

	ops := host.ApplyOps(fe.Op{
		Kind:   fe.Insert,
		Region: fe.RegionDock,
		ID:     "footer",
		Index:  0,
		Node: fe.Footer{
			Cwd:               "~/work/repo",
			GitBranch:         "main",
			Model:             "gpt-5.3-codex",
			ExtensionStatuses: []string{codexStatePrefix + string(stateJSON), "custom-badge"},
		},
	})

	// Sidebar still receives the raw codex-state JSON.
	if kv := terntest.NodeByID(ops, "layer.side.status"); kv == nil || kv["k"] != tern.KindKV {
		t.Fatalf("sidebar status kv = %#v", kv)
	}

	// Bottom status strip must not contain any node with "codex-state", while preserving other statuses.
	rawOps, err := json.Marshal(ops)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawOps), codexStatePrefix) {
		t.Fatalf("wire ops leaked %q into status strip: %s", codexStatePrefix, string(rawOps))
	}
	if st0 := terntest.NodeByID(ops, "dock.footer.status.0"); st0 == nil || terntest.StringProp(st0, "text") != "custom-badge" {
		t.Fatalf("expected non-state status preserved at dock.footer.status.0, got %#v", st0)
	}
}

func TestTernOnKeyShiftTabCtrlPAndF2(t *testing.T) {
	host := terntest.NewHost(t)
	host.OpenReady(Frontend(), nil)

	// Before any plan or warnings exist, Ctrl+P and F2 are left unconsumed.
	if host.Session().HandleInput("\x10") {
		t.Fatalf("Ctrl+P should not be consumed when no plan exists")
	}
	if host.Session().HandleInput("\x1bOQ") {
		t.Fatalf("F2 should not be consumed when no warnings exist")
	}

	// Shift+Tab sends "/plan toggle" via Env.Send.
	if !host.Session().HandleInput("\x1b[Z") {
		t.Fatalf("Shift+Tab should be consumed")
	}
	host.Eventually("Shift+Tab to send /plan toggle", func() bool {
		sends := host.Sends()
		return len(sends) == 1 && sends[0] == "/plan toggle"
	})

	// Publish CodexState with a plan and a warning.
	stateJSON, err := json.Marshal(CodexState{
		Model:    "gpt-5.3-codex",
		Plan:     []PlanStep{{Step: "Step 1", Status: "in_progress"}},
		Warnings: []string{"config deprecated key"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ops := host.ApplyOps(fe.Op{
		Kind:   fe.Insert,
		Region: fe.RegionDock,
		ID:     "footer",
		Index:  0,
		Node: fe.Footer{
			Model:             "gpt-5.3-codex",
			ExtensionStatuses: []string{codexStatePrefix + string(stateJSON)},
		},
	})
	if hint := terntest.NodeByID(ops, "layer.side.warnings"); hint == nil || terntest.StringProp(hint, "role") != "codex.sidebar.warnings.hint" {
		t.Fatalf("expected collapsed warning hint before F2, got %#v", hint)
	}

	// Ctrl+P collapses the sidebar plan checklist phase and flushes a render.
	host.Out().Take()
	if !host.Session().HandleInput("\x10") {
		t.Fatalf("Ctrl+P should be consumed when plan exists")
	}
	var planOps []any
	host.Eventually("Ctrl+P to collapse sidebar plan phase", func() bool {
		for _, f := range host.Frames() {
			if o, ok := f.Body["ops"].([]any); ok {
				planOps = append(planOps, o...)
			}
		}
		raw, _ := json.Marshal(planOps)
		return strings.Contains(string(raw), `"collapsed":true`)
	})

	// F2 expands the sidebar warnings KV list and flushes a render.
	host.Out().Take()
	if !host.Session().HandleInput("\x1bOQ") {
		t.Fatalf("F2 should be consumed when warnings exist")
	}
	var warnOps []any
	host.Eventually("F2 to show sidebar warnings KV", func() bool {
		for _, f := range host.Frames() {
			if o, ok := f.Body["ops"].([]any); ok {
				warnOps = append(warnOps, o...)
			}
		}
		n := terntest.NodeByID(warnOps, "layer.side.warnings")
		return n != nil && n["k"] == tern.KindKV && terntest.StringProp(n, "role") == "codex.sidebar.warnings"
	})
}

func TestTernCtrlXOToHidesSidebar(t *testing.T) {
	uiState := &codexNativeUIState{}
	if !uiState.handleKey(ternfe.KeyEvent{Key: tern.Key{Name: "x", Ctrl: true}}) {
		t.Fatalf("expected Ctrl+X leader to be consumed")
	}
	if !uiState.handleKey(ternfe.KeyEvent{Key: tern.Key{Name: "o"}}) {
		t.Fatalf("expected Ctrl+X o chord to be consumed")
	}
	if !uiState.sidebarsAreHidden() {
		t.Fatalf("expected sidebars hidden after Ctrl+X o")
	}
	stateJSON, err := json.Marshal(CodexState{Model: "gpt-5.3-codex", Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := ternfe.SideRegionContext{
		Cols:      120,
		HasFooter: true,
		Footer:    fe.Footer{Model: "gpt-5.3-codex", ExtensionStatuses: []string{codexStatePrefix + string(stateJSON)}},
	}
	if nodes := codexSideRegionNodes(ctx, uiState); len(nodes) != 0 {
		t.Fatalf("expected side region hidden, got %d nodes", len(nodes))
	}
	if !uiState.handleKey(ternfe.KeyEvent{Key: tern.Key{Name: "x", Ctrl: true}}) ||
		!uiState.handleKey(ternfe.KeyEvent{Key: tern.Key{Name: "o"}}) {
		t.Fatalf("expected second Ctrl+X o chord to be consumed")
	}
	if uiState.sidebarsAreHidden() {
		t.Fatalf("expected sidebars restored after second Ctrl+X o")
	}
	if nodes := codexSideRegionNodes(ctx, uiState); len(nodes) == 0 {
		t.Fatalf("expected side region visible after restoring")
	}
}

// TestTernQueuedMessagesAndOverlayButtons verifies CodexState queued-message
// rendering in codexDockHeaderNodes (the ternfe.DockHeaderContext queue fallback)
// and real Confirm/Close buttons in codexOverlayMapper wired to
// OverlayContext.Confirm / OverlayContext.Dismiss.
func TestTernQueuedMessagesAndOverlayButtons(t *testing.T) {
	host := terntest.NewHost(t)
	host.OpenReady(newCodexNativeFrontend(), nil)

	// 1. CodexState queued messages render steering + follow-up items in dock header.
	queueState, err := json.Marshal(CodexState{
		Model:            "gpt-5.3-codex",
		Effort:           "high",
		Goal:             "ship it",
		Persistent:       true,
		SteeringMessages: []string{"focus on tests"},
		FollowUpMessages: []string{"summarize diff"},
	})
	if err != nil {
		t.Fatalf("marshal CodexState: %v", err)
	}
	if err := host.Session().Apply(fe.Frame{
		Ops: []fe.Op{
			{
				Kind:   fe.Insert,
				Region: fe.RegionDock,
				ID:     "editor",
				Index:  0,
				Node:   fe.Editor{Sendable: true},
			},
			{
				Kind:   fe.Insert,
				Region: fe.RegionDock,
				ID:     "footer",
				Index:  1,
				Node:   fe.Footer{ExtensionStatuses: []string{codexStatePrefix + string(queueState)}},
			},
		},
	}); err != nil {
		t.Fatalf("Apply queued CodexState: %v", err)
	}
	var queueOps []any
	host.Eventually("CodexState queued messages rendered in dock header", func() bool {
		for _, f := range host.Frames() {
			if o, ok := f.Body["ops"].([]any); ok {
				queueOps = append(queueOps, o...)
			}
		}
		raw, _ := json.Marshal(queueOps)
		s := string(raw)
		return strings.Contains(s, "focus on tests") && strings.Contains(s, "summarize diff") &&
			strings.Contains(s, "ship it") && strings.Contains(s, "Persistent")
	})

	// 2. Non-View capturing overlay gets real Confirm and Close buttons wired to Env.Act.
	var confirmed, dismissed bool
	el, ok := codexOverlayMapper(ternfe.OverlayContext{
		ID:      "overlay.1",
		Overlay: fe.Overlay{Lines: []string{"Review changes?"}},
		Confirm: func() { confirmed = true },
		Dismiss: func() { dismissed = true },
	})
	if !ok {
		t.Fatalf("expected codexOverlayMapper to handle capturing overlay")
	}
	card, ok := el.(ui.Card)
	if !ok || card.Role != "codex.overlay" {
		t.Fatalf("expected ui.Card with role codex.overlay, got %#v", el)
	}
	var foundConfirm, foundClose bool
	for _, ch := range card.Children {
		row, ok := ch.(ui.Row)
		if !ok || row.Role != "codex.overlay.actions" {
			continue
		}
		for _, btnEl := range row.Children {
			btn, ok := btnEl.(ui.Button)
			if !ok {
				continue
			}
			switch btn.Role {
			case "codex.overlay.confirm":
				foundConfirm = true
				btn.OnClick(&tern.Action{})
			case "codex.overlay.close":
				foundClose = true
				btn.OnClick(&tern.Action{})
			}
		}
	}
	if !foundConfirm || !confirmed || !foundClose || !dismissed {
		t.Fatalf("expected Confirm and Close buttons to invoke callbacks: confirm=(%v,%v) close=(%v,%v)",
			foundConfirm, confirmed, foundClose, dismissed)
	}
}
