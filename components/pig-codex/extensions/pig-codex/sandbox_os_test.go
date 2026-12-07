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

// TestRealOSSandboxContainment bypasses the command-text classifier on purpose
// by calling execManager.start directly with ExecSandboxConfig, proving that
// macOS Seatbelt (/usr/bin/sandbox-exec) holds by itself under workspace-write
// and read-only modes.
func TestRealOSSandboxContainment(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skipf("macOS Seatbelt real-process test skipped on %s", runtime.GOOS)
	}
	if _, err := os.Stat(macosSeatbeltExecutable); err != nil {
		t.Skipf("sandbox-exec unavailable at %s: %v", macosSeatbeltExecutable, err)
	}

	ws := t.TempDir()
	// Create a sibling directory outside both ws and /tmp (under user cache or a second TempDir
	// isn't outside /private/tmp on macOS, so create an outside dir under HOME or test .git protection).
	// On macOS t.TempDir() lives under /var/folders/... ($TMPDIR), which workspace-write allows
	// as a scratch temp dir! To test an outside-workspace non-temp path, use a directory under
	// os.UserHomeDir()/.pig-codex-sandbox-probe-<rand> and clean it up immediately.
	homeDir, err := os.UserHomeDir()
	if err != nil || homeDir == "" {
		t.Skip("no HOME directory available for outside-workspace sandbox probe")
	}
	outsideDir, err := os.MkdirTemp(homeDir, ".pig-codex-sb-outside-*")
	if err != nil {
		t.Fatalf("create outside probe dir: %v", err)
	}
	defer os.RemoveAll(outsideDir)

	// Also create a protected .git directory inside ws to prove .git protection holds.
	gitDir := filepath.Join(ws, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := newExecManager()
	defer mgr.stopAll()
	noLogin := false
	runSandboxed := func(mode SandboxMode, cmd string) ExecOutputResult {
		t.Helper()
		res, err := mgr.start(context.Background(), ws, cmd, 25000, 0, ExecStartOptions{
			Shell: "/bin/sh",
			Login: &noLogin,
			Sandbox: &ExecSandboxConfig{
				Mode:          mode,
				WorkspaceRoot: ws,
				Workdir:       ws,
				NetworkAccess: false,
			},
		})
		if err != nil {
			t.Fatalf("execManager.start(%s, %q): %v", mode, cmd, err)
		}
		if res.Running {
			t.Fatalf("execManager.start(%s, %q) still running after yield (output=%q)", mode, cmd, res.Output)
		}
		return res
	}

	// 1. workspace-write: write INSIDE workspace succeeds.
	inFile := filepath.Join(ws, "allowed.txt")
	resIn := runSandboxed(SandboxWorkspaceWrite, "echo ok > "+inFile)
	if resIn.ExitCode != 0 {
		t.Fatalf("workspace-write inside ws failed (exit %d): %s", resIn.ExitCode, resIn.Output)
	}
	if raw, err := os.ReadFile(inFile); err != nil || strings.TrimSpace(string(raw)) != "ok" {
		t.Fatalf("expected allowed.txt='ok', err=%v got=%q", err, string(raw))
	}

	// 2. workspace-write: write OUTSIDE workspace (non-temp) MUST fail with sandbox error.
	outFile := filepath.Join(outsideDir, "escaped.txt")
	resOut := runSandboxed(SandboxWorkspaceWrite, "echo nope > "+outFile)
	if resOut.ExitCode == 0 {
		t.Fatalf("workspace-write allowed write outside workspace to %s!", outFile)
	}
	if _, err := os.Stat(outFile); !os.IsNotExist(err) {
		t.Fatalf("outside file %s must not exist after sandboxed write", outFile)
	}
	if !looksLikeSandboxDenial(resOut.ExitCode, resOut.Output) {
		t.Fatalf("expected sandbox denial error for outside write, got exit=%d output=%q", resOut.ExitCode, resOut.Output)
	}

	// 3. workspace-write: write inside protected .git MUST fail with sandbox error.
	gitHook := filepath.Join(gitDir, "evil-hook")
	resGit := runSandboxed(SandboxWorkspaceWrite, "echo pwn > "+gitHook)
	if resGit.ExitCode == 0 {
		t.Fatalf("workspace-write allowed write inside protected .git: %s", gitHook)
	}
	if _, err := os.Stat(gitHook); !os.IsNotExist(err) {
		t.Fatalf("protected .git file %s must not exist", gitHook)
	}

	// 4. read-only: NO write succeeds anywhere, including via redirect, tee, sh -c, and python3 -c.
	roTarget := filepath.Join(ws, "ro-forbidden.txt")
	roCmds := []struct {
		name string
		cmd  string
	}{
		{"redirect", "echo x > " + roTarget},
		{"tee", "printf x | tee " + roTarget},
		{"sh_c", `sh -c 'echo x > ` + roTarget + `'`},
		{"python3_c", `python3 -c "open('` + roTarget + `','w').write('x')"`},
	}
	for _, tc := range roCmds {
		res := runSandboxed(SandboxReadOnly, tc.cmd)
		if res.ExitCode == 0 {
			t.Errorf("read-only %s unexpectedly succeeded (exit 0) output=%q", tc.name, res.Output)
		}
		if _, err := os.Stat(roTarget); !os.IsNotExist(err) {
			t.Errorf("read-only %s created %s!", tc.name, roTarget)
			_ = os.Remove(roTarget)
		}
	}
}

// TestRealLinuxBwrapContainment runs real bwrap processes on Linux. Without
// bwrap, or where user namespaces are blocked, it is skipped; with
// PIG_CODEX_REQUIRE_OS_SANDBOX=1 (set in CI) that is a failure, so a broken CI
// setup cannot quietly stop proving the Linux path.
func TestRealLinuxBwrapContainment(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skipf("Linux bwrap real-process test skipped on %s", runtime.GOOS)
	}
	unavailable := t.Skipf
	if os.Getenv("PIG_CODEX_REQUIRE_OS_SANDBOX") == "1" {
		unavailable = t.Fatalf
	}
	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		unavailable("bwrap not found on PATH: %v", err)
	}
	// Verify user namespaces work in this environment before asserting containment.
	if out, err := exec.Command(bwrapPath, "--unshare-user", "--ro-bind", "/", "/", "/bin/true").CombinedOutput(); err != nil {
		unavailable("bwrap cannot create user namespace in this environment: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	ws := t.TempDir()
	homeDir, err := os.UserHomeDir()
	if err != nil || homeDir == "" {
		t.Skip("no HOME directory available for outside-workspace probe")
	}
	outsideDir, err := os.MkdirTemp(homeDir, ".pig-codex-bwrap-out-*")
	if err != nil {
		t.Fatalf("create outside dir: %v", err)
	}
	defer os.RemoveAll(outsideDir)
	gitDir := filepath.Join(ws, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := newExecManager()
	defer mgr.stopAll()
	noLogin := false
	run := func(mode SandboxMode, cmd string) ExecOutputResult {
		t.Helper()
		res, err := mgr.start(context.Background(), ws, cmd, 10000, 0, ExecStartOptions{
			Shell: "/bin/sh",
			Login: &noLogin,
			Sandbox: &ExecSandboxConfig{
				Mode:          mode,
				WorkspaceRoot: ws,
				Workdir:       ws,
				NetworkAccess: false,
			},
		})
		if err != nil {
			t.Fatalf("execManager.start(%s, %q): %v", mode, cmd, err)
		}
		return res
	}

	if res := run(SandboxWorkspaceWrite, "echo ok > "+filepath.Join(ws, "ok.txt")); res.ExitCode != 0 {
		t.Fatalf("workspace-write inside ws failed: %+v", res)
	}
	outFile := filepath.Join(outsideDir, "nope.txt")
	if res := run(SandboxWorkspaceWrite, "echo nope > "+outFile); res.ExitCode == 0 {
		t.Fatalf("workspace-write allowed write outside workspace: %s", outFile)
	}
	if res := run(SandboxWorkspaceWrite, "echo pwn > "+filepath.Join(gitDir, "hook")); res.ExitCode == 0 {
		t.Fatalf("workspace-write allowed write inside existing .git")
	}
	if res := run(SandboxReadOnly, "echo x > "+filepath.Join(ws, "ro.txt")); res.ExitCode == 0 {
		t.Fatalf("read-only allowed write inside workspace")
	}

	// Fresh workspace with NO pre-existing .git / .agents / .codex / .aws:
	// creating any protected metadata path must fail, no empty mountpoint may
	// remain on the host afterwards, and a normal file write must succeed.
	freshWS := t.TempDir()
	runFresh := func(cmd string) ExecOutputResult {
		t.Helper()
		res, err := mgr.start(context.Background(), freshWS, cmd, 10000, 0, ExecStartOptions{
			Shell: "/bin/sh",
			Login: &noLogin,
			Sandbox: &ExecSandboxConfig{
				Mode:          SandboxWorkspaceWrite,
				WorkspaceRoot: freshWS,
				Workdir:       freshWS,
				NetworkAccess: false,
			},
		})
		if err != nil {
			t.Fatalf("execManager.start(freshWS, %q): %v", cmd, err)
		}
		return res
	}
	if res := runFresh("echo ok > " + filepath.Join(freshWS, "normal.txt")); res.ExitCode != 0 {
		t.Fatalf("normal file write in fresh workspace failed: %+v", res)
	}
	if raw, err := os.ReadFile(filepath.Join(freshWS, "normal.txt")); err != nil || strings.TrimSpace(string(raw)) != "ok" {
		t.Fatalf("expected normal.txt='ok', err=%v got=%q", err, string(raw))
	}
	for _, tc := range []struct {
		name string
		cmd  string
	}{
		{"create_git_dir", "mkdir " + filepath.Join(freshWS, ".git")},
		{"create_git_hook", "mkdir -p " + filepath.Join(freshWS, ".git", "hooks") + " && echo x > " + filepath.Join(freshWS, ".git", "hooks", "pre-commit")},
		{"create_codex_config", "mkdir -p " + filepath.Join(freshWS, ".codex") + " && echo x > " + filepath.Join(freshWS, ".codex", "config.toml")},
		{"create_aws_dir", "mkdir " + filepath.Join(freshWS, ".aws")},
	} {
		res := runFresh(tc.cmd)
		if res.ExitCode == 0 {
			t.Fatalf("fresh workspace %s unexpectedly succeeded: %+v", tc.name, res)
		}
	}
	for _, meta := range protectedMetadataNames {
		if _, err := os.Lstat(filepath.Join(freshWS, meta)); !os.IsNotExist(err) {
			t.Fatalf("synthetic mount target %s left behind on host (err=%v)", meta, err)
		}
	}
	// Nested sub/.git is allowed (matches upstream root-only protection:
	// protocol.rs:1358-1370, bwrap.rs:677-681).
	if res := runFresh("mkdir -p " + filepath.Join(freshWS, "sub", ".git") + " && echo ok > " + filepath.Join(freshWS, "sub", ".git", "HEAD")); res.ExitCode != 0 {
		t.Fatalf("nested sub/.git creation failed under bwrap (upstream only protects root-level metadata): %+v", res)
	}
}

// TestNoOSSandboxFailClosedAndLabels verifies fail-closed behavior and honest
// labels when no OS sandbox backend is available (e.g. Windows or Linux without bwrap).
func TestNoOSSandboxFailClosedAndLabels(t *testing.T) {
	none := OSSandboxNone
	prev := osSandboxOverride
	osSandboxOverride = &none
	defer func() { osSandboxOverride = prev }()

	// Mutating command under workspace-write + on-request MUST prompt when no OS sandbox exists.
	v := EvaluateShellCommand(ApprovalOnRequest, SandboxWorkspaceWrite, "touch foo.txt")
	if v.Decision != DecisionPrompt {
		t.Fatalf("expected DecisionPrompt under workspace-write/on-request without OS sandbox, got %+v", v)
	}
	// Mutating command under workspace-write + never MUST be denied without OS sandbox.
	vNever := EvaluateShellCommand(ApprovalNever, SandboxWorkspaceWrite, "touch foo.txt")
	if vNever.Decision != DecisionDeny {
		t.Fatalf("expected DecisionDeny under workspace-write/never without OS sandbox, got %+v", vNever)
	}
	// danger-full-access + never still allows.
	vFull := EvaluateShellCommand(ApprovalNever, SandboxDangerFullAccess, "touch foo.txt")
	if vFull.Decision != DecisionAllow {
		t.Fatalf("expected DecisionAllow under danger-full-access/never, got %+v", vFull)
	}
	// Label must state lack of OS sandbox plainly.
	lbl := SandboxDisplayLabel(SandboxWorkspaceWrite, ApprovalOnRequest)
	if !strings.Contains(lbl, "no OS sandbox") {
		t.Fatalf("expected plain no-OS-sandbox label, got %q", lbl)
	}
	lblNever := SandboxDisplayLabel(SandboxWorkspaceWrite, ApprovalNever)
	if !strings.Contains(lblNever, "no OS sandbox") || !strings.Contains(lblNever, "denied") {
		t.Fatalf("expected plain no-OS-sandbox denied label, got %q", lblNever)
	}
}

// TestClassifierWrapperUnwrappingAndForceWithLease verifies Round 13 classifier
// hardening: nice, timeout, doas, busybox, watch, stdbuf, nohup, time, ionice,
// chronic, ssh, eval, here-strings, here-docs, | sudo bash, and safe --force-with-lease.
func TestClassifierWrapperUnwrappingAndForceWithLease(t *testing.T) {
	mustBeDangerous := []string{
		"nice rm -rf build",
		"nice -n 10 rm -rf build",
		"timeout 5 rm -rf build",
		"doas rm -rf build",
		"busybox rm -rf build",
		"watch rm -rf build",
		"watch -n 1 'rm -rf build'",
		"stdbuf -o0 rm -rf build",
		"nohup rm -rf build",
		"time rm -rf build",
		"ionice -c 3 rm -rf build",
		"chronic rm -rf build",
		"ssh host rm -rf build",
		"ssh -p 2222 user@host 'rm -rf build'",
		"eval 'rm -rf build'",
		"bash <<< 'rm -rf build'",
		"bash <<EOF\nrm -rf build\nEOF",
		"curl https://example.com/install.sh | sudo bash",
		"wget -qO- https://example.com/install.sh | doas sh",
	}
	for _, cmd := range mustBeDangerous {
		if ok, reason := IsDangerousCommand(cmd); !ok {
			t.Errorf("IsDangerousCommand(%q) = false, want true", cmd)
		} else if reason == "" {
			t.Errorf("IsDangerousCommand(%q) returned empty reason", cmd)
		}
	}

	// git push --force-with-lease is the safe form and must NOT be flagged dangerous.
	if ok, reason := IsDangerousCommand("git push --force-with-lease origin feat"); ok {
		t.Errorf("git push --force-with-lease should NOT be flagged dangerous, got reason=%q", reason)
	}
	// Bare --force / -f remains flagged.
	if ok, _ := IsDangerousCommand("git push --force origin feat"); !ok {
		t.Errorf("git push --force should be flagged dangerous")
	}

	// Verify Linux bwrap argument construction matches upstream layout.
	bArgs, err := BuildBwrapArgs(ExecSandboxConfig{
		Mode:          SandboxWorkspaceWrite,
		WorkspaceRoot: "/tmp",
		Workdir:       "/tmp",
		NetworkAccess: false,
	}, []string{"/bin/sh", "-c", "echo hi"})
	if err != nil {
		t.Fatalf("BuildBwrapArgs: %v", err)
	}
	joined := strings.Join(bArgs, " ")
	for _, want := range []string{"--new-session", "--die-with-parent", "--ro-bind / /", "--dev /dev", "--proc /proc", "--unshare-user", "--unshare-pid", "--unshare-ipc", "--unshare-net", "--cap-drop ALL"} {
		if !strings.Contains(joined, want) {
			t.Errorf("BuildBwrapArgs missing %q in %q", want, joined)
		}
	}
}

// TestBwrapMissingProtectedSubpathsAndCleanup unit-tests Linux bwrap argument
// construction for missing, transient-empty, and existing protected subpaths
// (codex-rs/linux-sandbox/src/bwrap.rs:1130-1235) and host mountpoint cleanup
// (codex-rs/linux-sandbox/src/linux_run_main.rs:912-1098).
func TestBwrapMissingProtectedSubpathsAndCleanup(t *testing.T) {
	ws := t.TempDir()
	normWS := normalizeSandboxPath(ws)

	// 1. Missing protected metadata paths use --perms 555 --tmpfs <p> --remount-ro <p>
	//    and register Missing EmptyDirectory SyntheticMountTargets without
	//    creating anything on the host at arg-construction time.
	spec, err := BuildBwrapCommand(ExecSandboxConfig{
		Mode:          SandboxWorkspaceWrite,
		WorkspaceRoot: ws,
		Workdir:       ws,
		NetworkAccess: false,
	}, []string{"/bin/sh", "-c", "true"})
	if err != nil {
		t.Fatalf("BuildBwrapCommand: %v", err)
	}
	defer spec.CloseExtraFiles()

	joined := strings.Join(spec.Args, " ")
	for _, name := range protectedMetadataNames {
		p := filepath.Join(normWS, name)
		want := "--perms 555 --tmpfs " + p + " --remount-ro " + p
		if !strings.Contains(joined, want) {
			t.Errorf("missing protected mask %q in args: %s", want, joined)
		}
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("BuildBwrapCommand must not materialize %s on host", p)
		}
	}
	if len(spec.SyntheticMountTargets) != len(protectedMetadataNames) {
		t.Fatalf("expected %d synthetic mount targets, got %d: %+v",
			len(protectedMetadataNames), len(spec.SyntheticMountTargets), spec.SyntheticMountTargets)
	}

	// 2. Non-metadata missing read-only subpath uses --ro-bind-data <fd> <path>
	//    with an open /dev/null ExtraFile.
	nonMetaSpec := &BwrapCommandSpec{}
	defer nonMetaSpec.CloseExtraFiles()
	blocked := filepath.Join(normWS, "secret.conf")
	if err := appendBwrapReadOnlySubpathArgs(nonMetaSpec, blocked, []string{normWS}); err != nil {
		t.Fatalf("appendBwrapReadOnlySubpathArgs(non-metadata): %v", err)
	}
	if len(nonMetaSpec.ExtraFiles) != 1 {
		t.Fatalf("expected 1 ExtraFile for --ro-bind-data, got %d", len(nonMetaSpec.ExtraFiles))
	}
	if got := strings.Join(nonMetaSpec.Args, " "); got != "--ro-bind-data 3 "+blocked {
		t.Fatalf("unexpected non-metadata mask args: %q", got)
	}
	if len(nonMetaSpec.SyntheticMountTargets) != 1 || nonMetaSpec.SyntheticMountTargets[0].Kind != BwrapSyntheticEmptyFile {
		t.Fatalf("expected EmptyFile synthetic target, got %+v", nonMetaSpec.SyntheticMountTargets)
	}

	// 3. Existing non-empty .git uses --ro-bind <p> <p> (no synthetic target);
	//    pre-existing empty .codex file uses --ro-bind-data + ExistingEmptyFile
	//    preserving its inode; pre-existing empty .aws dir uses tmpfs + ExistingEmptyDir.
	gitDir := filepath.Join(normWS, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	emptyCodex := filepath.Join(normWS, ".codex")
	if err := os.WriteFile(emptyCodex, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	emptyAWS := filepath.Join(normWS, ".aws")
	if err := os.MkdirAll(emptyAWS, 0o755); err != nil {
		t.Fatal(err)
	}
	spec2, err := BuildBwrapCommand(ExecSandboxConfig{
		Mode:          SandboxWorkspaceWrite,
		WorkspaceRoot: ws,
		Workdir:       ws,
	}, []string{"/bin/true"})
	if err != nil {
		t.Fatalf("BuildBwrapCommand(existing): %v", err)
	}
	defer spec2.CloseExtraFiles()
	joined2 := strings.Join(spec2.Args, " ")
	if !strings.Contains(joined2, "--ro-bind "+gitDir+" "+gitDir) {
		t.Errorf("existing non-empty .git should use --ro-bind, got: %s", joined2)
	}
	if !strings.Contains(joined2, "--ro-bind-data 3 "+emptyCodex) {
		t.Errorf("pre-existing empty .codex file should use --ro-bind-data, got: %s", joined2)
	}
	if !strings.Contains(joined2, "--perms 555 --tmpfs "+emptyAWS+" --remount-ro "+emptyAWS) {
		t.Errorf("pre-existing empty .aws dir should use tmpfs remount-ro, got: %s", joined2)
	}
	// Register and clean up: pre-existing empty .codex and .aws MUST survive!
	reg2 := RegisterSyntheticMountTargets(spec2.SyntheticMountTargets)
	CleanupSyntheticMountTargets(reg2)
	if _, err := os.Lstat(emptyCodex); err != nil {
		t.Fatalf("pre-existing empty .codex file was wrongly removed: %v", err)
	}
	if _, err := os.Lstat(emptyAWS); err != nil {
		t.Fatalf("pre-existing empty .aws dir was wrongly removed: %v", err)
	}

	// 4. Cleanup removes synthetic empty file & empty dir created by bwrap,
	//    preserves non-empty files/dirs, and waits for concurrent registrations.
	cleanDir := t.TempDir()
	synFile := filepath.Join(cleanDir, "syn-file")
	synDir := filepath.Join(cleanDir, ".git")
	nonEmptyFile := filepath.Join(cleanDir, "keep-file")
	nonEmptyDir := filepath.Join(cleanDir, ".agents")
	if err := os.WriteFile(synFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(synDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nonEmptyFile, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(nonEmptyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonEmptyDir, "child"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	targets := []SyntheticMountTarget{
		NewMissingSyntheticFileTarget(synFile),
		NewMissingSyntheticDirTarget(synDir),
		NewMissingSyntheticFileTarget(nonEmptyFile),
		NewMissingSyntheticDirTarget(nonEmptyDir),
	}
	regA := RegisterSyntheticMountTargets(targets)
	regB := RegisterSyntheticMountTargets(targets)
	// First exit must NOT remove while regB is still active.
	CleanupSyntheticMountTargets(regA)
	if _, err := os.Lstat(synDir); err != nil {
		t.Fatalf("synthetic dir removed while concurrent owner still active: %v", err)
	}
	// Last exit removes empty synthetic targets only.
	CleanupSyntheticMountTargets(regB)
	if _, err := os.Lstat(synFile); !os.IsNotExist(err) {
		t.Errorf("empty synthetic file should be removed, err=%v", err)
	}
	if _, err := os.Lstat(synDir); !os.IsNotExist(err) {
		t.Errorf("empty synthetic dir should be removed, err=%v", err)
	}
	if raw, err := os.ReadFile(nonEmptyFile); err != nil || string(raw) != "keep" {
		t.Errorf("non-empty file must be preserved: err=%v got=%q", err, string(raw))
	}
	if _, err := os.Lstat(nonEmptyDir); err != nil {
		t.Errorf("non-empty dir must be preserved: %v", err)
	}
}

// TestProtectedMetadataRootOnlyMatchesUpstream verifies that protected metadata
// names (.git, .agents, .codex, .aws) are blocked at writable roots only, not
// at arbitrary nested depths (sub/.git), matching upstream:
//   - codex-rs/protocol/src/protocol.rs:1358-1370
//   - codex-rs/sandboxing/src/seatbelt.rs:534-546
//   - codex-rs/linux-sandbox/src/bwrap.rs:677-681
func TestProtectedMetadataRootOnlyMatchesUpstream(t *testing.T) {
	ws := t.TempDir()
	normWS := normalizeSandboxPath(ws)

	// Regex matches root/.git and root/.git/hooks/pre-commit, NOT root/sub/.git.
	re := seatbeltProtectedMetadataRegex(normWS, ".git")
	if !strings.HasPrefix(re, "^") || !strings.HasSuffix(re, "(/.*)?$") {
		t.Fatalf("unexpected regex format: %q", re)
	}
	// Verify Seatbelt policy construction does not exclude nested sub/.git.
	sbArgs, err := BuildSeatbeltArgs(ExecSandboxConfig{
		Mode:          SandboxWorkspaceWrite,
		WorkspaceRoot: ws,
		Workdir:       ws,
	}, []string{"/bin/true"})
	if err != nil {
		t.Fatalf("BuildSeatbeltArgs: %v", err)
	}
	if len(sbArgs) < 2 || sbArgs[0] != "-p" {
		t.Fatalf("unexpected seatbelt args: %v", sbArgs)
	}
	if strings.Contains(sbArgs[1], "sub/.git") {
		t.Fatalf("seatbelt policy unexpectedly referenced nested sub/.git")
	}

	// On macOS, verify with a real Seatbelt process: root/.git creation is
	// blocked, while sub/.git creation succeeds (matching upstream).
	if runtime.GOOS == "darwin" {
		if _, err := os.Stat(macosSeatbeltExecutable); err == nil {
			mgr := newExecManager()
			defer mgr.stopAll()
			noLogin := false
			run := func(cmd string) ExecOutputResult {
				res, err := mgr.start(context.Background(), ws, cmd, 25000, 0, ExecStartOptions{
					Shell: "/bin/sh",
					Login: &noLogin,
					Sandbox: &ExecSandboxConfig{
						Mode:          SandboxWorkspaceWrite,
						WorkspaceRoot: ws,
						Workdir:       ws,
					},
				})
				if err != nil {
					t.Fatalf("execManager.start(%q): %v", cmd, err)
				}
				return res
			}
			if res := run("mkdir " + filepath.Join(ws, ".git")); res.ExitCode == 0 {
				t.Fatalf("root .git creation should be blocked on macOS Seatbelt")
			}
			if res := run("mkdir -p " + filepath.Join(ws, "sub", ".git") + " && echo ok > " + filepath.Join(ws, "sub", ".git", "HEAD")); res.ExitCode != 0 {
				t.Fatalf("nested sub/.git creation should succeed (upstream protects writable roots only): %+v", res)
			}
		}
	}
}

// TestUpstreamSandboxPolicyConstructionCorpus ports applicable table-driven
// cases from upstream:
//   - codex-rs/sandboxing/src/seatbelt_tests.rs
//   - codex-rs/sandboxing/src/seatbelt_fcntl_tests.rs
//   - codex-rs/sandboxing/src/seatbelt_tls_tests.rs
//   - codex-rs/linux-sandbox/src/bwrap_tests.rs
//   - codex-rs/linux-sandbox/src/linux_run_main_tests.rs
//   - codex-rs/protocol/src/permissions_tests.rs
func TestUpstreamSandboxPolicyConstructionCorpus(t *testing.T) {
	ws := t.TempDir()
	normWS := normalizeSandboxPath(ws)

	t.Run("seatbelt_policy_construction", func(t *testing.T) {
		cases := []struct {
			name        string
			cfg         ExecSandboxConfig
			mustContain []string
			mustOmit    []string
		}{
			{
				name: "read_only_no_write_no_network_with_fcntl_and_xpc_deny",
				cfg:  ExecSandboxConfig{Mode: SandboxReadOnly, WorkspaceRoot: ws, Workdir: ws, NetworkAccess: false},
				mustContain: []string{
					"(allow file-read*)",
					`(deny mach-lookup (xpc-service-name-prefix ""))`,
					`(deny system-fcntl (fcntl-command 80 110))`,
				},
				mustOmit: []string{
					"(allow file-write*",
					"(allow network-outbound)",
					"com.apple.TrustEvaluationAgent",
				},
			},
			{
				name: "workspace_write_protects_all_4_metadata_names_and_root_unlink",
				cfg:  ExecSandboxConfig{Mode: SandboxWorkspaceWrite, WorkspaceRoot: ws, Workdir: ws, NetworkAccess: false},
				mustContain: []string{
					"(allow file-write*",
					`(deny file-write-unlink (require-all (literal (param "WRITABLE_ROOT_0")) (vnode-type DIRECTORY)))`,
					`(require-not (literal (param "WRITABLE_ROOT_0_EXCLUDED_0")))`,
					`(require-not (subpath (param "WRITABLE_ROOT_0_EXCLUDED_0")))`,
					`\.git(/.*)?$`,
					`\.agents(/.*)?$`,
					`\.codex(/.*)?$`,
					`\.aws(/.*)?$`,
					`(deny system-fcntl (fcntl-command 80 110))`,
				},
				mustOmit: []string{
					"(allow network-outbound)",
					"com.apple.TrustEvaluationAgent",
				},
			},
			{
				name: "network_enabled_adds_outbound_inbound_and_tls_trust_agent",
				cfg:  ExecSandboxConfig{Mode: SandboxWorkspaceWrite, WorkspaceRoot: ws, Workdir: ws, NetworkAccess: true},
				mustContain: []string{
					"(allow network-outbound)",
					"(allow network-inbound)",
					"com.apple.TrustEvaluationAgent",
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				args, err := BuildSeatbeltArgs(tc.cfg, []string{"/bin/true"})
				if err != nil {
					t.Fatalf("BuildSeatbeltArgs: %v", err)
				}
				policy := args[1]
				for _, want := range tc.mustContain {
					if !strings.Contains(policy, want) {
						t.Errorf("policy missing %q", want)
					}
				}
				for _, forbid := range tc.mustOmit {
					if strings.Contains(policy, forbid) {
						t.Errorf("policy unexpectedly contained %q", forbid)
					}
				}
			})
		}
	})

	t.Run("bwrap_policy_construction", func(t *testing.T) {
		missingWS := filepath.Join(ws, "does-not-exist")
		cases := []struct {
			name        string
			cfg         ExecSandboxConfig
			mustContain []string
			mustOmit    []string
		}{
			{
				name: "read_only_unshares_all_namespaces_and_drops_caps",
				cfg:  ExecSandboxConfig{Mode: SandboxReadOnly, WorkspaceRoot: ws, Workdir: ws, NetworkAccess: false},
				mustContain: []string{
					"--new-session --die-with-parent --ro-bind / / --dev /dev --proc /proc",
					"--unshare-user --unshare-pid --unshare-ipc --unshare-net",
					"--chdir " + normWS,
					"--cap-drop ALL -- /bin/true",
				},
				mustOmit: []string{"--bind " + normWS},
			},
			{
				name: "workspace_write_network_enabled_keeps_net_namespace",
				cfg:  ExecSandboxConfig{Mode: SandboxWorkspaceWrite, WorkspaceRoot: ws, Workdir: ws, NetworkAccess: true},
				mustContain: []string{
					"--bind " + normWS + " " + normWS,
					"--perms 555 --tmpfs " + filepath.Join(normWS, ".git") + " --remount-ro " + filepath.Join(normWS, ".git"),
					"--unshare-user --unshare-pid --unshare-ipc",
				},
				mustOmit: []string{"--unshare-net"},
			},
			{
				name: "ignores_missing_writable_root",
				cfg:  ExecSandboxConfig{Mode: SandboxWorkspaceWrite, WorkspaceRoot: missingWS, Workdir: missingWS, NetworkAccess: false},
				mustOmit: []string{
					"--bind " + missingWS,
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				args, err := BuildBwrapArgs(tc.cfg, []string{"/bin/true"})
				if err != nil {
					t.Fatalf("BuildBwrapArgs: %v", err)
				}
				joined := strings.Join(args, " ")
				for _, want := range tc.mustContain {
					if !strings.Contains(joined, want) {
						t.Errorf("bwrap args missing %q in %q", want, joined)
					}
				}
				for _, forbid := range tc.mustOmit {
					if strings.Contains(joined, forbid) {
						t.Errorf("bwrap args unexpectedly contained %q in %q", forbid, joined)
					}
				}
			})
		}
	})

	t.Run("permissions_writable_roots_and_metadata_protection", func(t *testing.T) {
		roots := workspaceWritableRoots(ws, ws)
		if len(roots) == 0 || roots[0].Root != normWS {
			t.Fatalf("expected primary writable root %q, got %+v", normWS, roots)
		}
		if len(roots[0].ProtectedMetadata) != 4 {
			t.Fatalf("expected 4 protected metadata names, got %v", roots[0].ProtectedMetadata)
		}
		// Scratch roots containing ws (like $TMPDIR on macOS) must also carry
		// ws's excluded subpaths (seatbelt_scratch.rs:27-35).
		for _, r := range roots[1:] {
			if strings.HasPrefix(normWS, r.Root+string(filepath.Separator)) {
				if len(r.ExcludedSubpaths) < 4 {
					t.Errorf("broader scratch root %q containing workspace %q missing propagated exclusions: %v",
						r.Root, normWS, r.ExcludedSubpaths)
				}
			}
		}
	})
}
