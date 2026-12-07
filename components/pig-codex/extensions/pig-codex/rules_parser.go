package pigcodex

import (
	"fmt"
	"os"
	"strings"
)

// ExecRuleDecision mirrors codex-rs/execpolicy-rules/src/decision.rs:9-29.
// Ordered from least restrictive to most restrictive so multiple matching rules
// combine via max(decisions) (codex-rs/execpolicy-rules/src/policy.rs:585-589).
type ExecRuleDecision int

const (
	ExecRuleNone ExecRuleDecision = iota
	ExecRuleAllow
	ExecRulePrompt
	ExecRuleForbidden
)

// ExecPatternToken matches either a single literal or one of several alternatives
// (codex-rs/execpolicy-rules/src/rule.rs:23-26).
type ExecPatternToken struct {
	Alts []string
}

func (t ExecPatternToken) matches(tok string, canonical bool) bool {
	for _, alt := range t.Alts {
		if canonical {
			if strings.EqualFold(alt, tok) {
				return true
			}
		} else if alt == tok {
			return true
		}
	}
	return false
}

// ExecPrefixRule represents one parsed Starlark `prefix_rule(...)` entry
// (codex-rs/execpolicy/src/parser.rs:334-396).
type ExecPrefixRule struct {
	Pattern           []ExecPatternToken
	Decision          ExecRuleDecision
	Justification     string
	CanonicalMatching bool
	MatchExamples     [][]string
	NotMatchExamples  [][]string
}

func (r ExecPrefixRule) matches(argv []string) bool {
	if len(r.Pattern) == 0 || len(argv) < len(r.Pattern) {
		return false
	}
	for i, pt := range r.Pattern {
		if !pt.matches(argv[i], r.CanonicalMatching) {
			return false
		}
	}
	return true
}

// ExecPolicyRuleSet holds all rules parsed from .rules files.
// If any file fails to parse (syntax error, invalid decision, failed match/not_match
// validation, or unsupported construct), ParseErrors is non-empty and Evaluate
// fails closed (returns ExecRulePrompt rather than silently allowing).
type ExecPolicyRuleSet struct {
	Rules       []ExecPrefixRule
	ParseErrors []string
}

// ParseExecPolicyRules parses a Codex Starlark `.rules` file supporting:
//   - `prefix_rule(pattern=[...], decision="allow"|"prompt"|"forbidden",
//     match=[...], not_match=[...], justification="...", canonical_matching=True|False)`
//   - pattern token alternatives (`["git", ["pull", "fetch"]]`)
//   - multiline statements, `#` comments, `network_rule(...)`, `host_executable(...)`
//   - validation of `match` and `not_match` examples (parser.rs:135-154)
//
// Any unparseable statement or failed example validation returns an error rather
// than silently skipping a rule that might have been `forbidden` or `prompt`.
func ParseExecPolicyRules(src string) (*ExecPolicyRuleSet, error) {
	rs := &ExecPolicyRuleSet{}
	stmts, err := splitStarlarkTopLevelStatements(src)
	if err != nil {
		rs.ParseErrors = append(rs.ParseErrors, err.Error())
		return rs, err
	}
	for _, stmt := range stmts {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" {
			continue
		}
		switch {
		case strings.HasPrefix(stmt, "prefix_rule("):
			rule, err := parsePrefixRuleCall(stmt)
			if err != nil {
				rs.ParseErrors = append(rs.ParseErrors, err.Error())
				return rs, err
			}
			// Validate match / not_match examples against this rule (parser.rs:147-150).
			for _, ex := range rule.NotMatchExamples {
				if rule.matches(ex) {
					ve := fmt.Errorf("not_match example %q unexpectedly matched rule", strings.Join(ex, " "))
					rs.ParseErrors = append(rs.ParseErrors, ve.Error())
					return rs, ve
				}
			}
			for _, ex := range rule.MatchExamples {
				if !rule.matches(ex) {
					ve := fmt.Errorf("match example %q did not match rule", strings.Join(ex, " "))
					rs.ParseErrors = append(rs.ParseErrors, ve.Error())
					return rs, ve
				}
			}
			rs.Rules = append(rs.Rules, rule)
		case strings.HasPrefix(stmt, "network_rule("), strings.HasPrefix(stmt, "host_executable("):
			// Recognized non-prefix builtins: verify balanced parens, no prefix effect.
			if !strings.HasSuffix(stmt, ")") {
				pe := fmt.Errorf("unterminated rule call: %s", stmt)
				rs.ParseErrors = append(rs.ParseErrors, pe.Error())
				return rs, pe
			}
		default:
			pe := fmt.Errorf("unsupported or invalid execpolicy rule statement: %q", stmt)
			rs.ParseErrors = append(rs.ParseErrors, pe.Error())
			return rs, pe
		}
	}
	return rs, nil
}

// Evaluate checks all parsed plain command segments of cmd against the rule set,
// returning the strictest matching decision (Forbidden > Prompt > Allow > None)
// per codex-rs/execpolicy-rules/src/policy.rs:357-380,585-589.
// When ParseErrors is non-empty, fail closed to ExecRulePrompt so a broken
// forbidden/prompt rule file can never weaken security.
func (rs *ExecPolicyRuleSet) Evaluate(cmd string) (ExecRuleDecision, string) {
	if rs == nil {
		return ExecRuleNone, ""
	}
	if len(rs.ParseErrors) > 0 {
		return ExecRulePrompt, "execpolicy rules file failed to parse (fail-closed): " + rs.ParseErrors[0]
	}
	if len(rs.Rules) == 0 {
		return ExecRuleNone, ""
	}
	segments := splitShellSegmentsForPrefixCheck(cmd)
	if len(segments) == 0 {
		return ExecRuleNone, ""
	}
	overall := ExecRuleNone
	var overallJust string
	allMatchedAllow := true
	for _, seg := range segments {
		segDecision := ExecRuleNone
		var segJust string
		for _, r := range rs.Rules {
			if r.matches(seg) {
				if r.Decision > segDecision {
					segDecision = r.Decision
					segJust = r.Justification
				}
			}
		}
		if segDecision == ExecRuleNone {
			allMatchedAllow = false
			continue
		}
		if segDecision > overall {
			overall = segDecision
			overallJust = segJust
		}
		if segDecision != ExecRuleAllow {
			allMatchedAllow = false
		}
	}
	if overall == ExecRuleAllow && !allMatchedAllow {
		// In multi-segment commands, an allow rule on one segment does NOT allow
		// an unmatched second segment (codex-rs/core/src/exec_policy.rs:495-509).
		return ExecRuleNone, ""
	}
	return overall, overallJust
}

func (rs *ExecPolicyRuleSet) Merge(other *ExecPolicyRuleSet) {
	if rs == nil || other == nil {
		return
	}
	rs.Rules = append(rs.Rules, other.Rules...)
	rs.ParseErrors = append(rs.ParseErrors, other.ParseErrors...)
}

func loadExecPolicyFile(path string) (*ExecPolicyRuleSet, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &ExecPolicyRuleSet{}, nil
		}
		return &ExecPolicyRuleSet{ParseErrors: []string{err.Error()}}, err
	}
	return ParseExecPolicyRules(string(raw))
}

func splitStarlarkTopLevelStatements(src string) ([]string, error) {
	var stmts []string
	var cur strings.Builder
	depth := 0
	inStr := byte(0)
	escaped := false
	inComment := false

	for i := 0; i < len(src); i++ {
		ch := src[i]
		if inComment {
			if ch == '\n' {
				inComment = false
				if depth == 0 && strings.TrimSpace(cur.String()) != "" {
					stmts = append(stmts, strings.TrimSpace(cur.String()))
					cur.Reset()
				}
			}
			continue
		}
		if inStr != 0 {
			cur.WriteByte(ch)
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == inStr {
				inStr = 0
			}
			continue
		}
		switch ch {
		case '#':
			inComment = true
		case '"', '\'':
			inStr = ch
			cur.WriteByte(ch)
		case '(', '[', '{':
			depth++
			cur.WriteByte(ch)
		case ')', ']', '}':
			depth--
			if depth < 0 {
				return nil, fmt.Errorf("unexpected closing delimiter %q", ch)
			}
			cur.WriteByte(ch)
			if depth == 0 {
				stmts = append(stmts, strings.TrimSpace(cur.String()))
				cur.Reset()
			}
		case '\n', ';':
			if depth == 0 {
				if s := strings.TrimSpace(cur.String()); s != "" {
					stmts = append(stmts, s)
					cur.Reset()
				}
			} else {
				cur.WriteByte(' ')
			}
		default:
			cur.WriteByte(ch)
		}
	}
	if inStr != 0 {
		return nil, fmt.Errorf("unterminated string literal")
	}
	if depth != 0 {
		return nil, fmt.Errorf("unterminated delimiter (depth %d)", depth)
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		stmts = append(stmts, s)
	}
	return stmts, nil
}

func parsePrefixRuleCall(stmt string) (ExecPrefixRule, error) {
	if !strings.HasPrefix(stmt, "prefix_rule(") || !strings.HasSuffix(stmt, ")") {
		return ExecPrefixRule{}, fmt.Errorf("malformed prefix_rule call: %s", stmt)
	}
	inner := strings.TrimSpace(stmt[len("prefix_rule(") : len(stmt)-1])
	args, err := splitStarlarkArgs(inner)
	if err != nil {
		return ExecPrefixRule{}, err
	}
	rule := ExecPrefixRule{Decision: ExecRuleAllow} // default decision is allow (parser.rs:345)
	hasPattern := false
	for _, arg := range args {
		eq := findTopLevelEq(arg)
		if eq < 0 {
			return ExecPrefixRule{}, fmt.Errorf("expected keyword argument in prefix_rule, got %q", arg)
		}
		key := strings.TrimSpace(arg[:eq])
		val := strings.TrimSpace(arg[eq+1:])
		switch key {
		case "pattern":
			toks, err := parseStarlarkPattern(val)
			if err != nil {
				return ExecPrefixRule{}, err
			}
			rule.Pattern = toks
			hasPattern = true
		case "decision":
			s, err := parseStarlarkString(val)
			if err != nil {
				return ExecPrefixRule{}, fmt.Errorf("invalid decision: %w", err)
			}
			switch s {
			case "allow":
				rule.Decision = ExecRuleAllow
			case "prompt":
				rule.Decision = ExecRulePrompt
			case "forbidden":
				rule.Decision = ExecRuleForbidden
			default:
				return ExecPrefixRule{}, fmt.Errorf("invalid decision %q", s)
			}
		case "justification":
			s, err := parseStarlarkString(val)
			if err != nil {
				return ExecPrefixRule{}, fmt.Errorf("invalid justification: %w", err)
			}
			if strings.TrimSpace(s) == "" {
				return ExecPrefixRule{}, fmt.Errorf("justification cannot be empty")
			}
			rule.Justification = s
		case "canonical_matching":
			switch val {
			case "True", "true":
				rule.CanonicalMatching = true
			case "False", "false":
				rule.CanonicalMatching = false
			default:
				return ExecPrefixRule{}, fmt.Errorf("invalid canonical_matching %q", val)
			}
		case "match":
			exs, err := parseStarlarkExamples(val)
			if err != nil {
				return ExecPrefixRule{}, fmt.Errorf("invalid match examples: %w", err)
			}
			rule.MatchExamples = exs
		case "not_match":
			exs, err := parseStarlarkExamples(val)
			if err != nil {
				return ExecPrefixRule{}, fmt.Errorf("invalid not_match examples: %w", err)
			}
			rule.NotMatchExamples = exs
		default:
			return ExecPrefixRule{}, fmt.Errorf("unknown prefix_rule parameter %q", key)
		}
	}
	if !hasPattern || len(rule.Pattern) == 0 {
		return ExecPrefixRule{}, fmt.Errorf("prefix_rule requires non-empty pattern")
	}
	return rule, nil
}

func splitStarlarkArgs(s string) ([]string, error) {
	var parts []string
	var cur strings.Builder
	depth := 0
	inStr := byte(0)
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inStr != 0 {
			cur.WriteByte(ch)
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == inStr {
				inStr = 0
			}
			continue
		}
		switch ch {
		case '"', '\'':
			inStr = ch
			cur.WriteByte(ch)
		case '(', '[', '{':
			depth++
			cur.WriteByte(ch)
		case ')', ']', '}':
			depth--
			if depth < 0 {
				return nil, fmt.Errorf("unbalanced closing %q", ch)
			}
			cur.WriteByte(ch)
		case ',':
			if depth == 0 {
				if t := strings.TrimSpace(cur.String()); t != "" {
					parts = append(parts, t)
				}
				cur.Reset()
			} else {
				cur.WriteByte(ch)
			}
		default:
			cur.WriteByte(ch)
		}
	}
	if inStr != 0 || depth != 0 {
		return nil, fmt.Errorf("unterminated expression in args")
	}
	if t := strings.TrimSpace(cur.String()); t != "" {
		parts = append(parts, t)
	}
	return parts, nil
}

func findTopLevelEq(s string) int {
	inStr := byte(0)
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inStr != 0 {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == inStr {
				inStr = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inStr = ch
		} else if ch == '=' {
			return i
		}
	}
	return -1
}

func parseStarlarkString(val string) (string, error) {
	val = strings.TrimSpace(val)
	if len(val) < 2 {
		return "", fmt.Errorf("expected string literal, got %q", val)
	}
	q := val[0]
	if (q != '"' && q != '\'') || val[len(val)-1] != q {
		return "", fmt.Errorf("expected quoted string, got %q", val)
	}
	inner := val[1 : len(val)-1]
	var b strings.Builder
	for i := 0; i < len(inner); i++ {
		if inner[i] == '\\' && i+1 < len(inner) {
			i++
			switch inner[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case '\\', '"', '\'':
				b.WriteByte(inner[i])
			default:
				b.WriteByte('\\')
				b.WriteByte(inner[i])
			}
		} else {
			b.WriteByte(inner[i])
		}
	}
	return b.String(), nil
}

func parseStarlarkPattern(val string) ([]ExecPatternToken, error) {
	val = strings.TrimSpace(val)
	if !strings.HasPrefix(val, "[") || !strings.HasSuffix(val, "]") {
		return nil, fmt.Errorf("pattern must be a list, got %q", val)
	}
	items, err := splitStarlarkArgs(strings.TrimSpace(val[1 : len(val)-1]))
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("pattern cannot be empty")
	}
	var out []ExecPatternToken
	for _, it := range items {
		it = strings.TrimSpace(it)
		if strings.HasPrefix(it, "[") && strings.HasSuffix(it, "]") {
			subItems, err := splitStarlarkArgs(strings.TrimSpace(it[1 : len(it)-1]))
			if err != nil {
				return nil, err
			}
			if len(subItems) == 0 {
				return nil, fmt.Errorf("pattern alternatives cannot be empty")
			}
			var alts []string
			for _, si := range subItems {
				s, err := parseStarlarkString(si)
				if err != nil {
					return nil, fmt.Errorf("pattern alternative must be a string: %w", err)
				}
				alts = append(alts, s)
			}
			out = append(out, ExecPatternToken{Alts: alts})
		} else {
			s, err := parseStarlarkString(it)
			if err != nil {
				return nil, fmt.Errorf("pattern element must be a string or list of strings: %w", err)
			}
			out = append(out, ExecPatternToken{Alts: []string{s}})
		}
	}
	return out, nil
}

func parseStarlarkExamples(val string) ([][]string, error) {
	val = strings.TrimSpace(val)
	if !strings.HasPrefix(val, "[") || !strings.HasSuffix(val, "]") {
		return nil, fmt.Errorf("examples must be a list, got %q", val)
	}
	items, err := splitStarlarkArgs(strings.TrimSpace(val[1 : len(val)-1]))
	if err != nil {
		return nil, err
	}
	var out [][]string
	for _, it := range items {
		it = strings.TrimSpace(it)
		if strings.HasPrefix(it, "[") && strings.HasSuffix(it, "]") {
			subItems, err := splitStarlarkArgs(strings.TrimSpace(it[1 : len(it)-1]))
			if err != nil {
				return nil, err
			}
			if len(subItems) == 0 {
				return nil, fmt.Errorf("example list cannot be empty")
			}
			var toks []string
			for _, si := range subItems {
				s, err := parseStarlarkString(si)
				if err != nil {
					return nil, err
				}
				toks = append(toks, s)
			}
			out = append(out, toks)
		} else {
			s, err := parseStarlarkString(it)
			if err != nil {
				return nil, err
			}
			segs := splitShellSegmentsForPrefixCheck(s)
			if len(segs) != 1 || len(segs[0]) == 0 {
				return nil, fmt.Errorf("invalid example string %q", s)
			}
			out = append(out, segs[0])
		}
	}
	return out, nil
}
