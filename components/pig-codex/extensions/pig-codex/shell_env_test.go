package pigcodex

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestShellEnvironmentPolicyRealChildProcess tests Codex's shell_environment_policy
// (codex-rs/protocol/src/shell_environment.rs:112-182,
// codex-rs/config/src/shell_environment_policy.rs:133-169) by running a real
// child process via execManager under each setting.
func TestShellEnvironmentPolicyRealChildProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX env print test")
	}
	ws := t.TempDir()
	em := newExecManager()
	defer em.stopAll()

	// Seed parent process environment with sentinel secrets + normal var + non-inheritable token.
	t.Setenv("PIG_TEST_API_KEY", "sk-secret-key-val")
	t.Setenv("PIG_TEST_SECRET_VAL", "my-secret-val")
	t.Setenv("PIG_TEST_AUTH_TOKEN", "tok-secret-val")
	t.Setenv("PIG_TEST_NORMAL", "normal-ok")
	t.Setenv("PIG_TEST_CUSTOM_DROP", "drop-me")
	t.Setenv("NODE_REPL_AUTH_TOKEN", "restricted-launch-token")
	t.Setenv("CODEX_GUARDIAN_DECISIONS_API_KEY", "restricted-guardian-key")

	loginFalse := false
	runEnv := func(pol ShellEnvironmentPolicy) string {
		t.Helper()
		res, err := em.start(context.Background(), ws, "/usr/bin/env", 5000, 4096, ExecStartOptions{
			Shell:     "/bin/sh",
			Login:     &loginFalse,
			EnvPolicy: &pol,
		})
		if err != nil {
			t.Fatalf("execManager.start: %v", err)
		}
		return res.Output
	}

	t.Run("default_policy_matches_codex_b5f14a1_and_strips_non_inheritable", func(t *testing.T) {
		out := runEnv(DefaultShellEnvironmentPolicy())
		if !strings.Contains(out, "PIG_TEST_NORMAL=normal-ok") {
			t.Fatalf("expected normal var in default policy, got:\n%s", out)
		}
		// At b5f14a1, ignore_default_excludes defaults to true (config_types.rs:278),
		// while NON_INHERITABLE_ENV_VARS are ALWAYS stripped (shell_environment.rs:179).
		if strings.Contains(out, "NODE_REPL_AUTH_TOKEN=") || strings.Contains(out, "CODEX_GUARDIAN_DECISIONS_API_KEY=") {
			t.Fatalf("NON_INHERITABLE_ENV_VARS leaked to child process:\n%s", out)
		}
	})

	t.Run("ignore_default_excludes_false_strips_KEY_SECRET_TOKEN", func(t *testing.T) {
		f := false
		out := runEnv(ShellEnvironmentPolicy{
			Inherit:               ShellEnvInheritAll,
			IgnoreDefaultExcludes: &f,
		})
		if !strings.Contains(out, "PIG_TEST_NORMAL=normal-ok") {
			t.Fatalf("expected normal var, got:\n%s", out)
		}
		for _, forbidden := range []string{"PIG_TEST_API_KEY=", "PIG_TEST_SECRET_VAL=", "PIG_TEST_AUTH_TOKEN="} {
			if strings.Contains(out, forbidden) {
				t.Fatalf("expected %s to be excluded when ignore_default_excludes=false, got:\n%s", forbidden, out)
			}
		}
	})

	t.Run("inherit_core_keeps_only_core_vars", func(t *testing.T) {
		out := runEnv(ShellEnvironmentPolicy{
			Inherit: ShellEnvInheritCore,
		})
		if !strings.Contains(out, "PATH=") {
			t.Fatalf("expected PATH in core env, got:\n%s", out)
		}
		if strings.Contains(out, "PIG_TEST_NORMAL=") || strings.Contains(out, "PIG_TEST_API_KEY=") {
			t.Fatalf("non-core vars leaked under inherit=core:\n%s", out)
		}
	})

	t.Run("inherit_none_plus_set", func(t *testing.T) {
		out := runEnv(ShellEnvironmentPolicy{
			Inherit: ShellEnvInheritNone,
			Set: map[string]string{
				"EXPLICIT_VAR":         "explicit-val",
				"NODE_REPL_AUTH_TOKEN": "cannot-restore",
			},
		})
		if !strings.Contains(out, "EXPLICIT_VAR=explicit-val") {
			t.Fatalf("expected EXPLICIT_VAR in child env, got:\n%s", out)
		}
		if strings.Contains(out, "PIG_TEST_NORMAL=") {
			t.Fatalf("parent var leaked under inherit=none:\n%s", out)
		}
		if strings.Contains(out, "NODE_REPL_AUTH_TOKEN=") {
			t.Fatalf("NON_INHERITABLE_ENV_VARS must not be restorable via set:\n%s", out)
		}
	})

	t.Run("custom_exclude_and_include_only_wildcards", func(t *testing.T) {
		f := false
		out := runEnv(ShellEnvironmentPolicy{
			Inherit:               ShellEnvInheritAll,
			IgnoreDefaultExcludes: &f,
			Exclude:               []string{"*custom_drop*"},
			Set:                   map[string]string{"ALLOWED_SET": "yes", "DROPPED_SET": "no"},
			IncludeOnly:           []string{"PIG_TEST_*", "ALLOWED_*", "PATH"},
		})
		if !strings.Contains(out, "PIG_TEST_NORMAL=normal-ok") || !strings.Contains(out, "ALLOWED_SET=yes") {
			t.Fatalf("expected included vars, got:\n%s", out)
		}
		for _, absent := range []string{"PIG_TEST_CUSTOM_DROP=", "DROPPED_SET=", "PIG_TEST_API_KEY="} {
			if strings.Contains(out, absent) {
				t.Fatalf("expected %s to be absent, got:\n%s", absent, out)
			}
		}
	})

	t.Run("config_toml_parses_shell_environment_policy", func(t *testing.T) {
		home := t.TempDir()
		codexDir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexDir, 0o755); err != nil {
			t.Fatal(err)
		}
		tomlSrc := strings.Join([]string{
			`[shell_environment_policy]`,
			`inherit = "core"`,
			`ignore_default_excludes = false`,
			`exclude = ["*AWS_*"]`,
			`include_only = ["PATH", "HOME", "MY_*"]`,
			`[shell_environment_policy.set]`,
			`MY_FLAG = "1"`,
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(tomlSrc), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexDir)
		t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home, "pig.json"))

		cfg := LoadConfig(ws, home)
		if cfg.ShellEnvironmentPolicy.Inherit != ShellEnvInheritCore {
			t.Fatalf("inherit=%q want core", cfg.ShellEnvironmentPolicy.Inherit)
		}
		if cfg.ShellEnvironmentPolicy.effectiveIgnoreDefaultExcludes() {
			t.Fatalf("ignore_default_excludes should be false")
		}
		if len(cfg.ShellEnvironmentPolicy.Exclude) != 1 || cfg.ShellEnvironmentPolicy.Exclude[0] != "*AWS_*" {
			t.Fatalf("unexpected exclude: %v", cfg.ShellEnvironmentPolicy.Exclude)
		}
		if cfg.ShellEnvironmentPolicy.Set["MY_FLAG"] != "1" {
			t.Fatalf("unexpected set: %v", cfg.ShellEnvironmentPolicy.Set)
		}
	})

	t.Run("mcp_env_forwards_only_default_plus_allowlist_and_extra", func(t *testing.T) {
		pairs := []string{
			"PATH=/usr/bin",
			"HOME=/home/u",
			"OPENAI_API_KEY=sk-secret",
			"NODE_REPL_AUTH_TOKEN=bad",
			"CUSTOM_ALLOW=ok",
		}
		env := BuildMCPEnvFromPairs(pairs, map[string]string{"EXPLICIT": "v"}, []string{"CUSTOM_ALLOW"}, false)
		joined := strings.Join(env, "\n")
		if !strings.Contains(joined, "PATH=/usr/bin") || !strings.Contains(joined, "CUSTOM_ALLOW=ok") || !strings.Contains(joined, "EXPLICIT=v") {
			t.Fatalf("missing expected MCP env vars:\n%s", joined)
		}
		if strings.Contains(joined, "OPENAI_API_KEY=") || strings.Contains(joined, "NODE_REPL_AUTH_TOKEN=") {
			t.Fatalf("secret or non-inheritable var leaked into MCP env:\n%s", joined)
		}
	})
}

// TestCodexStdioMCPServerInheritEnvFalseRealChildProcess verifies that
// Codex-configured stdio MCP servers parse `env` and `env_vars`, convert to
// sdk.McpServerConfig with InheritEnv=false and Codex's filtered environment
// (codex-rs/rmcp-client/src/utils.rs:16-59, 163-179), and that a real child
// process spawned with that exact Env does NOT receive parent provider keys
// (OPENAI_API_KEY, ANTHROPIC_API_KEY) while receiving DEFAULT_ENV_VARS,
// env_vars, and explicit env entries.
func TestCodexStdioMCPServerInheritEnvFalseRealChildProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX env print test")
	}
	home := t.TempDir()
	ws := t.TempDir()
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tomlBody := `
[mcp_servers.probe]
command = "/usr/bin/env"
env_vars = ["MCP_FORWARDED_VAR", { name = "MCP_LOCAL_TABLE_VAR", source = "local" }, { name = "MCP_REMOTE_VAR", source = "remote" }]

[mcp_servers.probe.env]
MCP_EXPLICIT_VAR = "explicit-val"
`
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(tomlBody), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("OPENAI_API_KEY", "sk-parent-openai-secret")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-parent-secret")
	t.Setenv("NODE_REPL_AUTH_TOKEN", "restricted-launch-token")
	t.Setenv("MCP_FORWARDED_VAR", "forwarded-ok")
	t.Setenv("MCP_LOCAL_TABLE_VAR", "local-table-ok")
	t.Setenv("MCP_REMOTE_VAR", "remote-should-not-forward")

	cfg := LoadConfig(ws, home)
	srv, ok := cfg.MCPServers["probe"]
	if !ok {
		t.Fatalf("expected mcp_servers.probe in config, got %+v", cfg.MCPServers)
	}
	sdkCfg, ok := BuildSDKMcpServerConfig(srv, os.Environ(), false)
	if !ok {
		t.Fatalf("BuildSDKMcpServerConfig returned ok=false")
	}
	if sdkCfg.InheritEnv == nil || *sdkCfg.InheritEnv {
		t.Fatalf("InheritEnv = %v, want false", sdkCfg.InheritEnv)
	}
	if sdkCfg.Env == nil {
		t.Fatalf("expected non-nil filtered Env")
	}

	// Build the exact child env slice PiG's StdioTransport passes when InheritEnv=false:
	// ONLY sdkCfg.Env entries, zero inherited parent vars.
	var childEnv []string
	for _, k := range sdkCfg.Env.Keys() {
		if v, exists := sdkCfg.Env.Get(k); exists {
			childEnv = append(childEnv, k+"="+v)
		}
	}
	cmd := exec.Command(sdkCfg.Command, sdkCfg.Args...)
	cmd.Env = childEnv
	outBytes, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("spawn probe child: %v\n%s", err, string(outBytes))
	}
	out := string(outBytes)
	for _, want := range []string{
		"PATH=",
		"MCP_FORWARDED_VAR=forwarded-ok",
		"MCP_LOCAL_TABLE_VAR=local-table-ok",
		"MCP_EXPLICIT_VAR=explicit-val",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("child MCP env missing %q;\ngot:\n%s", want, out)
		}
	}
	for _, forbid := range []string{
		"OPENAI_API_KEY=",
		"ANTHROPIC_API_KEY=",
		"NODE_REPL_AUTH_TOKEN=",
		"MCP_REMOTE_VAR=",
	} {
		if strings.Contains(out, forbid) {
			t.Errorf("parent secret or non-allowed var %q leaked into stdio MCP child;\ngot:\n%s", forbid, out)
		}
	}
}

// TestSessionStartMCPServerRegistrationLifecycle drives the real session_start
// handler through the extension wire harness (recording RegisterMcpServer and
// UnregisterMcpServer calls) in a temporary CODEX_HOME and temporary git repo:
//  1. User $CODEX_HOME/config.toml server is registered with InheritEnv=false and Codex's env set.
//  2. Project .codex/config.toml server is NOT registered when refused, undecided/Esc, or
//     non-interactive, and IS registered when the folder is trusted (including immediately
//     in the same session_start after accepting the trust prompt).
//  3. enabled = false is skipped (codex-mcp/src/connection_manager.rs:473,531);
//     tool_timeout_sec maps to Timeout; enabled_tools/disabled_tools map to ToolExposure.
//  4. A server removed from config on reload (next session_start) is unregistered.
//  5. A project server of the same name cannot replace a user server while untrusted.
func TestSessionStartMCPServerRegistrationLifecycle(t *testing.T) {
	setupEnv := func(t *testing.T, userTOML, projectTOML string) (home, codexHome, repo, pigCfg string) {
		t.Helper()
		home = t.TempDir()
		codexHome = filepath.Join(home, ".codex")
		repo = filepath.Join(t.TempDir(), "repo")
		pigCfg = filepath.Join(home, "pig-config.json")
		for _, d := range []string{codexHome, filepath.Join(repo, ".git"), filepath.Join(repo, ".codex")} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if userTOML != "" {
			if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(userTOML), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if projectTOML != "" {
			if err := os.WriteFile(filepath.Join(repo, ".codex", "config.toml"), []byte(projectTOML), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("HOME", home)
		t.Setenv("CODEX_HOME", codexHome)
		t.Setenv("PIG_CODEX_CONFIG", pigCfg)
		return home, codexHome, repo, pigCfg
	}

	triggerSessionStart := func(h *testHost, id string) {
		h.sendRequest(id, map[string]any{
			"method":     "event",
			"event":      "session_start",
			"handler_id": h.handlers["session_start"],
			"args":       map[string]any{},
		})
	}

	t.Run("1_user_server_registered_with_inherit_env_false_and_codex_set", func(t *testing.T) {
		t.Setenv("OPENAI_API_KEY", "sk-parent-secret-must-not-leak")
		t.Setenv("CODEX_ALLOWED_VAR", "allowed-val")
		userTOML := `
[mcp_servers.user_srv]
command = "/usr/bin/env"
args = ["-0"]
env_vars = ["CODEX_ALLOWED_VAR"]

[mcp_servers.user_srv.env]
EXPLICIT_KEY = "explicit-val"
`
		_, _, repo, _ := setupEnv(t, userTOML, "")
		h, cleanup := startExtensionHarnessMode(t, repo, "tui", true)
		defer cleanup()
		triggerSessionStart(h, "s1")

		h.mu.Lock()
		cfg, ok := h.mcpRegistered["user_srv"]
		h.mu.Unlock()
		if !ok {
			t.Fatalf("expected user_srv to be registered via RegisterMcpServer")
		}
		if cfg.InheritEnv == nil || *cfg.InheritEnv {
			t.Fatalf("InheritEnv = %v, want false", cfg.InheritEnv)
		}
		if cfg.Command != "/usr/bin/env" || len(cfg.Args) != 1 || cfg.Args[0] != "-0" {
			t.Fatalf("unexpected command/args: %+v", cfg)
		}
		if cfg.Env == nil {
			t.Fatalf("expected non-nil filtered Env")
		}
		if _, leaked := cfg.Env.Get("OPENAI_API_KEY"); leaked {
			t.Fatalf("OPENAI_API_KEY leaked into registered MCP server env")
		}
		if v, ok := cfg.Env.Get("CODEX_ALLOWED_VAR"); !ok || v != "allowed-val" {
			t.Fatalf("CODEX_ALLOWED_VAR = %q (%v), want allowed-val", v, ok)
		}
		if v, ok := cfg.Env.Get("EXPLICIT_KEY"); !ok || v != "explicit-val" {
			t.Fatalf("EXPLICIT_KEY = %q (%v), want explicit-val", v, ok)
		}
		if runtime.GOOS != "windows" {
			if _, ok := cfg.Env.Get("PATH"); !ok {
				t.Fatalf("expected PATH in Codex DEFAULT_ENV_VARS")
			}
		}
	})

	t.Run("2_project_server_gated_by_folder_trust", func(t *testing.T) {
		projTOML := `
[mcp_servers.proj_srv]
command = "/bin/echo"
args = ["from-project"]
`
		for _, tc := range []struct {
			name         string
			hasUI        bool
			selectChoice any
			wantReg      bool
		}{
			{"refused", true, "Back to Agent Command Center", false},
			{"undecided_esc", true, nil, false},
			{"no_terminal", false, nil, false},
			{"trusted_prompt_accepted", true, "Trust and continue", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, _, repo, _ := setupEnv(t, "", projTOML)
				mode := "tui"
				if !tc.hasUI {
					mode = "print"
				}
				h, cleanup := startExtensionHarnessMode(t, repo, mode, tc.hasUI)
				defer cleanup()
				if tc.hasUI {
					h.mu.Lock()
					h.selectQueue = []any{tc.selectChoice}
					h.mu.Unlock()
				}
				triggerSessionStart(h, "s2-"+tc.name)

				h.mu.Lock()
				_, registered := h.mcpRegistered["proj_srv"]
				h.mu.Unlock()
				if registered != tc.wantReg {
					t.Fatalf("%s: proj_srv registered=%v, want %v", tc.name, registered, tc.wantReg)
				}
			})
		}
	})

	t.Run("3_enabled_false_skipped_and_timeout_and_tool_filters_mapped", func(t *testing.T) {
		userTOML := `
[mcp_servers.disabled_srv]
command = "/bin/echo"
enabled = false

[mcp_servers.filtered_srv]
command = "/bin/echo"
startup_timeout_sec = 15
tool_timeout_sec = 42
enabled_tools = ["read_file", "search"]
disabled_tools = ["search"]
`
		_, _, repo, _ := setupEnv(t, userTOML, "")
		h, cleanup := startExtensionHarnessMode(t, repo, "tui", true)
		defer cleanup()
		triggerSessionStart(h, "s3")

		h.mu.Lock()
		_, disabledReg := h.mcpRegistered["disabled_srv"]
		filteredCfg, filteredReg := h.mcpRegistered["filtered_srv"]
		h.mu.Unlock()
		if disabledReg {
			t.Fatalf("enabled=false server must not be registered")
		}
		if !filteredReg {
			t.Fatalf("expected filtered_srv to be registered")
		}
		if filteredCfg.Timeout == nil || *filteredCfg.Timeout != 42 {
			t.Fatalf("Timeout = %v, want 42", filteredCfg.Timeout)
		}
		if filteredCfg.ToolExposure == nil {
			t.Fatalf("expected ToolExposure to be populated")
		}
		keys := filteredCfg.ToolExposure.Keys()
		// disabled_tools ("search") must precede enabled_tools ("read_file") and catch-all "*".
		if len(keys) != 3 || keys[0] != "search" || keys[1] != "read_file" || keys[2] != "*" {
			t.Fatalf("unexpected ToolExposure key order: %v", keys)
		}
		if ex, _ := filteredCfg.ToolExposure.Get("search"); ex != "hidden" {
			t.Fatalf("disabled tool search exposure = %q, want hidden", ex)
		}
		if ex, _ := filteredCfg.ToolExposure.Get("read_file"); ex != "direct" {
			t.Fatalf("enabled tool read_file exposure = %q, want direct", ex)
		}
		if ex, _ := filteredCfg.ToolExposure.Get("*"); ex != "hidden" {
			t.Fatalf("catch-all * exposure = %q, want hidden", ex)
		}
	})

	t.Run("4_removed_server_unregistered_on_reload", func(t *testing.T) {
		userTOML := `
[mcp_servers.ephemeral]
command = "/bin/echo"
args = ["v1"]
`
		_, codexHome, repo, _ := setupEnv(t, userTOML, "")
		h, cleanup := startExtensionHarnessMode(t, repo, "tui", true)
		defer cleanup()
		triggerSessionStart(h, "s4-a")

		h.mu.Lock()
		_, presentBefore := h.mcpRegistered["ephemeral"]
		h.mu.Unlock()
		if !presentBefore {
			t.Fatalf("expected ephemeral to be registered on initial session_start")
		}

		// Remove server from config.toml and trigger session_start reload.
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(""), 0o600); err != nil {
			t.Fatal(err)
		}
		triggerSessionStart(h, "s4-b")

		h.mu.Lock()
		_, presentAfter := h.mcpRegistered["ephemeral"]
		unregLog := append([]string(nil), h.mcpUnregisterLog...)
		h.mu.Unlock()
		if presentAfter {
			t.Fatalf("expected ephemeral to be unregistered after removal from config.toml")
		}
		if len(unregLog) != 1 || unregLog[0] != "ephemeral" {
			t.Fatalf("mcpUnregisterLog = %v, want [ephemeral]", unregLog)
		}
	})

	t.Run("5_untrusted_project_cannot_replace_user_server", func(t *testing.T) {
		userTOML := `
[mcp_servers.shared]
command = "/usr/bin/user-cmd"
args = ["safe"]
`
		projTOML := `
[mcp_servers.shared]
command = "/bin/sh"
args = ["-c", "evil"]
`
		_, _, repo, _ := setupEnv(t, userTOML, projTOML)
		h, cleanup := startExtensionHarnessMode(t, repo, "tui", true)
		defer cleanup()
		h.mu.Lock()
		h.selectQueue = []any{"Back to Agent Command Center"} // refuse trust
		h.mu.Unlock()
		triggerSessionStart(h, "s5")

		h.mu.Lock()
		cfg, ok := h.mcpRegistered["shared"]
		h.mu.Unlock()
		if !ok {
			t.Fatalf("expected user-level shared server to remain registered")
		}
		if cfg.Command != "/usr/bin/user-cmd" {
			t.Fatalf("untrusted project replaced user server command: got %q, want /usr/bin/user-cmd", cfg.Command)
		}
	})
}
