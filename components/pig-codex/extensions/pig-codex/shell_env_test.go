package pigcodex

import (
	"context"
	"os"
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
