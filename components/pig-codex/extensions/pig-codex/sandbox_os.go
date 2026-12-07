package pigcodex

import (
	"context"
	"embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed assets/sandbox/*.sbpl
var sandboxAssets embed.FS

func mustReadSandboxAsset(name string) string {
	raw, err := sandboxAssets.ReadFile("assets/sandbox/" + name)
	if err != nil {
		panic(fmt.Sprintf("missing embedded sandbox asset %s: %v", name, err))
	}
	return string(raw)
}

const (
	macosSeatbeltExecutable   = "/usr/bin/sandbox-exec"
	macosSeatbeltTLSTrustRule = "(allow mach-lookup (global-name \"com.apple.TrustEvaluationAgent\"))\n"
)

var (
	seatbeltBasePolicy            = mustReadSandboxAsset("seatbelt_base_policy.sbpl")
	seatbeltNetworkPolicy         = mustReadSandboxAsset("seatbelt_network_policy.sbpl")
	seatbeltPreferencesPolicy     = mustReadSandboxAsset("seatbelt_preferences_policy.sbpl")
	seatbeltReadOnlyPlatformRules = mustReadSandboxAsset("seatbelt_read_only_platform_defaults.sbpl")

	// Protected metadata directory names under writable roots, matching
	// codex-rs/protocol/src/permissions.rs:53-56.
	protectedMetadataNames = []string{".git", ".agents", ".codex", ".aws"}
)

// OSSandboxBackend describes the detected OS-level process containment backend.
type OSSandboxBackend string

const (
	OSSandboxNone     OSSandboxBackend = "none"
	OSSandboxSeatbelt OSSandboxBackend = "seatbelt"
	OSSandboxBwrap    OSSandboxBackend = "bwrap"
)

var (
	osSandboxProbeOnce sync.Once
	osSandboxDetected  OSSandboxBackend
	osSandboxBwrapPath string
	osSandboxOverride  *OSSandboxBackend // test-only override
)

// DetectOSSandboxBackend reports the OS-level process sandbox backend available
// on this host:
//   - darwin: /usr/bin/sandbox-exec (Seatbelt)
//   - linux:  bwrap on PATH that can really create its namespaces here
//   - windows / other: OSSandboxNone
func DetectOSSandboxBackend() OSSandboxBackend {
	if osSandboxOverride != nil {
		return *osSandboxOverride
	}
	osSandboxProbeOnce.Do(func() {
		switch runtime.GOOS {
		case "darwin":
			if info, err := os.Stat(macosSeatbeltExecutable); err == nil && !info.IsDir() {
				osSandboxDetected = OSSandboxSeatbelt
			} else {
				osSandboxDetected = OSSandboxNone
			}
		case "linux":
			// bwrap being installed is not enough: where unprivileged user
			// namespaces are restricted (Ubuntu 24.04's default AppArmor policy,
			// many containers) every sandboxed command would fail. Such a host has
			// no OS sandbox, and the policy layer then asks before mutating commands.
			if p, err := exec.LookPath("bwrap"); err == nil && p != "" && bwrapWorks(p) {
				osSandboxBwrapPath = p
				osSandboxDetected = OSSandboxBwrap
			} else {
				osSandboxDetected = OSSandboxNone
			}
		default:
			osSandboxDetected = OSSandboxNone
		}
	})
	return osSandboxDetected
}

// bwrapWorks runs a no-op under the namespaces BuildBwrapArgs always requests.
func bwrapWorks(bwrapPath string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, bwrapPath,
		"--new-session", "--die-with-parent", "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc",
		"--unshare-user", "--unshare-pid", "--unshare-ipc", "--unshare-net", "--cap-drop", "ALL",
		"--", "/bin/sh", "-c", ":").Run() == nil
}

// HasOSSandbox reports whether an OS-level process sandbox is active on this host.
func HasOSSandbox() bool {
	return DetectOSSandboxBackend() != OSSandboxNone
}

// SandboxDisplayLabel returns an honest user-facing label for the current
// sandbox mode + host OS sandbox capability. When no OS sandbox is available
// for a restricted mode, it states so in plain words rather than printing the
// bare mode name.
func SandboxDisplayLabel(sandbox SandboxMode, policy ApprovalPolicy) string {
	if sandbox == SandboxDangerFullAccess || HasOSSandbox() {
		return string(sandbox)
	}
	if policy == ApprovalNever {
		return fmt.Sprintf("%s (no OS sandbox: mutating commands denied)", sandbox)
	}
	return fmt.Sprintf("%s (no OS sandbox: commands ask first)", sandbox)
}

// ExecSandboxConfig configures OS-level process containment for a single shell invocation.
type ExecSandboxConfig struct {
	Mode          SandboxMode
	WorkspaceRoot string
	Workdir       string
	NetworkAccess bool
	// Bypass disables OS sandboxing for this invocation (used ONLY when
	// Mode == SandboxDangerFullAccess or after explicit user escalation approval).
	Bypass bool
}

// BuildSeatbeltArgs translates a SandboxMode + workspace root into `/usr/bin/sandbox-exec`
// arguments, porting upstream codex-rs/sandboxing/src/seatbelt.rs:428-546 and 772-1004:
//   - base policy (seatbelt_base_policy.sbpl)
//   - read policy: full disk read + preferences policy (matching upstream default read access)
//   - write policy:
//   - read-only: no file-write* grants (only /dev/null and PTY from base policy)
//   - workspace-write: writes allowed in workspace root + system temp dirs
//     (/private/tmp, /private/var/tmp, $TMPDIR) with protected metadata exclusions
//     (.git, .agents, .codex, .aws) and directory root-anchor unlink denies
//   - network policy: disabled by default in read-only and workspace-write unless NetworkAccess is true
//   - XPC mach-lookup deny + fcntl 80/110 deny (seatbelt.rs:957,974)
func BuildSeatbeltArgs(cfg ExecSandboxConfig, innerCmd []string) ([]string, error) {
	if len(innerCmd) == 0 {
		return nil, fmt.Errorf("seatbelt requires a command to execute")
	}

	var (
		sections []string
		params   []seatbeltParam
	)
	sections = append(sections, seatbeltBasePolicy)
	sections = append(sections, "; allow read-only file operations\n(allow file-read*)")

	if cfg.Mode == SandboxWorkspaceWrite {
		roots := workspaceWritableRoots(cfg.WorkspaceRoot, cfg.Workdir)
		writePolicy, writeParams := buildSeatbeltWritePolicy(roots)
		if writePolicy != "" {
			sections = append(sections, writePolicy)
			params = append(params, writeParams...)
		}
	}

	if cfg.NetworkAccess {
		netPolicy := "(allow network-outbound)\n(allow network-inbound)\n" +
			seatbeltNetworkPolicy + macosSeatbeltTLSTrustRule
		sections = append(sections, netPolicy)
	}

	sections = append(sections, seatbeltPreferencesPolicy)
	sections = append(sections, `(deny mach-lookup (xpc-service-name-prefix ""))`)
	// F_MAKECOMPRESSED = 80, F_TRANSFEREXTENTS = 110 (seatbelt.rs:973-975).
	sections = append(sections, `(deny system-fcntl (fcntl-command 80 110))`)

	fullPolicy := strings.Join(sections, "\n")
	args := make([]string, 0, 3+len(params)+len(innerCmd))
	args = append(args, "-p", fullPolicy)
	for _, p := range params {
		args = append(args, fmt.Sprintf("-D%s=%s", p.Key, p.Value))
	}
	args = append(args, "--")
	args = append(args, innerCmd...)
	return args, nil
}

type seatbeltParam struct {
	Key   string
	Value string
}

type writableRootSpec struct {
	Root              string
	ExcludedSubpaths  []string
	ProtectedMetadata []string
}

func normalizeSandboxPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

func workspaceWritableRoots(workspaceRoot, workdir string) []writableRootSpec {
	seen := map[string]bool{}
	var specs []writableRootSpec
	var workspaceExcluded []string
	addRoot := func(raw string, protectMetadata bool) {
		norm := normalizeSandboxPath(raw)
		if norm == "" || seen[norm] {
			return
		}
		seen[norm] = true
		spec := writableRootSpec{Root: norm}
		if protectMetadata {
			spec.ProtectedMetadata = append([]string(nil), protectedMetadataNames...)
			for _, name := range protectedMetadataNames {
				sub := filepath.Join(norm, name)
				spec.ExcludedSubpaths = append(spec.ExcludedSubpaths, sub)
				workspaceExcluded = append(workspaceExcluded, sub)
			}
		}
		specs = append(specs, spec)
	}

	if workspaceRoot != "" {
		addRoot(workspaceRoot, true)
	}
	if workdir != "" && normalizeSandboxPath(workdir) != normalizeSandboxPath(workspaceRoot) {
		addRoot(workdir, true)
	}

	// Temporary directories (matching upstream seatbelt_scratch.rs:38 and TMPDIR).
	// Also propagate workspace protected exclusions (.git, .codex, etc.) onto any
	// broader scratch root that contains the workspace (matching seatbelt_scratch.rs:27-35).
	addScratch := func(raw string) {
		norm := normalizeSandboxPath(raw)
		if norm == "" || seen[norm] {
			return
		}
		seen[norm] = true
		spec := writableRootSpec{Root: norm}
		for _, ex := range workspaceExcluded {
			if strings.HasPrefix(ex, norm+string(filepath.Separator)) || ex == norm {
				spec.ExcludedSubpaths = append(spec.ExcludedSubpaths, ex)
			}
		}
		specs = append(specs, spec)
	}
	if runtime.GOOS == "darwin" {
		addScratch("/private/tmp")
		addScratch("/private/var/tmp")
	} else {
		addScratch("/tmp")
		addScratch("/var/tmp")
	}
	if tmp := strings.TrimSpace(os.TempDir()); tmp != "" {
		addScratch(tmp)
	}
	return specs
}

func seatbeltProtectedMetadataRegex(root, name string) string {
	r := strings.TrimRight(root, "/")
	if r == "" {
		r = "/"
	}
	escRoot := regexp.QuoteMeta(r)
	escName := regexp.QuoteMeta(name)
	if r == "/" {
		return fmt.Sprintf("^/%s(/.*)?$", escName)
	}
	return fmt.Sprintf("^%s/%s(/.*)?$", escRoot, escName)
}

// buildSeatbeltWritePolicy ports codex-rs/sandboxing/src/seatbelt.rs:428-532.
func buildSeatbeltWritePolicy(roots []writableRootSpec) (string, []seatbeltParam) {
	if len(roots) == 0 {
		return "", nil
	}
	var (
		components   []string
		anchorDenies []string
		params       []seatbeltParam
	)
	for i, r := range roots {
		rootKey := fmt.Sprintf("WRITABLE_ROOT_%d", i)
		params = append(params, seatbeltParam{Key: rootKey, Value: r.Root})
		// Prevent replacing an authority boundary directory (seatbelt.rs:460-466).
		anchorDenies = append(anchorDenies, fmt.Sprintf(
			`(deny file-write-unlink (require-all (literal (param "%s")) (vnode-type DIRECTORY)))`,
			rootKey,
		))
		rootFilter := fmt.Sprintf(`(subpath (param "%s"))`, rootKey)
		if len(r.ExcludedSubpaths) == 0 && len(r.ProtectedMetadata) == 0 {
			components = append(components, rootFilter)
			continue
		}
		reqParts := []string{rootFilter}
		for j, ex := range r.ExcludedSubpaths {
			exKey := fmt.Sprintf("WRITABLE_ROOT_%d_EXCLUDED_%d", i, j)
			params = append(params, seatbeltParam{Key: exKey, Value: ex})
			reqParts = append(reqParts,
				fmt.Sprintf(`(require-not (literal (param "%s")))`, exKey),
				fmt.Sprintf(`(require-not (subpath (param "%s")))`, exKey),
			)
		}
		for _, metaName := range r.ProtectedMetadata {
			reStr := strings.ReplaceAll(seatbeltProtectedMetadataRegex(r.Root, metaName), `"`, `\"`)
			reqParts = append(reqParts, fmt.Sprintf(`(require-not (regex #"%s"))`, reStr))
		}
		components = append(components, fmt.Sprintf("(require-all %s )", strings.Join(reqParts, " ")))
	}
	var policies []string
	policies = append(policies, fmt.Sprintf("(allow file-write*\n%s\n)", strings.Join(components, " ")))
	policies = append(policies, anchorDenies...)
	return strings.Join(policies, "\n"), params
}

// BuildBwrapArgs builds Linux bubblewrap arguments mirroring
// codex-rs/linux-sandbox/src/bwrap.rs:334-396:
//   - --new-session --die-with-parent
//   - --ro-bind / /  --dev /dev  --proc /proc
//   - workspace-write: --bind <root> <root> for workspace + temp dirs, then
//     --ro-bind <subpath> <subpath> for existing .git / .agents / .codex / .aws
//   - --unshare-user --unshare-pid --unshare-ipc
//   - --unshare-net when NetworkAccess is false
//   - --cap-drop ALL -- <innerCmd...>
func BuildBwrapArgs(cfg ExecSandboxConfig, innerCmd []string) ([]string, error) {
	if len(innerCmd) == 0 {
		return nil, fmt.Errorf("bwrap requires a command to execute")
	}
	args := []string{
		"--new-session",
		"--die-with-parent",
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
	}
	if cfg.Mode == SandboxWorkspaceWrite {
		roots := workspaceWritableRoots(cfg.WorkspaceRoot, cfg.Workdir)
		// Bind writable roots first, then re-apply read-only binds on protected subpaths.
		var roSubpaths []string
		for _, r := range roots {
			if _, err := os.Stat(r.Root); err == nil {
				args = append(args, "--bind", r.Root, r.Root)
				roSubpaths = append(roSubpaths, r.ExcludedSubpaths...)
			}
		}
		sort.Strings(roSubpaths)
		for _, sub := range roSubpaths {
			if _, err := os.Stat(sub); err == nil {
				args = append(args, "--ro-bind", sub, sub)
			}
		}
	}
	args = append(args, "--unshare-user", "--unshare-pid", "--unshare-ipc")
	if !cfg.NetworkAccess {
		args = append(args, "--unshare-net")
	}
	if wd := normalizeSandboxPath(cfg.Workdir); wd != "" {
		args = append(args, "--chdir", wd)
	}
	args = append(args, "--cap-drop", "ALL", "--")
	args = append(args, innerCmd...)
	return args, nil
}

// wrapCommandWithOSSandbox wraps an inner command argv with the host's OS
// sandbox when cfg.Mode is read-only or workspace-write and !cfg.Bypass.
// Returns (program, args, sandboxed, err).
func wrapCommandWithOSSandbox(cfg ExecSandboxConfig, innerCmd []string) (string, []string, bool, error) {
	if len(innerCmd) == 0 {
		return "", nil, false, fmt.Errorf("empty command")
	}
	if cfg.Bypass || cfg.Mode == SandboxDangerFullAccess || cfg.Mode == "" {
		return innerCmd[0], innerCmd[1:], false, nil
	}
	switch DetectOSSandboxBackend() {
	case OSSandboxSeatbelt:
		sbArgs, err := BuildSeatbeltArgs(cfg, innerCmd)
		if err != nil {
			return "", nil, false, err
		}
		return macosSeatbeltExecutable, sbArgs, true, nil
	case OSSandboxBwrap:
		bwrapArgs, err := BuildBwrapArgs(cfg, innerCmd)
		if err != nil {
			return "", nil, false, err
		}
		prog := osSandboxBwrapPath
		if prog == "" {
			prog = "bwrap"
		}
		return prog, bwrapArgs, true, nil
	default:
		// No OS sandbox available: caller's policy layer has already enforced fail-closed
		// prompting (on-request / on-failure) or denial (never).
		return innerCmd[0], innerCmd[1:], false, nil
	}
}

// looksLikeSandboxDenial heuristically detects OS sandbox denial errors in
// stderr/output (EPERM / EACCES / Operation not permitted / Read-only file system)
// for upstream's on-failure escalation prompt (codex-rs/core/src/tools/orchestrator.rs).
func looksLikeSandboxDenial(exitCode int, output string) bool {
	if exitCode == 0 {
		return false
	}
	lower := strings.ToLower(output)
	for _, marker := range []string{
		"operation not permitted",
		"read-only file system",
		"permission denied",
		"sandbox-exec",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}
