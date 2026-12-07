package pigcodex

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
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

func (d ExecRuleDecision) String() string {
	switch d {
	case ExecRuleAllow:
		return "allow"
	case ExecRulePrompt:
		return "prompt"
	case ExecRuleForbidden:
		return "forbidden"
	default:
		return "none"
	}
}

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

// ExecNetworkRule represents one parsed `network_rule(...)` entry
// (codex-rs/execpolicy/src/parser.rs:398-423).
type ExecNetworkRule struct {
	Host          string
	Protocol      string
	Decision      ExecRuleDecision
	Justification string
}

// ExecPolicyRuleSet holds all rules parsed from Starlark `.rules` files.
// If any file fails to parse or validate, ParseErrors is non-empty and Evaluate
// fails closed (returns ExecRulePrompt rather than silently allowing).
type ExecPolicyRuleSet struct {
	Rules           []ExecPrefixRule
	NetworkRules    []ExecNetworkRule
	HostExecutables map[string][]string // bare name -> allowed absolute paths
	ParseErrors     []string
}

// starlarkMaxSteps bounds Starlark execution so a malicious or looping `.rules`
// file cannot hang the agent.
const starlarkMaxSteps = 100_000

// ParseExecPolicyRules evaluates a Codex Starlark `.rules` program using
// `go.starlark.net/starlark` with `prefix_rule`, `network_rule`, and
// `host_executable` builtins matching codex-rs/execpolicy/src/parser.rs:55-461.
// No `load`, file I/O, or network access is exposed; execution is bounded by
// starlarkMaxSteps.
func ParseExecPolicyRules(src string) (*ExecPolicyRuleSet, error) {
	return ParseExecPolicyRulesNamed("<rules>", src)
}

func ParseExecPolicyRulesNamed(filename, src string) (*ExecPolicyRuleSet, error) {
	rs := &ExecPolicyRuleSet{
		HostExecutables: map[string][]string{},
	}
	type pendingValidation struct {
		rule       ExecPrefixRule
		matches    [][]string
		notMatches [][]string
	}
	var pending []pendingValidation

	prefixRuleFn := starlark.NewBuiltin("prefix_rule", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var (
			patternVal           starlark.Value
			decisionVal          starlark.Value
			matchVal             starlark.Value
			notMatchVal          starlark.Value
			justificationVal     starlark.Value
			canonicalMatchingVal starlark.Value
		)
		if err := starlark.UnpackArgs("prefix_rule", args, kwargs,
			"pattern", &patternVal,
			"decision?", &decisionVal,
			"match?", &matchVal,
			"not_match?", &notMatchVal,
			"justification?", &justificationVal,
			"canonical_matching?", &canonicalMatchingVal,
		); err != nil {
			return nil, err
		}

		dec := ExecRuleAllow // parser.rs:345
		if decisionVal != nil && decisionVal != starlark.None {
			s, ok := starlark.AsString(decisionVal)
			if !ok {
				return nil, fmt.Errorf("decision must be a string (got %s)", decisionVal.Type())
			}
			switch s {
			case "allow":
				dec = ExecRuleAllow
			case "prompt":
				dec = ExecRulePrompt
			case "forbidden":
				dec = ExecRuleForbidden
			default:
				return nil, fmt.Errorf("invalid decision %q", s)
			}
		}

		justification := ""
		if justificationVal != nil && justificationVal != starlark.None {
			s, ok := starlark.AsString(justificationVal)
			if !ok {
				return nil, fmt.Errorf("justification must be a string (got %s)", justificationVal.Type())
			}
			if strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("justification cannot be empty")
			}
			justification = s
		}

		canonical := false
		if canonicalMatchingVal != nil && canonicalMatchingVal != starlark.None {
			b, ok := canonicalMatchingVal.(starlark.Bool)
			if !ok {
				return nil, fmt.Errorf("canonical_matching must be a bool (got %s)", canonicalMatchingVal.Type())
			}
			canonical = bool(b)
		}

		patTokens, err := unpackStarlarkPattern(patternVal)
		if err != nil {
			return nil, err
		}

		var matches, notMatches [][]string
		if matchVal != nil && matchVal != starlark.None {
			matches, err = unpackStarlarkExamples(matchVal)
			if err != nil {
				return nil, err
			}
		}
		if notMatchVal != nil && notMatchVal != starlark.None {
			notMatches, err = unpackStarlarkExamples(notMatchVal)
			if err != nil {
				return nil, err
			}
		}

		rule := ExecPrefixRule{
			Pattern:           patTokens,
			Decision:          dec,
			Justification:     justification,
			CanonicalMatching: canonical,
			MatchExamples:     matches,
			NotMatchExamples:  notMatches,
		}
		rs.Rules = append(rs.Rules, rule)
		if len(matches) > 0 || len(notMatches) > 0 {
			pending = append(pending, pendingValidation{
				rule:       rule,
				matches:    matches,
				notMatches: notMatches,
			})
		}
		return starlark.None, nil
	})

	networkRuleFn := starlark.NewBuiltin("network_rule", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var (
			hostVal          starlark.Value
			protocolVal      starlark.Value
			decisionVal      starlark.Value
			justificationVal starlark.Value
		)
		if err := starlark.UnpackArgs("network_rule", args, kwargs,
			"host", &hostVal,
			"protocol", &protocolVal,
			"decision", &decisionVal,
			"justification?", &justificationVal,
		); err != nil {
			return nil, err
		}
		host, ok := starlark.AsString(hostVal)
		if !ok || strings.TrimSpace(host) == "" {
			return nil, fmt.Errorf("network_rule host must be a non-empty string")
		}
		proto, ok := starlark.AsString(protocolVal)
		if !ok {
			return nil, fmt.Errorf("network_rule protocol must be a string")
		}
		switch proto {
		case "http", "https", "https_connect", "http-connect", "socks5_tcp", "socks5_udp":
		default:
			return nil, fmt.Errorf("invalid network_rule protocol %q", proto)
		}
		decStr, ok := starlark.AsString(decisionVal)
		if !ok {
			return nil, fmt.Errorf("network_rule decision must be a string")
		}
		var dec ExecRuleDecision
		switch decStr {
		case "allow":
			dec = ExecRuleAllow
		case "prompt":
			dec = ExecRulePrompt
		case "deny", "forbidden":
			dec = ExecRuleForbidden
		default:
			return nil, fmt.Errorf("invalid network_rule decision %q", decStr)
		}
		justification := ""
		if justificationVal != nil && justificationVal != starlark.None {
			s, ok := starlark.AsString(justificationVal)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("justification cannot be empty")
			}
			justification = s
		}
		rs.NetworkRules = append(rs.NetworkRules, ExecNetworkRule{
			Host:          strings.ToLower(strings.TrimSpace(host)),
			Protocol:      proto,
			Decision:      dec,
			Justification: justification,
		})
		return starlark.None, nil
	})

	hostExecutableFn := starlark.NewBuiltin("host_executable", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var (
			nameVal  starlark.Value
			pathsVal starlark.Value
		)
		if err := starlark.UnpackArgs("host_executable", args, kwargs,
			"name", &nameVal,
			"paths", &pathsVal,
		); err != nil {
			return nil, err
		}
		name, ok := starlark.AsString(nameVal)
		if !ok || name == "" {
			return nil, fmt.Errorf("host_executable name cannot be empty")
		}
		if strings.ContainsAny(name, `/\`) || filepath.Base(name) != name || name == "." || name == ".." {
			return nil, fmt.Errorf("host_executable name must be a bare executable name (got %s)", name)
		}
		list, ok := pathsVal.(*starlark.List)
		if !ok {
			return nil, fmt.Errorf("host_executable paths must be a list (got %s)", pathsVal.Type())
		}
		var parsed []string
		seen := map[string]bool{}
		for i := range list.Len() {
			elem := list.Index(i)
			raw, ok := starlark.AsString(elem)
			if !ok {
				return nil, fmt.Errorf("host_executable paths must be strings (got %s)", elem.Type())
			}
			if !filepath.IsAbs(raw) && !strings.HasPrefix(raw, "/") {
				return nil, fmt.Errorf("host_executable paths must be absolute (got %s)", raw)
			}
			if filepath.Base(raw) != name {
				return nil, fmt.Errorf("host_executable path `%s` must have basename `%s`", raw, name)
			}
			if !seen[raw] {
				seen[raw] = true
				parsed = append(parsed, raw)
			}
		}
		rs.HostExecutables[name] = parsed
		return starlark.None, nil
	})

	predeclared := starlark.StringDict{
		"prefix_rule":     prefixRuleFn,
		"network_rule":    networkRuleFn,
		"host_executable": hostExecutableFn,
	}
	opts := &syntax.FileOptions{
		Set:             true,
		While:           false,
		TopLevelControl: true,
		GlobalReassign:  true,
		Recursion:       false,
	}
	thread := &starlark.Thread{
		Name: filename,
		Load: func(_ *starlark.Thread, module string) (starlark.StringDict, error) {
			return nil, fmt.Errorf("load(%q) is not allowed in execpolicy rules", module)
		},
	}
	thread.SetMaxExecutionSteps(starlarkMaxSteps)

	if _, err := starlark.ExecFileOptions(opts, thread, filename, src, predeclared); err != nil {
		rs.ParseErrors = append(rs.ParseErrors, err.Error())
		return rs, err
	}

	// Validate pending match / not_match examples after module evaluation
	// (codex-rs/execpolicy/src/parser.rs:77-79, 135-154).
	for _, pv := range pending {
		for _, ex := range pv.notMatches {
			if ruleMatchesWithHostExecs(pv.rule, ex, rs.HostExecutables) {
				err := fmt.Errorf("not_match example %q unexpectedly matched rule", strings.Join(ex, " "))
				rs.ParseErrors = append(rs.ParseErrors, err.Error())
				return rs, err
			}
		}
		for _, ex := range pv.matches {
			if !ruleMatchesWithHostExecs(pv.rule, ex, rs.HostExecutables) {
				err := fmt.Errorf("match example %q did not match rule", strings.Join(ex, " "))
				rs.ParseErrors = append(rs.ParseErrors, err.Error())
				return rs, err
			}
		}
	}
	return rs, nil
}

func ruleMatchesWithHostExecs(r ExecPrefixRule, argv []string, hostExecs map[string][]string) bool {
	if r.matches(argv) {
		return true
	}
	if len(argv) == 0 {
		return false
	}
	prog := argv[0]
	if !filepath.IsAbs(prog) && !strings.HasPrefix(prog, "/") {
		return false
	}
	base := filepath.Base(prog)
	// Per codex-rs/execpolicy-rules/src/policy.rs:476-493: if host_executable(name=base, paths=...)
	// is declared, only those exact paths match basename rules; if not declared, any absolute path
	// with that basename falls back to basename rules (unless an exact path rule already matched).
	if paths, restricted := hostExecs[base]; restricted {
		allowed := false
		for _, p := range paths {
			if p == prog {
				allowed = true
				break
			}
		}
		if !allowed {
			return false
		}
	}
	alt := make([]string, len(argv))
	alt[0] = base
	copy(alt[1:], argv[1:])
	return r.matches(alt)
}

func unpackStarlarkPattern(val starlark.Value) ([]ExecPatternToken, error) {
	list, ok := val.(*starlark.List)
	if !ok {
		return nil, fmt.Errorf("pattern must be a list (got %s)", val.Type())
	}
	if list.Len() == 0 {
		return nil, fmt.Errorf("pattern cannot be empty")
	}
	out := make([]ExecPatternToken, 0, list.Len())
	for i := range list.Len() {
		elem := list.Index(i)
		if s, ok := starlark.AsString(elem); ok {
			out = append(out, ExecPatternToken{Alts: []string{s}})
			continue
		}
		sub, ok := elem.(*starlark.List)
		if !ok {
			return nil, fmt.Errorf("pattern element must be a string or list of strings (got %s)", elem.Type())
		}
		if sub.Len() == 0 {
			return nil, fmt.Errorf("pattern alternatives cannot be empty")
		}
		alts := make([]string, 0, sub.Len())
		for j := range sub.Len() {
			s, ok := starlark.AsString(sub.Index(j))
			if !ok {
				return nil, fmt.Errorf("pattern alternative must be a string (got %s)", sub.Index(j).Type())
			}
			alts = append(alts, s)
		}
		out = append(out, ExecPatternToken{Alts: alts})
	}
	return out, nil
}

func unpackStarlarkExamples(val starlark.Value) ([][]string, error) {
	list, ok := val.(*starlark.List)
	if !ok {
		return nil, fmt.Errorf("examples must be a list (got %s)", val.Type())
	}
	out := make([][]string, 0, list.Len())
	for i := range list.Len() {
		elem := list.Index(i)
		if s, ok := starlark.AsString(elem); ok {
			segs := splitShellSegmentsForPrefixCheck(s)
			if len(segs) != 1 || len(segs[0]) == 0 {
				return nil, fmt.Errorf("invalid example string %q", s)
			}
			out = append(out, segs[0])
			continue
		}
		sub, ok := elem.(*starlark.List)
		if !ok {
			return nil, fmt.Errorf("example must be a string or list of strings (got %s)", elem.Type())
		}
		if sub.Len() == 0 {
			return nil, fmt.Errorf("example cannot be an empty list")
		}
		toks := make([]string, 0, sub.Len())
		for j := range sub.Len() {
			s, ok := starlark.AsString(sub.Index(j))
			if !ok {
				return nil, fmt.Errorf("example tokens must be strings (got %s)", sub.Index(j).Type())
			}
			toks = append(toks, s)
		}
		out = append(out, toks)
	}
	return out, nil
}

// EvaluateArgv evaluates a single tokenized command argv against the rule set
// (matching codex-rs/execpolicy-rules/src/policy.rs:329-474).
func (rs *ExecPolicyRuleSet) EvaluateArgv(argv []string) (ExecRuleDecision, string) {
	if rs == nil {
		return ExecRuleNone, ""
	}
	if len(rs.ParseErrors) > 0 {
		return ExecRulePrompt, "execpolicy rules file failed to parse (fail-closed): " + rs.ParseErrors[0]
	}
	if len(rs.Rules) == 0 || len(argv) == 0 {
		return ExecRuleNone, ""
	}
	// First check exact program rules; fall back to host_executable basename
	// resolution only if no exact rule matched (policy.rs:403-412).
	best := ExecRuleNone
	bestJust := ""
	for _, r := range rs.Rules {
		if r.matches(argv) && r.Decision > best {
			best = r.Decision
			bestJust = r.Justification
		}
	}
	if best != ExecRuleNone {
		return best, bestJust
	}
	for _, r := range rs.Rules {
		if ruleMatchesWithHostExecs(r, argv, rs.HostExecutables) && r.Decision > best {
			best = r.Decision
			bestJust = r.Justification
		}
	}
	return best, bestJust
}

// Evaluate checks all parsed plain command segments of cmd against the rule set,
// returning the strictest matching decision (Forbidden > Prompt > Allow > None)
// per codex-rs/execpolicy-rules/src/policy.rs:357-380,585-589.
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
	overallJust := ""
	allMatchedAllow := true
	for _, seg := range segments {
		segDec, segJust := rs.EvaluateArgv(seg)
		if segDec == ExecRuleNone {
			allMatchedAllow = false
			continue
		}
		if segDec > overall {
			overall = segDec
			overallJust = segJust
		}
		if segDec != ExecRuleAllow {
			allMatchedAllow = false
		}
	}
	if overall == ExecRuleAllow && !allMatchedAllow {
		return ExecRuleNone, ""
	}
	return overall, overallJust
}

func (rs *ExecPolicyRuleSet) Merge(other *ExecPolicyRuleSet) {
	if rs == nil || other == nil {
		return
	}
	rs.Rules = append(rs.Rules, other.Rules...)
	rs.NetworkRules = append(rs.NetworkRules, other.NetworkRules...)
	if len(other.HostExecutables) > 0 {
		if rs.HostExecutables == nil {
			rs.HostExecutables = map[string][]string{}
		}
		for k, v := range other.HostExecutables {
			rs.HostExecutables[k] = append([]string(nil), v...)
		}
	}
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
	return ParseExecPolicyRulesNamed(path, string(raw))
}
