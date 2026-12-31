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
	"strconv"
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
	cmd := exec.CommandContext(ctx, bwrapPath,
		"--new-session", "--die-with-parent", "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc",
		"--unshare-user", "--unshare-pid", "--unshare-ipc", "--unshare-net", "--cap-drop", "ALL",
		"--", "/bin/sh", "-c", ":")
	cmd.Env = BuildShellEnv(ShellEnvironmentPolicy{Inherit: ShellEnvInheritCore})
	return cmd.Run() == nil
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
	Mode                SandboxMode
	WorkspaceRoot       string
	Workdir             string
	WritableRoots       []string
	ReadOnlySubpaths    []string
	ExcludeTmpdirEnvVar bool
	ExcludeSlashTmp     bool
	NetworkAccess       bool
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
		roots := workspaceWritableRootsFromConfig(cfg)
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

// BwrapSyntheticMountKind mirrors codex-rs/linux-sandbox/src/bwrap.rs:148-151.
type BwrapSyntheticMountKind int

const (
	BwrapSyntheticEmptyFile BwrapSyntheticMountKind = iota
	BwrapSyntheticEmptyDirectory
)

type bwrapFileIdentity struct {
	Dev uint64
	Ino uint64
}

// SyntheticMountTarget tracks a host-side mountpoint that bubblewrap may create
// while masking a missing or transient-empty protected path, matching
// codex-rs/linux-sandbox/src/bwrap.rs:154-226.
type SyntheticMountTarget struct {
	Path        string
	Kind        BwrapSyntheticMountKind
	preExisting *bwrapFileIdentity
}

// NewMissingSyntheticFileTarget creates a target for a non-existent path masked
// via --ro-bind-data of /dev/null.
func NewMissingSyntheticFileTarget(path string) SyntheticMountTarget {
	return SyntheticMountTarget{Path: path, Kind: BwrapSyntheticEmptyFile}
}

// NewMissingSyntheticDirTarget creates a target for a non-existent protected
// metadata path masked via --perms 555 --tmpfs <p> --remount-ro <p>.
func NewMissingSyntheticDirTarget(path string) SyntheticMountTarget {
	return SyntheticMountTarget{Path: path, Kind: BwrapSyntheticEmptyDirectory}
}

// NewExistingEmptySyntheticTarget records a pre-existing empty file or empty
// directory's (dev, ino) so cleanup will not delete it if it is still the same
// inode after bwrap exits (bwrap.rs:179-193).
func NewExistingEmptySyntheticTarget(path string, kind BwrapSyntheticMountKind, info os.FileInfo) SyntheticMountTarget {
	t := SyntheticMountTarget{Path: path, Kind: kind}
	if dev, ino, ok := fileIdentity(info); ok {
		t.preExisting = &bwrapFileIdentity{Dev: dev, Ino: ino}
	}
	return t
}

// ShouldRemoveAfterBwrap reports whether cleanup may remove the host path
// after bwrap exits, matching bwrap.rs:207-225.
func (t SyntheticMountTarget) ShouldRemoveAfterBwrap(info os.FileInfo) bool {
	switch t.Kind {
	case BwrapSyntheticEmptyFile:
		if !info.Mode().IsRegular() || info.Size() != 0 {
			return false
		}
	case BwrapSyntheticEmptyDirectory:
		if !info.IsDir() {
			return false
		}
	}
	if t.preExisting != nil {
		dev, ino, ok := fileIdentity(info)
		if !ok {
			return false
		}
		return dev != t.preExisting.Dev || ino != t.preExisting.Ino
	}
	return true
}

// BwrapCommandSpec holds bubblewrap argv plus extra files (--ro-bind-data fds)
// and synthetic mount targets that must be cleaned up once bwrap exits.
type BwrapCommandSpec struct {
	Args                  []string
	ExtraFiles            []*os.File
	SyntheticMountTargets []SyntheticMountTarget
}

// CloseExtraFiles closes any /dev/null fds opened for --ro-bind-data.
func (s *BwrapCommandSpec) CloseExtraFiles() {
	if s == nil {
		return
	}
	for _, f := range s.ExtraFiles {
		if f != nil {
			_ = f.Close()
		}
	}
	s.ExtraFiles = nil
}

const (
	syntheticMountMarkerSynthetic = "synthetic\n"
	syntheticMountMarkerExisting  = "existing\n"
)

// SyntheticMountTargetRegistration mirrors
// codex-rs/linux-sandbox/src/linux_run_main.rs:53-57.
type SyntheticMountTargetRegistration struct {
	Target     SyntheticMountTarget
	MarkerFile string
	MarkerDir  string
}

var (
	syntheticMountMu      sync.Mutex
	syntheticMountActive  = map[string]int{}
	syntheticMountRegOnce sync.Once
	syntheticMountRegRoot string
)

// syntheticMountRegistryRoot mirrors
// codex-rs/linux-sandbox/src/linux_run_main.rs:1152-1178.
func syntheticMountRegistryRoot() string {
	syntheticMountRegOnce.Do(func() {
		tmpDir := os.TempDir()
		if resolved, err := filepath.EvalSymlinks(tmpDir); err == nil {
			tmpDir = resolved
		} else if abs, err := filepath.Abs(tmpDir); err == nil {
			tmpDir = abs
		}
		syntheticMountRegRoot = filepath.Join(tmpDir, fmt.Sprintf("codex-bwrap-synthetic-mount-targets-%d", os.Geteuid()))
	})
	return syntheticMountRegRoot
}

// checkSyntheticMountRegistryRoot refuses a registry root that is a symlink: it
// could redirect the bookkeeping into a writable root that does not overlap
// TMPDIR and so escapes the read-only mount (linux_run_main.rs:1168-1174).
// Upstream aborts its per-command helper; here the command is refused, since
// the name is predictable and in a shared temporary directory another user can
// create it, which must not take the whole agent down.
func checkSyntheticMountRegistryRoot() error {
	root := syntheticMountRegistryRoot()
	if info, err := os.Lstat(root); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("synthetic mount registry must not be a symlink: %s", root)
	}
	return nil
}

// hashSyntheticMountPath mirrors linux_run_main.rs:1180-1187 (FNV-1a 64-bit).
func hashSyntheticMountPath(path string) uint64 {
	var h uint64 = 0xcbf29ce484222325
	for i := range len(path) {
		h ^= uint64(path[i])
		h *= 0x100000001b3
	}
	return h
}

func syntheticMountMarkerDir(path string) string {
	return filepath.Join(syntheticMountRegistryRoot(), fmt.Sprintf("%016x", hashSyntheticMountPath(path)))
}

func syntheticMountMarkerContents(t SyntheticMountTarget) string {
	if t.preExisting != nil {
		return syntheticMountMarkerExisting
	}
	return syntheticMountMarkerSynthetic
}

// withSyntheticMountRegistryLock runs fn holding the in-process mutex and an
// exclusive flock on the registry lock file (linux_run_main.rs:1109-1146). When
// the registry cannot be locked it returns an error without running fn, as
// upstream aborts there: without the lock two processes can each conclude that
// they are the last owner of a mount point.
func withSyntheticMountRegistryLock(fn func() error) error {
	syntheticMountMu.Lock()
	defer syntheticMountMu.Unlock()
	if err := checkSyntheticMountRegistryRoot(); err != nil {
		return err
	}
	regRoot := syntheticMountRegistryRoot()
	if err := os.MkdirAll(regRoot, 0o700); err != nil {
		return fmt.Errorf("create synthetic mount registry %s: %w", regRoot, err)
	}
	lockFile, err := os.OpenFile(filepath.Join(regRoot, "lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("open synthetic mount registry lock: %w", err)
	}
	defer lockFile.Close()
	if err := flockFile(lockFile); err != nil {
		return fmt.Errorf("lock synthetic mount registry: %w", err)
	}
	defer func() { _ = funlockFile(lockFile) }()
	return fn()
}

func syntheticMountMarkerDirHasActiveProcessMatching(markerDir string, match func(markerPath string) bool) bool {
	entries, err := os.ReadDir(markerDir)
	if err != nil {
		return false
	}
	found := false
	for _, entry := range entries {
		name := entry.Name()
		pid, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		markerPath := filepath.Join(markerDir, name)
		if !processIsActive(pid) {
			_ = os.Remove(markerPath)
			continue
		}
		if !found && match(markerPath) {
			found = true
		}
	}
	return found
}

func syntheticMountMarkerDirHasActiveSyntheticOwner(markerDir string) bool {
	return syntheticMountMarkerDirHasActiveProcessMatching(markerDir, func(markerPath string) bool {
		raw, err := os.ReadFile(markerPath)
		return err == nil && string(raw) == syntheticMountMarkerSynthetic
	})
}

func syntheticMountMarkerDirHasActiveProcess(markerDir string) bool {
	return syntheticMountMarkerDirHasActiveProcessMatching(markerDir, func(string) bool { return true })
}

// releaseSyntheticMountOwnerLocked drops one in-process owner of a target and
// removes this process's marker when it was the last. The caller holds
// syntheticMountMu.
func releaseSyntheticMountOwnerLocked(reg SyntheticMountTargetRegistration) {
	p := reg.Target.Path
	if n := syntheticMountActive[p]; n > 1 {
		syntheticMountActive[p] = n - 1
		return
	}
	delete(syntheticMountActive, p)
	_ = os.Remove(reg.MarkerFile)
}

// RegisterSyntheticMountTargets registers synthetic mount targets both
// in-process (for concurrent commands in one pig-codex process) and in the
// cross-process registry under TMPDIR (matching linux_run_main.rs:912-970).
// A target that cannot be recorded is an error and nothing stays registered:
// a command whose mount points other processes cannot see must not start.
func RegisterSyntheticMountTargets(targets []SyntheticMountTarget) ([]SyntheticMountTargetRegistration, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	regs := make([]SyntheticMountTargetRegistration, 0, len(targets))
	err := withSyntheticMountRegistryLock(func() error {
		pidStr := strconv.Itoa(os.Getpid())
		for _, t := range targets {
			markerDir := syntheticMountMarkerDir(t.Path)
			if err := os.MkdirAll(markerDir, 0o700); err != nil {
				return fmt.Errorf("create synthetic mount marker directory %s: %w", markerDir, err)
			}
			if t.preExisting != nil &&
				(syntheticMountActive[t.Path] > 0 || syntheticMountMarkerDirHasActiveSyntheticOwner(markerDir)) {
				t.preExisting = nil
			}
			markerFile := filepath.Join(markerDir, pidStr)
			// Preserve "synthetic\n" if this process already owns a synthetic
			// registration for the same target.
			wantContent := syntheticMountMarkerContents(t)
			if existing, err := os.ReadFile(markerFile); err == nil && string(existing) == syntheticMountMarkerSynthetic {
				wantContent = syntheticMountMarkerSynthetic
			}
			if err := os.WriteFile(markerFile, []byte(wantContent), 0o600); err != nil {
				return fmt.Errorf("register synthetic mount target %s: %w", t.Path, err)
			}
			syntheticMountActive[t.Path]++
			regs = append(regs, SyntheticMountTargetRegistration{
				Target:     t,
				MarkerFile: markerFile,
				MarkerDir:  markerDir,
			})
		}
		return nil
	})
	if err != nil {
		syntheticMountMu.Lock()
		for i := len(regs) - 1; i >= 0; i-- {
			releaseSyntheticMountOwnerLocked(regs[i])
		}
		syntheticMountMu.Unlock()
		return nil, err
	}
	return regs, nil
}

// CleanupSyntheticMountTargets decrements in-process refcounts, removes this
// process's marker file only when its last in-process owner finishes, and
// removes the host mountpoint only when no active process (in-process or
// cross-process) still owns it (matching linux_run_main.rs:1035-1098). If the
// registry cannot be locked, the owners are released and the empty mount
// points stay on the host: removing one that another process still uses would
// detach that process's protection.
func CleanupSyntheticMountTargets(regs []SyntheticMountTargetRegistration) {
	if len(regs) == 0 {
		return
	}
	err := withSyntheticMountRegistryLock(func() error {
		for i := len(regs) - 1; i >= 0; i-- {
			releaseSyntheticMountOwnerLocked(regs[i])
		}
		for i := len(regs) - 1; i >= 0; i-- {
			reg := regs[i]
			if syntheticMountActive[reg.Target.Path] > 0 {
				continue
			}
			if syntheticMountMarkerDirHasActiveProcess(reg.MarkerDir) {
				continue
			}
			removeSyntheticMountTarget(reg.Target)
			_ = os.Remove(reg.MarkerDir)
		}
		return nil
	})
	if err != nil {
		syntheticMountMu.Lock()
		for i := len(regs) - 1; i >= 0; i-- {
			releaseSyntheticMountOwnerLocked(regs[i])
		}
		syntheticMountMu.Unlock()
	}
}

func removeSyntheticMountTarget(t SyntheticMountTarget) {
	info, err := os.Lstat(t.Path)
	if err != nil {
		return
	}
	if !t.ShouldRemoveAfterBwrap(info) {
		return
	}
	switch t.Kind {
	case BwrapSyntheticEmptyFile:
		_ = os.Remove(t.Path)
	case BwrapSyntheticEmptyDirectory:
		// os.Remove only removes an empty directory (ENOTEMPTY is ignored).
		_ = os.Remove(t.Path)
	}
}

func isProtectedMetadataName(name string) bool {
	for _, n := range protectedMetadataNames {
		if name == n {
			return true
		}
	}
	return false
}

func dirIsEmpty(path string) bool {
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) == 0
}

func findFirstNonExistentComponent(targetPath string) string {
	clean := filepath.Clean(targetPath)
	if !filepath.IsAbs(clean) {
		return ""
	}
	parts := strings.Split(strings.TrimPrefix(clean, string(filepath.Separator)), string(filepath.Separator))
	cur := string(filepath.Separator)
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		if _, err := os.Lstat(cur); os.IsNotExist(err) {
			return cur
		}
	}
	return ""
}

func isWithinPaths(path string, roots []string) bool {
	for _, r := range roots {
		if path == r || strings.HasPrefix(path, r+string(filepath.Separator)) {
			return true
		}
	}
	return false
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
	return resolveSymlinksBestEffort(abs)
}

// resolveSymlinksBestEffort resolves the longest existing prefix of abs through
// symlinks and appends any non-existent tail unchanged, so a denied subpath
// created after policy construction still resolves beneath its physical root
// (codex 0.179 #68036).
func resolveSymlinksBestEffort(abs string) string {
	clean := filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved
	}
	cur := clean
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur || parent == "" {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved
		}
	}
}

// sandboxPathAliases returns the literal absolute path and its best-effort
// symlink-resolved path, deduplicated, so Seatbelt/bwrap enforce exclusions at
// both configured and physical names.
func sandboxPathAliases(p string) []string {
	p = strings.TrimSpace(p)
	if p == "" {
		return nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	} else {
		abs = filepath.Clean(abs)
	}
	resolved := resolveSymlinksBestEffort(abs)
	if resolved == abs {
		return []string{abs}
	}
	return []string{abs, resolved}
}

func workspaceWritableRoots(workspaceRoot, workdir string) []writableRootSpec {
	return workspaceWritableRootsFromConfig(ExecSandboxConfig{
		Mode:          SandboxWorkspaceWrite,
		WorkspaceRoot: workspaceRoot,
		Workdir:       workdir,
	})
}

// workspaceWritableRootsFromConfig computes the writable roots and read-only
// subpaths for workspace-write mode, matching codex-rs/protocol/src/protocol.rs:1444-1532,
// codex-rs/protocol/src/permissions.rs:2350-2393, and seatbelt_scratch.rs:15-80.
func workspaceWritableRootsFromConfig(cfg ExecSandboxConfig) []writableRootSpec {
	seen := map[string]bool{}
	var specs []writableRootSpec
	var allExcluded []string

	var extraRO []string
	seenExtraRO := map[string]bool{}
	for _, raw := range cfg.ReadOnlySubpaths {
		for _, alias := range sandboxPathAliases(raw) {
			if alias != "" && !seenExtraRO[alias] {
				seenExtraRO[alias] = true
				extraRO = append(extraRO, alias)
				allExcluded = append(allExcluded, alias)
			}
		}
	}

	addExcluded := func(spec *writableRootSpec, ex string) {
		for _, existing := range spec.ExcludedSubpaths {
			if existing == ex {
				return
			}
		}
		spec.ExcludedSubpaths = append(spec.ExcludedSubpaths, ex)
	}

	addRoot := func(raw string, protectMetadata bool) {
		rootAliases := sandboxPathAliases(raw)
		norm := normalizeSandboxPath(raw)
		if norm == "" || seen[norm] {
			return
		}
		seen[norm] = true
		spec := writableRootSpec{Root: norm}
		metadataRoots := append([]string{norm}, rootAliases...)
		if protectMetadata {
			spec.ProtectedMetadata = append([]string(nil), protectedMetadataNames...)
			seenMetaRoot := map[string]bool{}
			for _, metaRoot := range metadataRoots {
				if metaRoot == "" || seenMetaRoot[metaRoot] {
					continue
				}
				seenMetaRoot[metaRoot] = true
				for _, name := range protectedMetadataNames {
					sub := filepath.Join(metaRoot, name)
					addExcluded(&spec, sub)
					allExcluded = append(allExcluded, sub)
				}
				// Also resolve .git file pointer (gitdir: ...) for worktrees/submodules
				// (protocol/src/permissions.rs:2363-2368).
				if gitdir := resolveGitdirFromDotGitFile(filepath.Join(metaRoot, ".git")); gitdir != "" {
					addExcluded(&spec, gitdir)
					allExcluded = append(allExcluded, gitdir)
				}
			}
		}
		for _, ro := range extraRO {
			for _, rootPath := range metadataRoots {
				if rootPath == "" {
					continue
				}
				if ro == rootPath || strings.HasPrefix(ro, rootPath+string(filepath.Separator)) {
					addExcluded(&spec, ro)
					break
				}
			}
		}
		specs = append(specs, spec)
	}

	if cfg.WorkspaceRoot != "" {
		addRoot(cfg.WorkspaceRoot, true)
	}
	if cfg.Workdir != "" && normalizeSandboxPath(cfg.Workdir) != normalizeSandboxPath(cfg.WorkspaceRoot) {
		addRoot(cfg.Workdir, true)
	}
	for _, extra := range cfg.WritableRoots {
		raw := strings.TrimSpace(extra)
		if raw == "" {
			continue
		}
		if !filepath.IsAbs(raw) && cfg.WorkspaceRoot != "" {
			raw = filepath.Join(cfg.WorkspaceRoot, raw)
		}
		addRoot(raw, true)
	}

	// Temporary directories: /tmp (unless ExcludeSlashTmp) and $TMPDIR (unless
	// ExcludeTmpdirEnvVar), matching protocol/src/protocol.rs:1475-1510.
	// Propagate protected exclusions onto any broader scratch root that contains
	// a workspace/configured root (matching seatbelt_scratch.rs:27-35).
	addScratch := func(raw string) {
		norm := normalizeSandboxPath(raw)
		if norm == "" || seen[norm] {
			return
		}
		seen[norm] = true
		spec := writableRootSpec{Root: norm}
		for _, ex := range allExcluded {
			if strings.HasPrefix(ex, norm+string(filepath.Separator)) || ex == norm {
				spec.ExcludedSubpaths = append(spec.ExcludedSubpaths, ex)
			}
		}
		specs = append(specs, spec)
	}
	if !cfg.ExcludeSlashTmp {
		if runtime.GOOS == "darwin" {
			addScratch("/private/tmp")
		} else {
			addScratch("/tmp")
		}
	}
	if !cfg.ExcludeTmpdirEnvVar {
		if tmp := strings.TrimSpace(os.Getenv("TMPDIR")); tmp != "" {
			addScratch(tmp)
		}
	}

	// Preserve write restrictions across overlapping Seatbelt writable grants
	// (codex-rs/protocol/src/permissions.rs #67096): a broader writable root
	// must inherit exclusions and protected metadata from narrower roots inside it,
	// unless an excluded subpath itself was explicitly requested as a writable root.
	for i := range specs {
		root := specs[i].Root
		existing := make(map[string]bool, len(specs[i].ExcludedSubpaths))
		for _, sub := range specs[i].ExcludedSubpaths {
			existing[sub] = true
		}
		for _, ex := range allExcluded {
			if existing[ex] || seen[ex] {
				continue
			}
			if ex == root || strings.HasPrefix(ex, root+string(filepath.Separator)) {
				specs[i].ExcludedSubpaths = append(specs[i].ExcludedSubpaths, ex)
				existing[ex] = true
			}
		}
	}
	return specs
}

func resolveGitdirFromDotGitFile(dotGitPath string) string {
	info, err := os.Stat(dotGitPath)
	if err != nil || info.IsDir() {
		return ""
	}
	raw, err := os.ReadFile(dotGitPath)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.SplitN(string(raw), "\n", 2)[0])
	if !strings.HasPrefix(strings.ToLower(line), "gitdir:") {
		return ""
	}
	target := strings.TrimSpace(line[len("gitdir:"):])
	if target == "" {
		return ""
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(dotGitPath), target)
	}
	return normalizeSandboxPath(target)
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
// codex-rs/linux-sandbox/src/bwrap.rs:334-396 and 1130-1235.
func BuildBwrapArgs(cfg ExecSandboxConfig, innerCmd []string) ([]string, error) {
	spec, err := BuildBwrapCommand(cfg, innerCmd)
	if err != nil {
		return nil, err
	}
	spec.CloseExtraFiles()
	return spec.Args, nil
}

// BuildBwrapCommand builds Linux bubblewrap arguments together with any
// ExtraFiles needed for --ro-bind-data and SyntheticMountTargets that must be
// cleaned up after bwrap exits (codex-rs/linux-sandbox/src/bwrap.rs:1130-1235).
func BuildBwrapCommand(cfg ExecSandboxConfig, innerCmd []string) (*BwrapCommandSpec, error) {
	if len(innerCmd) == 0 {
		return nil, fmt.Errorf("bwrap requires a command to execute")
	}
	spec := &BwrapCommandSpec{
		Args: []string{
			"--new-session",
			"--die-with-parent",
			"--ro-bind", "/", "/",
			"--dev", "/dev",
			"--proc", "/proc",
		},
	}
	if cfg.Mode == SandboxWorkspaceWrite {
		roots := workspaceWritableRootsFromConfig(cfg)
		// protected subpaths.
		var (
			allowedWritePaths []string
			roSubpaths        []string
			seenSub           = map[string]bool{}
		)
		for _, r := range roots {
			if _, err := os.Stat(r.Root); err == nil {
				spec.Args = append(spec.Args, "--bind", r.Root, r.Root)
				allowedWritePaths = append(allowedWritePaths, r.Root)
				for _, sub := range r.ExcludedSubpaths {
					if !seenSub[sub] {
						seenSub[sub] = true
						roSubpaths = append(roSubpaths, sub)
					}
				}
			}
		}
		sort.Strings(roSubpaths)
		for _, sub := range roSubpaths {
			if err := appendBwrapReadOnlySubpathArgs(spec, sub, allowedWritePaths); err != nil {
				spec.CloseExtraFiles()
				return nil, err
			}
		}
		// Protect the synthetic mount registry read-only where a writable bind
		// exposes it (codex-rs/linux-sandbox/src/bwrap.rs:723-740).
		if err := checkSyntheticMountRegistryRoot(); err != nil {
			spec.CloseExtraFiles()
			return nil, err
		}
		regRoot := syntheticMountRegistryRoot()
		var regMount string
		for _, wr := range allowedWritePaths {
			if regRoot == wr || strings.HasPrefix(regRoot, wr+string(filepath.Separator)) {
				regMount = regRoot
				break
			}
			if strings.HasPrefix(wr, regRoot+string(filepath.Separator)) {
				regMount = wr
				break
			}
		}
		if regMount != "" {
			if err := os.MkdirAll(regRoot, 0o700); err != nil {
				spec.CloseExtraFiles()
				return nil, fmt.Errorf("create synthetic mount registry %s: %w", regRoot, err)
			}
			spec.Args = append(spec.Args, "--ro-bind", regMount, regMount)
		}
	}
	spec.Args = append(spec.Args, "--unshare-user", "--unshare-pid", "--unshare-ipc")
	if !cfg.NetworkAccess {
		spec.Args = append(spec.Args, "--unshare-net")
	}
	if wd := normalizeSandboxPath(cfg.Workdir); wd != "" {
		spec.Args = append(spec.Args, "--chdir", wd)
	}
	spec.Args = append(spec.Args, "--cap-drop", "ALL", "--")
	spec.Args = append(spec.Args, innerCmd...)
	return spec, nil
}

// appendBwrapReadOnlySubpathArgs ports codex-rs/linux-sandbox/src/bwrap.rs:1131-1235.
func appendBwrapReadOnlySubpathArgs(spec *BwrapCommandSpec, subpath string, allowedWritePaths []string) error {
	if !isWithinPaths(subpath, allowedWritePaths) {
		return nil
	}
	// Check for a transient empty protected metadata path (bwrap.rs:1137-1152, 1332-1347).
	if isProtectedMetadataName(filepath.Base(subpath)) {
		if info, err := os.Lstat(subpath); err == nil {
			if info.Mode().IsRegular() && info.Size() == 0 {
				if err := appendBwrapEmptyFileBindData(spec, subpath); err != nil {
					return err
				}
				spec.SyntheticMountTargets = append(spec.SyntheticMountTargets,
					NewExistingEmptySyntheticTarget(subpath, BwrapSyntheticEmptyFile, info))
				return nil
			}
			if info.IsDir() && dirIsEmpty(subpath) {
				appendBwrapEmptyDirectoryArgs(spec, subpath)
				spec.SyntheticMountTargets = append(spec.SyntheticMountTargets,
					NewExistingEmptySyntheticTarget(subpath, BwrapSyntheticEmptyDirectory, info))
				return nil
			}
		}
	}
	if _, err := os.Lstat(subpath); os.IsNotExist(err) {
		firstMissing := findFirstNonExistentComponent(subpath)
		if firstMissing != "" && isWithinPaths(firstMissing, allowedWritePaths) {
			return appendBwrapMissingReadOnlySubpathArgs(spec, firstMissing)
		}
		return nil
	}
	spec.Args = append(spec.Args, "--ro-bind", subpath, subpath)
	return nil
}

func appendBwrapEmptyDirectoryArgs(spec *BwrapCommandSpec, path string) {
	spec.Args = append(spec.Args, "--perms", "555", "--tmpfs", path, "--remount-ro", path)
}

func appendBwrapEmptyFileBindData(spec *BwrapCommandSpec, path string) error {
	f, err := os.Open(os.DevNull)
	if err != nil {
		return fmt.Errorf("open %s for bwrap --ro-bind-data: %w", os.DevNull, err)
	}
	// Go assigns ExtraFiles[i] to child fd 3+i.
	fd := 3 + len(spec.ExtraFiles)
	spec.ExtraFiles = append(spec.ExtraFiles, f)
	spec.Args = append(spec.Args, "--ro-bind-data", fmt.Sprintf("%d", fd), path)
	return nil
}

func appendBwrapMissingReadOnlySubpathArgs(spec *BwrapCommandSpec, path string) error {
	if isProtectedMetadataName(filepath.Base(path)) {
		appendBwrapEmptyDirectoryArgs(spec, path)
		spec.SyntheticMountTargets = append(spec.SyntheticMountTargets, NewMissingSyntheticDirTarget(path))
		return nil
	}
	if err := appendBwrapEmptyFileBindData(spec, path); err != nil {
		return err
	}
	spec.SyntheticMountTargets = append(spec.SyntheticMountTargets, NewMissingSyntheticFileTarget(path))
	return nil
}

// wrapCommandWithOSSandbox wraps an inner command argv with the host's OS
// sandbox when cfg.Mode is read-only or workspace-write and !cfg.Bypass.
// Returns (program, args, sandboxed, err).
// wrappedSandboxCmd describes a sandbox-wrapped command together with any
// ExtraFiles and cleanup hook that must run after the child exits.
type wrappedSandboxCmd struct {
	Program    string
	Args       []string
	ExtraFiles []*os.File
	Sandboxed  bool
	Cleanup    func()
}

func wrapCommandWithOSSandbox(cfg ExecSandboxConfig, innerCmd []string) (wrappedSandboxCmd, error) {
	if len(innerCmd) == 0 {
		return wrappedSandboxCmd{}, fmt.Errorf("empty command")
	}
	if cfg.Bypass || cfg.Mode == SandboxDangerFullAccess || cfg.Mode == "" {
		return wrappedSandboxCmd{Program: innerCmd[0], Args: innerCmd[1:]}, nil
	}
	switch DetectOSSandboxBackend() {
	case OSSandboxSeatbelt:
		sbArgs, err := BuildSeatbeltArgs(cfg, innerCmd)
		if err != nil {
			return wrappedSandboxCmd{}, err
		}
		return wrappedSandboxCmd{Program: macosSeatbeltExecutable, Args: sbArgs, Sandboxed: true}, nil
	case OSSandboxBwrap:
		spec, err := BuildBwrapCommand(cfg, innerCmd)
		if err != nil {
			return wrappedSandboxCmd{}, err
		}
		prog := osSandboxBwrapPath
		if prog == "" {
			prog = "bwrap"
		}
		registered, err := RegisterSyntheticMountTargets(spec.SyntheticMountTargets)
		if err != nil {
			spec.CloseExtraFiles()
			return wrappedSandboxCmd{}, err
		}
		var cleanupOnce sync.Once
		cleanup := func() {
			cleanupOnce.Do(func() {
				spec.CloseExtraFiles()
				CleanupSyntheticMountTargets(registered)
			})
		}
		return wrappedSandboxCmd{
			Program:    prog,
			Args:       spec.Args,
			ExtraFiles: spec.ExtraFiles,
			Sandboxed:  true,
			Cleanup:    cleanup,
		}, nil
	default:
		// No OS sandbox available: caller's policy layer has already enforced fail-closed
		// prompting (on-request / on-failure) or denial (never).
		return wrappedSandboxCmd{Program: innerCmd[0], Args: innerCmd[1:]}, nil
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
