package pigcodex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// ApprovalPolicy mirrors OpenAI Codex's approval_policy values.
type ApprovalPolicy string

const (
	ApprovalUntrusted ApprovalPolicy = "untrusted"
	ApprovalOnFailure ApprovalPolicy = "on-failure"
	ApprovalOnRequest ApprovalPolicy = "on-request"
	ApprovalNever     ApprovalPolicy = "never"
)

// SandboxMode mirrors OpenAI Codex's sandbox_mode values.
type SandboxMode string

const (
	SandboxReadOnly         SandboxMode = "read-only"
	SandboxWorkspaceWrite   SandboxMode = "workspace-write"
	SandboxDangerFullAccess SandboxMode = "danger-full-access"
)

// ReasoningEffort mirrors OpenAI Codex's model_reasoning_effort values.
type ReasoningEffort string

const (
	EffortNone    ReasoningEffort = "none"
	EffortMinimal ReasoningEffort = "minimal"
	EffortLow     ReasoningEffort = "low"
	EffortMedium  ReasoningEffort = "medium"
	EffortHigh    ReasoningEffort = "high"
	EffortXHigh   ReasoningEffort = "xhigh"
	EffortMax     ReasoningEffort = "max"
)

// MCPServerConfig represents a `[mcp_servers.<name>]` table from Codex config.
type MCPServerConfig struct {
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	URL     string            `json:"url,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Enabled *bool             `json:"enabled,omitempty"`
}

// ProfileConfig represents a `[profiles.<name>]` table from Codex config.
type ProfileConfig struct {
	Model          string          `json:"model,omitempty"`
	Effort         ReasoningEffort `json:"model_reasoning_effort,omitempty"`
	ApprovalPolicy ApprovalPolicy  `json:"approval_policy,omitempty"`
	SandboxMode    SandboxMode     `json:"sandbox_mode,omitempty"`
	Statusline     []string        `json:"statusline,omitempty"`
}

// SandboxWorkspaceWriteConfig mirrors OpenAI Codex's [sandbox_workspace_write] table
// (codex-rs/core/src/config/permissions.rs:381-387, protocol/src/protocol.rs:1299-1320).
type SandboxWorkspaceWriteConfig struct {
	WritableRoots       []string `json:"writable_roots,omitempty"`
	NetworkAccess       bool     `json:"network_access,omitempty"`
	ExcludeTmpdirEnvVar bool     `json:"exclude_tmpdir_env_var,omitempty"`
	ExcludeSlashTmp     bool     `json:"exclude_slash_tmp,omitempty"`
}

// ConfigLayer captures one loaded configuration source and its provenance.
type ConfigLayer struct {
	Name      string         `json:"name"`
	Path      string         `json:"path"`
	Exists    bool           `json:"exists"`
	ReadOnly  bool           `json:"read_only"`
	Overrides map[string]any `json:"overrides,omitempty"`
	Warning   string         `json:"warning,omitempty"`
	Disabled  bool           `json:"disabled,omitempty"`
}

// DefaultProjectDocMaxBytes is the default combined byte budget for AGENTS.md files.
const DefaultProjectDocMaxBytes = 32768

// CodexConfig holds the merged configuration across Codex drop-in and Pig-owned layers.
type CodexConfig struct {
	Model                       string                      `json:"model"`
	Effort                      ReasoningEffort             `json:"effort"`
	ApprovalPolicy              ApprovalPolicy              `json:"approval_policy"`
	SandboxMode                 SandboxMode                 `json:"sandbox_mode"`
	SandboxWorkspaceWrite       SandboxWorkspaceWriteConfig `json:"sandbox_workspace_write,omitempty"`
	Profile                     string                      `json:"profile"`
	Statusline                  []string                    `json:"statusline"`
	CodexHome                   string                      `json:"codex_home"`
	PigConfigPath               string                      `json:"pig_config_path"`
	ProjectDocMaxBytes          int                         `json:"project_doc_max_bytes"`
	ProjectDocFallbackFilenames []string                    `json:"project_doc_fallback_filenames,omitempty"`
	ProjectRootMarkers          []string                    `json:"project_root_markers,omitempty"`
	ProjectRootMarkersSet       bool                        `json:"-"`
	Instructions                string                      `json:"instructions,omitempty"`
	DeveloperInstructions       string                      `json:"developer_instructions,omitempty"`
	ModelInstructionsFile       string                      `json:"model_instructions_file,omitempty"`
	CompactPrompt               string                      `json:"compact_prompt,omitempty"`
	Profiles                    map[string]ProfileConfig    `json:"profiles,omitempty"`
	MCPServers                  map[string]MCPServerConfig  `json:"mcp_servers,omitempty"`
	AgentsFiles                 []string                    `json:"agents_files,omitempty"`
	Layers                      []ConfigLayer               `json:"layers,omitempty"`
	ProjectsTrust               map[string]string           `json:"projects_trust,omitempty"`
	ProjectTrusted              bool                        `json:"project_trusted"`
	ProjectTrustLevel           string                      `json:"project_trust_level,omitempty"` // "trusted" | "untrusted" | ""
	TitleItems                  []string                    `json:"title_items,omitempty"`
	ModelExplicit               bool                        `json:"-"`
	EffortExplicit              bool                        `json:"-"`
	Warnings                    []string                    `json:"warnings,omitempty"`
}

// PigConfigFile is the Pig-owned persistent override file (never ~/.codex/config.toml).
type PigConfigFile struct {
	Model          string          `json:"model,omitempty"`
	Effort         ReasoningEffort `json:"effort,omitempty"`
	ApprovalPolicy ApprovalPolicy  `json:"approval_policy,omitempty"`
	SandboxMode    SandboxMode     `json:"sandbox_mode,omitempty"`
	Profile        string          `json:"profile,omitempty"`
	TitleItems     []string        `json:"title_items,omitempty"`
	Statusline     []string        `json:"statusline,omitempty"`
}

// DefaultStatusline returns the default Codex TUI statusline item list.
func DefaultStatusline() []string {
	return []string{"model-with-reasoning", "current-dir"}
}

// DefaultProjectRootMarkers returns the default root markers for AGENTS.md traversal.
func DefaultProjectRootMarkers() []string {
	return []string{".git"}
}

// DefaultConfig returns Codex defaults before applying any config files.
func DefaultConfig() CodexConfig {
	return CodexConfig{
		Model:              "",
		Effort:             EffortMedium,
		ApprovalPolicy:     ApprovalOnRequest,
		SandboxMode:        SandboxWorkspaceWrite,
		Statusline:         DefaultStatusline(),
		ProjectDocMaxBytes: DefaultProjectDocMaxBytes,
		ProjectRootMarkers: DefaultProjectRootMarkers(),
		Profiles:           map[string]ProfileConfig{},
		MCPServers:         map[string]MCPServerConfig{},
	}
}

// ResolveCodexHome returns CODEX_HOME if set, else ~/.codex.
func ResolveCodexHome(homeDir string) string {
	if env := strings.TrimSpace(os.Getenv("CODEX_HOME")); env != "" {
		return env
	}
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	if homeDir == "" {
		return ".codex"
	}
	return filepath.Join(homeDir, ".codex")
}

// ResolvePigConfigPath returns the Pig-owned config path where mutable settings are stored.
// It NEVER returns a path inside ~/.codex.
func ResolvePigConfigPath(homeDir string) string {
	if env := strings.TrimSpace(os.Getenv("PIG_CODEX_CONFIG")); env != "" {
		return env
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "pig-codex", "config.json")
	}
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	if homeDir == "" {
		return filepath.Join(".pig-codex", "config.json")
	}
	return filepath.Join(homeDir, ".config", "pig-codex", "config.json")
}

// LoadConfig loads configuration layers with Pig-wins precedence:
//  1. Defaults
//  2. Read-only ~/.codex/config.toml (user Codex drop-in)
//  3. Read-only <cwd>/.codex/config.toml (project Codex drop-in)
//  4. Selected profile from [profiles.<name>] (if any)
//  5. Pig-owned config.json (user overrides, Pig wins)
//  6. Environment overrides (PIG_CODEX_MODEL, PIG_CODEX_EFFORT, PIG_CODEX_APPROVAL_POLICY, PIG_CODEX_SANDBOX_MODE)
func LoadConfig(cwd, homeDir string) CodexConfig {
	cfg := DefaultConfig()
	codexHome := ResolveCodexHome(homeDir)
	pigPath := ResolvePigConfigPath(homeDir)
	cfg.CodexHome = codexHome
	cfg.PigConfigPath = pigPath

	userTOML := filepath.Join(codexHome, "config.toml")
	applyTOMLLayer(&cfg, "user-codex", userTOML, false)

	// Determine project trust from user config's [projects."<path>"].trust_level
	// using exact-key lookup in Codex's precedence order: cwd -> project root
	// (nearest ancestor with root marker) -> main git repo root (resolving linked
	// worktrees) (codex-rs/config/src/loader/mod.rs:1168-1205,1545-1580,1666-1712).
	trustLevel, trustKey := resolveProjectTrustDecision(cwd, cfg.ProjectRootMarkers, cfg.ProjectRootMarkersSet, cfg.ProjectsTrust)
	cfg.ProjectTrustLevel = trustLevel
	cfg.ProjectTrusted = trustLevel == "trusted"

	if cwd != "" {
		projTOML := filepath.Join(cwd, ".codex", "config.toml")
		if filepath.Clean(projTOML) != filepath.Clean(userTOML) {
			if cfg.ProjectTrusted {
				applyTOMLLayer(&cfg, "project-codex", projTOML, true)
			} else {
				_, statErr := os.Stat(projTOML)
				disabledLayer := ConfigLayer{
					Name:     "project-codex",
					Path:     projTOML,
					Exists:   statErr == nil,
					ReadOnly: true,
					Disabled: true,
				}
				hasProjectRules := false
				if entries, err := filepath.Glob(filepath.Join(cwd, ".codex", "rules", "*.rules")); err == nil && len(entries) > 0 {
					hasProjectRules = true
				}
				if statErr == nil || hasProjectRules {
					notice := formatProjectTrustDisabledNotice(trustLevel, trustKey, userTOML)
					disabledLayer.Warning = notice
					cfg.Warnings = append(cfg.Warnings, notice)
				}
				cfg.Layers = append(cfg.Layers, disabledLayer)
			}
		}
	}

	initialProfile := cfg.Profile
	if cfg.Profile != "" {
		if prof, ok := cfg.Profiles[cfg.Profile]; ok {
			applyProfile(&cfg, prof)
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("profile %q not found in config", cfg.Profile))
		}
	}

	pigFile := applyPigJSONLayer(&cfg, "pig-owned", pigPath)

	// Re-apply profile if Pig config selected a different profile, keeping
	// any explicit Pig-owned fields on top of the newly selected profile.
	if pigFile.Profile != "" && pigFile.Profile != initialProfile {
		if prof, ok := cfg.Profiles[pigFile.Profile]; ok {
			applyProfile(&cfg, prof)
			applyPigExplicitFields(&cfg, pigFile)
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("profile %q not found in config", pigFile.Profile))
		}
	}

	applyEnvOverrides(&cfg)
	if !cfg.ProjectTrusted {
		// codex-rs/core/src/agents_md.rs:67: untrusted/unknown repositories skip project AGENTS.md.
		cfg.AgentsFiles = DiscoverAgentsFilesWithOptions("", codexHome, cfg.ProjectRootMarkers, cfg.ProjectRootMarkersSet, cfg.ProjectDocFallbackFilenames)
	} else {
		cfg.AgentsFiles = DiscoverAgentsFilesWithOptions(cwd, codexHome, cfg.ProjectRootMarkers, cfg.ProjectRootMarkersSet, cfg.ProjectDocFallbackFilenames)
	}
	return cfg
}

// formatProjectTrustDisabledNotice matches codex-rs/config/src/loader/mod.rs:1187-1205.
func formatProjectTrustDisabledNotice(trustLevel, trustKey, userConfigFile string) string {
	const gatedFeatures = "project-local config, hooks, and exec policies"
	if trustLevel == "untrusted" {
		return fmt.Sprintf("%s is marked as untrusted in the effective configuration. To load %s, update its trust setting. If that setting is managed by your organization, contact your administrator.", trustKey, gatedFeatures)
	}
	return fmt.Sprintf("To load %s, add %s as a trusted project in %s.", gatedFeatures, trustKey, userConfigFile)
}

// resolveProjectTrustDecision mirrors codex-rs/config/src/loader/mod.rs:1168-1185,
// 1545-1580, and 1666-1712: exact-key lookup only (never arbitrary ancestors),
// first hit wins across:
//  1. cwd (canonical path, then as-written)
//  2. project root (nearest ancestor with root marker, default ".git"; cwd if none)
//  3. main git repository root (for linked worktrees, resolves commondir parent)
func resolveProjectTrustDecision(cwd string, rootMarkers []string, markersExplicit bool, projects map[string]string) (level, trustKey string) {
	if cwd == "" {
		return "", ""
	}
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		absCwd = filepath.Clean(cwd)
	}
	markers := rootMarkers
	if !markersExplicit && len(markers) == 0 {
		markers = DefaultProjectRootMarkers()
	}
	projectRoot := discoverProjectRoot(absCwd, markers)
	if projectRoot == "" {
		projectRoot = absCwd
	}
	repoRoot := resolveMainGitRepoRoot(absCwd)

	var keys []string
	keys = append(keys, normalizedProjectTrustKeys(absCwd)...)
	projKeys := normalizedProjectTrustKeys(projectRoot)
	keys = append(keys, projKeys...)
	var repoKeys []string
	if repoRoot != "" {
		repoKeys = normalizedProjectTrustKeys(repoRoot)
		keys = append(keys, repoKeys...)
	}

	for _, k := range keys {
		if matchedKey, lvl, ok := lookupProjectTrustKey(projects, k); ok {
			return strings.ToLower(strings.TrimSpace(lvl)), matchedKey
		}
	}
	if len(repoKeys) > 0 {
		return "", repoKeys[0]
	}
	if len(projKeys) > 0 {
		return "", projKeys[0]
	}
	return "", absCwd
}

func normalizedProjectTrustKeys(path string) []string {
	clean := filepath.Clean(path)
	canon := clean
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" {
		canon = filepath.Clean(resolved)
	}
	norm := func(s string) string {
		if runtime.GOOS == "windows" {
			return strings.ToLower(s)
		}
		return s
	}
	nc := norm(canon)
	np := norm(clean)
	if nc == np {
		return []string{nc}
	}
	return []string{nc, np}
}

func lookupProjectTrustKey(projects map[string]string, lookupKey string) (string, string, bool) {
	if len(projects) == 0 {
		return "", "", false
	}
	if v, ok := projects[lookupKey]; ok {
		return lookupKey, v, true
	}
	if runtime.GOOS == "windows" {
		bestKey := ""
		bestVal := ""
		found := false
		for k, v := range projects {
			if strings.EqualFold(k, lookupKey) && (!found || k < bestKey) {
				bestKey = k
				bestVal = v
				found = true
			}
		}
		if found {
			return bestKey, bestVal, true
		}
	}
	return "", "", false
}

func discoverProjectRoot(absCwd string, markers []string) string {
	if len(markers) == 0 {
		return ""
	}
	cur := absCwd
	for {
		for _, m := range markers {
			m = strings.TrimSpace(m)
			if m == "" {
				continue
			}
			if _, err := os.Stat(filepath.Join(cur, m)); err == nil {
				return cur
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

// resolveMainGitRepoRoot walks up from absCwd for a `.git` directory or file.
// For a linked git worktree (`.git` file with `gitdir: <path>/worktrees/<name>`
// and a `commondir` file or parent `.git`), it resolves to the main repository root.
func resolveMainGitRepoRoot(absCwd string) string {
	cur := absCwd
	for {
		dotGit := filepath.Join(cur, ".git")
		info, err := os.Stat(dotGit)
		if err == nil {
			if info.IsDir() {
				return cur
			}
			// Linked worktree / submodule `.git` file: `gitdir: ...`
			raw, rerr := os.ReadFile(dotGit)
			if rerr != nil {
				return cur
			}
			line := strings.TrimSpace(strings.SplitN(string(raw), "\n", 2)[0])
			if !strings.HasPrefix(strings.ToLower(line), "gitdir:") {
				return cur
			}
			gitDir := strings.TrimSpace(line[len("gitdir:"):])
			if gitDir == "" {
				return cur
			}
			if !filepath.IsAbs(gitDir) {
				gitDir = filepath.Join(cur, gitDir)
			}
			gitDir = filepath.Clean(gitDir)
			// Linked worktrees have `<main>/.git/worktrees/<name>` with a `commondir` file (usually `../..`).
			if commonRaw, cerr := os.ReadFile(filepath.Join(gitDir, "commondir")); cerr == nil {
				common := strings.TrimSpace(string(commonRaw))
				if common != "" {
					if !filepath.IsAbs(common) {
						common = filepath.Join(gitDir, common)
					}
					common = filepath.Clean(common)
					if filepath.Base(common) == ".git" {
						return filepath.Dir(common)
					}
				}
			}
			// Fallback: if gitDir is `<main>/.git/worktrees/<name>`, strip `/worktrees/<name>` and `.git`.
			parent := filepath.Dir(gitDir)
			if filepath.Base(parent) == "worktrees" {
				mainGit := filepath.Dir(parent)
				if filepath.Base(mainGit) == ".git" {
					return filepath.Dir(mainGit)
				}
			}
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

// DiscoverAgentsFiles finds AGENTS.override.md / AGENTS.md from codexHome and
// walking from the nearest project root marker (default ".git") down to cwd.
// If no project root marker is found, only cwd is checked.
func DiscoverAgentsFiles(cwd, codexHome string) []string {
	return DiscoverAgentsFilesWithOptions(cwd, codexHome, DefaultProjectRootMarkers(), false, nil)
}

// DiscoverAgentsFilesWithOptions discovers AGENTS instruction files using upstream
// Codex semantics: first match per directory (`AGENTS.override.md` else `AGENTS.md`
// else configured fallbacks), walking only from the project root marker down to cwd
// (or only cwd when no marker is found or markers is explicitly empty).
func DiscoverAgentsFilesWithOptions(cwd, codexHome string, rootMarkers []string, markersExplicit bool, fallbackFilenames []string) []string {
	var found []string
	seen := map[string]bool{}

	candidates := []string{"AGENTS.override.md", "AGENTS.md"}
	for _, fb := range fallbackFilenames {
		fb = strings.TrimSpace(fb)
		if fb == "" || strings.ContainsAny(fb, `/\`) || fb == "." || fb == ".." {
			continue
		}
		if !slices.Contains(candidates, fb) {
			candidates = append(candidates, fb)
		}
	}

	addFirstInDir := func(dir string, names []string) {
		if dir == "" {
			return
		}
		for _, name := range names {
			clean := filepath.Clean(filepath.Join(dir, name))
			if seen[clean] {
				return
			}
			if info, err := os.Stat(clean); err == nil && !info.IsDir() {
				seen[clean] = true
				found = append(found, clean)
				return
			}
		}
	}

	// Global codexHome: first match of AGENTS.override.md else AGENTS.md.
	if codexHome != "" {
		addFirstInDir(codexHome, []string{"AGENTS.override.md", "AGENTS.md"})
	}
	if cwd == "" {
		return found
	}
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		return found
	}

	markers := rootMarkers
	if !markersExplicit && len(markers) == 0 {
		markers = DefaultProjectRootMarkers()
	}

	// Walk upwards from absCwd to find the nearest ancestor containing any root marker.
	// If no marker is found (or markers is explicitly empty), only absCwd is checked.
	var chain []string
	if len(markers) == 0 {
		chain = []string{absCwd}
	} else {
		var walked []string
		cur := absCwd
		foundRoot := false
		for {
			walked = append(walked, cur)
			if dirHasAnyMarker(cur, markers) {
				foundRoot = true
				break
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
		if foundRoot {
			slices.Reverse(walked)
			chain = walked
		} else {
			chain = []string{absCwd}
		}
	}

	for _, dir := range chain {
		addFirstInDir(dir, candidates)
	}
	return found
}

func dirHasAnyMarker(dir string, markers []string) bool {
	for _, m := range markers {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, m)); err == nil {
			return true
		}
	}
	return false
}

// LoadAgentsInstructions reads discovered AGENTS.md files under the configured
// maxBytes budget, returning the assembled contents and any truncation warnings.
func LoadAgentsInstructions(files []string, maxBytes int) (string, []string) {
	if maxBytes <= 0 || len(files) == 0 {
		return "", nil
	}
	remaining := maxBytes
	var parts []string
	var warnings []string

	for _, f := range files {
		if remaining <= 0 {
			warnings = append(warnings, fmt.Sprintf("Skipped AGENTS instructions from %s because the %d-byte project_doc_max_bytes budget was exhausted.", f, maxBytes))
			break
		}
		data, err := os.ReadFile(f)
		if err != nil || len(data) == 0 {
			continue
		}
		if len(data) > remaining {
			warnings = append(warnings, fmt.Sprintf("Loaded only %d of %d bytes from %s under the %d-byte project_doc_max_bytes budget.", remaining, len(data), f, maxBytes))
			data = data[:remaining]
		}
		remaining -= len(data)
		text := strings.TrimSpace(string(data))
		if text != "" {
			parts = append(parts, fmt.Sprintf("--- Instructions from %s ---\n%s", f, text))
		}
	}
	return strings.Join(parts, "\n\n"), warnings
}

// SavePigConfig atomically writes Pig-owned configuration while preserving
// existing file permissions and resolving symlinks. Refuses to write inside codexHome.
func SavePigConfig(path, codexHome string, data PigConfigFile) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("pig config path is empty")
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve pig config path: %w", err)
	}
	if codexHome != "" {
		if absHome, err := filepath.Abs(codexHome); err == nil {
			if rel, err := filepath.Rel(absHome, absPath); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("refusing to mutate read-only Codex home path: %s", absPath)
			}
		}
	}

	payload, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal pig config: %w", err)
	}
	payload = append(payload, '\n')
	return writeFileAtomicPreserve(absPath, payload, 0o600)
}

// writeFileAtomicPreserve atomically writes data to path using os.CreateTemp in the
// destination directory, preserving existing file mode and following symlinks to
// their real target so symlinked config files are not replaced by regular files.
func writeFileAtomicPreserve(path string, data []byte, defaultMode os.FileMode) error {
	target := path
	mode := defaultMode

	if linfo, err := os.Lstat(path); err == nil {
		if linfo.Mode()&os.ModeSymlink != 0 {
			resolved, rerr := filepath.EvalSymlinks(path)
			if rerr != nil {
				return fmt.Errorf("resolve symlink %s: %w", path, rerr)
			}
			target = resolved
		}
		if info, serr := os.Stat(target); serr == nil {
			mode = info.Mode().Perm()
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat %s: %w", path, err)
	}

	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".pig-codex-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	cleanup = false
	return nil
}

func applyTOMLLayer(cfg *CodexConfig, name, path string, isProjectLayer bool) {
	layer := ConfigLayer{
		Name:      name,
		Path:      path,
		ReadOnly:  true,
		Overrides: map[string]any{},
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			layer.Warning = err.Error()
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: %v", path, err))
		}
		cfg.Layers = append(cfg.Layers, layer)
		return
	}
	layer.Exists = true

	doc, warns := parseMinimalTOML(string(raw))
	for _, w := range warns {
		msg := fmt.Sprintf("%s: %s", path, w)
		cfg.Warnings = append(cfg.Warnings, msg)
		if layer.Warning == "" {
			layer.Warning = w
		}
	}

	if v, ok := doc.stringVal("model"); ok && v != "" {
		cfg.Model = v
		cfg.ModelExplicit = true
		layer.Overrides["model"] = v
	}
	if v, ok := doc.stringVal("model_reasoning_effort"); ok {
		if eff, valid := ParseReasoningEffort(v); valid {
			cfg.Effort = eff
			cfg.EffortExplicit = true
			layer.Overrides["model_reasoning_effort"] = string(eff)
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: invalid model_reasoning_effort %q", path, v))
		}
	}
	if v, ok := doc.stringVal("approval_policy"); ok {
		if pol, valid := ParseApprovalPolicy(v); valid {
			cfg.ApprovalPolicy = pol
			layer.Overrides["approval_policy"] = string(pol)
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: invalid approval_policy %q", path, v))
		}
	}
	if v, ok := doc.stringVal("sandbox_mode"); ok {
		if sb, valid := ParseSandboxMode(v); valid {
			cfg.SandboxMode = sb
			layer.Overrides["sandbox_mode"] = string(sb)
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: invalid sandbox_mode %q", path, v))
		}
	}
	if roots, ok := doc.stringSliceVal("sandbox_workspace_write.writable_roots"); ok {
		cfg.SandboxWorkspaceWrite.WritableRoots = slices.Clone(roots)
		layer.Overrides["sandbox_workspace_write.writable_roots"] = roots
	}
	if v, ok := doc.boolVal("sandbox_workspace_write.network_access"); ok {
		cfg.SandboxWorkspaceWrite.NetworkAccess = v
		layer.Overrides["sandbox_workspace_write.network_access"] = v
	}
	if v, ok := doc.boolVal("sandbox_workspace_write.exclude_tmpdir_env_var"); ok {
		cfg.SandboxWorkspaceWrite.ExcludeTmpdirEnvVar = v
		layer.Overrides["sandbox_workspace_write.exclude_tmpdir_env_var"] = v
	}
	if v, ok := doc.boolVal("sandbox_workspace_write.exclude_slash_tmp"); ok {
		cfg.SandboxWorkspaceWrite.ExcludeSlashTmp = v
		layer.Overrides["sandbox_workspace_write.exclude_slash_tmp"] = v
	}
	// Per codex-rs/config/src/loader/mod.rs:132-145 (PROJECT_LOCAL_CONFIG_DENYLIST),
	// project-local config cannot set profile/profiles/notify/model_provider(s)/otel.
	if !isProjectLayer {
		if v, ok := doc.stringVal("profile"); ok && v != "" {
			cfg.Profile = v
			layer.Overrides["profile"] = v
		}
	}
	if items, ok := doc.stringSliceVal("tui.status_line"); ok && len(items) > 0 {
		cfg.Statusline = items
		layer.Overrides["tui.status_line"] = items
	} else if items, ok := doc.stringSliceVal("tui.statusline"); ok && len(items) > 0 {
		cfg.Statusline = items
		layer.Overrides["tui.statusline"] = items
	}
	if n, ok := doc.intVal("project_doc_max_bytes"); ok {
		if n >= 0 {
			cfg.ProjectDocMaxBytes = int(n)
			layer.Overrides["project_doc_max_bytes"] = int(n)
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: invalid project_doc_max_bytes %d (must be >= 0)", path, n))
		}
	}
	if items, ok := doc.stringSliceVal("project_doc_fallback_filenames"); ok {
		cfg.ProjectDocFallbackFilenames = slices.Clone(items)
		layer.Overrides["project_doc_fallback_filenames"] = items
	}
	if items, ok := doc.stringSliceVal("project_root_markers"); ok {
		cfg.ProjectRootMarkers = slices.Clone(items)
		cfg.ProjectRootMarkersSet = true
		layer.Overrides["project_root_markers"] = items
	}
	if v, ok := doc.stringVal("instructions"); ok && strings.TrimSpace(v) != "" {
		cfg.Instructions = v
		layer.Overrides["instructions"] = v
	}
	if v, ok := doc.stringVal("developer_instructions"); ok && strings.TrimSpace(v) != "" {
		cfg.DeveloperInstructions = v
		layer.Overrides["developer_instructions"] = v
	}
	if v, ok := doc.stringVal("model_instructions_file"); ok && strings.TrimSpace(v) != "" {
		cfg.ModelInstructionsFile = v
		layer.Overrides["model_instructions_file"] = v
	}
	if v, ok := doc.stringVal("compact_prompt"); ok && strings.TrimSpace(v) != "" {
		cfg.CompactPrompt = v
		layer.Overrides["compact_prompt"] = v
	}

	// [profiles.<name>] — user-only per PROJECT_LOCAL_CONFIG_DENYLIST (loader/mod.rs:140-141).
	if !isProjectLayer {
		for profName, fields := range doc.subtables("profiles") {
			p := cfg.Profiles[profName]
			if v, ok := fields["model"].(string); ok && v != "" {
				p.Model = v
			}
			if v, ok := fields["model_reasoning_effort"].(string); ok {
				if eff, valid := ParseReasoningEffort(v); valid {
					p.Effort = eff
				}
			}
			if v, ok := fields["approval_policy"].(string); ok {
				if pol, valid := ParseApprovalPolicy(v); valid {
					p.ApprovalPolicy = pol
				}
			}
			if v, ok := fields["sandbox_mode"].(string); ok {
				if sb, valid := ParseSandboxMode(v); valid {
					p.SandboxMode = sb
				}
			}
			if v, ok := fields["statusline"].([]string); ok && len(v) > 0 {
				p.Statusline = v
			}
			cfg.Profiles[profName] = p
		}
		// [projects."<path>"].trust_level — user-only (config_toml.rs:492,632-643).
		for projPath, fields := range doc.subtables("projects") {
			if tl, ok := fields["trust_level"].(string); ok && strings.TrimSpace(tl) != "" {
				if cfg.ProjectsTrust == nil {
					cfg.ProjectsTrust = map[string]string{}
				}
				cfg.ProjectsTrust[projPath] = strings.ToLower(strings.TrimSpace(tl))
			}
		}
	}
	// [mcp_servers.<name>] and [mcp_servers.<name>.env]
	for srvName, fields := range doc.subtables("mcp_servers") {
		s := cfg.MCPServers[srvName]
		if v, ok := fields["command"].(string); ok {
			s.Command = v
		}
		if v, ok := fields["args"].([]string); ok {
			s.Args = v
		}
		if v, ok := fields["url"].(string); ok {
			s.URL = v
		}
		if v, ok := fields["enabled"].(bool); ok {
			b := v
			s.Enabled = &b
		}
		if envMap, ok := fields["env"].(map[string]string); ok {
			if s.Env == nil {
				s.Env = map[string]string{}
			}
			for ek, ev := range envMap {
				s.Env[ek] = ev
			}
		}
		cfg.MCPServers[srvName] = s
	}

	cfg.Layers = append(cfg.Layers, layer)
}

func applyProfile(cfg *CodexConfig, p ProfileConfig) {
	if p.Model != "" {
		cfg.Model = p.Model
		cfg.ModelExplicit = true
	}
	if p.Effort != "" {
		cfg.Effort = p.Effort
		cfg.EffortExplicit = true
	}
	if p.ApprovalPolicy != "" {
		cfg.ApprovalPolicy = p.ApprovalPolicy
	}
	if p.SandboxMode != "" {
		cfg.SandboxMode = p.SandboxMode
	}
	if len(p.Statusline) > 0 {
		cfg.Statusline = slices.Clone(p.Statusline)
	}
}

func applyPigExplicitFields(cfg *CodexConfig, pf PigConfigFile) {
	if pf.Model != "" {
		cfg.Model = pf.Model
		cfg.ModelExplicit = true
	}
	if pf.Effort != "" {
		if eff, valid := ParseReasoningEffort(string(pf.Effort)); valid {
			cfg.Effort = eff
			cfg.EffortExplicit = true
		}
	}
	if pf.ApprovalPolicy != "" {
		if pol, valid := ParseApprovalPolicy(string(pf.ApprovalPolicy)); valid {
			cfg.ApprovalPolicy = pol
		}
	}
	if pf.SandboxMode != "" {
		if sb, valid := ParseSandboxMode(string(pf.SandboxMode)); valid {
			cfg.SandboxMode = sb
		}
	}
	if len(pf.Statusline) > 0 {
		cfg.Statusline = slices.Clone(pf.Statusline)
	}
}

func applyPigJSONLayer(cfg *CodexConfig, name, path string) PigConfigFile {
	layer := ConfigLayer{
		Name:      name,
		Path:      path,
		ReadOnly:  false,
		Overrides: map[string]any{},
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			layer.Warning = err.Error()
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: %v", path, err))
		}
		cfg.Layers = append(cfg.Layers, layer)
		return PigConfigFile{}
	}
	layer.Exists = true
	var pf PigConfigFile
	if err := json.Unmarshal(raw, &pf); err != nil {
		layer.Warning = err.Error()
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: %v", path, err))
		cfg.Layers = append(cfg.Layers, layer)
		return PigConfigFile{}
	}
	if pf.Model != "" {
		cfg.Model = pf.Model
		cfg.ModelExplicit = true
		layer.Overrides["model"] = pf.Model
	}
	if pf.Effort != "" {
		if eff, valid := ParseReasoningEffort(string(pf.Effort)); valid {
			cfg.Effort = eff
			cfg.EffortExplicit = true
			layer.Overrides["effort"] = string(eff)
		}
	}
	if pf.ApprovalPolicy != "" {
		if pol, valid := ParseApprovalPolicy(string(pf.ApprovalPolicy)); valid {
			cfg.ApprovalPolicy = pol
			layer.Overrides["approval_policy"] = string(pol)
		}
	}
	if pf.SandboxMode != "" {
		if sb, valid := ParseSandboxMode(string(pf.SandboxMode)); valid {
			cfg.SandboxMode = sb
			layer.Overrides["sandbox_mode"] = string(sb)
		}
	}
	if pf.Profile != "" {
		cfg.Profile = pf.Profile
		layer.Overrides["profile"] = pf.Profile
	}
	if len(pf.Statusline) > 0 {
		cfg.Statusline = slices.Clone(pf.Statusline)
		layer.Overrides["statusline"] = pf.Statusline
	}
	cfg.Layers = append(cfg.Layers, layer)
	return pf
}

func applyEnvOverrides(cfg *CodexConfig) {
	layer := ConfigLayer{
		Name:      "env",
		Path:      "environment",
		ReadOnly:  true,
		Overrides: map[string]any{},
	}
	if v := strings.TrimSpace(os.Getenv("PIG_CODEX_MODEL")); v != "" {
		cfg.Model = v
		cfg.ModelExplicit = true
		layer.Exists = true
		layer.Overrides["PIG_CODEX_MODEL"] = v
	}
	if v := strings.TrimSpace(os.Getenv("PIG_CODEX_EFFORT")); v != "" {
		if eff, ok := ParseReasoningEffort(v); ok {
			cfg.Effort = eff
			cfg.EffortExplicit = true
			layer.Exists = true
			layer.Overrides["PIG_CODEX_EFFORT"] = string(eff)
		}
	}
	if v := strings.TrimSpace(os.Getenv("PIG_CODEX_APPROVAL_POLICY")); v != "" {
		if pol, ok := ParseApprovalPolicy(v); ok {
			cfg.ApprovalPolicy = pol
			layer.Exists = true
			layer.Overrides["PIG_CODEX_APPROVAL_POLICY"] = string(pol)
		}
	}
	if v := strings.TrimSpace(os.Getenv("PIG_CODEX_SANDBOX_MODE")); v != "" {
		if sb, ok := ParseSandboxMode(v); ok {
			cfg.SandboxMode = sb
			layer.Exists = true
			layer.Overrides["PIG_CODEX_SANDBOX_MODE"] = string(sb)
		}
	}
	if layer.Exists {
		cfg.Layers = append(cfg.Layers, layer)
	}
}

// ParseApprovalPolicy normalizes and validates an approval policy string.
func ParseApprovalPolicy(s string) (ApprovalPolicy, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "untrusted":
		return ApprovalUntrusted, true
	case "on-failure":
		return ApprovalOnFailure, true
	case "on-request":
		return ApprovalOnRequest, true
	case "never":
		return ApprovalNever, true
	default:
		return "", false
	}
}

// ParseSandboxMode normalizes and validates a sandbox mode string.
func ParseSandboxMode(s string) (SandboxMode, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "read-only":
		return SandboxReadOnly, true
	case "workspace-write":
		return SandboxWorkspaceWrite, true
	case "danger-full-access":
		return SandboxDangerFullAccess, true
	default:
		return "", false
	}
}

// ParseReasoningEffort normalizes and validates a reasoning effort level.
func ParseReasoningEffort(s string) (ReasoningEffort, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "none":
		return EffortNone, true
	case "minimal":
		return EffortMinimal, true
	case "low":
		return EffortLow, true
	case "medium":
		return EffortMedium, true
	case "high":
		return EffortHigh, true
	case "xhigh":
		return EffortXHigh, true
	case "max":
		return EffortMax, true
	default:
		return "", false
	}
}

// ── Minimal Pure-Go TOML Parser ──────────────────────────────────────────────

type tomlDoc struct {
	values map[string]any // dotted key -> string | bool | int64 | []string | map[string]string
}

func (d *tomlDoc) stringVal(key string) (string, bool) {
	v, ok := d.values[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func (d *tomlDoc) stringSliceVal(key string) ([]string, bool) {
	v, ok := d.values[key]
	if !ok {
		return nil, false
	}
	ss, ok := v.([]string)
	return ss, ok
}

func (d *tomlDoc) intVal(key string) (int64, bool) {
	v, ok := d.values[key]
	if !ok {
		return 0, false
	}
	n, ok := v.(int64)
	return n, ok
}
func (d *tomlDoc) boolVal(key string) (bool, bool) {
	v, ok := d.values[key]
	if !ok {
		return false, false
	}
	b, ok := v.(bool)
	return b, ok
}

func (d *tomlDoc) subtables(prefix string) map[string]map[string]any {
	out := map[string]map[string]any{}
	head := prefix + "."
	for k, v := range d.values {
		if !strings.HasPrefix(k, head) {
			continue
		}
		rest := strings.TrimPrefix(k, head)
		dot := strings.IndexByte(rest, '.')
		if dot <= 0 {
			continue
		}
		subName := rest[:dot]
		field := rest[dot+1:]
		if out[subName] == nil {
			out[subName] = map[string]any{}
		}
		if strings.HasPrefix(field, "env.") {
			envKey := strings.TrimPrefix(field, "env.")
			envMap, _ := out[subName]["env"].(map[string]string)
			if envMap == nil {
				envMap = map[string]string{}
				out[subName]["env"] = envMap
			}
			if sv, ok := v.(string); ok {
				envMap[envKey] = sv
			}
			continue
		}
		out[subName][field] = v
	}
	return out
}

// parseMinimalTOML parses a practical subset of TOML (tables, dotted keys,
// basic/literal strings, booleans, integers, string arrays, and inline tables)
// while collecting non-fatal warnings for malformed lines.
func parseMinimalTOML(src string) (*tomlDoc, []string) {
	doc := &tomlDoc{values: map[string]any{}}
	var warnings []string
	var section string

	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		lineNo := i + 1
		raw := stripTOMLComment(lines[i])
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}

		if strings.HasPrefix(trimmed, "[") {
			if strings.HasPrefix(trimmed, "[[") {
				// Array-of-tables: treat header cleanly as section prefix.
				if !strings.HasSuffix(trimmed, "]]") {
					warnings = append(warnings, fmt.Sprintf("line %d: unclosed array table header", lineNo))
					continue
				}
				section = normalizeTOMLKeyPath(strings.TrimSpace(trimmed[2 : len(trimmed)-2]))
				continue
			}
			if !strings.HasSuffix(trimmed, "]") {
				warnings = append(warnings, fmt.Sprintf("line %d: unclosed table header", lineNo))
				continue
			}
			section = normalizeTOMLKeyPath(strings.TrimSpace(trimmed[1 : len(trimmed)-1]))
			continue
		}

		eq := findTopLevelChar(trimmed, '=')
		if eq < 0 {
			warnings = append(warnings, fmt.Sprintf("line %d: expected key = value", lineNo))
			continue
		}

		keyPart := normalizeTOMLKeyPath(strings.TrimSpace(trimmed[:eq]))
		if keyPart == "" {
			warnings = append(warnings, fmt.Sprintf("line %d: empty key", lineNo))
			continue
		}
		valPart := strings.TrimSpace(trimmed[eq+1:])

		// Handle multi-line triple-quoted strings ("""...""" or '''...''').
		rawEq := findTopLevelChar(lines[i], '=')
		rawAfterEq := ""
		if rawEq >= 0 {
			rawAfterEq = strings.TrimSpace(lines[i][rawEq+1:])
		}
		if strings.HasPrefix(rawAfterEq, `"""`) || strings.HasPrefix(rawAfterEq, `'''`) {
			delim := rawAfterEq[:3]
			rest := rawAfterEq[3:]
			if closeIdx := findTripleQuoteClose(rest, delim); closeIdx >= 0 {
				valPart = delim + rest[:closeIdx] + delim
			} else {
				var buf bytes.Buffer
				buf.WriteString(delim)
				buf.WriteString(rest)
				closed := false
				for i+1 < len(lines) {
					i++
					buf.WriteByte('\n')
					if closeIdx := findTripleQuoteClose(lines[i], delim); closeIdx >= 0 {
						buf.WriteString(lines[i][:closeIdx])
						buf.WriteString(delim)
						closed = true
						break
					}
					buf.WriteString(lines[i])
				}
				if !closed {
					warnings = append(warnings, fmt.Sprintf("line %d: unclosed multiline string", lineNo))
					continue
				}
				valPart = buf.String()
			}
		} else if strings.HasPrefix(valPart, "[") && !isBalancedBrackets(valPart) {
			// Handle multi-line arrays (`[` ... `]`).
			var buf bytes.Buffer
			buf.WriteString(valPart)
			for i+1 < len(lines) && !isBalancedBrackets(buf.String()) {
				i++
				buf.WriteByte('\n')
				buf.WriteString(stripTOMLComment(lines[i]))
			}
			valPart = strings.TrimSpace(buf.String())
		}

		val, err := parseTOMLValue(valPart)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("line %d: %v", lineNo, err))
			continue
		}

		fullKey := keyPart
		if section != "" {
			fullKey = section + "." + keyPart
		}
		doc.values[fullKey] = val
	}

	return doc, warnings
}

func normalizeTOMLKeyPath(raw string) string {
	var parts []string
	var cur strings.Builder
	inQuote := byte(0)
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if inQuote != 0 {
			if ch == inQuote && (inQuote == '\'' || i == 0 || raw[i-1] != '\\') {
				inQuote = 0
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			continue
		}
		if ch == '.' {
			parts = append(parts, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if tail := strings.TrimSpace(cur.String()); tail != "" {
		parts = append(parts, tail)
	}
	return strings.Join(parts, ".")
}

func stripTOMLComment(line string) string {
	inQuote := byte(0)
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inQuote != 0 {
			if ch == inQuote && (inQuote == '\'' || i == 0 || line[i-1] != '\\') {
				inQuote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			continue
		}
		if ch == '#' {
			return line[:i]
		}
	}
	return line
}

func findTopLevelChar(s string, target byte) int {
	inQuote := byte(0)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuote != 0 {
			if ch == inQuote && (inQuote == '\'' || i == 0 || s[i-1] != '\\') {
				inQuote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			continue
		}
		if ch == target {
			return i
		}
	}
	return -1
}

func isBalancedBrackets(s string) bool {
	depth := 0
	inQuote := byte(0)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuote != 0 {
			if ch == inQuote && (inQuote == '\'' || i == 0 || s[i-1] != '\\') {
				inQuote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'':
			inQuote = ch
		case '[':
			depth++
		case ']':
			depth--
		}
	}
	return depth <= 0 && inQuote == 0
}

func parseTOMLValue(raw string) (any, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("empty value")
	}
	switch s[0] {
	case '"':
		if strings.HasPrefix(s, `"""`) {
			if len(s) < 6 || !strings.HasSuffix(s, `"""`) {
				return nil, errors.New("unclosed multiline basic string")
			}
			body := s[3 : len(s)-3]
			body = strings.TrimPrefix(body, "\n")
			return unescapeTOMLBasicString(body), nil
		}
		u, err := strconv.Unquote(s)
		if err != nil {
			return nil, fmt.Errorf("invalid string literal: %w", err)
		}
		return u, nil
	case '\'':
		if strings.HasPrefix(s, `'''`) {
			if len(s) < 6 || !strings.HasSuffix(s, `'''`) {
				return nil, errors.New("unclosed multiline literal string")
			}
			body := s[3 : len(s)-3]
			body = strings.TrimPrefix(body, "\n")
			return body, nil
		}
		if len(s) < 2 || s[len(s)-1] != '\'' {
			return nil, errors.New("unclosed literal string")
		}
		return s[1 : len(s)-1], nil
	case '[':
		if s[len(s)-1] != ']' {
			return nil, errors.New("unclosed array")
		}
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return []string{}, nil
		}
		elems := splitTOMLList(inner)
		out := make([]string, 0, len(elems))
		for _, el := range elems {
			el = strings.TrimSpace(el)
			if el == "" {
				continue
			}
			v, err := parseTOMLValue(el)
			if err != nil {
				return nil, err
			}
			out = append(out, fmt.Sprint(v))
		}
		return out, nil
	case '{':
		if s[len(s)-1] != '}' {
			return nil, errors.New("unclosed inline table")
		}
		inner := strings.TrimSpace(s[1 : len(s)-1])
		m := map[string]string{}
		if inner == "" {
			return m, nil
		}
		for _, pair := range splitTOMLList(inner) {
			pair = strings.TrimSpace(pair)
			if pair == "" {
				continue
			}
			eq := findTopLevelChar(pair, '=')
			if eq < 0 {
				return nil, fmt.Errorf("invalid inline table entry %q", pair)
			}
			k := normalizeTOMLKeyPath(strings.TrimSpace(pair[:eq]))
			v, err := parseTOMLValue(strings.TrimSpace(pair[eq+1:]))
			if err != nil {
				return nil, err
			}
			m[k] = fmt.Sprint(v)
		}
		return m, nil
	}

	if s == "true" {
		return true, nil
	}
	if s == "false" {
		return false, nil
	}
	cleanedNum := strings.ReplaceAll(s, "_", "")
	if n, err := strconv.ParseInt(cleanedNum, 10, 64); err == nil {
		return n, nil
	}
	if f, err := strconv.ParseFloat(cleanedNum, 64); err == nil {
		return f, nil
	}
	return nil, fmt.Errorf("unrecognized value %q", s)
}

func findTripleQuoteClose(s, delim string) int {
	if delim == `'''` {
		return strings.Index(s, delim)
	}
	for i := 0; i+3 <= len(s); i++ {
		if s[i:i+3] == delim {
			// Count preceding backslashes to ignore escaped quotes.
			bs := 0
			for j := i - 1; j >= 0 && s[j] == '\\'; j-- {
				bs++
			}
			if bs%2 == 0 {
				return i
			}
		}
	}
	return -1
}

func unescapeTOMLBasicString(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case 'n':
				b.WriteByte('\n')
				i++
				continue
			case 'r':
				b.WriteByte('\r')
				i++
				continue
			case 't':
				b.WriteByte('\t')
				i++
				continue
			case '"':
				b.WriteByte('"')
				i++
				continue
			case '\\':
				b.WriteByte('\\')
				i++
				continue
			case '\n':
				// Line-ending backslash trims newline and following whitespace.
				i += 2
				for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
					i++
				}
				i--
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func splitTOMLList(s string) []string {
	var parts []string
	var cur strings.Builder
	inQuote := byte(0)
	depth := 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuote != 0 {
			cur.WriteByte(ch)
			if ch == inQuote && (inQuote == '\'' || i == 0 || s[i-1] != '\\') {
				inQuote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'':
			inQuote = ch
			cur.WriteByte(ch)
		case '[', '{':
			depth++
			cur.WriteByte(ch)
		case ']', '}':
			depth--
			cur.WriteByte(ch)
		case ',':
			if depth == 0 {
				parts = append(parts, cur.String())
				cur.Reset()
			} else {
				cur.WriteByte(ch)
			}
		default:
			cur.WriteByte(ch)
		}
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	return parts
}
