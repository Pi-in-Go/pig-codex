package pigcodex

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTOMLParserFullComplianceAndCodexOracle verifies the go-toml/v2 config
// reader across TOML 1.0 features and pins observations against installed
// `codex doctor --json` (codex-rs/config/src/loader/mod.rs:677-681,1989-2009).
//
// Upstream Codex behavior (verified on codex 0.174.0 and source):
//   - User config.toml syntax error or duplicate key: toml::from_str fails
//     (codex-rs/config/src/loader/mod.rs:677-681); nothing from that file is
//     applied (in pig-codex, defaults + Pig-owned config.json + env still load,
//     with a parse warning recorded on the user-codex layer).
//   - Trusted project .codex/config.toml syntax error: toml::from_str fails
//     (codex-rs/config/src/loader/mod.rs:1989-2000); nothing from the broken
//     project file is applied (never half-applied), and a warning is recorded.
//   - Duplicate keys: rejected by TOML 1.0 (toml::from_str returns Err).
func TestTOMLParserFullComplianceAndCodexOracle(t *testing.T) {
	t.Run("1_quoted_keys_with_dots_and_spaces", func(t *testing.T) {
		// Observed codex doctor --json: status=ok, model=proj-dot-space, fs=restricted (read-only).
		home := t.TempDir()
		codexDir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexDir, 0o755); err != nil {
			t.Fatal(err)
		}
		proj := filepath.Join(t.TempDir(), "my.proj dir")
		if err := os.MkdirAll(filepath.Join(proj, ".codex"), 0o755); err != nil {
			t.Fatal(err)
		}
		canonProj, err := filepath.EvalSymlinks(proj)
		if err != nil {
			canonProj = proj
		}
		userTOML := fmt.Sprintf("model = \"base-m\"\n[projects.%q]\ntrust_level = \"trusted\"\n", canonProj)
		if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(userTOML), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(proj, ".codex", "config.toml"), []byte("model = \"proj-dot-space\"\nsandbox_mode = \"read-only\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexDir)
		t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home, "pig.json"))

		cfg := LoadConfig(proj, home)
		if !cfg.ProjectTrusted {
			t.Fatalf("expected project with dot & space in path to be trusted; ProjectsTrust=%v", cfg.ProjectsTrust)
		}
		if cfg.Model != "proj-dot-space" {
			t.Fatalf("expected project model=proj-dot-space, got %q", cfg.Model)
		}
		if cfg.SandboxMode != SandboxReadOnly {
			t.Fatalf("expected sandbox_mode=read-only, got %q", cfg.SandboxMode)
		}
	})

	t.Run("2_dotted_keys", func(t *testing.T) {
		// Observed codex doctor --json: status=ok, model=dotted-m, approval=Never, net=enabled.
		home := t.TempDir()
		codexDir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexDir, 0o755); err != nil {
			t.Fatal(err)
		}
		src := "model = \"dotted-m\"\nsandbox_mode = \"workspace-write\"\nsandbox_workspace_write.network_access = true\napproval_policy = \"never\"\n"
		if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexDir)
		t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home, "pig.json"))

		cfg := LoadConfig(t.TempDir(), home)
		if cfg.Model != "dotted-m" || cfg.ApprovalPolicy != ApprovalNever || !cfg.SandboxWorkspaceWrite.NetworkAccess {
			t.Fatalf("unexpected dotted-key config: model=%q approval=%q net=%v", cfg.Model, cfg.ApprovalPolicy, cfg.SandboxWorkspaceWrite.NetworkAccess)
		}
	})

	t.Run("3_inline_tables", func(t *testing.T) {
		// Observed codex doctor --json: status=ok, model=inline-m, mcp=1.
		home := t.TempDir()
		codexDir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexDir, 0o755); err != nil {
			t.Fatal(err)
		}
		src := strings.Join([]string{
			`model = "inline-m"`,
			`sandbox_workspace_write = { network_access = true, exclude_slash_tmp = true }`,
			`[mcp_servers.demo]`,
			`command = "echo"`,
			`args = ["hi"]`,
			`env = { FOO = "bar" }`,
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexDir)
		t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home, "pig.json"))

		cfg := LoadConfig(t.TempDir(), home)
		if cfg.Model != "inline-m" || !cfg.SandboxWorkspaceWrite.NetworkAccess || !cfg.SandboxWorkspaceWrite.ExcludeSlashTmp {
			t.Fatalf("unexpected inline table sandbox config: %+v", cfg.SandboxWorkspaceWrite)
		}
		srv, ok := cfg.MCPServers["demo"]
		if !ok || srv.Command != "echo" || len(srv.Args) != 1 || srv.Args[0] != "hi" || srv.Env["FOO"] != "bar" {
			t.Fatalf("unexpected inline table mcp server: %+v", srv)
		}
	})

	t.Run("4_arrays_of_tables", func(t *testing.T) {
		// Observed codex doctor --json: parse=ok, model=aot-m, sandbox_mode=read-only.
		home := t.TempDir()
		codexDir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexDir, 0o755); err != nil {
			t.Fatal(err)
		}
		src := "model = \"aot-m\"\nsandbox_mode = \"read-only\"\n[[custom_items]]\nname = \"first\"\n[[custom_items]]\nname = \"second\"\n"
		if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexDir)
		t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home, "pig.json"))

		cfg := LoadConfig(t.TempDir(), home)
		if cfg.Model != "aot-m" || cfg.SandboxMode != SandboxReadOnly {
			t.Fatalf("unexpected array-of-tables config: model=%q sandbox=%q warnings=%v", cfg.Model, cfg.SandboxMode, cfg.Warnings)
		}
		if len(cfg.Warnings) != 0 {
			t.Fatalf("unexpected warnings on valid array-of-tables: %v", cfg.Warnings)
		}
	})

	t.Run("5_multiline_literal_strings_and_comments", func(t *testing.T) {
		// Observed codex doctor --json: status=ok, model=lit-model.
		home := t.TempDir()
		codexDir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexDir, 0o755); err != nil {
			t.Fatal(err)
		}
		src := "# top comment\nmodel = 'lit-model' # inline comment\ndeveloper_instructions = \"\"\"\nline one\nline two\n\"\"\"\ncompact_prompt = '''\nraw \\n literal\n'''\n"
		if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexDir)
		t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home, "pig.json"))

		cfg := LoadConfig(t.TempDir(), home)
		if cfg.Model != "lit-model" {
			t.Fatalf("expected model=lit-model, got %q", cfg.Model)
		}
		if cfg.DeveloperInstructions != "line one\nline two\n" {
			t.Fatalf("unexpected developer_instructions: %q", cfg.DeveloperInstructions)
		}
		if cfg.CompactPrompt != "raw \\n literal\n" {
			t.Fatalf("unexpected compact_prompt (literal string must not unescape \\n): %q", cfg.CompactPrompt)
		}
	})

	t.Run("6_integers_and_booleans", func(t *testing.T) {
		// Observed codex doctor --json: status=ok, model=int-bool-m, net=restricted.
		home := t.TempDir()
		codexDir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexDir, 0o755); err != nil {
			t.Fatal(err)
		}
		src := "model = \"int-bool-m\"\nproject_doc_max_bytes = 65_536\nsandbox_mode = \"workspace-write\"\n[sandbox_workspace_write]\nnetwork_access = false\n"
		if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexDir)
		t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home, "pig.json"))

		cfg := LoadConfig(t.TempDir(), home)
		if cfg.Model != "int-bool-m" || cfg.ProjectDocMaxBytes != 65536 || cfg.SandboxWorkspaceWrite.NetworkAccess {
			t.Fatalf("unexpected int/bool config: model=%q maxBytes=%d net=%v", cfg.Model, cfg.ProjectDocMaxBytes, cfg.SandboxWorkspaceWrite.NetworkAccess)
		}
	})

	t.Run("7_duplicate_key_rejected_like_codex", func(t *testing.T) {
		// Observed codex doctor --json: status=fail (toml::from_str rejects duplicate keys).
		home := t.TempDir()
		codexDir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexDir, 0o755); err != nil {
			t.Fatal(err)
		}
		src := "model = \"first\"\nmodel = \"second\"\n"
		if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexDir)
		t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home, "pig.json"))

		cfg := LoadConfig(t.TempDir(), home)
		if cfg.Model != "" {
			t.Fatalf("duplicate key file must not apply any keys; got model=%q", cfg.Model)
		}
		if len(cfg.Warnings) == 0 {
			t.Fatalf("expected parse warning on duplicate key")
		}
	})

	t.Run("8_user_syntax_error_does_not_half_apply", func(t *testing.T) {
		// Observed codex doctor --json: status=fail (codex-rs/config/src/loader/mod.rs:677-681).
		// In pig-codex, nothing from the broken user config.toml is applied;
		// defaults and Pig-owned config.json still load.
		home := t.TempDir()
		codexDir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexDir, 0o755); err != nil {
			t.Fatal(err)
		}
		src := "model = \"should-not-load\"\nbroken = [1, 2\nsandbox_mode = \"read-only\"\n"
		if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		pigPath := filepath.Join(home, "pig.json")
		if err := SavePigConfig(pigPath, codexDir, PigConfigFile{Model: "pig-fallback"}); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexDir)
		t.Setenv("PIG_CODEX_CONFIG", pigPath)

		cfg := LoadConfig(t.TempDir(), home)
		if cfg.Model != "pig-fallback" {
			t.Fatalf("expected Pig-owned fallback model, got %q", cfg.Model)
		}
		if cfg.SandboxMode != SandboxWorkspaceWrite {
			t.Fatalf("broken user config must not half-apply sandbox_mode; got %q", cfg.SandboxMode)
		}
		if len(cfg.Warnings) == 0 {
			t.Fatalf("expected parse warning for broken user config.toml")
		}
	})

	t.Run("9_project_syntax_error_loads_nothing_from_project", func(t *testing.T) {
		// Observed codex doctor --json: status=fail (codex-rs/config/src/loader/mod.rs:1989-2000).
		// In pig-codex, nothing from the broken project file is applied.
		home := t.TempDir()
		codexDir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexDir, 0o755); err != nil {
			t.Fatal(err)
		}
		proj := t.TempDir()
		if err := os.MkdirAll(filepath.Join(proj, ".codex"), 0o755); err != nil {
			t.Fatal(err)
		}
		canonProj, err := filepath.EvalSymlinks(proj)
		if err != nil {
			canonProj = proj
		}
		userTOML := fmt.Sprintf("model = \"user-ok\"\n[projects.%q]\ntrust_level = \"trusted\"\n", canonProj)
		if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(userTOML), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(proj, ".codex", "config.toml"), []byte("model = \"proj-half\"\nsandbox_mode = \"read-only\"\nbroken = = =\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexDir)
		t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home, "pig.json"))

		cfg := LoadConfig(proj, home)
		if cfg.Model != "user-ok" {
			t.Fatalf("broken project config must not half-apply model; got %q", cfg.Model)
		}
		if cfg.SandboxMode != SandboxWorkspaceWrite {
			t.Fatalf("broken project config must not half-apply sandbox_mode; got %q", cfg.SandboxMode)
		}
		if len(cfg.Warnings) == 0 {
			t.Fatalf("expected parse warning for broken project config.toml")
		}
	})

	t.Run("10_quoted_mcp_server_name_with_dot", func(t *testing.T) {
		// Observed codex doctor --json: status=ok, model=mcp-m, mcp=1.
		home := t.TempDir()
		codexDir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexDir, 0o755); err != nil {
			t.Fatal(err)

		}
		src := strings.Join([]string{
			`model = "mcp-m"`,
			`[mcp_servers."my.srv"]`,
			`command = "echo"`,
			`args = ["a", "b"]`,
			`enabled = true`,
			`[mcp_servers."my.srv".env]`,
			`K = "V"`,
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", codexDir)
		t.Setenv("PIG_CODEX_CONFIG", filepath.Join(home, "pig.json"))

		cfg := LoadConfig(t.TempDir(), home)
		srv, ok := cfg.MCPServers["my.srv"]
		if !ok || srv.Command != "echo" || len(srv.Args) != 2 || srv.Env["K"] != "V" || srv.Enabled == nil || !*srv.Enabled {
			t.Fatalf("expected quoted dotted MCP server name to parse intact; got %+v", cfg.MCPServers)
		}
	})
}

// TestFolderTrustOnboardingWritesPigConfigAndReadsBoth verifies that trusting a
// project persists trust_level into Pig-owned config.json (never ~/.codex/config.toml),
// that LoadConfig reads trust from both files, and that the prompt trigger fires
// only when .codex files would otherwise be ignored.
func TestFolderTrustOnboardingWritesPigConfigAndReadsBoth(t *testing.T) {
	home := t.TempDir()
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	userTOML := filepath.Join(codexDir, "config.toml")
	origUser := "model = \"user-default\"\n"
	if err := os.WriteFile(userTOML, []byte(origUser), 0o644); err != nil {
		t.Fatal(err)
	}
	pigPath := filepath.Join(home, ".config", "pig-codex", "config.json")
	t.Setenv("CODEX_HOME", codexDir)
	t.Setenv("PIG_CODEX_CONFIG", pigPath)

	// 1. Directory without .codex files: ProjectHasIgnoredCodexFiles must be false.
	cleanDir := t.TempDir()
	cfgClean := LoadConfig(cleanDir, home)
	if cfgClean.ProjectHasIgnoredCodexFiles {
		t.Fatalf("clean directory without .codex files must not trigger trust prompt")
	}

	// 2. Directory with .codex/config.toml and no decision: ignored + prompt flag true.
	projDir := filepath.Join(t.TempDir(), "repo.with.dot")
	if err := os.MkdirAll(filepath.Join(projDir, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, ".codex", "config.toml"), []byte("sandbox_mode = \"read-only\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgBefore := LoadConfig(projDir, home)
	if cfgBefore.ProjectTrusted || !cfgBefore.ProjectHasIgnoredCodexFiles {
		t.Fatalf("expected untrusted project with ignored .codex files; trusted=%v ignored=%v", cfgBefore.ProjectTrusted, cfgBefore.ProjectHasIgnoredCodexFiles)
	}
	if cfgBefore.SandboxMode != SandboxWorkspaceWrite {
		t.Fatalf("untrusted project config must not apply; got %q", cfgBefore.SandboxMode)
	}

	// 3. Persist trust via saveProjectTrustDecision -> writes Pig-owned config.json, never ~/.codex.
	if err := saveProjectTrustDecision(pigPath, codexDir, cfgBefore.ProjectTrustTarget, "trusted"); err != nil {
		t.Fatalf("saveProjectTrustDecision: %v", err)
	}
	gotUser, err := os.ReadFile(userTOML)
	if err != nil || string(gotUser) != origUser {
		t.Fatalf("~/.codex/config.toml must remain read-only and untouched; got %q", string(gotUser))
	}

	// 4. Reload reads trust from Pig-owned config.json and applies project .codex/config.toml.
	cfgAfter := LoadConfig(projDir, home)
	if !cfgAfter.ProjectTrusted || cfgAfter.ProjectHasIgnoredCodexFiles {
		t.Fatalf("expected trusted project after saving decision; trusted=%v ignored=%v", cfgAfter.ProjectTrusted, cfgAfter.ProjectHasIgnoredCodexFiles)
	}
	if cfgAfter.SandboxMode != SandboxReadOnly {
		t.Fatalf("expected project sandbox_mode=read-only after trusting, got %q", cfgAfter.SandboxMode)
	}
}
