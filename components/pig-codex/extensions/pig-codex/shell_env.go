package pigcodex

import (
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/Pi-in-Go/PiG/extensions/sdk"
)

// ShellEnvironmentPolicyInherit controls the starting environment set for
// spawned child processes (codex-rs/protocol/src/config_types.rs:220-231).
type ShellEnvironmentPolicyInherit string

const (
	ShellEnvInheritAll  ShellEnvironmentPolicyInherit = "all"
	ShellEnvInheritCore ShellEnvironmentPolicyInherit = "core"
	ShellEnvInheritNone ShellEnvironmentPolicyInherit = "none"
)

// ShellEnvironmentPolicy mirrors codex-rs/protocol/src/config_types.rs:253-285
// and codex-rs/config/src/shell_environment_policy.rs:15-169.
//
// At upstream b5f14a1:
//   - inherit defaults to "all"
//   - ignore_default_excludes defaults to true (config_types.rs:278,
//     shell_environment_policy.rs:136)
//   - When ignore_default_excludes is false, variables matching *KEY*, *SECRET*,
//     or *TOKEN* (case-insensitive) are removed (shell_environment.rs:146-153).
//   - NON_INHERITABLE_ENV_VARS are always removed even when set is specified
//     (shell_environment.rs:19-29, 177-179).
type ShellEnvironmentPolicy struct {
	Inherit               ShellEnvironmentPolicyInherit `json:"inherit,omitempty"`
	IgnoreDefaultExcludes *bool                         `json:"ignore_default_excludes,omitempty"`
	Exclude               []string                      `json:"exclude,omitempty"`
	Set                   map[string]string             `json:"set,omitempty"`
	IncludeOnly           []string                      `json:"include_only,omitempty"`
	UseProfile            bool                          `json:"use_profile,omitempty"`
}

// DefaultShellEnvironmentPolicy returns Codex's default shell environment policy
// at b5f14a1 (codex-rs/protocol/src/config_types.rs:274-285).
func DefaultShellEnvironmentPolicy() ShellEnvironmentPolicy {
	t := true
	return ShellEnvironmentPolicy{
		Inherit:               ShellEnvInheritAll,
		IgnoreDefaultExcludes: &t,
	}
}

func (p ShellEnvironmentPolicy) effectiveInherit() ShellEnvironmentPolicyInherit {
	switch strings.ToLower(strings.TrimSpace(string(p.Inherit))) {
	case "core":
		return ShellEnvInheritCore
	case "none":
		return ShellEnvInheritNone
	default:
		return ShellEnvInheritAll
	}
}

func (p ShellEnvironmentPolicy) effectiveIgnoreDefaultExcludes() bool {
	if p.IgnoreDefaultExcludes == nil {
		return true
	}
	return *p.IgnoreDefaultExcludes
}

// nonInheritableEnvVars mirrors codex-rs/protocol/src/shell_environment.rs:19-29.
var nonInheritableEnvVars = []string{
	"CODEX_EXEC_SERVER_NOISE_AUTH_TOKEN",
	"NODE_REPL_AUTH_TOKEN",
	"CODEX_GUARDIAN_DECISIONS_API_KEY",
	"OPENAI_FEDERATION_RULE_ID",
	"OPENAI_IDENTITY_TOKEN_FILE",
	"OPENAI_IDENTITY_TOKEN_SOURCE",
	"OPENAI_SPIFFE_AUDIENCE",
	"OPENAI_SPIFFE_ID",
	"OPENAI_WORKLOAD_IDENTITY_CONTEXT",
}

// unixCoreEnvVars mirrors codex-rs/protocol/src/shell_environment.rs:185-188.
var unixCoreEnvVars = []string{
	"PATH", "SHELL", "TMPDIR", "TEMP", "TMP", "HOME", "LANG", "LC_ALL", "LC_CTYPE", "LOGNAME", "USER",
}

// windowsCoreEnvVars mirrors codex-rs/protocol/src/shell_environment.rs:191-222.
var windowsCoreEnvVars = []string{
	"PATH", "PATHEXT", "SHELL", "COMSPEC", "SYSTEMROOT", "WINDIR", "SYSTEMDRIVE",
	"USERNAME", "USERDOMAIN", "USERPROFILE", "HOMEDRIVE", "HOMEPATH",
	"PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMW6432", "PROGRAMDATA",
	"LOCALAPPDATA", "APPDATA", "TEMP", "TMP", "TMPDIR", "POWERSHELL", "PWSH",
}

// mcpDefaultEnvVarsUnix mirrors codex-rs/rmcp-client/src/utils.rs:163-175.
var mcpDefaultEnvVarsUnix = []string{
	"HOME", "LOGNAME", "PATH", "SHELL", "USER", "__CF_USER_TEXT_ENCODING",
	"LANG", "LC_ALL", "TERM", "TMPDIR", "TZ",
}

// IsNonInheritableEnvVar checks whether name is restricted from child processes
// (codex-rs/protocol/src/shell_environment.rs:31-35).
func IsNonInheritableEnvVar(name string) bool {
	for _, restricted := range nonInheritableEnvVars {
		if strings.EqualFold(restricted, name) {
			return true
		}
	}
	return false
}

// BuildShellEnv constructs the child process environment slice ("KEY=VAL") from
// os.Environ() according to policy (codex-rs/protocol/src/shell_environment.rs:76-182).
func BuildShellEnv(policy ShellEnvironmentPolicy) []string {
	return BuildShellEnvFromPairs(os.Environ(), policy, runtime.GOOS == "windows")
}

// BuildShellEnvFromPairs applies Codex's 6-step populate_env algorithm to the
// supplied "KEY=VAL" pairs (codex-rs/protocol/src/shell_environment.rs:112-182).
func BuildShellEnvFromPairs(environ []string, policy ShellEnvironmentPolicy, isWindows bool) []string {
	envMap := make(map[string]string)

	// Step 1: inherit strategy (all | core | none).
	inherit := policy.effectiveInherit()
	var coreList []string
	if isWindows {
		coreList = windowsCoreEnvVars
	} else {
		coreList = unixCoreEnvVars
	}
	if inherit != ShellEnvInheritNone {
		for _, kv := range environ {
			eq := strings.IndexByte(kv, '=')
			if eq <= 0 {
				continue
			}
			k, v := kv[:eq], kv[eq+1:]
			if inherit == ShellEnvInheritCore && !containsFold(coreList, k) {
				continue
			}
			envMap[k] = v
		}
	}

	// Step 2: default excludes (*KEY*, *SECRET*, *TOKEN*) when ignore_default_excludes is false.
	if !policy.effectiveIgnoreDefaultExcludes() {
		defaultExcludes := []string{"*KEY*", "*SECRET*", "*TOKEN*"}
		for k := range envMap {
			if matchesAnyWildcardCI(k, defaultExcludes) {
				delete(envMap, k)
			}
		}
	}

	// Step 3: custom excludes (case-insensitive wildcard).
	if len(policy.Exclude) > 0 {
		for k := range envMap {
			if matchesAnyWildcardCI(k, policy.Exclude) {
				delete(envMap, k)
			}
		}
	}

	// Step 4: explicit set overrides.
	for k, v := range policy.Set {
		if isWindows {
			for existing := range envMap {
				if strings.EqualFold(existing, k) {
					delete(envMap, existing)
				}
			}
		}
		envMap[k] = v
	}

	// Step 5: include_only filter when non-empty.
	if len(policy.IncludeOnly) > 0 {
		for k := range envMap {
			if !matchesAnyWildcardCI(k, policy.IncludeOnly) {
				delete(envMap, k)
			}
		}
	}

	// Step 6: always strip NON_INHERITABLE_ENV_VARS (cannot be restored by set).
	for k := range envMap {
		if IsNonInheritableEnvVar(k) {
			delete(envMap, k)
		}
	}

	// Windows PATHEXT fallback (shell_environment.rs:105-107).
	if isWindows {
		hasPathExt := false
		for k := range envMap {
			if strings.EqualFold(k, "PATHEXT") {
				hasPathExt = true
				break
			}
		}
		if !hasPathExt {
			envMap["PATHEXT"] = ".COM;.EXE;.BAT;.CMD"
		}
	}

	return envMapToSortedSlice(envMap)
}

// BuildMCPEnv constructs the minimal environment for spawning a local stdio MCP
// server, matching codex-rs/rmcp-client/src/utils.rs:16-59.
func BuildMCPEnv(extraEnv map[string]string, allowEnvVars []string) []string {
	return BuildMCPEnvFromPairs(os.Environ(), extraEnv, allowEnvVars, runtime.GOOS == "windows")
}

// BuildMCPEnvFromPairs builds an MCP child environment from parent pairs,
// forwarding only DEFAULT_ENV_VARS + allowEnvVars + extraEnv, and always
// stripping NON_INHERITABLE_ENV_VARS.
func BuildMCPEnvFromPairs(environ []string, extraEnv map[string]string, allowEnvVars []string, isWindows bool) []string {
	parent := make(map[string]string, len(environ))
	for _, kv := range environ {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		parent[kv[:eq]] = kv[eq+1:]
	}
	defaults := mcpDefaultEnvVarsUnix
	if isWindows {
		defaults = windowsCoreEnvVars
	}
	allowed := make([]string, 0, len(defaults)+len(allowEnvVars))
	allowed = append(allowed, defaults...)
	allowed = append(allowed, allowEnvVars...)

	envMap := make(map[string]string)
	for k, v := range parent {
		if containsFold(allowed, k) && !IsNonInheritableEnvVar(k) {
			envMap[k] = v
		}
	}
	for k, v := range extraEnv {
		if IsNonInheritableEnvVar(k) {
			continue
		}
		if isWindows {
			for existing := range envMap {
				if strings.EqualFold(existing, k) {
					delete(envMap, existing)
				}
			}
		}
		envMap[k] = v
	}
	return envMapToSortedSlice(envMap)
}

// BuildMCPEnvOrdered builds the filtered MCP environment as sorted key/value
// pairs ready for sdk.McpServerConfig.Env (host-side InheritEnv=false awaits
// PiG#612 + feat/piglet-lock on PiG SDK v0.9.5)
// (codex-rs/rmcp-client/src/utils.rs:16-59, 163-179).
func BuildMCPEnvOrdered(environ []string, extraEnv map[string]string, allowEnvVars []string, isWindows bool) *sdk.OrderedStrings {
	pairs := BuildMCPEnvFromPairs(environ, extraEnv, allowEnvVars, isWindows)
	if len(pairs) == 0 {
		return nil
	}
	kv := make([]string, 0, len(pairs)*2)
	for _, pair := range pairs {
		eq := strings.IndexByte(pair, '=')
		if eq <= 0 {
			continue
		}
		kv = append(kv, pair[:eq], pair[eq+1:])
	}
	if len(kv) == 0 {
		return nil
	}
	return sdk.NewOrderedStrings(kv...)
}

// BuildSDKMcpServerConfig converts a Codex MCPServerConfig into a PiG SDK
// McpServerConfig.
//   - `enabled = false` skips registration (codex-rs/codex-mcp/src/connection_manager.rs:473,531).
//   - Stdio servers supply Codex's filtered environment via Env
//     (DEFAULT_ENV_VARS + env_vars + env, minus NON_INHERITABLE_ENV_VARS) per
//     codex-rs/rmcp-client/src/utils.rs:16-59,163-179; host-side InheritEnv=false
//     awaits PiG#612 + feat/piglet-lock on PiG SDK v0.9.5.
//   - `tool_timeout_sec` maps to `McpServerConfig.Timeout` (connection_manager.rs:609-613).
//   - `enabled_tools` / `disabled_tools` map to `ToolExposure` (codex-mcp/src/tools.rs:84-120:
//     disabled wins over enabled; when enabled_tools is set, unlisted tools are hidden).
//   - `startup_timeout_sec` has no separate field in PiG's `sdk.McpServerConfig` and is not ported.
func BuildSDKMcpServerConfig(srv MCPServerConfig, environ []string, isWindows bool) (sdk.McpServerConfig, bool) {
	if srv.Enabled != nil && !*srv.Enabled {
		return sdk.McpServerConfig{}, false
	}
	var out sdk.McpServerConfig
	switch {
	case strings.TrimSpace(srv.Command) != "":
		// Note: PiG SDK v0.9.5 sdk.McpServerConfig does not expose InheritEnv
		// (awaits PiG#612 + feat/piglet-lock); pass Codex's filtered environment via Env.
		out = sdk.McpServerConfig{
			Type:    "stdio",
			Command: srv.Command,
			Args:    slices.Clone(srv.Args),
			Cwd:     srv.Cwd,
			Env:     BuildMCPEnvOrdered(environ, srv.Env, srv.EnvVars, isWindows),
		}
	case strings.TrimSpace(srv.URL) != "":
		out = sdk.McpServerConfig{
			Type: "http",
			URL:  srv.URL,
		}
	default:
		return sdk.McpServerConfig{}, false
	}
	if srv.ToolTimeoutSec != nil && *srv.ToolTimeoutSec > 0 {
		t := *srv.ToolTimeoutSec
		out.Timeout = &t
	}
	if len(srv.DisabledTools) > 0 || len(srv.EnabledTools) > 0 {
		// PiG matches ToolExposure patterns in insertion order (first match wins):
		// disabled_tools first -> hidden; enabled_tools next -> direct; if enabled_tools
		// is set, catch-all "*" -> hidden (matches ToolFilter in codex-mcp/src/tools.rs:84-120).
		var kv []string
		seen := make(map[string]struct{}, len(srv.DisabledTools)+len(srv.EnabledTools))
		for _, name := range srv.DisabledTools {
			if name != "" {
				if _, dup := seen[name]; !dup {
					seen[name] = struct{}{}
					kv = append(kv, name, string(sdk.McpExposureHidden))
				}
			}
		}
		for _, name := range srv.EnabledTools {
			if name != "" {
				if _, dup := seen[name]; !dup {
					seen[name] = struct{}{}
					kv = append(kv, name, string(sdk.McpExposureDirect))
				}
			}
		}
		if len(srv.EnabledTools) > 0 {
			kv = append(kv, "*", string(sdk.McpExposureHidden))
		}
		if len(kv) > 0 {
			out.ToolExposure = sdk.NewOrderedExposures(kv...)
		}
	}
	return out, true
}

// ScrubHelperEnv returns a clean environment for internal helper subprocesses
// (git, pbcopy/xclip, bwrap probe) by applying the active policy (or default
// core/non-inheritable scrub) so restricted launch tokens never leak.
func ScrubHelperEnv(policy ShellEnvironmentPolicy) []string {
	return BuildShellEnv(policy)
}

func containsFold(list []string, target string) bool {
	for _, item := range list {
		if strings.EqualFold(item, target) {
			return true
		}
	}
	return false
}

func matchesAnyWildcardCI(name string, patterns []string) bool {
	upper := strings.ToUpper(name)
	for _, p := range patterns {
		if wildcardMatch(strings.ToUpper(p), upper) {
			return true
		}
	}
	return false
}

// wildcardMatch matches '*' (any sequence) and '?' (any single rune), matching
// Rust's wildmatch::WildMatchPattern<'*', '?'> (protocol/src/config_types.rs:243).
func wildcardMatch(pattern, s string) bool {
	pr := []rune(pattern)
	sr := []rune(s)
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(sr) {
		if pi < len(pr) && (pr[pi] == '?' || pr[pi] == sr[si]) {
			pi++
			si++
		} else if pi < len(pr) && pr[pi] == '*' {
			starIdx = pi
			matchIdx = si
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pr) && pr[pi] == '*' {
		pi++
	}
	return pi == len(pr)
}

func envMapToSortedSlice(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	return out
}
