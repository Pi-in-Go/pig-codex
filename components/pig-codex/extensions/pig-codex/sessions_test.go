package pigcodex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDiscoverCodexAndPigSessionsAndMergeLinked(t *testing.T) {
	tmp := t.TempDir()
	codexHome := filepath.Join(tmp, "codex")
	agentDir := filepath.Join(tmp, "pig-agent")
	cwd := filepath.Join(tmp, "workspace")

	// 1. Write Codex session_index.jsonl (last-wins for thread_name).
	if err := os.MkdirAll(filepath.Join(codexHome, "sessions", "2026", "12", "04"), 0o755); err != nil {
		t.Fatal(err)
	}
	indexContent := strings.Join([]string{
		`{"id":"codex-unlinked-1","thread_name":"Old Title","updated_at":"2026-12-04T09:00:00Z"}`,
		`{"id":"codex-unlinked-1","thread_name":"Refactor auth middleware","updated_at":"2026-12-04T10:00:00Z"}`,
		`{"id":"codex-linked-2","thread_name":"Fix SQLite locking","updated_at":"2026-12-04T11:00:00Z"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(codexHome, "session_index.jsonl"), []byte(indexContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Write two Codex rollout JSONL files.
	rollout1 := filepath.Join(codexHome, "sessions", "2026", "12", "04", "rollout-2026-12-04T10-00-00-codex-unlinked-1.jsonl")
	rollout1Content := strings.Join([]string{
		`{"timestamp":"2026-12-04T10:00:00.000Z","type":"session_meta","payload":{"id":"codex-unlinked-1","cwd":"` + filepath.ToSlash(cwd) + `","timestamp":"2026-12-04T10:00:00.000Z","git":{"branch":"feat/auth"}}}`,
		`{"timestamp":"2026-12-04T10:00:01.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fallback user prompt"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(rollout1, []byte(rollout1Content), 0o644); err != nil {
		t.Fatal(err)
	}

	rollout2 := filepath.Join(codexHome, "sessions", "2026", "12", "04", "rollout-2026-12-04T11-00-00-codex-linked-2.jsonl")
	rollout2Content := strings.Join([]string{
		`{"timestamp":"2026-12-04T11:00:00.000Z","ordinal":0,"type":"session_meta","payload":{"id":"codex-linked-2","cwd":"` + filepath.ToSlash(cwd) + `","timestamp":"2026-12-04T11:00:00.000Z","history_mode":"paginated","git":{"branch":"fix/sqlite"}}}`,
		`{"timestamp":"2026-12-04T11:00:01.000Z","ordinal":1,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Investigate busy lock"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(rollout2, []byte(rollout2Content), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Write two PiG v3 session JSONL files: one linked to rollout2, one standalone active PiG session.
	pigDir := filepath.Join(agentDir, "sessions", "--tmp-workspace--")
	if err := os.MkdirAll(pigDir, 0o700); err != nil {
		t.Fatal(err)
	}

	linkPayload, _ := json.Marshal(map[string]any{
		"codexPath":   rollout2,
		"codexID":     "codex-linked-2",
		"historyMode": "paginated",
		"lastOrdinal": 1,
	})
	pigLinked := filepath.Join(pigDir, "2026-12-04T11-05-00_pig-linked-1.jsonl")
	pigLinkedContent := strings.Join([]string{
		`{"type":"session","version":3,"id":"pig-linked-1","timestamp":"2026-12-04T11:05:00Z","cwd":"` + filepath.ToSlash(cwd) + `"}`,
		`{"type":"custom","id":"c1","parentId":null,"timestamp":"2026-12-04T11:05:00Z","customType":"codex-session-link","data":` + string(linkPayload) + `}`,
		`{"type":"message","id":"m1","parentId":"c1","timestamp":"2026-12-04T11:05:01Z","message":{"role":"user","content":[{"type":"text","text":"Investigate busy lock"}],"timestamp":1764846301000}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(pigLinked, []byte(pigLinkedContent), 0o644); err != nil {
		t.Fatal(err)
	}

	pigActive := filepath.Join(pigDir, "2026-12-04T12-00-00_pig-active-1.jsonl")
	pigActiveContent := strings.Join([]string{
		`{"type":"session","version":3,"id":"pig-active-1","timestamp":"2026-12-04T12:00:00Z","cwd":"` + filepath.ToSlash(cwd) + `"}`,
		`{"type":"session_info","id":"s1","parentId":null,"timestamp":"2026-12-04T12:00:00Z","name":"Active PiG task"}`,
		`{"type":"message","id":"m2","parentId":"s1","timestamp":"2026-12-04T12:00:01Z","message":{"role":"user","content":[{"type":"text","text":"Hello PiG"}],"timestamp":1764849601000}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(pigActive, []byte(pigActiveContent), 0o644); err != nil {
		t.Fatal(err)
	}

	sessions := discoverSessions(codexHome, agentDir, cwd, pigActive)

	// Expect 3 deduplicated entries: active pig-active-1, merged linked pig-linked-1, unlinked codex-unlinked-1.
	if len(sessions) != 3 {
		t.Fatalf("expected 3 deduplicated sessions, got %d: %+v", len(sessions), sessions)
	}

	// Active session must be first.
	if !sessions[0].Active || sessions[0].ID != "pig-active-1" || sessions[0].Status != "ready" || sessions[0].Title != "Active PiG task" {
		t.Fatalf("unexpected active session at index 0: %+v", sessions[0])
	}

	byID := map[string]SessionSummary{}
	for _, s := range sessions {
		byID[s.ID] = s
	}

	// Unlinked Codex session should have last-wins title from session_index.jsonl & git branch.
	unlinked, ok := byID["codex-unlinked-1"]
	if !ok {
		t.Fatalf("missing codex-unlinked-1 in %+v", sessions)
	}
	if unlinked.Source != "codex" || unlinked.Title != "Refactor auth middleware" || unlinked.GitBranch != "feat/auth" || unlinked.Status != "inactive" {
		t.Fatalf("unexpected unlinked codex session: %+v", unlinked)
	}

	// Linked session should be merged (no duplicate codex-linked-2 entry!).
	if _, dup := byID["codex-linked-2"]; dup {
		t.Fatalf("codex-linked-2 should have been merged into pig-linked-1, not duplicated")
	}
	linked, ok := byID["pig-linked-1"]
	if !ok {
		t.Fatalf("missing merged pig-linked-1 in %+v", sessions)
	}
	if linked.Source != "linked" || linked.CodexPath != filepath.Clean(rollout2) || linked.PigPath != filepath.Clean(pigLinked) || linked.GitBranch != "fix/sqlite" {
		t.Fatalf("unexpected merged linked session: %+v", linked)
	}
}

func TestPaginatedRolloutTranslationAndMonotonicWriteBack(t *testing.T) {
	tmp := t.TempDir()
	rolloutPath := filepath.Join(tmp, "rollout-2026-12-04T10-00-00-thread-abc.jsonl")

	// Write a paginated Codex rollout with ordinals 0, 1, 2 (intentionally no trailing newline
	// to verify appendTurnToCodexRollout inserts one before appending).
	origLines := []string{
		`{"timestamp":"2026-12-04T10:00:00.000Z","ordinal":0,"type":"session_meta","payload":{"id":"thread-abc","cwd":"/repo","timestamp":"2026-12-04T10:00:00.000Z","history_mode":"paginated","git":{"branch":"main"}}}`,
		`{"timestamp":"2026-12-04T10:00:01.000Z","ordinal":1,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Check tests"}]}}`,
		`{"timestamp":"2026-12-04T10:00:02.000Z","ordinal":2,"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"All tests pass."}]}}`,
	}
	if err := os.WriteFile(rolloutPath, []byte(strings.Join(origLines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}

	parsed, err := parseCodexRollout(rolloutPath, nil)
	if err != nil {
		t.Fatalf("parseCodexRollout: %v", err)
	}
	if parsed.ID != "thread-abc" || parsed.HistoryMode != "paginated" || !parsed.HasOrdinal || parsed.MaxOrdinal != 2 {
		t.Fatalf("unexpected parsed metadata: %+v", parsed)
	}
	if len(parsed.Messages) != 2 {
		t.Fatalf("expected 2 translated messages, got %d: %+v", len(parsed.Messages), parsed.Messages)
	}
	if parsed.Messages[0].Role != "user" || parsed.Messages[0].Text != "Check tests" {
		t.Fatalf("unexpected message 0: %+v", parsed.Messages[0])
	}
	if parsed.Messages[1].Role != "assistant" || parsed.Messages[1].Text != "All tests pass." {
		t.Fatalf("unexpected message 1: %+v", parsed.Messages[1])
	}

	// Now append a new user + assistant turn via live write-back.
	link := &linkedCodexSession{
		CodexPath:      rolloutPath,
		CodexID:        parsed.ID,
		HistoryMode:    parsed.HistoryMode,
		UseOrdinal:     parsed.HasOrdinal || parsed.HistoryMode == "paginated",
		NextOrdinal:    parsed.MaxOrdinal + 1,
		SyncedEntryIDs: map[string]bool{},
	}

	t1 := time.Date(2026, 12, 4, 10, 5, 0, 123000000, time.UTC)
	t2 := time.Date(2026, 12, 4, 10, 5, 2, 456000000, time.UTC)
	if err := appendTurnToCodexRollout(link, "user", "Add a benchmark too", t1); err != nil {
		t.Fatalf("append user turn: %v", err)
	}
	if err := appendTurnToCodexRollout(link, "assistant", "Added BenchmarkParse.", t2); err != nil {
		t.Fatalf("append assistant turn: %v", err)
	}
	if link.NextOrdinal != 5 {
		t.Fatalf("expected NextOrdinal=5, got %d", link.NextOrdinal)
	}

	raw, err := os.ReadFile(rolloutPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(raw), "\n") {
		t.Fatalf("rollout file must end with trailing newline")
	}

	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 lines after appending 2 turns, got %d:\n%s", len(lines), string(raw))
	}

	// Verify lines 0..2 are byte-for-byte untouched.
	for i := range 3 {
		if lines[i] != origLines[i] {
			t.Fatalf("line %d was modified!\nwant: %s\ngot:  %s", i, origLines[i], lines[i])
		}
	}

	// Verify lines 3 and 4 have strictly monotonic ordinals 3 and 4 and valid Codex response_item schema.
	type wireRecord struct {
		Timestamp string  `json:"timestamp"`
		Ordinal   *uint64 `json:"ordinal"`
		Type      string  `json:"type"`
		Payload   struct {
			Type    string `json:"type"`
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"payload"`
	}

	var rec3, rec4 wireRecord
	if err := json.Unmarshal([]byte(lines[3]), &rec3); err != nil {
		t.Fatalf("unmarshal line 3: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[4]), &rec4); err != nil {
		t.Fatalf("unmarshal line 4: %v", err)
	}

	if rec3.Ordinal == nil || *rec3.Ordinal != 3 || rec3.Type != "response_item" || rec3.Timestamp != "2026-12-04T10:05:00.123Z" {
		t.Fatalf("unexpected line 3 envelope: %+v", rec3)
	}
	if rec3.Payload.Type != "message" || rec3.Payload.Role != "user" || len(rec3.Payload.Content) != 1 || rec3.Payload.Content[0].Type != "input_text" || rec3.Payload.Content[0].Text != "Add a benchmark too" {
		t.Fatalf("unexpected line 3 payload: %+v", rec3.Payload)
	}

	if rec4.Ordinal == nil || *rec4.Ordinal != 4 || rec4.Type != "response_item" || rec4.Timestamp != "2026-12-04T10:05:02.456Z" {
		t.Fatalf("unexpected line 4 envelope: %+v", rec4)
	}
	if rec4.Payload.Type != "message" || rec4.Payload.Role != "assistant" || len(rec4.Payload.Content) != 1 || rec4.Payload.Content[0].Type != "output_text" || rec4.Payload.Content[0].Text != "Added BenchmarkParse." {
		t.Fatalf("unexpected line 4 payload: %+v", rec4.Payload)
	}

	// Verify handleMessageEndForWriteBack deduplicates repeated events for the same entry.
	rt := newCodexRuntime()
	rt.linkedCodex = link
	dupEvent := map[string]any{
		"messageEntryId": "entry-99",
		"message": map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "text", "text": "Deduped turn"},
			},
		},
	}
	rt.handleMessageEndForWriteBack(dupEvent)
	rt.handleMessageEndForWriteBack(dupEvent)

	rawAfter, err := os.ReadFile(rolloutPath)
	if err != nil {
		t.Fatal(err)
	}
	linesAfter := strings.Split(strings.TrimSuffix(string(rawAfter), "\n"), "\n")
	if len(linesAfter) != 6 {
		t.Fatalf("expected exactly 6 lines after deduplicated write-back, got %d", len(linesAfter))
	}
}

func TestDiscoverCodexPluginsAllFormats(t *testing.T) {
	codexHome := t.TempDir()

	// 1. .codex-plugin/plugin.json in cache/<marketplace>/<plugin>/<version>/
	codexPluginDir := filepath.Join(codexHome, "plugins", "cache", "openai", "deploy-helper", "1.2.0")
	if err := os.MkdirAll(filepath.Join(codexPluginDir, ".codex-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(codexPluginDir, "skills", "k8s-rollout"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(codexPluginDir, "commands"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexPluginDir, ".codex-plugin", "plugin.json"), []byte(`{
		"name": "deploy-helper",
		"version": "1.2.0",
		"description": "Kubernetes rollout assistant"
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexPluginDir, "skills", "k8s-rollout", "SKILL.md"), []byte("---\nname: k8s-rollout\ndescription: Safely roll out k8s deployments\n---\n# Body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexPluginDir, ".mcp.json"), []byte(`{
		"mcpServers": {
			"k8s-mcp": {"command": "npx", "args": ["-y", "k8s-mcp"]}
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexPluginDir, "commands", "rollout.md"), []byte("# Rollout command\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. .claude-plugin/plugin.json directly under plugins/
	claudePluginDir := filepath.Join(codexHome, "plugins", "claude-lint")
	if err := os.MkdirAll(filepath.Join(claudePluginDir, ".claude-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(claudePluginDir, "skills", "lint-fix"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudePluginDir, ".claude-plugin", "plugin.json"), []byte(`{
		"name": "claude-lint",
		"version": "0.4.0",
		"description": "Linter plugin",
		"mcpServers": {
			"lint-srv": {"url": "http://localhost:9000/mcp"}
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudePluginDir, "skills", "lint-fix", "SKILL.md"), []byte("# Lint Fix\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Agent Plugins v1 plugin.json in cache/
	agentPluginDir := filepath.Join(codexHome, "plugins", "cache", "community", "agent-sql", "2.0.0")
	if err := os.MkdirAll(filepath.Join(agentPluginDir, "skills", "sql-explain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentPluginDir, "plugin.json"), []byte(`{
		"$schema": "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
		"name": "agent-sql",
		"version": "2.0.0",
		"description": "SQL query optimizer"
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentPluginDir, "skills", "sql-explain", "SKILL.md"), []byte("---\ndescription: Analyze SQL EXPLAIN plans\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	plugins := DiscoverCodexPlugins(codexHome)
	if len(plugins) != 3 {
		t.Fatalf("expected 3 plugins, got %d: %+v", len(plugins), plugins)
	}

	byName := map[string]CodexPlugin{}
	for _, p := range plugins {
		byName[p.Name] = p
	}

	dp, ok := byName["deploy-helper"]
	if !ok {
		t.Fatalf("missing deploy-helper plugin")
	}
	if dp.Format != "codex" || dp.Marketplace != "openai" || dp.Version != "1.2.0" {
		t.Fatalf("unexpected deploy-helper metadata: %+v", dp)
	}
	if len(dp.Skills) != 1 || dp.Skills[0].Name != "k8s-rollout" || dp.Skills[0].Description != "Safely roll out k8s deployments" {
		t.Fatalf("unexpected deploy-helper skills: %+v", dp.Skills)
	}
	if srv, ok := dp.MCPServers["k8s-mcp"]; !ok || srv.Command != "npx" {
		t.Fatalf("unexpected deploy-helper MCPServers: %+v", dp.MCPServers)
	}
	if len(dp.Commands) != 1 || dp.Commands[0] != "rollout" {
		t.Fatalf("unexpected deploy-helper commands: %+v", dp.Commands)
	}

	cp, ok := byName["claude-lint"]
	if !ok || cp.Format != "claude" || len(cp.Skills) != 1 || cp.MCPServers["lint-srv"].URL != "http://localhost:9000/mcp" {
		t.Fatalf("unexpected claude-lint plugin: %+v", cp)
	}

	ap, ok := byName["agent-sql"]
	if !ok || ap.Format != "agent-v1" || ap.Marketplace != "community" || len(ap.Skills) != 1 || ap.Skills[0].Name != "sql-explain" {
		t.Fatalf("unexpected agent-sql plugin: %+v", ap)
	}
}
