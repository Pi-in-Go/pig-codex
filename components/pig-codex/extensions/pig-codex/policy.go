package pigcodex

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/MichaelKinsy/PiG/extensions/sdk"
)

// PolicyDecision is the outcome of evaluating a tool call or command against
// Codex's approval policy and sandbox mode.
type PolicyDecision string

const (
	DecisionAllow  PolicyDecision = "allow"
	DecisionPrompt PolicyDecision = "prompt"
	DecisionDeny   PolicyDecision = "deny"
)

// PolicyVerdict explains why a tool call was allowed, prompted, or denied.
type PolicyVerdict struct {
	Decision  PolicyDecision `json:"decision"`
	Reason    string         `json:"reason,omitempty"`
	Dangerous bool           `json:"dangerous,omitempty"`
	Mutating  bool           `json:"mutating,omitempty"`
}

const maxDangerousWrapperDepth = 8

// splitShellSegments parses a POSIX shell command string into independent
// command argv slices split at unquoted control operators (|, ||, &&, ;, &,
// newlines, subshells, and `$(...)` / backtick command substitutions).
// Quoted strings preserve their literal content and are NOT split on operators,
// so `echo 'rm -rf /'` yields [["echo", "rm -rf /"]] rather than matching `rm`.
// Backslash-escaped executable names (`\rm`) are unescaped to `rm`.
func splitShellSegments(cmd string) (segments [][]string, hasRedirectToDev bool) {
	var (
		curSeg   []string
		curWord  strings.Builder
		inWord   bool
		inSingle bool
		inDouble bool
	)
	flushWord := func() {
		if inWord {
			curSeg = append(curSeg, curWord.String())
			curWord.Reset()
			inWord = false
		}
	}
	flushSeg := func() {
		flushWord()
		if len(curSeg) > 0 {
			segments = append(segments, curSeg)
			curSeg = nil
		}
	}

	n := len(cmd)
	for i := 0; i < n; i++ {
		ch := cmd[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			} else {
				curWord.WriteByte(ch)
				inWord = true
			}
			continue
		}
		if inDouble {
			if ch == '\\' && i+1 < n {
				next := cmd[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					curWord.WriteByte(next)
					inWord = true
					i++
					continue
				}
			}
			if ch == '$' && i+1 < n && cmd[i+1] == '(' {
				// Extract $(...) command substitution as its own nested segment.
				if end := findMatchingParen(cmd, i+2); end > i+2 {
					inner, innerDev := splitShellSegments(cmd[i+2 : end])
					segments = append(segments, inner...)
					if innerDev {
						hasRedirectToDev = true
					}
					curWord.WriteString(cmd[i : end+1])
					inWord = true
					i = end
					continue
				}
			}
			if ch == '"' {
				inDouble = false
			} else {
				curWord.WriteByte(ch)
				inWord = true
			}
			continue
		}

		switch ch {
		case '\'':
			inSingle = true
			inWord = true
		case '"':
			inDouble = true
			inWord = true
		case '\\':
			if i+1 < n {
				curWord.WriteByte(cmd[i+1])
				inWord = true
				i++
			}
		case ' ', '\t':
			flushWord()
		case '\n', '\r', ';':
			flushSeg()
		case '|':
			flushSeg()
			if i+1 < n && cmd[i+1] == '|' {
				i++
			}
		case '&':
			flushSeg()
			if i+1 < n && cmd[i+1] == '&' {
				i++
			}
		case '(', ')', '{', '}':
			flushSeg()
		case '$':
			if i+1 < n && cmd[i+1] == '(' {
				if end := findMatchingParen(cmd, i+2); end > i+2 {
					inner, innerDev := splitShellSegments(cmd[i+2 : end])
					segments = append(segments, inner...)
					if innerDev {
						hasRedirectToDev = true
					}
					i = end
					continue
				}
			}
			curWord.WriteByte(ch)
			inWord = true
		case '`':
			if end := strings.IndexByte(cmd[i+1:], '`'); end >= 0 {
				inner, innerDev := splitShellSegments(cmd[i+1 : i+1+end])
				segments = append(segments, inner...)
				if innerDev {
					hasRedirectToDev = true
				}
				i = i + 1 + end
				continue
			}
			curWord.WriteByte(ch)
			inWord = true
		case '>':
			flushWord()
			j := i + 1
			if j < n && cmd[j] == '>' {
				j++
			}
			for j < n && (cmd[j] == ' ' || cmd[j] == '\t') {
				j++
			}
			rest := strings.ToLower(cmd[j:])
			if strings.HasPrefix(rest, "/dev/sd") || strings.HasPrefix(rest, "/dev/nvme") || strings.HasPrefix(rest, "/dev/disk") {
				hasRedirectToDev = true
			}
			// Skip the redirect target word so it does not pollute argv.
			for j < n && cmd[j] != ' ' && cmd[j] != '\t' && cmd[j] != ';' && cmd[j] != '|' && cmd[j] != '&' && cmd[j] != '\n' {
				j++
			}
			i = j - 1
		default:
			curWord.WriteByte(ch)
			inWord = true
		}
	}
	flushSeg()
	return segments, hasRedirectToDev
}

func findMatchingParen(s string, start int) int {
	depth := 1
	inS, inD := false, false
	for i := start; i < len(s); i++ {
		ch := s[i]
		if inS {
			if ch == '\'' {
				inS = false
			}
			continue
		}
		if inD {
			if ch == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if ch == '"' {
				inD = false
			}
			continue
		}
		switch ch {
		case '\'':
			inS = true
		case '"':
			inD = true
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// stripShellControlKeywords strips leading shell control-flow keywords (then, do, else, elif, if, while, until)
// and leading FOO=bar variable assignments from a parsed command segment.
func stripLeadingShellKeywordsAndEnv(argv []string) []string {
	i := 0
	for i < len(argv) {
		tok := argv[i]
		switch tok {
		case "if", "then", "else", "elif", "do", "while", "until", "!", "time", "nohup":
			i++
			continue
		case "for":
			// `for x in ...` header is not an executable; skip until next segment.
			return nil
		case "fi", "done", "esac", "in":
			i++
			continue
		}
		if eq := strings.IndexByte(tok, '='); eq > 0 && !strings.HasPrefix(tok, "-") && isValidShellIdent(tok[:eq]) {
			i++
			continue
		}
		break
	}
	if i >= len(argv) {
		return nil
	}
	return argv[i:]
}

func isValidShellIdent(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 && c >= '0' && c <= '9' {
			return false
		}
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return len(s) > 0
}

func execBaseName(raw string) string {
	name := strings.TrimSpace(raw)
	if name == "" {
		return ""
	}
	// Handle both POSIX '/' and Windows '\' separators.
	if idx := strings.LastIndexAny(name, `/\`); idx >= 0 {
		name = name[idx+1:]
	}
	return name
}

func rmArgsIncludeForce(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == "--force" {
			return true
		}
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.ContainsRune(arg[1:], 'f') {
			return true
		}
	}
	return false
}

// classifyDangerousArgv mirrors codex-rs/shell-command/src/command_safety/is_dangerous_command.rs
// plus Codex's destructive/system-level command guards over parsed argv tokens.
func classifyDangerousArgv(argv []string, depth int) (bool, string) {
	if depth > maxDangerousWrapperDepth {
		return true, "dangerous command wrapper depth exceeded"
	}
	argv = stripLeadingShellKeywordsAndEnv(argv)
	if len(argv) == 0 {
		return false, ""
	}
	cmd0 := execBaseName(argv[0])
	lower0 := strings.ToLower(cmd0)
	args := argv[1:]

	switch lower0 {
	case "rm":
		if rmArgsIncludeForce(args) {
			return true, "forced rm command detected"
		}
	case "sudo", "doas":
		idx := 0
		for idx < len(args) && strings.HasPrefix(args[idx], "-") {
			if args[idx] == "--" {
				idx++
				break
			}
			if args[idx] == "-u" || args[idx] == "-g" || args[idx] == "-p" || args[idx] == "-C" {
				idx += 2
				continue
			}
			idx++
		}
		return classifyDangerousArgv(args[idx:], depth+1)
	case "command", "builtin", "exec", "nohup", "time", "chronic", "busybox":
		idx := 0
		for idx < len(args) && strings.HasPrefix(args[idx], "-") {
			if args[idx] == "--" {
				idx++
				break
			}
			idx++
		}
		return classifyDangerousArgv(args[idx:], depth+1)
	case "nice":
		idx := 0
		for idx < len(args) && strings.HasPrefix(args[idx], "-") {
			if args[idx] == "--" {
				idx++
				break
			}
			if args[idx] == "-n" || args[idx] == "--adjustment" {
				idx += 2
				continue
			}
			idx++
		}
		return classifyDangerousArgv(args[idx:], depth+1)
	case "timeout":
		idx := 0
		for idx < len(args) && strings.HasPrefix(args[idx], "-") {
			if args[idx] == "--" {
				idx++
				break
			}
			if args[idx] == "-k" || args[idx] == "-s" || args[idx] == "--kill-after" || args[idx] == "--signal" {
				idx += 2
				continue
			}
			idx++
		}
		if idx < len(args) {
			idx++
		}
		return classifyDangerousArgv(args[idx:], depth+1)
	case "watch":
		idx := 0
		for idx < len(args) && strings.HasPrefix(args[idx], "-") {
			if args[idx] == "--" {
				idx++
				break
			}
			if args[idx] == "-n" || args[idx] == "--interval" {
				idx += 2
				continue
			}
			idx++
		}
		if idx < len(args) {
			if len(args[idx:]) == 1 {
				return isDangerousScriptWithDepth(args[idx], depth+1)
			}
			return classifyDangerousArgv(args[idx:], depth+1)
		}
	case "stdbuf":
		idx := 0
		for idx < len(args) && strings.HasPrefix(args[idx], "-") {
			if args[idx] == "--" {
				idx++
				break
			}
			if args[idx] == "-i" || args[idx] == "-o" || args[idx] == "-e" || args[idx] == "--input" || args[idx] == "--output" || args[idx] == "--error" {
				idx += 2
				continue
			}
			idx++
		}
		return classifyDangerousArgv(args[idx:], depth+1)
	case "ionice":
		idx := 0
		for idx < len(args) && strings.HasPrefix(args[idx], "-") {
			if args[idx] == "--" {
				idx++
				break
			}
			if args[idx] == "-c" || args[idx] == "-n" || args[idx] == "-p" || args[idx] == "-P" || args[idx] == "-u" {
				idx += 2
				continue
			}
			idx++
		}
		return classifyDangerousArgv(args[idx:], depth+1)
	case "ssh":
		idx := 0
		for idx < len(args) && strings.HasPrefix(args[idx], "-") {
			if args[idx] == "--" {
				idx++
				break
			}
			switch args[idx] {
			case "-b", "-c", "-D", "-E", "-e", "-F", "-I", "-i", "-J", "-L", "-l", "-m", "-O", "-o", "-p", "-Q", "-R", "-S", "-W", "-w":
				idx += 2
				continue
			}
			idx++
		}
		if idx < len(args) {
			idx++
		}
		if idx < len(args) {
			return isDangerousScriptWithDepth(strings.Join(args[idx:], " "), depth+1)
		}
	case "eval":
		if len(args) > 0 {
			return isDangerousScriptWithDepth(strings.Join(args, " "), depth+1)
		}
	case "env":
		idx := 0
		for idx < len(args) {
			a := args[idx]
			if a == "--" {
				idx++
				break
			}
			if a == "-i" || a == "--ignore-environment" || (strings.Contains(a, "=") && !strings.HasPrefix(a, "-")) {
				idx++
				continue
			}
			break
		}
		return classifyDangerousArgv(args[idx:], depth+1)
	case "xargs":
		idx := 0
		for idx < len(args) && strings.HasPrefix(args[idx], "-") {
			a := args[idx]
			if a == "--" {
				idx++
				break
			}
			if a == "-I" || a == "-L" || a == "-n" || a == "-P" || a == "-d" || a == "-E" || a == "-s" {
				idx += 2
				continue
			}
			idx++
		}
		return classifyDangerousArgv(args[idx:], depth+1)
	case "sh", "bash", "zsh", "dash":
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "-c" || args[i] == "-lc" || args[i] == "-ic" || args[i] == "<<<" {
				return isDangerousScriptWithDepth(args[i+1], depth+1)
			}
		}
		for _, a := range args {
			if strings.HasPrefix(a, "<<<") && len(a) > 3 {
				return isDangerousScriptWithDepth(a[3:], depth+1)
			}
		}
	case "trap":
		idx := 0
		if idx < len(args) && args[idx] == "--" {
			idx++
		}
		if idx < len(args) && !strings.HasPrefix(args[idx], "-") {
			return isDangerousScriptWithDepth(args[idx], depth+1)
		}
	case "find":
		for i, a := range args {
			if a == "-delete" {
				return true, "destructive find -delete detected"
			}
			if (a == "-exec" || a == "-execdir" || a == "-ok" || a == "-okdir") && i+1 < len(args) {
				if ok, reason := classifyDangerousArgv(args[i+1:], depth+1); ok {
					return true, reason
				}
			}
		}
	case "git":
		if len(args) > 0 {
			subIdx := skipGitGlobalFlags(args)
			if subIdx < len(args) {
				sub := args[subIdx]
				subArgs := args[subIdx+1:]
				switch sub {
				case "push":
					// Only flag bare --force / -f; --force-with-lease is the safe form.
					for _, a := range subArgs {
						if a == "--force" || a == "-f" {
							return true, "dangerous git push --force detected"
						}
					}
				case "reset":
					for _, a := range subArgs {
						if a == "--hard" {
							return true, "dangerous git reset --hard detected"
						}
					}
				case "clean":
					for _, a := range subArgs {
						if a == "--force" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsRune(a[1:], 'f')) {
							return true, "dangerous git clean -f detected"
						}
					}
				}
			}
		}
	case "shutdown", "reboot", "halt", "poweroff":
		return true, fmt.Sprintf("dangerous system power command %q detected", lower0)
	case "dd":
		for _, a := range args {
			if strings.HasPrefix(strings.ToLower(a), "of=/dev/") {
				return true, "dangerous dd write to /dev/ detected"
			}
		}
	case "chmod":
		hasR, has777, hasRoot := false, false, false
		for _, a := range args {
			if a == "-R" || a == "--recursive" {
				hasR = true
			} else if a == "777" {
				has777 = true
			} else if a == "/" {
				hasRoot = true
			}
		}
		if hasR && has777 && hasRoot {
			return true, "dangerous chmod -R 777 / detected"
		}
	case "chown":
		hasR, hasRoot := false, false
		for _, a := range args {
			if a == "-R" || a == "--recursive" {
				hasR = true
			} else if a == "/" {
				hasRoot = true
			}
		}
		if hasR && hasRoot {
			return true, "dangerous chown -R on / detected"
		}
	default:
		if strings.HasPrefix(lower0, "mkfs") {
			return true, fmt.Sprintf("dangerous filesystem format command %q detected", lower0)
		}
	}
	return false, ""
}

func isDangerousScriptWithDepth(cmd string, depth int) (bool, string) {
	if depth > maxDangerousWrapperDepth {
		return true, "dangerous command wrapper depth exceeded"
	}
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return false, ""
	}
	// Check fork bomb literal.
	compact := strings.ReplaceAll(trimmed, " ", "")
	if strings.Contains(compact, ":(){:|:&};:") {
		return true, "dangerous fork bomb detected"
	}
	segments, hasDevRedir := splitShellSegments(trimmed)
	if hasDevRedir {
		return true, "dangerous redirection to raw block device detected"
	}
	// Check curl/wget piped into a shell (including `| sudo bash`, `| doas sh`, `| env sh`).
	for i := 0; i+1 < len(segments); i++ {
		s0 := stripLeadingShellKeywordsAndEnv(segments[i])
		s1 := unwrapPipeTargetShell(segments[i+1])
		if len(s0) > 0 && s1 != "" {
			c0 := strings.ToLower(execBaseName(s0[0]))
			if c0 == "curl" || c0 == "wget" {
				return true, fmt.Sprintf("dangerous %s | %s remote execution detected", c0, s1)
			}
		}
	}
	// Check here-documents fed to a shell (e.g. `bash <<EOF\n...\nEOF`).
	if ok, reason := checkShellHereDoc(trimmed, depth); ok {
		return true, reason
	}
	if ok, reason := isDangerousWindowsCommand(trimmed); ok {
		return true, reason
	}
	for _, seg := range segments {
		if ok, reason := classifyDangerousArgv(seg, depth); ok {
			return true, reason
		}
	}
	return false, ""
}

// isDangerousWindowsCommand ports codex-rs/shell-command/src/command_safety/windows_dangerous_commands.rs:7-254:
// PowerShell/CMD URL launches (Start-Process/Invoke-Item/start/explorer/mshta/rundll32 url.dll/browsers),
// ShellExecute/Shell.Application, PowerShell force-delete cmdlets (Remove-Item/ri/rm/del/erase/rd/rmdir -Force),
// and CMD force-delete (del /f, erase /f, rd /s /q, rmdir /s /q).
func isDangerousWindowsCommand(cmd string) (bool, string) {
	lower := strings.ToLower(strings.TrimSpace(cmd))
	if lower == "" {
		return false, ""
	}
	hasURL := strings.Contains(lower, "http://") || strings.Contains(lower, "https://") ||
		strings.Contains(lower, "file://") || strings.Contains(lower, "ms-settings:")

	// Split on CMD/PowerShell separators.
	parts := strings.FieldsFunc(lower, func(r rune) bool {
		return r == ';' || r == '&' || r == '|' || r == '\n' || r == '\r'
	})
	for _, seg := range parts {
		toks := strings.Fields(seg)
		if len(toks) == 0 {
			continue
		}
		// Unwrap powershell / pwsh / cmd /c prefixes.
		idx := 0
		for idx < len(toks) {
			base := strings.TrimSuffix(execBaseName(strings.Trim(toks[idx], `"'`)), ".exe")
			if base == "powershell" || base == "pwsh" || base == "cmd" {
				idx++
				for idx < len(toks) {
					a := strings.Trim(toks[idx], `"'`)
					if strings.HasPrefix(a, "-") || strings.HasPrefix(a, "/") {
						idx++
						if a == "-command" || a == "-c" || a == "-encodedcommand" || a == "-e" || a == "-ec" || a == "/c" || a == "/r" || a == "/k" {
							break
						}
						continue
					}
					break
				}
				continue
			}
			break
		}
		if idx >= len(toks) {
			continue
		}
		head := strings.TrimSuffix(execBaseName(strings.Trim(toks[idx], `"'`)), ".exe")
		rest := toks[idx+1:]
		segHasURL := hasURL && (strings.Contains(seg, "http://") || strings.Contains(seg, "https://") || strings.Contains(seg, "file://") || strings.Contains(seg, "ms-settings:"))

		if segHasURL {
			switch head {
			case "start-process", "start", "saps", "invoke-item", "ii", "explorer", "mshta",
				"chrome", "msedge", "firefox", "brave", "opera", "vivaldi", "iexplore":
				return true, fmt.Sprintf("dangerous Windows URL launch via %s detected", head)
			case "rundll32":
				if strings.Contains(seg, "url.dll,fileprotocolhandler") {
					return true, "dangerous Windows rundll32 url.dll URL launch detected"
				}
			}
			if strings.Contains(seg, "shellexecute") || strings.Contains(seg, "shell.application") {
				return true, "dangerous Windows ShellExecute URL launch detected"
			}
		}

		// PowerShell force-delete cmdlets (windows_dangerous_commands.rs:291-356).
		switch head {
		case "remove-item", "ri", "rm", "del", "erase", "rd", "rmdir":
			hasForce := false
			hasRecurse := false
			hasQuiet := false
			for _, r := range rest {
				a := strings.Trim(r, `"'`)
				if a == "-force" || a == "-fo" || a == "/f" {
					hasForce = true
				}
				if a == "-recurse" || a == "/s" {
					hasRecurse = true
				}
				if a == "/q" {
					hasQuiet = true
				}
			}
			if hasForce {
				return true, fmt.Sprintf("dangerous Windows force-delete via %s detected", head)
			}
			if (head == "rd" || head == "rmdir") && hasRecurse && hasQuiet {
				return true, fmt.Sprintf("dangerous Windows recursive delete via %s /s /q detected", head)
			}
		}
	}
	return false, ""
}

func unwrapPipeTargetShell(seg []string) string {
	argv := stripLeadingShellKeywordsAndEnv(seg)
	for depth := 0; depth < maxDangerousWrapperDepth && len(argv) > 0; depth++ {
		c := strings.ToLower(execBaseName(argv[0]))
		switch c {
		case "sh", "bash", "zsh", "dash":
			return c
		case "sudo", "doas", "env", "command", "builtin", "exec", "nohup", "time", "nice":
			idx := 1
			for idx < len(argv) && (strings.HasPrefix(argv[idx], "-") || (c == "env" && strings.Contains(argv[idx], "="))) {
				idx++
			}
			argv = argv[idx:]
		default:
			return ""
		}
	}
	return ""
}

func checkShellHereDoc(cmd string, depth int) (bool, string) {
	nl := strings.IndexByte(cmd, '\n')
	if nl < 0 {
		return false, ""
	}
	firstLine := cmd[:nl]
	idx := strings.Index(firstLine, "<<")
	if idx < 0 || (idx+2 < len(firstLine) && firstLine[idx+2] == '<') {
		return false, ""
	}
	before := strings.Fields(firstLine[:idx])
	if len(before) == 0 {
		return false, ""
	}
	shellName := strings.ToLower(execBaseName(before[len(before)-1]))
	if shellName != "sh" && shellName != "bash" && shellName != "zsh" && shellName != "dash" {
		return false, ""
	}
	body := cmd[nl+1:]
	return isDangerousScriptWithDepth(body, depth+1)
}

// IsDangerousCommand reports whether a shell command matches known destructive
// or remote-code-execution rules using structured shell tokenization.
func IsDangerousCommand(cmd string) (bool, string) {
	return isDangerousScriptWithDepth(cmd, 0)
}

func skipGitGlobalFlags(args []string) int {
	idx := 0
	for idx < len(args) && strings.HasPrefix(args[idx], "-") {
		switch args[idx] {
		case "-C", "--git-dir", "--work-tree", "-c", "--config-env", "--namespace", "--super-prefix":
			idx += 2
			continue
		}
		idx++
	}
	return idx
}

// IsReadOnlyCommand checks whether a shell command is strictly read-only
// (safe to auto-approve under read-only / untrusted without prompting).
func IsReadOnlyCommand(cmd string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return true
	}
	// Reject shell metacharacters, chaining, pipes, command substitution, and redirections.
	if strings.ContainsAny(trimmed, ">|;&`\n\r") || strings.Contains(trimmed, "$(") {
		return false
	}
	segments, hasDevRedir := splitShellSegments(trimmed)
	if hasDevRedir || len(segments) != 1 {
		return false
	}
	fields := segments[0]
	if len(fields) == 0 {
		return true
	}
	head := execBaseName(fields[0])
	args := fields[1:]
	switch head {
	case "ls", "pwd", "cat", "head", "tail", "wc", "stat", "file", "which", "echo", "printf", "printenv", "date", "uname", "id", "whoami", "grep", "tree":
		return true
	case "rg":
		// rg --pre / --pre-glob / --search-zip can execute arbitrary commands.
		for _, f := range args {
			if f == "--pre" || strings.HasPrefix(f, "--pre=") || f == "--pre-glob" || strings.HasPrefix(f, "--pre-glob=") || strings.HasPrefix(f, "--pre{") {
				return false
			}
		}
		return true
	case "fd":
		// fd -x / -X / --exec / --exec-batch executes arbitrary commands.
		for _, f := range args {
			if f == "-x" || f == "-X" || f == "--exec" || f == "--exec-batch" || strings.HasPrefix(f, "--exec=") || strings.HasPrefix(f, "--exec-batch=") {
				return false
			}
		}
		return true
	case "find":
		for _, f := range args {
			switch f {
			case "-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls":
				return false
			}
		}
		return true
	case "sed":
		// sed is only read-only when NOT editing in-place (-i / --in-place) and not writing files.
		for _, f := range args {
			if f == "-i" || strings.HasPrefix(f, "-i") || f == "--in-place" || strings.HasPrefix(f, "--in-place=") {
				return false
			}
		}
		return true
	case "git":
		if len(args) == 0 {
			return true
		}
		// Reject git -c / --config-env which can override core.fsmonitor/core.pager/diff.external.
		for _, a := range args {
			if a == "-c" || strings.HasPrefix(a, "-c") || a == "--config-env" || strings.HasPrefix(a, "--config-env=") {
				return false
			}
		}
		idx := skipGitGlobalFlags(args)
		if idx >= len(args) {
			return true
		}
		sub := args[idx]
		subArgs := args[idx+1:]
		switch sub {
		case "status", "diff", "log", "show", "rev-parse", "ls-files", "blame", "grep":
			return true
		case "branch":
			for _, a := range subArgs {
				switch a {
				case "-d", "-D", "-m", "-M", "-c", "-C", "--delete", "--move", "--copy", "--set-upstream-to", "--unset-upstream", "-u", "-f", "--force":
					return false
				}
				if !strings.HasPrefix(a, "-") {
					return false
				}
			}
			return true
		}
	}
	return false
}

// EvaluateShellCommand evaluates a shell command against approvalPolicy and sandboxMode.
func EvaluateShellCommand(policy ApprovalPolicy, sandbox SandboxMode, cmd string) PolicyVerdict {
	dangerous, dangerReason := IsDangerousCommand(cmd)
	readOnly := !dangerous && IsReadOnlyCommand(cmd)
	mutating := !readOnly

	// Read-only sandbox forbids mutating or dangerous shell commands.
	if sandbox == SandboxReadOnly && (dangerous || mutating) {
		reason := "sandbox mode 'read-only' forbids mutating shell commands"
		if dangerous {
			reason = fmt.Sprintf("sandbox mode 'read-only' blocks command: %s", dangerReason)
		}
		return PolicyVerdict{
			Decision:  DecisionDeny,
			Reason:    reason,
			Dangerous: dangerous,
			Mutating:  mutating,
		}
	}

	if dangerous {
		// Upstream exec_policy.rs:897-904 forbids dangerous commands under
		// approval_policy = never regardless of sandbox mode (even danger-full-access).
		if policy == ApprovalNever {
			return PolicyVerdict{
				Decision:  DecisionDeny,
				Reason:    fmt.Sprintf("blocked under %s sandbox: %s", sandbox, dangerReason),
				Dangerous: true,
				Mutating:  true,
			}
		}
		return PolicyVerdict{
			Decision:  DecisionPrompt,
			Reason:    dangerReason,
			Dangerous: true,
			Mutating:  true,
		}
	}

	switch policy {
	case ApprovalNever:
		if !readOnly && sandbox != SandboxDangerFullAccess && !HasOSSandbox() {
			return PolicyVerdict{
				Decision: DecisionDeny,
				Reason:   fmt.Sprintf("sandbox mode '%s' has no OS sandbox on this host; mutating commands are denied under approval_policy 'never'", sandbox),
				Mutating: true,
			}
		}
		return PolicyVerdict{Decision: DecisionAllow, Mutating: mutating}
	case ApprovalOnFailure, ApprovalOnRequest:
		if readOnly {
			return PolicyVerdict{Decision: DecisionAllow, Mutating: false}
		}
		if sandbox == SandboxDangerFullAccess {
			return PolicyVerdict{Decision: DecisionAllow, Mutating: true}
		}
		if sandbox == SandboxWorkspaceWrite && HasOSSandbox() {
			return PolicyVerdict{Decision: DecisionAllow, Mutating: true}
		}
		reason := fmt.Sprintf("mutating command requires approval under '%s'", policy)
		if sandbox == SandboxWorkspaceWrite && !HasOSSandbox() {
			reason = "no OS sandbox available on this host; mutating command requires approval"
		}
		return PolicyVerdict{
			Decision: DecisionPrompt,
			Reason:   reason,
			Mutating: true,
		}
	case ApprovalUntrusted:
		// Upstream codex-rs/core/src/exec_policy.rs:913-917 prompts for EVERY
		// command under AskForApproval::UnlessTrusted unless explicitly allowed
		// by an execpolicy rule (no hardcoded read-only bypass under untrusted).
		return PolicyVerdict{
			Decision: DecisionPrompt,
			Reason:   "untrusted approval policy requires confirmation for commands without an allow rule",
			Mutating: mutating,
		}
	default:
		return PolicyVerdict{Decision: DecisionAllow, Mutating: mutating}
	}
}

// EvaluateToolCall evaluates any PiG/Codex tool call against policy + sandbox.
// When workspaceRoot is empty, patch target containment checks fall back to
// sandbox-mode-only evaluation.
func EvaluateToolCall(policy ApprovalPolicy, sandbox SandboxMode, toolName string, input map[string]any) PolicyVerdict {
	return EvaluateToolCallInRoot(policy, sandbox, "", toolName, input)
}

// EvaluateToolCallInRoot evaluates any PiG/Codex tool call against policy + sandbox
// with workspaceRoot for apply_patch target containment (mirroring upstream
// codex-rs/core/src/safety.rs:assess_patch_safety).
func EvaluateToolCallInRoot(policy ApprovalPolicy, sandbox SandboxMode, workspaceRoot, toolName string, input map[string]any) PolicyVerdict {
	switch toolName {
	case "shell_command", "exec_command", "bash", "exec":
		cmd := stringParam(input, "command")
		if cmd == "" {
			cmd = stringParam(input, "cmd")
		}
		return EvaluateShellCommand(policy, sandbox, cmd)

	case "write_stdin":
		if chars := stringParam(input, "chars"); chars != "" {
			if sandbox == SandboxReadOnly {
				return PolicyVerdict{
					Decision: DecisionDeny,
					Reason:   "sandbox mode 'read-only' forbids sending stdin input to exec sessions",
					Mutating: true,
				}
			}
		}
		return PolicyVerdict{Decision: DecisionAllow, Mutating: false}

	case "apply_patch":
		return evaluateApplyPatch(policy, sandbox, workspaceRoot, input)

	case "edit", "write":
		if sandbox == SandboxReadOnly {
			return PolicyVerdict{
				Decision: DecisionDeny,
				Reason:   fmt.Sprintf("sandbox mode 'read-only' forbids %s", toolName),
				Mutating: true,
			}
		}
		if policy == ApprovalUntrusted {
			return PolicyVerdict{
				Decision: DecisionPrompt,
				Reason:   fmt.Sprintf("approval policy 'untrusted' requires confirmation for %s", toolName),
				Mutating: true,
			}
		}
		return PolicyVerdict{Decision: DecisionAllow, Mutating: true}

	case "view_image", "read", "grep", "glob", "update_plan", "request_user_input":
		return PolicyVerdict{Decision: DecisionAllow, Mutating: false}

	default:
		if policy == ApprovalUntrusted {
			return PolicyVerdict{
				Decision: DecisionPrompt,
				Reason:   fmt.Sprintf("approval policy 'untrusted' requires confirmation for tool %q", toolName),
			}
		}
		return PolicyVerdict{Decision: DecisionAllow}
	}
}

// evaluateApplyPatch mirrors upstream codex-rs/core/src/safety.rs:assess_patch_safety.
func evaluateApplyPatch(policy ApprovalPolicy, sandbox SandboxMode, workspaceRoot string, input map[string]any) PolicyVerdict {
	// Upstream safety.rs:85-87: UnlessTrusted always asks the user before checking writable paths.
	if policy == ApprovalUntrusted {
		return PolicyVerdict{
			Decision: DecisionPrompt,
			Reason:   "approval policy 'untrusted' requires confirmation for apply_patch",
			Mutating: true,
		}
	}

	// Upstream safety.rs:106-112: auto-approve iff all patch targets are within writable
	// paths (and not under protected root metadata) AND either full-access (Disabled) or
	// an OS sandbox is available.
	constrained := false
	switch sandbox {
	case SandboxDangerFullAccess:
		constrained = true
	case SandboxReadOnly:
		constrained = false
	case SandboxWorkspaceWrite:
		if HasOSSandbox() {
			constrained = isPatchConstrainedToWorkspace(workspaceRoot, input)
		}
	}

	if constrained {
		return PolicyVerdict{Decision: DecisionAllow, Mutating: true}
	}
	if policy == ApprovalNever {
		reason := "writing outside of the project; rejected by user approval settings"
		if sandbox == SandboxReadOnly {
			reason = "writing is blocked by read-only sandbox; rejected by user approval settings"
		}
		return PolicyVerdict{
			Decision: DecisionDeny,
			Reason:   reason,
			Mutating: true,
		}
	}
	reason := "apply_patch targets a path outside writable roots or without OS sandbox"
	if sandbox == SandboxReadOnly {
		reason = "sandbox mode 'read-only' requires approval for apply_patch"
	}
	return PolicyVerdict{
		Decision: DecisionPrompt,
		Reason:   reason,
		Mutating: true,
	}
}

func isPatchConstrainedToWorkspace(workspaceRoot string, input map[string]any) bool {
	patchText := stringParam(input, "input")
	if strings.TrimSpace(patchText) == "" {
		patchText = stringParam(input, "patch")
	}
	if strings.TrimSpace(workspaceRoot) == "" || strings.TrimSpace(patchText) == "" {
		return true
	}
	paths, err := ExtractPatchTargetPaths(workspaceRoot, patchText)
	if err != nil {
		return false
	}
	absRoot := normalizeSandboxPath(workspaceRoot)
	for _, p := range paths {
		if isUnderProtectedRootMetadata(absRoot, p) {
			return false
		}
	}
	return true
}

func isUnderProtectedRootMetadata(absRoot, targetPath string) bool {
	if absRoot == "" {
		return false
	}
	for _, name := range protectedMetadataNames {
		meta := filepath.Join(absRoot, name)
		if targetPath == meta || strings.HasPrefix(targetPath, meta+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// enforcePolicyOnContext applies a PolicyVerdict during EventToolCall or tool execution.
// Returns (blocked, reason).
func enforcePolicyOnContext(ctx sdk.Context, toolName string, verdict PolicyVerdict, detail string) (bool, string) {
	switch verdict.Decision {
	case DecisionAllow:
		return false, ""
	case DecisionDeny:
		return true, verdict.Reason
	case DecisionPrompt:
		if !ctx.HasUI() {
			return true, fmt.Sprintf("approval required for %s (%s), but no interactive UI is available", toolName, verdict.Reason)
		}
		body := verdict.Reason
		if trimmed := strings.TrimSpace(detail); trimmed != "" {
			if len(trimmed) > 300 {
				trimmed = trimmed[:300] + "..."
			}
			body = fmt.Sprintf("%s\n\n%s", trimmed, verdict.Reason)
		}
		confirmed, err := ctx.Confirm(
			fmt.Sprintf("Approve %s?", toolName),
			body,
		)
		if err != nil {
			return true, fmt.Sprintf("approval dialog failed: %v", err)
		}
		if b, ok := confirmed.(bool); ok && b {
			return false, ""
		}
		return true, fmt.Sprintf("user denied %s (%s)", toolName, verdict.Reason)
	default:
		return false, ""
	}
}

func summarizeToolCallDetail(toolName string, input map[string]any) string {
	switch toolName {
	case "shell_command", "exec_command", "bash", "exec":
		cmd := stringParam(input, "command")
		if cmd == "" {
			cmd = stringParam(input, "cmd")
		}
		if cmd != "" {
			return "Command: " + cmd
		}
	case "apply_patch":
		patchText := stringParam(input, "input")
		if patchText == "" {
			patchText = stringParam(input, "patch")
		}
		if hunks, err := ParsePatch(patchText); err == nil && len(hunks) > 0 {
			parts := make([]string, 0, len(hunks))
			for _, h := range hunks {
				switch h.Kind {
				case HunkAdd:
					parts = append(parts, "A "+h.Path)
				case HunkDelete:
					parts = append(parts, "D "+h.Path)
				case HunkUpdate:
					if h.MovePath != "" {
						parts = append(parts, "R "+h.Path+" -> "+h.MovePath)
					} else {
						parts = append(parts, "M "+h.Path)
					}
				}
			}
			return "Patch: " + strings.Join(parts, ", ")
		}
	case "write_stdin":
		if chars := stringParam(input, "chars"); chars != "" {
			return fmt.Sprintf("Stdin: %q", chars)
		}
	default:
		if p := stringParam(input, "path"); p != "" {
			return "Path: " + p
		}
	}
	return ""
}

func stringParam(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func PermissionsLabel(policy ApprovalPolicy, sandbox SandboxMode) string {
	switch {
	case sandbox == SandboxReadOnly:
		return "read-only"
	case sandbox == SandboxDangerFullAccess && policy == ApprovalNever:
		return "full-access"
	case sandbox == SandboxWorkspaceWrite && policy == ApprovalNever:
		return "full-auto"
	default:
		return fmt.Sprintf("%s / %s", sandbox, policy)
	}
}
