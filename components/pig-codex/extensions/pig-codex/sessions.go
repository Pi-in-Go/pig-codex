package pigcodex

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Pi-in-Go/PiG/extensions/sdk"
)

const (
	codexLinkCustomType      = "codex-session-link"
	maxScanFilesPerSource    = 60
	maxPublishedSessions     = 40
	maxRolloutScannerBytes   = 8 * 1024 * 1024 // 8 MiB per JSONL line
	maxSessionTitleRunes     = 80
	defaultUntitledTaskTitle = "Untitled task"
	codexTimestampLayout     = "2006-01-02T15:04:05.000Z"
)

// SessionSummary describes a Codex, PiG, or linked bidirectional session
// published in CodexState.Sessions for the Command Center sidebar.
type SessionSummary struct {
	ID        string `json:"id"`
	Source    string `json:"source"`              // "codex" | "pig" | "linked"
	Title     string `json:"title"`               // session title or "Untitled task"
	Cwd       string `json:"cwd"`                 // absolute working directory
	Status    string `json:"status"`              // "ready" | "working" | "needs_you" | "inactive"
	Active    bool   `json:"active,omitempty"`    // currently loaded session
	UpdatedAt string `json:"updatedAt,omitempty"` // RFC3339
	Path      string `json:"path,omitempty"`      // primary file path (Codex rollout or PiG session)
	CodexPath string `json:"codexPath,omitempty"` // linked Codex rollout path (for live write-back)
	PigPath   string `json:"pigPath,omitempty"`   // linked PiG session path
	GitBranch string `json:"gitBranch,omitempty"`
}

// linkedCodexSession tracks an active PiG session linked to an upstream Codex
// rollout JSONL file so subsequent turns are written back safely.
type linkedCodexSession struct {
	CodexPath      string
	CodexID        string
	PigPath        string
	HistoryMode    string
	UseOrdinal     bool
	NextOrdinal    uint64
	SyncedEntryIDs map[string]bool
}

// parsedCodexRollout holds the parsed header, messages, and ordinal metadata
// of a Codex rollout JSONL file.
type parsedCodexRollout struct {
	ID          string
	Cwd         string
	Timestamp   string
	GitBranch   string
	HistoryMode string
	HasOrdinal  bool
	MaxOrdinal  uint64
	Title       string
	Messages    []translatedMessage
}

type translatedMessage struct {
	Role      string
	Text      string
	Timestamp int64
}

type fileWithModTime struct {
	path    string
	modTime time.Time
}

// ResolvePigAgentDir returns PIG_CODING_AGENT_DIR if set, else ~/.pig/agent.
func ResolvePigAgentDir(homeDir string) string {
	if env := strings.TrimSpace(os.Getenv("PIG_CODING_AGENT_DIR")); env != "" {
		return env
	}
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	if homeDir == "" {
		return filepath.Join(".pig", "agent")
	}
	return filepath.Join(homeDir, ".pig", "agent")
}

// discoverSessions scans both Codex rollout JSONL files under codexHome/sessions
// and PiG v3 session JSONL files under agentDir/sessions, merges linked sessions
// (via codex-session-link custom entries), ensures the active session is always
// represented, sorts newest-first, and caps the result to maxPublishedSessions.
func discoverSessions(codexHome, agentDir, currentCwd, activeSessionFile string) []SessionSummary {
	return discoverSessionsWithActive(codexHome, agentDir, currentCwd, activeSessionFile, "", "", "ready", "")
}

func discoverSessionsWithActive(codexHome, agentDir, currentCwd, activeSessionFile, activeSessionID, activeSessionName, activeStatus, activeGitBranch string) []SessionSummary {
	if activeStatus == "" {
		activeStatus = "ready"
	}
	cleanActiveFile := ""
	if strings.TrimSpace(activeSessionFile) != "" {
		cleanActiveFile = filepath.Clean(activeSessionFile)
	}

	codexIndex := readCodexSessionIndex(filepath.Join(codexHome, "session_index.jsonl"))

	// 1. Scan Codex rollout JSONL files.
	codexByPath := map[string]*SessionSummary{}
	codexByID := map[string]*SessionSummary{}
	var codexList []*SessionSummary

	if strings.TrimSpace(codexHome) != "" {
		codexFiles := collectRecentJSONLFiles(filepath.Join(codexHome, "sessions"), "rollout-", maxScanFilesPerSource)
		for _, f := range codexFiles {
			summary, ok := scanCodexRolloutSummary(f.path, f.modTime, codexIndex)
			if !ok {
				continue
			}
			cleanPath := filepath.Clean(f.path)
			summary.Path = cleanPath
			summary.CodexPath = cleanPath
			cp := summary
			codexByPath[cleanPath] = &cp
			if cp.ID != "" {
				codexByID[cp.ID] = &cp
			}
			codexList = append(codexList, &cp)
		}
	}

	// 2. Scan PiG v3 session JSONL files and merge linked Codex sessions.
	var pigOnly []SessionSummary
	mergedCodexPaths := map[string]bool{}
	mergedCodexIDs := map[string]bool{}
	activeFound := false

	if strings.TrimSpace(agentDir) != "" {
		pigFiles := collectRecentJSONLFiles(filepath.Join(agentDir, "sessions"), "", maxScanFilesPerSource)
		for _, f := range pigFiles {
			summary, linkCodexPath, linkCodexID, ok := scanPigSessionSummary(f.path, f.modTime)
			if !ok {
				continue
			}
			cleanPig := filepath.Clean(f.path)
			summary.Path = cleanPig
			summary.PigPath = cleanPig

			isActive := cleanActiveFile != "" && cleanPig == cleanActiveFile
			if !isActive && activeSessionID != "" && summary.ID == activeSessionID {
				isActive = true
			}
			if isActive {
				summary.Active = true
				summary.Status = activeStatus
				if strings.TrimSpace(activeSessionName) != "" {
					summary.Title = sanitizeSessionTitle(activeSessionName)
				}
				if summary.GitBranch == "" && activeGitBranch != "" {
					summary.GitBranch = activeGitBranch
				}
				activeFound = true
			} else {
				summary.Status = "inactive"
			}

			// Merge with matching Codex session if linked.
			var matched *SessionSummary
			if linkCodexPath != "" {
				cleanLink := filepath.Clean(linkCodexPath)
				if c, ok := codexByPath[cleanLink]; ok {
					matched = c
				}
			}
			if matched == nil && linkCodexID != "" {
				if c, ok := codexByID[linkCodexID]; ok {
					matched = c
				}
			}

			if matched != nil {
				mergedCodexPaths[filepath.Clean(matched.CodexPath)] = true
				if matched.ID != "" {
					mergedCodexIDs[matched.ID] = true
				}
				merged := mergeLinkedSession(*matched, summary)
				if isActive {
					merged.Active = true
					merged.Status = activeStatus
				}
				pigOnly = append(pigOnly, merged)
				continue
			}

			// Even if the Codex rollout file is outside the top-60 scan window,
			// still mark this PiG session as linked when it carries a codex-session-link.
			if linkCodexPath != "" || linkCodexID != "" {
				summary.Source = "linked"
				if linkCodexPath != "" {
					summary.CodexPath = filepath.Clean(linkCodexPath)
				}
				if linkCodexID != "" {
					mergedCodexIDs[linkCodexID] = true
				}
				if summary.CodexPath != "" {
					mergedCodexPaths[summary.CodexPath] = true
				}
			}
			pigOnly = append(pigOnly, summary)
		}
	}

	// 3. Combine unmerged Codex sessions + PiG/linked sessions.
	results := make([]SessionSummary, 0, len(codexList)+len(pigOnly)+1)
	for _, c := range codexList {
		if mergedCodexPaths[filepath.Clean(c.CodexPath)] || (c.ID != "" && mergedCodexIDs[c.ID]) {
			continue
		}
		results = append(results, *c)
	}
	results = append(results, pigOnly...)

	// 4. Always ensure the current active session is included (even if unsaved/in-memory).
	if !activeFound {
		id := strings.TrimSpace(activeSessionID)
		if id == "" {
			id = "current"
		}
		title := sanitizeSessionTitle(activeSessionName)
		if title == "" {
			title = defaultUntitledTaskTitle
		}
		cur := SessionSummary{
			ID:        id,
			Source:    "pig",
			Title:     title,
			Cwd:       currentCwd,
			Status:    activeStatus,
			Active:    true,
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
			Path:      cleanActiveFile,
			PigPath:   cleanActiveFile,
			GitBranch: activeGitBranch,
		}
		results = append(results, cur)
	}

	// 5. Sort newest-first by UpdatedAt (keeping active session first on tie or top).
	sort.SliceStable(results, func(i, j int) bool {
		if results[i].Active != results[j].Active {
			return results[i].Active
		}
		ti := parseSessionTime(results[i].UpdatedAt)
		tj := parseSessionTime(results[j].UpdatedAt)
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return results[i].ID < results[j].ID
	})

	if len(results) > maxPublishedSessions {
		results = results[:maxPublishedSessions]
	}
	return results
}

func mergeLinkedSession(codexSess, pigSess SessionSummary) SessionSummary {
	out := pigSess
	out.Source = "linked"
	out.CodexPath = codexSess.CodexPath
	out.PigPath = pigSess.PigPath
	if out.Path == "" {
		out.Path = pigSess.PigPath
	}
	if out.Title == "" || out.Title == defaultUntitledTaskTitle {
		if codexSess.Title != "" && codexSess.Title != defaultUntitledTaskTitle {
			out.Title = codexSess.Title
		} else {
			out.Title = defaultUntitledTaskTitle
		}
	}
	if out.Cwd == "" {
		out.Cwd = codexSess.Cwd
	}
	if out.GitBranch == "" {
		out.GitBranch = codexSess.GitBranch
	}
	if parseSessionTime(codexSess.UpdatedAt).After(parseSessionTime(out.UpdatedAt)) {
		out.UpdatedAt = codexSess.UpdatedAt
	}
	return out
}

func collectRecentJSONLFiles(rootDir, namePrefix string, limit int) []fileWithModTime {
	if strings.TrimSpace(rootDir) == "" {
		return nil
	}
	info, err := os.Stat(rootDir)
	if err != nil || !info.IsDir() {
		return nil
	}
	var files []fileWithModTime
	_ = filepath.WalkDir(rootDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".jsonl") {
			return nil
		}
		if namePrefix != "" && !strings.HasPrefix(name, namePrefix) {
			return nil
		}
		fi, statErr := d.Info()
		if statErr != nil {
			return nil
		}
		files = append(files, fileWithModTime{path: path, modTime: fi.ModTime()})
		return nil
	})
	sort.Slice(files, func(i, j int) bool {
		if !files[i].modTime.Equal(files[j].modTime) {
			return files[i].modTime.After(files[j].modTime)
		}
		return files[i].path > files[j].path
	})
	if limit > 0 && len(files) > limit {
		files = files[:limit]
	}
	return files
}

// readCodexSessionIndex parses $CODEX_HOME/session_index.jsonl (last-wins map of id -> thread_name).
func readCodexSessionIndex(indexPath string) map[string]string {
	out := map[string]string{}
	f, err := os.Open(indexPath)
	if err != nil {
		return out
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec struct {
			ID         string `json:"id"`
			ThreadName string `json:"thread_name"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		id := strings.TrimSpace(rec.ID)
		name := strings.TrimSpace(rec.ThreadName)
		if id != "" && name != "" {
			out[id] = name
		}
	}
	return out
}

func scanCodexRolloutSummary(path string, modTime time.Time, codexIndex map[string]string) (SessionSummary, bool) {
	f, err := os.Open(path)
	if err != nil {
		return SessionSummary{}, false
	}
	defer f.Close()

	sc := bufio.NewScanner(io.LimitReader(f, 512*1024))
	sc.Buffer(make([]byte, 0, 16*1024), 512*1024)

	var (
		id        string
		cwd       string
		timestamp string
		gitBranch string
		firstUser string
		linesRead int
	)

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		linesRead++

		var env struct {
			Timestamp string          `json:"timestamp"`
			Type      string          `json:"type"`
			Payload   json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			if linesRead == 1 {
				return SessionSummary{}, false
			}
			continue
		}

		if env.Type == "session_meta" && id == "" {
			var meta struct {
				ID        string `json:"id"`
				SessionID string `json:"session_id"`
				Cwd       string `json:"cwd"`
				Timestamp string `json:"timestamp"`
				Git       *struct {
					Branch string `json:"branch"`
				} `json:"git"`
			}
			if err := json.Unmarshal(env.Payload, &meta); err == nil {
				id = strings.TrimSpace(meta.ID)
				if id == "" {
					id = strings.TrimSpace(meta.SessionID)
				}
				cwd = strings.TrimSpace(meta.Cwd)
				timestamp = strings.TrimSpace(meta.Timestamp)
				if timestamp == "" {
					timestamp = strings.TrimSpace(env.Timestamp)
				}
				if meta.Git != nil {
					gitBranch = strings.TrimSpace(meta.Git.Branch)
				}
			}
			if id != "" && codexIndex[id] != "" {
				// Index already has a title; no need to scan further.
				break
			}
			continue
		}

		if env.Type == "response_item" && firstUser == "" {
			role, text := extractCodexResponseMessage(env.Payload)
			if role == "user" && strings.TrimSpace(text) != "" {
				firstUser = text
				break
			}
		}

		// Lightweight cap on scan depth for fast startup.
		if linesRead >= 40 {
			break
		}
	}

	if id == "" {
		id = inferCodexIDFromFilename(path)
	}
	if id == "" {
		return SessionSummary{}, false
	}

	title := sanitizeSessionTitle(codexIndex[id])
	if title == "" {
		title = sanitizeSessionTitle(firstUser)
	}
	if title == "" {
		title = defaultUntitledTaskTitle
	}

	updatedAt := modTime.UTC().Format(time.RFC3339)
	if t := parseSessionTime(timestamp); !t.IsZero() && t.After(modTime) {
		updatedAt = t.UTC().Format(time.RFC3339)
	}

	return SessionSummary{
		ID:        id,
		Source:    "codex",
		Title:     title,
		Cwd:       cwd,
		Status:    "inactive",
		UpdatedAt: updatedAt,
		Path:      filepath.Clean(path),
		CodexPath: filepath.Clean(path),
		GitBranch: gitBranch,
	}, true
}

func scanPigSessionSummary(path string, modTime time.Time) (summary SessionSummary, linkCodexPath, linkCodexID string, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return SessionSummary{}, "", "", false
	}
	defer f.Close()

	sc := bufio.NewScanner(io.LimitReader(f, 512*1024))
	sc.Buffer(make([]byte, 0, 16*1024), 512*1024)

	var (
		id          string
		cwd         string
		timestamp   string
		sessionName string
		firstUser   string
		linesRead   int
	)

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		linesRead++

		var rec struct {
			Type       string          `json:"type"`
			ID         string          `json:"id"`
			Cwd        string          `json:"cwd"`
			Timestamp  string          `json:"timestamp"`
			Name       string          `json:"name"`
			CustomType string          `json:"customType"`
			Data       json.RawMessage `json:"data"`
			Message    json.RawMessage `json:"message"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			if linesRead == 1 {
				return SessionSummary{}, "", "", false
			}
			continue
		}

		if linesRead == 1 {
			if rec.Type != "session" {
				return SessionSummary{}, "", "", false
			}
			id = strings.TrimSpace(rec.ID)
			cwd = strings.TrimSpace(rec.Cwd)
			timestamp = strings.TrimSpace(rec.Timestamp)
			continue
		}

		switch rec.Type {
		case "session_info":
			if n := strings.TrimSpace(rec.Name); n != "" {
				sessionName = n
			}
		case "custom":
			if rec.CustomType == codexLinkCustomType {
				var link struct {
					CodexPath string `json:"codexPath"`
					CodexID   string `json:"codexID"`
				}
				if err := json.Unmarshal(rec.Data, &link); err == nil {
					if strings.TrimSpace(link.CodexPath) != "" {
						linkCodexPath = strings.TrimSpace(link.CodexPath)
					}
					if strings.TrimSpace(link.CodexID) != "" {
						linkCodexID = strings.TrimSpace(link.CodexID)
					}
				}
			}
		case "message":
			if firstUser == "" {
				role, text := extractPigMessageRoleAndText(rec.Message)
				if role == "user" && strings.TrimSpace(text) != "" {
					firstUser = text
				}
			}
		}

		if linesRead >= 40 {
			break
		}
	}

	if id == "" {
		return SessionSummary{}, "", "", false
	}

	title := sanitizeSessionTitle(sessionName)
	if title == "" {
		title = sanitizeSessionTitle(firstUser)
	}
	if title == "" {
		title = defaultUntitledTaskTitle
	}

	updatedAt := modTime.UTC().Format(time.RFC3339)
	if t := parseSessionTime(timestamp); !t.IsZero() && t.After(modTime) {
		updatedAt = t.UTC().Format(time.RFC3339)
	}

	return SessionSummary{
		ID:        id,
		Source:    "pig",
		Title:     title,
		Cwd:       cwd,
		Status:    "inactive",
		UpdatedAt: updatedAt,
		Path:      filepath.Clean(path),
		PigPath:   filepath.Clean(path),
	}, linkCodexPath, linkCodexID, true
}

func inferCodexIDFromFilename(path string) string {
	base := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	if !strings.HasPrefix(base, "rollout-") {
		return ""
	}
	// Pattern: rollout-YYYY-MM-DDTHH-MM-SS-<thread_id>[_<rollout_id>]
	rest := strings.TrimPrefix(base, "rollout-")
	if len(rest) > 20 && rest[19] == '-' {
		id := rest[20:]
		if idx := strings.IndexByte(id, '_'); idx > 0 {
			id = id[:idx]
		}
		return strings.TrimSpace(id)
	}
	return base
}

func sanitizeSessionTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Take first non-empty line and collapse whitespace.
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			s = trimmed
			break
		}
	}
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) > maxSessionTitleRunes {
		return string(runes[:maxSessionTitleRunes-1]) + "…"
	}
	return s
}

func parseSessionTime(ts string) time.Time {
	ts = strings.TrimSpace(ts)
	if ts == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		return t
	}
	return time.Time{}
}

// ── Codex Rollout Parsing & Translation ──────────────────────────────────────

// parseCodexRollout parses a Codex rollout JSONL file into structured metadata,
// translated conversation messages, and exact ordinal state for safe write-back.
func parseCodexRollout(codexPath string, codexIndex map[string]string) (parsedCodexRollout, error) {
	f, err := os.Open(codexPath)
	if err != nil {
		return parsedCodexRollout{}, err
	}
	defer f.Close()

	var out parsedCodexRollout
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), maxRolloutScannerBytes)

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var env struct {
			Timestamp string          `json:"timestamp"`
			Ordinal   *uint64         `json:"ordinal"`
			Type      string          `json:"type"`
			Payload   json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			continue
		}
		if env.Ordinal != nil {
			if !out.HasOrdinal || *env.Ordinal > out.MaxOrdinal {
				out.MaxOrdinal = *env.Ordinal
			}
			out.HasOrdinal = true
		}

		tsMillis := time.Now().UnixMilli()
		if t := parseSessionTime(env.Timestamp); !t.IsZero() {
			tsMillis = t.UnixMilli()
		}

		switch env.Type {
		case "session_meta":
			var meta struct {
				ID          string `json:"id"`
				SessionID   string `json:"session_id"`
				Cwd         string `json:"cwd"`
				Timestamp   string `json:"timestamp"`
				HistoryMode string `json:"history_mode"`
				Git         *struct {
					Branch string `json:"branch"`
				} `json:"git"`
			}
			if err := json.Unmarshal(env.Payload, &meta); err == nil {
				if meta.ID != "" {
					out.ID = meta.ID
				} else if meta.SessionID != "" {
					out.ID = meta.SessionID
				}
				if meta.Cwd != "" {
					out.Cwd = meta.Cwd
				}
				if meta.Timestamp != "" {
					out.Timestamp = meta.Timestamp
				} else if env.Timestamp != "" {
					out.Timestamp = env.Timestamp
				}
				if meta.HistoryMode != "" {
					out.HistoryMode = meta.HistoryMode
				}
				if meta.Git != nil && meta.Git.Branch != "" {
					out.GitBranch = meta.Git.Branch
				}
			}

		case "response_item":
			if msg, ok := translateCodexResponseItem(env.Payload, tsMillis); ok {
				out.Messages = append(out.Messages, msg)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return parsedCodexRollout{}, err
	}

	if out.ID == "" {
		out.ID = inferCodexIDFromFilename(codexPath)
	}
	if codexIndex != nil {
		if indexed := sanitizeSessionTitle(codexIndex[out.ID]); indexed != "" {
			out.Title = indexed
		}
	}
	if out.Title == "" {
		for _, m := range out.Messages {
			if m.Role == "user" && strings.TrimSpace(m.Text) != "" {
				out.Title = sanitizeSessionTitle(m.Text)
				break
			}
		}
	}
	if out.Title == "" {
		out.Title = defaultUntitledTaskTitle
	}
	return out, nil
}

func translateCodexResponseItem(payload json.RawMessage, tsMillis int64) (translatedMessage, bool) {
	var head struct {
		Type      string          `json:"type"`
		Role      string          `json:"role"`
		Content   json.RawMessage `json:"content"`
		Name      string          `json:"name"`
		Arguments string          `json:"arguments"`
		Input     string          `json:"input"`
		CallID    string          `json:"call_id"`
		Output    json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(payload, &head); err != nil {
		return translatedMessage{}, false
	}

	switch head.Type {
	case "message":
		role := strings.ToLower(strings.TrimSpace(head.Role))
		if role != "user" && role != "assistant" {
			return translatedMessage{}, false
		}
		text := extractCodexContentText(head.Content)
		if strings.TrimSpace(text) == "" {
			return translatedMessage{}, false
		}
		return translatedMessage{
			Role:      role,
			Text:      text,
			Timestamp: tsMillis,
		}, true

	case "function_call", "custom_tool_call":
		name := strings.TrimSpace(head.Name)
		if name == "" {
			name = head.Type
		}
		args := strings.TrimSpace(head.Arguments)
		if args == "" {
			args = strings.TrimSpace(head.Input)
		}
		if len(args) > 512 {
			args = args[:512] + "…"
		}
		summary := fmt.Sprintf("[tool call %s]", name)
		if args != "" {
			summary = fmt.Sprintf("[tool call %s] %s", name, args)
		}
		return translatedMessage{
			Role:      "assistant",
			Text:      summary,
			Timestamp: tsMillis,
		}, true

	case "function_call_output", "custom_tool_call_output":
		outText := extractRawStringOrText(head.Output)
		outText = strings.TrimSpace(outText)
		if len(outText) > 1024 {
			outText = outText[:1024] + "…"
		}
		label := "[tool output]"
		if strings.TrimSpace(head.CallID) != "" {
			label = fmt.Sprintf("[tool output %s]", strings.TrimSpace(head.CallID))
		}
		if outText != "" {
			label += " " + outText
		}
		return translatedMessage{
			Role:      "user",
			Text:      label,
			Timestamp: tsMillis,
		}, true
	}

	return translatedMessage{}, false
}

func extractCodexResponseMessage(payload json.RawMessage) (role, text string) {
	var msg struct {
		Type    string          `json:"type"`
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(payload, &msg); err != nil || msg.Type != "message" {
		return "", ""
	}
	return strings.ToLower(strings.TrimSpace(msg.Role)), extractCodexContentText(msg.Content)
}

func extractCodexContentText(raw json.RawMessage) string {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return s
		}
		return ""
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "input_text", "output_text", "text", "":
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
	}
	return strings.Join(parts, "\n")
}

func extractRawStringOrText(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal([]byte(trimmed), &s); err == nil {
			return s
		}
	}
	if text := extractCodexContentText(raw); text != "" {
		return text
	}
	return trimmed
}

func extractPigMessageRoleAndText(raw json.RawMessage) (role, text string) {
	var msg struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return "", ""
	}
	return strings.ToLower(strings.TrimSpace(msg.Role)), extractCodexContentText(msg.Content)
}

func extractAnyMessageRoleAndText(msg map[string]any) (role, text string) {
	if msg == nil {
		return "", ""
	}
	role = strings.ToLower(strings.TrimSpace(fmt.Sprint(msg["role"])))
	if role == "<nil>" {
		role = ""
	}
	switch c := msg["content"].(type) {
	case string:
		text = c
	case []any:
		var parts []string
		for _, item := range c {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := m["type"].(string)
			if typ == "" || typ == "text" || typ == "input_text" || typ == "output_text" {
				if t, ok := m["text"].(string); ok && t != "" {
					parts = append(parts, t)
				}
			}
		}
		text = strings.Join(parts, "\n")
	}
	return role, text
}

// ── Live Bidirectional Write-Back to Original Codex Rollout ──────────────────

// appendTurnToCodexRollout appends a single completed user or assistant message
// back to the original Codex rollout JSONL file without truncating or rewriting
// any existing lines, preserving monotonic ordinals when required.
func appendTurnToCodexRollout(link *linkedCodexSession, role, text string, ts time.Time) error {
	if link == nil || strings.TrimSpace(link.CodexPath) == "" {
		return errors.New("no linked codex rollout path")
	}
	role = strings.ToLower(strings.TrimSpace(role))
	if role != "user" && role != "assistant" {
		return nil
	}
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if ts.IsZero() {
		ts = time.Now().UTC()
	}

	contentType := "input_text"
	if role == "assistant" {
		contentType = "output_text"
	}

	type codexTextBlock struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	type codexMessagePayload struct {
		Type    string           `json:"type"`
		Role    string           `json:"role"`
		Content []codexTextBlock `json:"content"`
	}
	type codexEnvelope struct {
		Timestamp string              `json:"timestamp"`
		Ordinal   *uint64             `json:"ordinal,omitempty"`
		Type      string              `json:"type"`
		Payload   codexMessagePayload `json:"payload"`
	}

	env := codexEnvelope{
		Timestamp: ts.UTC().Format(codexTimestampLayout),
		Type:      "response_item",
		Payload: codexMessagePayload{
			Type: roleMessageType,
			Role: role,
			Content: []codexTextBlock{
				{Type: contentType, Text: text},
			},
		},
	}

	useOrdinal := link.UseOrdinal || link.HistoryMode == "paginated"
	if useOrdinal {
		ord := link.NextOrdinal
		env.Ordinal = &ord
	}

	encoded, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("marshal codex response_item: %w", err)
	}

	f, err := os.OpenFile(link.CodexPath, os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open codex rollout %s: %w", link.CodexPath, err)
	}
	defer f.Close()

	needLeadingNewline := false
	if info, err := f.Stat(); err == nil && info.Size() > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], info.Size()-1); err == nil && last[0] != '\n' {
			needLeadingNewline = true
		}
	}

	var buf []byte
	if needLeadingNewline {
		buf = append(buf, '\n')
	}
	buf = append(buf, encoded...)
	buf = append(buf, '\n')

	if _, err := f.Write(buf); err != nil {
		return fmt.Errorf("append codex rollout %s: %w", link.CodexPath, err)
	}
	if useOrdinal {
		link.NextOrdinal++
	}
	return nil
}

const roleMessageType = "message"

// appendCodexSessionIndexTitle appends a title update to $CODEX_HOME/session_index.jsonl
// (last-wins append-only format used by upstream Codex).
func appendCodexSessionIndexTitle(codexHome, codexID, title string) error {
	if strings.TrimSpace(codexHome) == "" || strings.TrimSpace(codexID) == "" || strings.TrimSpace(title) == "" {
		return nil
	}
	indexPath := filepath.Join(codexHome, "session_index.jsonl")
	if err := os.MkdirAll(filepath.Dir(indexPath), 0o755); err != nil {
		return err
	}
	rec := struct {
		ID         string `json:"id"`
		ThreadName string `json:"thread_name"`
		UpdatedAt  string `json:"updated_at"`
	}{
		ID:         strings.TrimSpace(codexID),
		ThreadName: sanitizeSessionTitle(title),
		UpdatedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	encoded, err := json.Marshal(rec)
	if err != nil {
		return err
	}

	f, err := os.OpenFile(indexPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	needLeadingNewline := false
	if info, err := f.Stat(); err == nil && info.Size() > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], info.Size()-1); err == nil && last[0] != '\n' {
			needLeadingNewline = true
		}
	}

	var buf []byte
	if needLeadingNewline {
		buf = append(buf, '\n')
	}
	buf = append(buf, encoded...)
	buf = append(buf, '\n')
	_, err = f.Write(buf)
	return err
}

// inspectRolloutOrdinal reads a Codex rollout file to determine its current
// highest ordinal and whether it uses paginated ordinals.
func inspectRolloutOrdinal(codexPath string) (historyMode string, hasOrdinal bool, nextOrdinal uint64, err error) {
	f, err := os.Open(codexPath)
	if err != nil {
		return "", false, 0, err
	}
	defer f.Close()

	var maxOrd uint64
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), maxRolloutScannerBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var env struct {
			Ordinal *uint64         `json:"ordinal"`
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			continue
		}
		if env.Ordinal != nil {
			if !hasOrdinal || *env.Ordinal > maxOrd {
				maxOrd = *env.Ordinal
			}
			hasOrdinal = true
		}
		if env.Type == "session_meta" && historyMode == "" {
			var meta struct {
				HistoryMode string `json:"history_mode"`
			}
			if err := json.Unmarshal(env.Payload, &meta); err == nil && meta.HistoryMode != "" {
				historyMode = meta.HistoryMode
			}
		}
	}
	if err := sc.Err(); err != nil && !errors.Is(err, io.EOF) {
		return "", false, 0, err
	}
	if hasOrdinal {
		return historyMode, true, maxOrd + 1, nil
	}
	if historyMode == "paginated" {
		return historyMode, true, 0, nil
	}
	return historyMode, false, 0, nil
}

// ── Runtime Session Integration ──────────────────────────────────────────────

// restoreLinkedCodexFromContext inspects the current PiG session's entries for
// a codex-session-link custom entry and restores live write-back state.
func (s *codexRuntime) restoreLinkedCodexFromContext(ctx sdk.Context) {
	entries, err := ctx.GetEntries()
	if err != nil {
		return
	}
	var linkData struct {
		CodexPath   string `json:"codexPath"`
		CodexID     string `json:"codexID"`
		HistoryMode string `json:"historyMode"`
		LastOrdinal uint64 `json:"lastOrdinal"`
		HasOrdinal  bool   `json:"hasOrdinal"`
	}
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
		if rec.Type == "custom" && rec.CustomType == codexLinkCustomType {
			if err := json.Unmarshal(rec.Data, &linkData); err == nil && strings.TrimSpace(linkData.CodexPath) != "" {
				found = true
			}
		}
	}

	if !found {
		s.mu.Lock()
		s.linkedCodex = nil
		s.mu.Unlock()
		return
	}

	// Re-inspect the live Codex rollout file so nextOrdinal reflects any turns
	// written by upstream `codex --resume` while PiG was away.
	historyMode := linkData.HistoryMode
	useOrdinal := linkData.HasOrdinal || historyMode == "paginated"
	nextOrd := linkData.LastOrdinal + 1
	if !useOrdinal {
		nextOrd = 0
	}
	if hm, ho, no, err := inspectRolloutOrdinal(linkData.CodexPath); err == nil {
		if hm != "" {
			historyMode = hm
		}
		useOrdinal = ho || historyMode == "paginated"
		nextOrd = no
	}

	pigPath := ""
	if sf, err := ctx.GetSessionFile(); err == nil && sf != nil {
		pigPath = filepath.Clean(*sf)
	}

	s.mu.Lock()
	s.linkedCodex = &linkedCodexSession{
		CodexPath:      filepath.Clean(linkData.CodexPath),
		CodexID:        linkData.CodexID,
		PigPath:        pigPath,
		HistoryMode:    historyMode,
		UseOrdinal:     useOrdinal,
		NextOrdinal:    nextOrd,
		SyncedEntryIDs: map[string]bool{},
	}
	s.mu.Unlock()
}

// refreshSessions discovers Codex + PiG sessions and caches them on codexRuntime.
func (s *codexRuntime) refreshSessions(ctx sdk.Context) []SessionSummary {
	home, _ := os.UserHomeDir()
	agentDir := ResolvePigAgentDir(home)

	s.mu.RLock()
	codexHome := s.cfg.CodexHome
	cwd := s.cwd
	gitBranch := s.gitBranch
	turnActive := s.turnActive
	s.mu.RUnlock()

	if cwd == "" {
		cwd = ctx.Cwd()
	}
	if codexHome == "" {
		codexHome = ResolveCodexHome(home)
	}

	activeFile := ""
	if sf, err := ctx.GetSessionFile(); err == nil && sf != nil {
		activeFile = *sf
	}
	activeID, _ := ctx.GetSessionID()
	activeName := strings.TrimSpace(ctx.SessionName())
	if activeName == "" {
		if sn, err := ctx.GetSessionName(); err == nil && sn != nil {
			activeName = strings.TrimSpace(*sn)
		}
	}
	activeStatus := "ready"
	if turnActive {
		activeStatus = "working"
	}

	sessions := discoverSessionsWithActive(codexHome, agentDir, cwd, activeFile, activeID, activeName, activeStatus, gitBranch)
	s.mu.RLock()
	archived := make(map[string]bool, len(s.cfg.ArchivedSessions))
	for _, id := range s.cfg.ArchivedSessions {
		if id != "" {
			archived[id] = true
		}
	}
	s.mu.RUnlock()
	if len(archived) > 0 {
		filtered := make([]SessionSummary, 0, len(sessions))
		for _, sess := range sessions {
			if archived[sess.ID] && !sess.Active {
				continue
			}
			filtered = append(filtered, sess)
		}
		sessions = filtered
	}
	s.mu.Lock()
	s.sessions = sessions
	s.mu.Unlock()
	return sessions
}

// handleMessageEndForWriteBack writes completed user/assistant turns back to
// the linked Codex rollout JSONL file, deduplicating repeated events.
func (s *codexRuntime) handleMessageEndForWriteBack(data map[string]any) {
	msg, _ := data["message"].(map[string]any)
	if msg == nil {
		return
	}
	role, text := extractAnyMessageRoleAndText(msg)
	if (role != "user" && role != "assistant") || strings.TrimSpace(text) == "" {
		return
	}

	// Build a deterministic dedup key from entry/message ID or timestamp+role+text.
	dedupKey := ""
	if id := strings.TrimSpace(stringParam(data, "messageEntryId")); id != "" {
		dedupKey = "entry:" + id
	} else if id := strings.TrimSpace(stringParam(msg, "id")); id != "" {
		dedupKey = "msg:" + id
	} else {
		tsPart := fmt.Sprint(msg["timestamp"])
		dedupKey = fmt.Sprintf("%s:%s:%s", role, tsPart, text)
	}

	s.mu.Lock()
	link := s.linkedCodex
	if link == nil {
		s.mu.Unlock()
		return
	}
	if link.SyncedEntryIDs == nil {
		link.SyncedEntryIDs = map[string]bool{}
	}
	if link.SyncedEntryIDs[dedupKey] {
		s.mu.Unlock()
		return
	}
	link.SyncedEntryIDs[dedupKey] = true
	// Serialize file appends under link lock by keeping the write quick & synchronized.
	err := appendTurnToCodexRollout(link, role, text, time.Now().UTC())
	if err != nil {
		delete(link.SyncedEntryIDs, dedupKey)
		s.cfg.Warnings = append(s.cfg.Warnings, fmt.Sprintf("codex write-back failed: %v", err))
	}
	s.mu.Unlock()
}

// takeoverSession switches to a PiG session, starts a fresh session ("new"),
// or translates & links a Codex rollout session into PiG with live write-back.
func (s *codexRuntime) takeoverSession(ctx sdk.Context, target string) error {
	target = strings.TrimSpace(target)
	if strings.EqualFold(target, "new") {
		res, err := ctx.NewSession(nil)
		if err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Unable to start a new session: %v", err))
		}
		if res.Cancelled {
			return sendCommandOutput(ctx, "New session cancelled.")
		}
		s.mu.Lock()
		s.plan = nil
		s.linkedCodex = nil
		s.lastInjectedAgents = ""
		s.mu.Unlock()
		s.refreshSessions(ctx)
		s.publishState(ctx)
		return sendCommandOutput(ctx, "Started a fresh session.")
	}

	sessions := s.refreshSessions(ctx)

	if target == "" {
		if !ctx.HasUI() {
			return sendCommandOutput(ctx, "Usage: /takeover <session-id|new> (run /sessions to list available sessions)")
		}
		options := make([]string, 0, len(sessions)+1)
		optionMap := map[string]SessionSummary{}
		const newSessionChoice = "+ New session"
		options = append(options, newSessionChoice)
		for _, sess := range sessions {
			shortID := sess.ID
			if len(shortID) > 12 {
				shortID = shortID[:12]
			}
			activeTag := ""
			if sess.Active {
				activeTag = " *active*"
			}
			label := fmt.Sprintf("[%s] %s (%s)%s", sess.Source, sess.Title, shortID, activeTag)
			options = append(options, label)
			optionMap[label] = sess
		}
		choice, ok, err := ctx.Select("Take over or switch session", options)
		if err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Failed to open session picker: %v", err))
		}
		if !ok {
			return nil
		}
		picked := fmt.Sprint(choice)
		if picked == newSessionChoice {
			return s.takeoverSession(ctx, "new")
		}
		if sess, ok := optionMap[picked]; ok {
			return s.switchOrTakeoverSummary(ctx, sess)
		}
		return sendCommandOutput(ctx, fmt.Sprintf("Session %q not found.", picked))
	}

	// Find matching session by exact ID, prefix, or path.
	var matched *SessionSummary
	for i := range sessions {
		sess := &sessions[i]
		if sess.ID == target || sess.Path == target || sess.CodexPath == target || sess.PigPath == target {
			matched = sess
			break
		}
	}
	if matched == nil {
		for i := range sessions {
			if strings.HasPrefix(sessions[i].ID, target) {
				matched = &sessions[i]
				break
			}
		}
	}
	if matched == nil {
		// Allow passing a direct Codex rollout file path.
		if info, err := os.Stat(target); err == nil && !info.IsDir() && strings.HasSuffix(target, ".jsonl") {
			if strings.HasPrefix(filepath.Base(target), "rollout-") {
				return s.takeoverCodexRollout(ctx, target)
			}
			res, err := ctx.SwitchSession(target, nil)
			if err != nil {
				return sendCommandOutput(ctx, fmt.Sprintf("Failed to switch session: %v", err))
			}
			if res.Cancelled {
				return sendCommandOutput(ctx, "Session switch cancelled.")
			}
			s.mu.Lock()
			s.lastInjectedAgents = ""
			s.mu.Unlock()
			s.syncInjectedAgentsFromBranch(ctx)
			s.restoreLinkedCodexFromContext(ctx)
			s.refreshSessions(ctx)
			s.publishState(ctx)
			return sendCommandOutput(ctx, fmt.Sprintf("Switched to session %s.", target))
		}
		return sendCommandOutput(ctx, fmt.Sprintf("Session %q not found. Run /sessions to list available sessions.", target))
	}

	return s.switchOrTakeoverSummary(ctx, *matched)
}

func (s *codexRuntime) switchOrTakeoverSummary(ctx sdk.Context, sess SessionSummary) error {
	// If this is a PiG or already-linked session with a PiG session file, switch directly.
	if (sess.Source == "pig" || sess.Source == "linked") && strings.TrimSpace(sess.PigPath) != "" {
		res, err := ctx.SwitchSession(sess.PigPath, nil)
		if err != nil {
			return sendCommandOutput(ctx, fmt.Sprintf("Failed to switch to session %s: %v", sess.ID, err))
		}
		if res.Cancelled {
			return sendCommandOutput(ctx, "Session switch cancelled.")
		}
		s.mu.Lock()
		s.lastInjectedAgents = ""
		s.mu.Unlock()
		s.syncInjectedAgentsFromBranch(ctx)
		s.restoreLinkedCodexFromContext(ctx)
		s.refreshSessions(ctx)
		s.publishState(ctx)
		if sess.Source == "linked" {
			return sendCommandOutput(ctx, fmt.Sprintf("Resumed linked session %q (%s) with live Codex write-back.", sess.Title, sess.ID))
		}
		return sendCommandOutput(ctx, fmt.Sprintf("Switched to PiG session %q (%s).", sess.Title, sess.ID))
	}

	// Codex-only session: translate rollout JSONL -> new linked PiG session.
	if sess.CodexPath != "" {
		return s.takeoverCodexRollout(ctx, sess.CodexPath)
	}
	return sendCommandOutput(ctx, fmt.Sprintf("Session %q has no loadable file path.", sess.ID))
}

func (s *codexRuntime) takeoverCodexRollout(ctx sdk.Context, codexPath string) error {
	s.mu.RLock()
	codexHome := s.cfg.CodexHome
	s.mu.RUnlock()

	codexIndex := readCodexSessionIndex(filepath.Join(codexHome, "session_index.jsonl"))
	parsed, err := parseCodexRollout(codexPath, codexIndex)
	if err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Failed to parse Codex rollout %s: %v", codexPath, err))
	}

	cleanCodexPath := filepath.Clean(codexPath)
	useOrdinal := parsed.HasOrdinal || parsed.HistoryMode == "paginated"
	nextOrdinal := uint64(0)
	if parsed.HasOrdinal {
		nextOrdinal = parsed.MaxOrdinal + 1
	}

	res, err := ctx.NewSession(map[string]any{
		"setup": sdk.SetupFunc(func(sm sdk.SetupSessionManager) error {
			if _, err := sm.AppendCustomEntry(codexLinkCustomType, map[string]any{
				"codexPath":   cleanCodexPath,
				"codexID":     parsed.ID,
				"historyMode": parsed.HistoryMode,
				"lastOrdinal": parsed.MaxOrdinal,
				"hasOrdinal":  parsed.HasOrdinal,
			}); err != nil {
				return err
			}
			if parsed.Title != "" && parsed.Title != defaultUntitledTaskTitle {
				if _, err := sm.AppendSessionInfo(parsed.Title); err != nil {
					return err
				}
			}
			for _, m := range parsed.Messages {
				if _, err := sm.AppendMessage(map[string]any{
					"role": m.Role,
					"content": []map[string]any{
						{"type": "text", "text": m.Text},
					},
					"timestamp": m.Timestamp,
				}); err != nil {
					return err
				}
			}
			return nil
		}),
	})
	if err != nil {
		return sendCommandOutput(ctx, fmt.Sprintf("Failed to take over Codex session %s: %v", parsed.ID, err))
	}
	if res.Cancelled {
		return sendCommandOutput(ctx, "Session takeover cancelled.")
	}

	pigPath := ""
	if sf, err := ctx.GetSessionFile(); err == nil && sf != nil {
		pigPath = filepath.Clean(*sf)
	}

	s.mu.Lock()
	s.plan = nil
	s.linkedCodex = &linkedCodexSession{
		CodexPath:      cleanCodexPath,
		CodexID:        parsed.ID,
		PigPath:        pigPath,
		HistoryMode:    parsed.HistoryMode,
		UseOrdinal:     useOrdinal,
		NextOrdinal:    nextOrdinal,
		SyncedEntryIDs: map[string]bool{},
	}
	s.mu.Unlock()

	s.refreshSessions(ctx)
	s.publishState(ctx)

	return sendCommandOutput(ctx, fmt.Sprintf(
		"Took over Codex session %q (%s) — imported %d message(s); live write-back enabled -> %s",
		parsed.Title, parsed.ID, len(parsed.Messages), cleanCodexPath,
	))
}

func (s *codexRuntime) cmdSessions(ctx sdk.Context) error {
	sessions := s.refreshSessions(ctx)
	s.publishState(ctx)

	s.mu.RLock()
	link := s.linkedCodex
	s.mu.RUnlock()

	var b strings.Builder
	b.WriteString("Sessions (Codex & PiG):\n")
	if len(sessions) == 0 {
		b.WriteString("  (none discovered)\n")
	} else {
		for _, sess := range sessions {
			marker := " "
			if sess.Active {
				marker = "*"
			}
			shortID := sess.ID
			if len(shortID) > 12 {
				shortID = shortID[:12]
			}
			extra := ""
			if sess.GitBranch != "" {
				extra = " (" + sess.GitBranch + ")"
			}
			fmt.Fprintf(&b, " %s [%-6s] %-9s %s — %s%s\n", marker, sess.Source, sess.Status, shortID, sess.Title, extra)
		}
	}

	if link != nil {
		ordInfo := "legacy"
		if link.UseOrdinal || link.HistoryMode == "paginated" {
			ordInfo = fmt.Sprintf("paginated (next ordinal=%d)", link.NextOrdinal)
		}
		fmt.Fprintf(&b, "\nActive Codex write-back: %s [%s]", link.CodexPath, ordInfo)
	}
	return sendCommandOutput(ctx, strings.TrimRight(b.String(), "\n"))
}

// Ensure slices import is used cleanly across session helpers.
var _ = slices.Clone[[]SessionSummary]
