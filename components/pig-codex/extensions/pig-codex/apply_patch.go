package pigcodex

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	beginPatchMarker = "*** Begin Patch"
	endPatchMarker   = "*** End Patch"
	addFileMarker    = "*** Add File: "
	deleteFileMarker = "*** Delete File: "
	updateFileMarker = "*** Update File: "
	moveToMarker     = "*** Move to: "
	eofMarker        = "*** End of File"
	envIDMarker      = "*** Environment ID: "
	changeCtxPrefix  = "@@ "
	emptyChangeCtx   = "@@"
)

// PatchHunkKind classifies a parsed V4A patch hunk.
type PatchHunkKind int

const (
	HunkAdd PatchHunkKind = iota + 1
	HunkDelete
	HunkUpdate
)

// PatchChunk is one contiguous change block inside an Update File hunk.
type PatchChunk struct {
	ChangeContext string
	HasContext    bool
	OldLines      []string
	NewLines      []string
	IsEndOfFile   bool
}

// PatchHunk represents one Add, Delete, or Update (optionally with Move) operation.
type PatchHunk struct {
	Kind     PatchHunkKind
	Path     string
	MovePath string
	Contents string
	Chunks   []PatchChunk
}

// PatchResult summarizes the files modified by ApplyPatch.
type PatchResult struct {
	Added   []string `json:"added,omitempty"`
	Updated []string `json:"updated,omitempty"`
	Moved   []string `json:"moved,omitempty"`
	Deleted []string `json:"deleted,omitempty"`
}

// Summary formats a Codex-style unified summary of applied patch operations.
func (r PatchResult) Summary() string {
	var b strings.Builder
	b.WriteString("Success. Updated the following files:\n")
	for _, p := range r.Added {
		fmt.Fprintf(&b, "A %s\n", p)
	}
	for _, p := range r.Updated {
		fmt.Fprintf(&b, "M %s\n", p)
	}
	for _, p := range r.Moved {
		fmt.Fprintf(&b, "R %s\n", p)
	}
	for _, p := range r.Deleted {
		fmt.Fprintf(&b, "D %s\n", p)
	}
	return strings.TrimRight(b.String(), "\n")
}

// HasChanges reports whether at least one file operation was applied.
func (r PatchResult) HasChanges() bool {
	return len(r.Added) > 0 || len(r.Updated) > 0 || len(r.Moved) > 0 || len(r.Deleted) > 0
}

// PartialSummary formats the files already applied before a mid-patch failure.
func (r PatchResult) PartialSummary() string {
	if !r.HasChanges() {
		return ""
	}
	var b strings.Builder
	b.WriteString("Partial changes already applied to workspace before failure:\n")
	for _, p := range r.Added {
		fmt.Fprintf(&b, "A %s\n", p)
	}
	for _, p := range r.Updated {
		fmt.Fprintf(&b, "M %s\n", p)
	}
	for _, p := range r.Moved {
		fmt.Fprintf(&b, "R %s\n", p)
	}
	for _, p := range r.Deleted {
		fmt.Fprintf(&b, "D %s\n", p)
	}
	return strings.TrimRight(b.String(), "\n")
}

// ParsePatch parses OpenAI Codex's V4A apply_patch format (supporting lenient heredoc wrappers).
func ParsePatch(input string) ([]PatchHunk, error) {
	normalized := strings.ReplaceAll(input, "\r\n", "\n")
	lines := strings.Split(strings.TrimSpace(normalized), "\n")
	if len(lines) == 0 || (len(lines) == 1 && lines[0] == "") {
		return nil, errors.New("invalid patch: empty input")
	}

	// Lenient heredoc wrapper stripping (mirrors upstream ParseMode::Lenient).
	firstTrim := strings.TrimSpace(lines[0])
	lastTrim := strings.TrimSpace(lines[len(lines)-1])
	if len(lines) >= 4 &&
		(firstTrim == "<<EOF" || firstTrim == "<<'EOF'" || firstTrim == "<<\"EOF\"") &&
		strings.HasSuffix(lastTrim, "EOF") {
		lines = lines[1 : len(lines)-1]
		firstTrim = strings.TrimSpace(lines[0])
		lastTrim = strings.TrimSpace(lines[len(lines)-1])
	}

	if firstTrim != beginPatchMarker {
		return nil, errors.New("invalid patch: first line must be '*** Begin Patch'")
	}
	if lastTrim != endPatchMarker {
		return nil, errors.New("invalid patch: last line must be '*** End Patch'")
	}

	inner := lines[1 : len(lines)-1]
	idx := 0
	if idx < len(inner) && strings.HasPrefix(strings.TrimSpace(inner[idx]), envIDMarker) {
		idx++
	}

	var hunks []PatchHunk
	for idx < len(inner) {
		line := strings.TrimSpace(inner[idx])
		if line == "" {
			idx++
			continue
		}

		switch {
		case strings.HasPrefix(line, addFileMarker):
			relPath := strings.TrimSpace(strings.TrimPrefix(line, addFileMarker))
			if relPath == "" {
				return nil, fmt.Errorf("invalid hunk at line %d: empty Add File path", idx+2)
			}
			idx++
			var contentLines []string
			for idx < len(inner) {
				l := inner[idx]
				if isHunkHeader(strings.TrimSpace(l)) {
					break
				}
				if !strings.HasPrefix(l, "+") {
					return nil, fmt.Errorf("invalid Add File line at line %d: must start with '+'", idx+2)
				}
				contentLines = append(contentLines, l[1:])
				idx++
			}
			contents := ""
			if len(contentLines) > 0 {
				contents = strings.Join(contentLines, "\n") + "\n"
			}
			hunks = append(hunks, PatchHunk{
				Kind:     HunkAdd,
				Path:     relPath,
				Contents: contents,
			})

		case strings.HasPrefix(line, deleteFileMarker):
			relPath := strings.TrimSpace(strings.TrimPrefix(line, deleteFileMarker))
			if relPath == "" {
				return nil, fmt.Errorf("invalid hunk at line %d: empty Delete File path", idx+2)
			}
			idx++
			hunks = append(hunks, PatchHunk{
				Kind: HunkDelete,
				Path: relPath,
			})

		case strings.HasPrefix(line, updateFileMarker):
			relPath := strings.TrimSpace(strings.TrimPrefix(line, updateFileMarker))
			if relPath == "" {
				return nil, fmt.Errorf("invalid hunk at line %d: empty Update File path", idx+2)
			}
			hunkLine := idx + 2
			idx++
			var movePath string
			if idx < len(inner) && strings.HasPrefix(strings.TrimSpace(inner[idx]), moveToMarker) {
				movePath = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(inner[idx]), moveToMarker))
				if movePath == "" {
					return nil, fmt.Errorf("invalid hunk at line %d: empty Move to path", idx+2)
				}
				idx++
			}

			var chunks []PatchChunk
			for idx < len(inner) {
				trimmed := strings.TrimSpace(inner[idx])
				if isHunkHeader(trimmed) {
					break
				}
				if trimmed == "" {
					idx++
					continue
				}

				var chunk PatchChunk
				if trimmed == emptyChangeCtx {
					idx++
				} else if strings.HasPrefix(inner[idx], changeCtxPrefix) {
					chunk.HasContext = true
					chunk.ChangeContext = strings.TrimPrefix(inner[idx], changeCtxPrefix)
					idx++
				} else if len(chunks) > 0 {
					return nil, fmt.Errorf("invalid hunk at line %d: expected '@@' context header, got %q", idx+2, inner[idx])
				}

				parsedLines := 0
				for idx < len(inner) {
					l := inner[idx]
					lt := strings.TrimSpace(l)
					if isHunkHeader(lt) {
						break
					}
					if lt == eofMarker {
						chunk.IsEndOfFile = true
						idx++
						break
					}
					if lt == emptyChangeCtx || strings.HasPrefix(l, changeCtxPrefix) {
						break
					}
					if l == "" {
						// Treat a completely empty line inside a chunk as an empty context line.
						chunk.OldLines = append(chunk.OldLines, "")
						chunk.NewLines = append(chunk.NewLines, "")
						parsedLines++
						idx++
						continue
					}
					switch l[0] {
					case ' ':
						chunk.OldLines = append(chunk.OldLines, l[1:])
						chunk.NewLines = append(chunk.NewLines, l[1:])
						parsedLines++
						idx++
					case '+':
						chunk.NewLines = append(chunk.NewLines, l[1:])
						parsedLines++
						idx++
					case '-':
						chunk.OldLines = append(chunk.OldLines, l[1:])
						parsedLines++
						idx++
					default:
						if parsedLines == 0 {
							return nil, fmt.Errorf("invalid hunk at line %d: unexpected line %q", idx+2, l)
						}
						goto doneChunk
					}
				}
			doneChunk:
				if parsedLines == 0 && !chunk.HasContext {
					return nil, fmt.Errorf("invalid hunk at line %d: empty update chunk for %q", hunkLine, relPath)
				}
				chunks = append(chunks, chunk)
			}

			if len(chunks) == 0 && movePath == "" {
				return nil, fmt.Errorf("invalid hunk at line %d: Update file hunk for path '%s' is empty", hunkLine, relPath)
			}
			hunks = append(hunks, PatchHunk{
				Kind:     HunkUpdate,
				Path:     relPath,
				MovePath: movePath,
				Chunks:   chunks,
			})

		default:
			return nil, fmt.Errorf("invalid hunk at line %d: unexpected header %q", idx+2, line)
		}
	}

	return hunks, nil
}

func isHunkHeader(trimmed string) bool {
	return strings.HasPrefix(trimmed, addFileMarker) ||
		strings.HasPrefix(trimmed, deleteFileMarker) ||
		strings.HasPrefix(trimmed, updateFileMarker)
}

// ExtractPatchTargetPaths parses patchText and returns the sorted, deduplicated
// canonical paths of every file touched by the patch (adds, deletes, updates,
// and both source and destination of moves), verified to lie inside workspaceRoot.
func ExtractPatchTargetPaths(workspaceRoot, patchText string) ([]string, error) {
	return extractPatchTargetPaths(workspaceRoot, patchText, false)
}

// ExtractPatchTargetPathsUncontained returns the sorted, deduplicated canonical
// paths of every file touched by patchText, including paths outside workspaceRoot.
func ExtractPatchTargetPathsUncontained(workspaceRoot, patchText string) ([]string, error) {
	return extractPatchTargetPaths(workspaceRoot, patchText, true)
}

func extractPatchTargetPaths(workspaceRoot, patchText string, allowOutside bool) ([]string, error) {
	hunks, err := ParsePatch(patchText)
	if err != nil {
		return nil, err
	}
	if len(hunks) == 0 {
		return nil, errors.New("patch contains no file operations")
	}
	absRoot, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace root: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = resolved
	}
	seen := make(map[string]struct{}, len(hunks))
	paths := make([]string, 0, len(hunks))
	addResolved := func(rel string) error {
		target, err := resolveContainedPath(absRoot, rel, allowOutside)
		if err != nil {
			return err
		}
		if _, ok := seen[target]; !ok {
			seen[target] = struct{}{}
			paths = append(paths, target)
		}
		return nil
	}
	for _, h := range hunks {
		if err := addResolved(h.Path); err != nil {
			return nil, err
		}
		if h.MovePath != "" {
			if err := addResolved(h.MovePath); err != nil {
				return nil, err
			}
		}
	}
	slices.Sort(paths)
	return paths, nil
}

// ApplyPatch parses and applies a V4A patch within workspaceRoot, enforcing sandboxMode.
func ApplyPatch(workspaceRoot string, sandbox SandboxMode, patchText string) (PatchResult, error) {
	if sandbox == SandboxReadOnly {
		return PatchResult{}, errors.New("sandbox policy 'read-only' forbids modifying files via apply_patch")
	}
	hunks, err := ParsePatch(patchText)
	if err != nil {
		return PatchResult{}, err
	}
	if len(hunks) == 0 {
		return PatchResult{}, errors.New("patch contains no file operations")
	}

	absRoot, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return PatchResult{}, fmt.Errorf("resolve workspace root: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = resolved
	}

	allowOutside := sandbox == SandboxDangerFullAccess
	var res PatchResult

	for _, h := range hunks {
		target, err := resolveContainedPath(absRoot, h.Path, allowOutside)
		if err != nil {
			return res, err
		}

		switch h.Kind {
		case HunkAdd:
			if err := writeFileAtomicPreserve(target, []byte(h.Contents), 0o644); err != nil {
				return res, fmt.Errorf("add %s: %w", h.Path, err)
			}
			res.Added = append(res.Added, h.Path)

		case HunkDelete:
			if err := os.Remove(target); err != nil {
				return res, fmt.Errorf("delete %s: %w", h.Path, err)
			}
			res.Deleted = append(res.Deleted, h.Path)

		case HunkUpdate:
			origBytes, err := os.ReadFile(target)
			if err != nil {
				return res, fmt.Errorf("read %s: %w", h.Path, err)
			}
			updatedText, err := applyUpdateChunks(string(origBytes), h.Path, h.Chunks)
			if err != nil {
				return res, err
			}

			if h.MovePath != "" {
				dest, err := resolveContainedPath(absRoot, h.MovePath, allowOutside)
				if err != nil {
					return res, err
				}
				mode := os.FileMode(0o644)
				if info, serr := os.Stat(target); serr == nil {
					mode = info.Mode().Perm()
				}
				if err := writeFileAtomicPreserve(dest, []byte(updatedText), mode); err != nil {
					return res, fmt.Errorf("move %s -> %s: %w", h.Path, h.MovePath, err)
				}
				if filepath.Clean(dest) != filepath.Clean(target) {
					if err := os.Remove(target); err != nil {
						return res, fmt.Errorf("remove moved source %s: %w", h.Path, err)
					}
				}
				res.Moved = append(res.Moved, fmt.Sprintf("%s -> %s", h.Path, h.MovePath))
			} else {
				if err := writeFileAtomicPreserve(target, []byte(updatedText), 0o644); err != nil {
					return res, fmt.Errorf("update %s: %w", h.Path, err)
				}
				res.Updated = append(res.Updated, h.Path)
			}
		}
	}

	return res, nil
}

// resolveContainedPath resolves relPath against absRoot and verifies it does not
// escape absRoot (unless allowOutside is true).
func resolveContainedPath(absRoot, rawPath string, allowOutside bool) (string, error) {
	if strings.TrimSpace(rawPath) == "" {
		return "", errors.New("empty file path")
	}
	if a, err := filepath.Abs(absRoot); err == nil {
		absRoot = a
	}
	if resolvedRoot, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = resolvedRoot
	}
	var candidate string
	if filepath.IsAbs(rawPath) {
		candidate = filepath.Clean(rawPath)
		if resolvedCand, err := filepath.EvalSymlinks(candidate); err == nil {
			candidate = resolvedCand
		}
	} else {
		candidate = filepath.Clean(filepath.Join(absRoot, rawPath))
	}

	if allowOutside {
		return candidate, nil
	}

	// Check lexical containment first.
	rel, err := filepath.Rel(absRoot, candidate)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes workspace root %q", rawPath, absRoot)
	}

	// Also resolve the deepest existing ancestor to block symlink escapes out of workspace.
	probe := candidate
	for {
		if _, err := os.Lstat(probe); err == nil {
			if resolved, rerr := filepath.EvalSymlinks(probe); rerr == nil {
				rrel, rerr2 := filepath.Rel(absRoot, resolved)
				if rerr2 != nil || rrel == ".." || strings.HasPrefix(rrel, ".."+string(filepath.Separator)) {
					return "", fmt.Errorf("path %q resolves outside workspace root via symlink", rawPath)
				}
			}
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}

	return candidate, nil
}

func applyUpdateChunks(original, path string, chunks []PatchChunk) (string, error) {
	hasCRLF := strings.Contains(original, "\r\n")
	normalized := strings.ReplaceAll(original, "\r\n", "\n")
	trailingNewline := strings.HasSuffix(normalized, "\n")
	body := strings.TrimSuffix(normalized, "\n")

	var lines []string
	if body != "" {
		lines = strings.Split(body, "\n")
	} else if normalized == "\n" {
		lines = []string{""}
	}

	type replacement struct {
		start  int
		oldLen int
		newSeq []string
	}
	var reps []replacement
	cursor := 0

	for _, ch := range chunks {
		if ch.HasContext {
			idx := seekSequence(lines, []string{ch.ChangeContext}, cursor, false)
			if idx < 0 {
				return "", fmt.Errorf("failed to find context %q in %s", ch.ChangeContext, path)
			}
			cursor = idx + 1
		}

		if len(ch.OldLines) == 0 {
			reps = append(reps, replacement{
				start:  len(lines),
				oldLen: 0,
				newSeq: slices.Clone(ch.NewLines),
			})
			continue
		}

		pattern := ch.OldLines
		newSeq := ch.NewLines
		found := seekSequence(lines, pattern, cursor, ch.IsEndOfFile)
		if found < 0 && len(pattern) > 0 && pattern[len(pattern)-1] == "" {
			pattern = pattern[:len(pattern)-1]
			if len(newSeq) > 0 && newSeq[len(newSeq)-1] == "" {
				newSeq = newSeq[:len(newSeq)-1]
			}
			found = seekSequence(lines, pattern, cursor, ch.IsEndOfFile)
		}
		if found < 0 {
			return "", fmt.Errorf("failed to find expected lines in %s:\n%s", path, strings.Join(ch.OldLines, "\n"))
		}

		reps = append(reps, replacement{
			start:  found,
			oldLen: len(pattern),
			newSeq: slices.Clone(newSeq),
		})
		cursor = found + len(pattern)
	}

	// Apply replacements in reverse index order so earlier indices remain valid.
	slices.SortFunc(reps, func(a, b replacement) int {
		return a.start - b.start
	})
	for i := len(reps) - 1; i >= 0; i-- {
		r := reps[i]
		head := slices.Clone(lines[:r.start])
		tail := lines[r.start+r.oldLen:]
		head = append(head, r.newSeq...)
		head = append(head, tail...)
		lines = head
	}

	out := strings.Join(lines, "\n")
	if len(lines) > 0 && (trailingNewline || original == "") {
		out += "\n"
	}
	if hasCRLF {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out, nil
}

// seekSequence mirrors upstream seek_sequence.rs: exact -> trimRight -> trim -> normalized punctuation.
func seekSequence(lines, pattern []string, start int, eof bool) int {
	if len(pattern) == 0 {
		return start
	}
	if len(pattern) > len(lines) {
		return -1
	}
	searchStart := start
	if eof {
		eofStart := len(lines) - len(pattern)
		if eofStart > searchStart {
			searchStart = eofStart
		}
	}
	maxStart := len(lines) - len(pattern)
	if searchStart > maxStart {
		return -1
	}

	// Pass 1: exact match.
	for i := searchStart; i <= maxStart; i++ {
		if slices.Equal(lines[i:i+len(pattern)], pattern) {
			return i
		}
	}
	// Pass 2: trim trailing whitespace.
	for i := searchStart; i <= maxStart; i++ {
		match := true
		for j, pat := range pattern {
			if strings.TrimRight(lines[i+j], " \t") != strings.TrimRight(pat, " \t") {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	// Pass 3: trim both ends.
	for i := searchStart; i <= maxStart; i++ {
		match := true
		for j, pat := range pattern {
			if strings.TrimSpace(lines[i+j]) != strings.TrimSpace(pat) {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	// Pass 4: normalize typographic punctuation & spaces.
	for i := searchStart; i <= maxStart; i++ {
		match := true
		for j, pat := range pattern {
			if normalizeSeekLine(lines[i+j]) != normalizeSeekLine(pat) {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func normalizeSeekLine(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch r {
		case '\u2010', '\u2011', '\u2012', '\u2013', '\u2014', '\u2015', '\u2212':
			b.WriteByte('-')
		case '\u2018', '\u2019', '\u201A', '\u201B':
			b.WriteByte('\'')
		case '\u201C', '\u201D', '\u201E', '\u201F':
			b.WriteByte('"')
		case '\u00A0', '\u2002', '\u2003', '\u2004', '\u2005', '\u2006', '\u2007', '\u2008', '\u2009', '\u200A', '\u202F', '\u205F', '\u3000':
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
