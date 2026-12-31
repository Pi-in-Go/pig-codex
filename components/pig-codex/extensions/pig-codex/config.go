package pigcodex

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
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

// Verbosity mirrors OpenAI Codex's model_verbosity values (codex 0.180 --verbosity).
type Verbosity string

const (
	VerbosityLow    Verbosity = "low"
	VerbosityMedium Verbosity = "medium"
	VerbosityHigh   Verbosity = "high"
)

// ReasoningSummary mirrors OpenAI Codex's model_reasoning_summary values.
type ReasoningSummary string

const (
	ReasoningSummaryAuto     ReasoningSummary = "auto"
	ReasoningSummaryConcise  ReasoningSummary = "concise"
	ReasoningSummaryDetailed ReasoningSummary = "detailed"
	ReasoningSummaryNone     ReasoningSummary = "none"
)

// ApprovalsReviewer mirrors Codex's approvals_reviewer setting.
type ApprovalsReviewer string

const (
	ReviewerUser       ApprovalsReviewer = "user"
	ReviewerAutoReview ApprovalsReviewer = "auto_review"
)

// MCPServerConfig represents a `[mcp_servers.<name>]` table from Codex config
// (codex-rs/config/src/mcp_types.rs:232-314).
type MCPServerConfig struct {
	Command           string            `json:"command,omitempty"`
	Args              []string          `json:"args,omitempty"`
	Cwd               string            `json:"cwd,omitempty"`
	URL               string            `json:"url,omitempty"`
	Env               map[string]string `json:"env,omitempty"`
	EnvVars           []string          `json:"env_vars,omitempty"`
	Enabled           *bool             `json:"enabled,omitempty"`
	StartupTimeoutSec *float64          `json:"startup_timeout_sec,omitempty"`
	ToolTimeoutSec    *float64          `json:"tool_timeout_sec,omitempty"`
	EnabledTools      []string          `json:"enabled_tools,omitempty"`
	DisabledTools     []string          `json:"disabled_tools,omitempty"`
}

// ProfileConfig represents a `[profiles.<name>]` table from Codex config.
type ProfileConfig struct {
	Model            string           `json:"model,omitempty"`
	Effort           ReasoningEffort  `json:"model_reasoning_effort,omitempty"`
	Verbosity        Verbosity        `json:"model_verbosity,omitempty"`
	ReasoningSummary ReasoningSummary `json:"model_reasoning_summary,omitempty"`
	ApprovalPolicy   ApprovalPolicy   `json:"approval_policy,omitempty"`
	SandboxMode      SandboxMode      `json:"sandbox_mode,omitempty"`
	Statusline       []string         `json:"statusline,omitempty"`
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

// ConfigRequirements captures enterprise/managed policy constraints loaded
// from read-only requirements.toml (codex-rs/core/src/config_loader/config_requirements.rs).
type ConfigRequirements struct {
	Source                          string   `json:"source,omitempty"`
	AllowedApprovalPolicies         []string `json:"allowed_approval_policies,omitempty"`
	AllowedSandboxModes             []string `json:"allowed_sandbox_modes,omitempty"`
	AllowedWebSearchModes           []string `json:"allowed_web_search_modes,omitempty"`
	AdditionalDeveloperInstructions string   `json:"additional_developer_instructions,omitempty"`
	EnforceResidency                string   `json:"enforce_residency,omitempty"`
	HasRules                        bool     `json:"has_rules,omitempty"`
}

// CodexConfig holds the merged configuration across Codex drop-in and Pig-owned layers.
type CodexConfig struct {
	Model                        string                      `json:"model"`
	ModelProvider                string                      `json:"model_provider,omitempty"`
	OpenAIBaseURL                string                      `json:"openai_base_url,omitempty"`
	Effort                       ReasoningEffort             `json:"effort"`
	Verbosity                    Verbosity                   `json:"model_verbosity,omitempty"`
	ReasoningSummary             ReasoningSummary            `json:"model_reasoning_summary,omitempty"`
	ApprovalPolicy               ApprovalPolicy              `json:"approval_policy"`
	ApprovalsReviewer            ApprovalsReviewer           `json:"approvals_reviewer,omitempty"`
	ApprovalsReviewerExplicit    bool                        `json:"-"`
	MonthlySpendLimitUSD         float64                     `json:"monthly_spend_limit_usd,omitempty"`
	SandboxMode                  SandboxMode                 `json:"sandbox_mode"`
	SandboxWorkspaceWrite        SandboxWorkspaceWriteConfig `json:"sandbox_workspace_write,omitempty"`
	ShellEnvironmentPolicy       ShellEnvironmentPolicy      `json:"shell_environment_policy,omitempty"`
	Profile                      string                      `json:"profile"`
	Statusline                   []string                    `json:"statusline"`
	CodexHome                    string                      `json:"codex_home"`
	PigConfigPath                string                      `json:"pig_config_path"`
	ProjectDocMaxBytes           int                         `json:"project_doc_max_bytes"`
	ProjectDocFallbackFilenames  []string                    `json:"project_doc_fallback_filenames,omitempty"`
	ProjectRootMarkers           []string                    `json:"project_root_markers,omitempty"`
	ProjectRootMarkersSet        bool                        `json:"-"`
	Instructions                 string                      `json:"instructions,omitempty"`
	DeveloperInstructions        string                      `json:"developer_instructions,omitempty"`
	ManagedDeveloperInstructions string                      `json:"managed_developer_instructions,omitempty"`
	ModelInstructionsFile        string                      `json:"model_instructions_file,omitempty"`
	CompactPrompt                string                      `json:"compact_prompt,omitempty"`
	Requirements                 ConfigRequirements          `json:"requirements,omitempty"`
	Profiles                     map[string]ProfileConfig    `json:"profiles,omitempty"`
	MCPServers                   map[string]MCPServerConfig  `json:"mcp_servers,omitempty"`
	AgentsFiles                  []string                    `json:"agents_files,omitempty"`
	Layers                       []ConfigLayer               `json:"layers,omitempty"`
	ProjectsTrust                map[string]string           `json:"projects_trust,omitempty"`
	ProjectTrusted               bool                        `json:"project_trusted"`
	ProjectTrustLevel            string                      `json:"project_trust_level,omitempty"` // "trusted" | "untrusted" | ""
	ProjectTrustTarget           string                      `json:"project_trust_target,omitempty"`
	ProjectHasIgnoredCodexFiles  bool                        `json:"project_has_ignored_codex_files,omitempty"`
	TitleItems                   []string                    `json:"title_items,omitempty"`
	Features                     map[string]bool             `json:"features,omitempty"`
	Presets                      map[string]string           `json:"presets,omitempty"`
	ArchivedSessions             []string                    `json:"archived_sessions,omitempty"`
	ModelExplicit                bool                        `json:"-"`
	EffortExplicit               bool                        `json:"-"`
	Warnings                     []string                    `json:"warnings,omitempty"`
}

// PigConfigFile is the Pig-owned persistent override file (never ~/.codex/config.toml).
type PigConfigFile struct {
	Model             string            `json:"model,omitempty"`
	Effort            ReasoningEffort   `json:"effort,omitempty"`
	Verbosity         Verbosity         `json:"verbosity,omitempty"`
	ReasoningSummary  ReasoningSummary  `json:"reasoning_summary,omitempty"`
	ApprovalPolicy    ApprovalPolicy    `json:"approval_policy,omitempty"`
	ApprovalsReviewer ApprovalsReviewer `json:"approvals_reviewer,omitempty"`
	SandboxMode       SandboxMode       `json:"sandbox_mode,omitempty"`
	Profile           string            `json:"profile,omitempty"`
	TitleItems        []string          `json:"title_items,omitempty"`
	Statusline        []string          `json:"statusline,omitempty"`
	ProjectsTrust     map[string]string `json:"projects_trust,omitempty"`
	Features          map[string]bool   `json:"features,omitempty"`
	Presets           map[string]string `json:"presets,omitempty"`
	ArchivedSessions  []string          `json:"archived_sessions,omitempty"`
}

// DefaultStatusline returns the default Codex TUI statusline item list
// (codex-rs/config/src/types.rs:1069: model-with-reasoning, current-dir, thread-name).
func DefaultStatusline() []string {
	return []string{"model-with-reasoning", "current-dir", "thread-name"}
}

// DefaultProjectRootMarkers returns the default root markers for AGENTS.md traversal.
func DefaultProjectRootMarkers() []string {
	return []string{".git"}
}

// DefaultConfig returns Codex defaults before applying any config files.
func DefaultConfig() CodexConfig {
	return CodexConfig{
		Model:                  "",
		Effort:                 EffortMedium,
		ApprovalPolicy:         ApprovalOnRequest,
		SandboxMode:            SandboxWorkspaceWrite,
		ShellEnvironmentPolicy: DefaultShellEnvironmentPolicy(),
		Statusline:             DefaultStatusline(),
		ProjectDocMaxBytes:     DefaultProjectDocMaxBytes,
		ProjectRootMarkers:     DefaultProjectRootMarkers(),
		Profiles:               map[string]ProfileConfig{},
		MCPServers:             map[string]MCPServerConfig{},
		Features:               map[string]bool{},
		Presets:                map[string]string{},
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

// systemConfigDirOverride is a test-only override for ResolveSystemCodexDir.
// Production code must never read an environment variable here so runtime
// users/agents cannot bypass /etc/codex/{config,managed_config,requirements}.toml.
var systemConfigDirOverride string

// ResolveSystemCodexDir returns the read-only system/enterprise Codex directory
// (/etc/codex on Unix, %ProgramData%\OpenAI\Codex on Windows).
func ResolveSystemCodexDir() string {
	if systemConfigDirOverride != "" {
		return systemConfigDirOverride
	}
	if runtime.GOOS == "windows" {
		if pd := strings.TrimSpace(os.Getenv("ProgramData")); pd != "" {
			return filepath.Join(pd, "OpenAI", "Codex")
		}
		return filepath.Join(`C:\ProgramData`, "OpenAI", "Codex")
	}
	return "/etc/codex"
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

// LoadConfig loads configuration layers with upstream Codex + Pig-wins precedence:
//  1. Defaults
//  2. Read-only system config.toml (/etc/codex/config.toml)
//  3. Read-only ~/.codex/config.toml (user Codex drop-in)
//  4. Read-only <cwd>/.codex/config.toml (project Codex drop-in, trust-gated)
//  5. Selected profile from [profiles.<name>] (if any)
//  6. Pig-owned config.json (user overrides, Pig wins over user/project)
//  7. Environment overrides (PIG_CODEX_MODEL, PIG_CODEX_EFFORT, PIG_CODEX_APPROVAL_POLICY, PIG_CODEX_SANDBOX_MODE)
//  8. Read-only legacy managed_config.toml (/etc/codex/managed_config.toml, overrides user/project/Pig)
//  9. Read-only requirements.toml (/etc/codex/requirements.toml, enforces constraints fail-closed)
func LoadConfig(cwd, homeDir string) CodexConfig {
	cfg := DefaultConfig()
	codexHome := ResolveCodexHome(homeDir)
	pigPath := ResolvePigConfigPath(homeDir)
	systemDir := ResolveSystemCodexDir()
	cfg.CodexHome = codexHome
	cfg.PigConfigPath = pigPath

	if systemDir != "" {
		sysTOML := filepath.Join(systemDir, "config.toml")
		applyTOMLLayer(&cfg, "system", sysTOML, false)
	}

	userTOML := filepath.Join(codexHome, "config.toml")
	applyTOMLLayer(&cfg, "user-codex", userTOML, false)

	// Merge project trust decisions from Pig-owned config.json on top of
	// ~/.codex/config.toml so trust lookup reads both while ~/.codex stays
	// strictly read-only.
	var prePig PigConfigFile
	if rawPig, err := os.ReadFile(pigPath); err == nil {
		if json.Unmarshal(rawPig, &prePig) == nil && len(prePig.ProjectsTrust) > 0 {
			if cfg.ProjectsTrust == nil {
				cfg.ProjectsTrust = map[string]string{}
			}
			for k, v := range prePig.ProjectsTrust {
				if tl := strings.ToLower(strings.TrimSpace(v)); tl != "" {
					cfg.ProjectsTrust[k] = tl
				}
			}
		}
	}

	// Determine project trust from merged [projects."<path>"].trust_level + Pig-owned
	// projects_trust using exact-key lookup in Codex's precedence order: cwd -> project
	// root (nearest ancestor with root marker) -> main git repo root (resolving linked
	// worktrees) (codex-rs/config/src/loader/mod.rs:1168-1205,1545-1580,1666-1712).
	trustLevel, trustKey := resolveProjectTrustDecision(cwd, cfg.ProjectRootMarkers, cfg.ProjectRootMarkersSet, cfg.ProjectsTrust)
	cfg.ProjectTrustLevel = trustLevel
	cfg.ProjectTrustTarget = trustKey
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
					cfg.ProjectHasIgnoredCodexFiles = true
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
	if systemDir != "" {
		managedTOML := filepath.Join(systemDir, "managed_config.toml")
		applyTOMLLayerWithScope(&cfg, "managed-codex", managedTOML, false, true)
		reqTOML := filepath.Join(systemDir, "requirements.toml")
		applyRequirementsLayer(&cfg, reqTOML)
	}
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
	applyTOMLLayerWithScope(cfg, name, path, isProjectLayer, false)
}

func applyTOMLLayerWithScope(cfg *CodexConfig, name, path string, isProjectLayer, isManagedLayer bool) {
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
			if isManagedLayer {
				cfg.ApprovalPolicy = ApprovalUntrusted
				cfg.SandboxMode = SandboxReadOnly
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: %v (enforcing strict fallback)", path, err))
			} else {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: %v", path, err))
			}
		}
		cfg.Layers = append(cfg.Layers, layer)
		return
	}
	layer.Exists = true

	doc, err := parseTOMLDocument(raw)
	if err != nil {
		// Match Codex's all-or-nothing TOML parsing: never half-apply a broken
		// config file (codex-rs/config/src/loader/mod.rs:677-681,1989-2009).
		layer.Warning = err.Error()
		if isManagedLayer {
			cfg.ApprovalPolicy = ApprovalUntrusted
			cfg.SandboxMode = SandboxReadOnly
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: %v (enforcing strict fallback)", path, err))
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: %v", path, err))
		}
		cfg.Layers = append(cfg.Layers, layer)
		return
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
	if v, ok := doc.stringVal("model_verbosity"); ok {
		if verb, valid := ParseVerbosity(v); valid {
			cfg.Verbosity = verb
			layer.Overrides["model_verbosity"] = string(verb)
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: invalid model_verbosity %q", path, v))
		}
	}
	if v, ok := doc.stringVal("model_reasoning_summary"); ok {
		if rs, valid := ParseReasoningSummary(v); valid {
			cfg.ReasoningSummary = rs
			layer.Overrides["model_reasoning_summary"] = string(rs)
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: invalid model_reasoning_summary %q", path, v))
		}
		// Codex 0.180 deprecates configuring model_reasoning_summary through config.
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: model_reasoning_summary in config is deprecated; prefer --reasoning-summary for exec/review", path))
	}
	if v, ok := doc.stringVal("approvals_reviewer"); ok {
		if reviewer, valid := ParseApprovalsReviewer(v); valid {
			cfg.ApprovalsReviewer = reviewer
			cfg.ApprovalsReviewerExplicit = true
			layer.Overrides["approvals_reviewer"] = string(reviewer)
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: invalid approvals_reviewer %q", path, v))
		}
	}
	if raw, ok := doc.lookup("monthly_spend_limit_usd"); ok {
		if v, ok := tomlFloat64(raw); ok && v >= 0 {
			cfg.MonthlySpendLimitUSD = v
			layer.Overrides["monthly_spend_limit_usd"] = v
		} else if v < 0 {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: invalid monthly_spend_limit_usd %v (must be >= 0)", path, v))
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
	if roots, ok := doc.stringSliceVal("sandbox_workspace_write", "writable_roots"); ok {
		cfg.SandboxWorkspaceWrite.WritableRoots = slices.Clone(roots)
		layer.Overrides["sandbox_workspace_write.writable_roots"] = roots
	}
	if v, ok := doc.boolVal("sandbox_workspace_write", "network_access"); ok {
		cfg.SandboxWorkspaceWrite.NetworkAccess = v
		layer.Overrides["sandbox_workspace_write.network_access"] = v
	}
	if v, ok := doc.boolVal("sandbox_workspace_write", "exclude_tmpdir_env_var"); ok {
		cfg.SandboxWorkspaceWrite.ExcludeTmpdirEnvVar = v
		layer.Overrides["sandbox_workspace_write.exclude_tmpdir_env_var"] = v
	}
	if v, ok := doc.boolVal("sandbox_workspace_write", "exclude_slash_tmp"); ok {
		cfg.SandboxWorkspaceWrite.ExcludeSlashTmp = v
		layer.Overrides["sandbox_workspace_write.exclude_slash_tmp"] = v
	}
	// [shell_environment_policy] (codex-rs/config/src/shell_environment_policy.rs:15-169,
	// codex-rs/protocol/src/shell_environment.rs:112-182).
	if v, ok := doc.stringVal("shell_environment_policy", "inherit"); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "all":
			cfg.ShellEnvironmentPolicy.Inherit = ShellEnvInheritAll
			layer.Overrides["shell_environment_policy.inherit"] = "all"
		case "core":
			cfg.ShellEnvironmentPolicy.Inherit = ShellEnvInheritCore
			layer.Overrides["shell_environment_policy.inherit"] = "core"
		case "none":
			cfg.ShellEnvironmentPolicy.Inherit = ShellEnvInheritNone
			layer.Overrides["shell_environment_policy.inherit"] = "none"
		default:
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: invalid shell_environment_policy.inherit %q", path, v))
		}
	}
	if v, ok := doc.boolVal("shell_environment_policy", "ignore_default_excludes"); ok {
		b := v
		cfg.ShellEnvironmentPolicy.IgnoreDefaultExcludes = &b
		layer.Overrides["shell_environment_policy.ignore_default_excludes"] = v
	}
	if items, ok := doc.stringSliceVal("shell_environment_policy", "exclude"); ok {
		cfg.ShellEnvironmentPolicy.Exclude = slices.Clone(items)
		layer.Overrides["shell_environment_policy.exclude"] = items
	}
	if items, ok := doc.stringSliceVal("shell_environment_policy", "include_only"); ok {
		cfg.ShellEnvironmentPolicy.IncludeOnly = slices.Clone(items)
		layer.Overrides["shell_environment_policy.include_only"] = items
	}
	if setRaw, ok := doc.lookup("shell_environment_policy", "set"); ok {
		if setMap, ok := tomlStringMap(setRaw); ok {
			if cfg.ShellEnvironmentPolicy.Set == nil {
				cfg.ShellEnvironmentPolicy.Set = map[string]string{}
			}
			for k, v := range setMap {
				if isProjectLayer && (strings.EqualFold(k, "ZDOTDIR") || strings.EqualFold(k, "BASH_ENV")) {
					continue
				}
				cfg.ShellEnvironmentPolicy.Set[k] = v
			}
			// Record only key names in Overrides, never values (values may hold secrets).
			setKeys := make([]string, 0, len(setMap))
			for k := range setMap {
				setKeys = append(setKeys, k)
			}
			layer.Overrides["shell_environment_policy.set"] = setKeys
		}
	}
	if filtersRaw, ok := doc.lookup("shell_environment_policy", "filters"); ok {
		if filtersMap, ok := tomlStringMap(filtersRaw); ok {
			var exc, inc []string
			for pat, action := range filtersMap {
				switch strings.ToLower(strings.TrimSpace(action)) {
				case "exclude":
					exc = append(exc, pat)
				case "include":
					inc = append(inc, pat)
				}
			}
			cfg.ShellEnvironmentPolicy.Exclude = exc
			cfg.ShellEnvironmentPolicy.IncludeOnly = inc
		}
	}
	if !isProjectLayer {
		if v, ok := doc.boolVal("shell_environment_policy", "experimental_use_profile"); ok {
			cfg.ShellEnvironmentPolicy.UseProfile = v
			layer.Overrides["shell_environment_policy.experimental_use_profile"] = v
		}
	}
	// Per codex-rs/config/src/loader/mod.rs:132-145 (PROJECT_LOCAL_CONFIG_DENYLIST),
	// project-local config cannot set profile/profiles/notify/model_provider(s)/otel.
	if !isProjectLayer {
		if v, ok := doc.stringVal("profile"); ok && v != "" {
			cfg.Profile = v
			layer.Overrides["profile"] = v
		}
		if v, ok := doc.stringVal("model_provider"); ok && strings.TrimSpace(v) != "" {
			cfg.ModelProvider = strings.TrimSpace(v)
			layer.Overrides["model_provider"] = cfg.ModelProvider
		}
		if v, ok := doc.stringVal("openai_base_url"); ok && strings.TrimSpace(v) != "" {
			cfg.OpenAIBaseURL = strings.TrimSpace(v)
			layer.Overrides["openai_base_url"] = cfg.OpenAIBaseURL
		}
	}
	if items, ok := doc.stringSliceVal("tui", "status_line"); ok && len(items) > 0 {
		cfg.Statusline = items
		layer.Overrides["tui.status_line"] = items
	} else if items, ok := doc.stringSliceVal("tui", "statusline"); ok && len(items) > 0 {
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
		if isManagedLayer {
			cfg.ManagedDeveloperInstructions = v
		} else {
			cfg.DeveloperInstructions = v
		}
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
	if featRaw, ok := doc.lookup("features"); ok {
		if featTbl, ok := featRaw.(map[string]any); ok {
			if cfg.Features == nil {
				cfg.Features = map[string]bool{}
			}
			for fk, fv := range featTbl {
				if bv, ok := fv.(bool); ok {
					cfg.Features[fk] = bv
				}
			}
		}
	}
	for slot, fields := range doc.subtables("tui", "quick_dials") {
		if inp, ok := fields["input"].(string); ok && strings.TrimSpace(inp) != "" {
			if cfg.Presets == nil {
				cfg.Presets = map[string]string{}
			}
			cfg.Presets[slot] = inp
		}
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
			if v, ok := fields["model_verbosity"].(string); ok {
				if verb, valid := ParseVerbosity(v); valid {
					p.Verbosity = verb
				}
			}
			if v, ok := fields["model_reasoning_summary"].(string); ok {
				if rs, valid := ParseReasoningSummary(v); valid {
					p.ReasoningSummary = rs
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
			if v, ok := tomlStringSlice(fields["statusline"]); ok && len(v) > 0 {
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
		if v, ok := tomlStringSlice(fields["args"]); ok {
			s.Args = v
		}
		if v, ok := fields["cwd"].(string); ok {
			s.Cwd = v
		}
		if v, ok := fields["url"].(string); ok {
			s.URL = v
		}
		if v, ok := fields["enabled"].(bool); ok {
			b := v
			s.Enabled = &b
		}
		if envMap, ok := tomlStringMap(fields["env"]); ok {
			if s.Env == nil {
				s.Env = map[string]string{}
			}
			for ek, ev := range envMap {
				s.Env[ek] = ev
			}
		}
		if v, ok := tomlMCPEnvVarNames(fields["env_vars"]); ok {
			s.EnvVars = v
		}
		if v, ok := tomlFloat64(fields["startup_timeout_sec"]); ok && v > 0 {
			s.StartupTimeoutSec = &v
		}
		if v, ok := tomlFloat64(fields["tool_timeout_sec"]); ok && v > 0 {
			s.ToolTimeoutSec = &v
		}
		if v, ok := tomlStringSlice(fields["enabled_tools"]); ok {
			s.EnabledTools = v
		}
		if v, ok := tomlStringSlice(fields["disabled_tools"]); ok {
			s.DisabledTools = v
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
	if p.Verbosity != "" {
		cfg.Verbosity = p.Verbosity
	}
	if p.ReasoningSummary != "" {
		cfg.ReasoningSummary = p.ReasoningSummary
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
	if pf.Verbosity != "" {
		if verb, valid := ParseVerbosity(string(pf.Verbosity)); valid {
			cfg.Verbosity = verb
		}
	}
	if pf.ReasoningSummary != "" {
		if rs, valid := ParseReasoningSummary(string(pf.ReasoningSummary)); valid {
			cfg.ReasoningSummary = rs
		}
	}
	if pf.ApprovalPolicy != "" {
		if pol, valid := ParseApprovalPolicy(string(pf.ApprovalPolicy)); valid {
			cfg.ApprovalPolicy = pol
		}
	}
	if pf.ApprovalsReviewer != "" {
		if reviewer, valid := ParseApprovalsReviewer(string(pf.ApprovalsReviewer)); valid {
			cfg.ApprovalsReviewer = reviewer
			cfg.ApprovalsReviewerExplicit = true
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
	if pf.Verbosity != "" {
		if verb, valid := ParseVerbosity(string(pf.Verbosity)); valid {
			cfg.Verbosity = verb
			layer.Overrides["model_verbosity"] = string(verb)
		}
	}
	if pf.ReasoningSummary != "" {
		if rs, valid := ParseReasoningSummary(string(pf.ReasoningSummary)); valid {
			cfg.ReasoningSummary = rs
			layer.Overrides["model_reasoning_summary"] = string(rs)
		}
	}
	if pf.ApprovalPolicy != "" {
		if pol, valid := ParseApprovalPolicy(string(pf.ApprovalPolicy)); valid {
			cfg.ApprovalPolicy = pol
			layer.Overrides["approval_policy"] = string(pol)
		}
	}
	if pf.ApprovalsReviewer != "" {
		if reviewer, valid := ParseApprovalsReviewer(string(pf.ApprovalsReviewer)); valid {
			cfg.ApprovalsReviewer = reviewer
			cfg.ApprovalsReviewerExplicit = true
			layer.Overrides["approvals_reviewer"] = string(reviewer)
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
	if len(pf.Features) > 0 {
		if cfg.Features == nil {
			cfg.Features = map[string]bool{}
		}
		for k, v := range pf.Features {
			cfg.Features[k] = v
		}
		layer.Overrides["features"] = pf.Features
	}
	if len(pf.Presets) > 0 {
		if cfg.Presets == nil {
			cfg.Presets = map[string]string{}
		}
		for k, v := range pf.Presets {
			cfg.Presets[k] = v
		}
		layer.Overrides["presets"] = pf.Presets
	}
	if len(pf.ArchivedSessions) > 0 {
		cfg.ArchivedSessions = slices.Clone(pf.ArchivedSessions)
		layer.Overrides["archived_sessions"] = pf.ArchivedSessions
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

func approvalRestrictivenessRank(p ApprovalPolicy) int {
	switch p {
	case ApprovalUntrusted:
		return 0
	case ApprovalOnFailure:
		return 1
	case ApprovalOnRequest:
		return 2
	case ApprovalNever:
		return 3
	default:
		return 0
	}
}

func sandboxRestrictivenessRank(s SandboxMode) int {
	switch s {
	case SandboxReadOnly:
		return 0
	case SandboxWorkspaceWrite:
		return 1
	case SandboxDangerFullAccess:
		return 2
	default:
		return 0
	}
}

// applyRequirementsLayer loads read-only enterprise requirements.toml and
// enforces constraints fail-closed (never relaxing approvals or sandbox).
func applyRequirementsLayer(cfg *CodexConfig, path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		// Unreadable requirements.toml fails closed.
		cfg.Requirements.Source = path
		cfg.Requirements.AllowedApprovalPolicies = []string{string(ApprovalUntrusted)}
		cfg.Requirements.AllowedSandboxModes = []string{string(SandboxReadOnly)}
		cfg.ApprovalPolicy = ApprovalUntrusted
		cfg.SandboxMode = SandboxReadOnly
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: %v (enforcing strict fallback)", path, err))
		return
	}
	doc, err := parseTOMLDocument(raw)
	if err != nil {
		cfg.Requirements.Source = path
		cfg.Requirements.AllowedApprovalPolicies = []string{string(ApprovalUntrusted)}
		cfg.Requirements.AllowedSandboxModes = []string{string(SandboxReadOnly)}
		cfg.ApprovalPolicy = ApprovalUntrusted
		cfg.SandboxMode = SandboxReadOnly
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: %v (enforcing strict fallback)", path, err))
		return
	}

	req := ConfigRequirements{Source: path}
	if _, hasAllowedPol := doc.lookup("allowed_approval_policies"); hasAllowedPol {
		items, ok := doc.stringSliceVal("allowed_approval_policies")
		if !ok {
			req.AllowedApprovalPolicies = []string{string(ApprovalUntrusted)}
			cfg.ApprovalPolicy = ApprovalUntrusted
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: invalid allowed_approval_policies (enforcing untrusted)", path))
		} else {
			var validPolicies []ApprovalPolicy
			for _, item := range items {
				if pol, valid := ParseApprovalPolicy(item); valid {
					if !slices.Contains(validPolicies, pol) {
						validPolicies = append(validPolicies, pol)
					}
				} else {
					cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: ignoring unknown allowed_approval_policies entry %q", path, item))
				}
			}
			if len(validPolicies) == 0 {
				validPolicies = []ApprovalPolicy{ApprovalUntrusted}
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: empty allowed_approval_policies (enforcing untrusted)", path))
			}
			for _, pol := range validPolicies {
				req.AllowedApprovalPolicies = append(req.AllowedApprovalPolicies, string(pol))
			}
			if !slices.Contains(validPolicies, cfg.ApprovalPolicy) {
				strictest := validPolicies[0]
				for _, cand := range validPolicies[1:] {
					if approvalRestrictivenessRank(cand) < approvalRestrictivenessRank(strictest) {
						strictest = cand
					}
				}
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("approval_policy '%s' is not permitted by requirements.toml; using '%s'.", cfg.ApprovalPolicy, strictest))
				cfg.ApprovalPolicy = strictest
			}
		}
	}

	if _, hasAllowedSB := doc.lookup("allowed_sandbox_modes"); hasAllowedSB {
		items, ok := doc.stringSliceVal("allowed_sandbox_modes")
		if !ok {
			req.AllowedSandboxModes = []string{string(SandboxReadOnly)}
			cfg.SandboxMode = SandboxReadOnly
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: invalid allowed_sandbox_modes (enforcing read-only)", path))
		} else {
			var validModes []SandboxMode
			for _, item := range items {
				if sb, valid := ParseSandboxMode(item); valid {
					if !slices.Contains(validModes, sb) {
						validModes = append(validModes, sb)
					}
				} else {
					cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: ignoring unknown allowed_sandbox_modes entry %q", path, item))
				}
			}
			if len(validModes) == 0 {
				validModes = []SandboxMode{SandboxReadOnly}
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: empty allowed_sandbox_modes (enforcing read-only)", path))
			}
			for _, sb := range validModes {
				req.AllowedSandboxModes = append(req.AllowedSandboxModes, string(sb))
			}
			if !slices.Contains(validModes, cfg.SandboxMode) {
				strictest := validModes[0]
				for _, cand := range validModes[1:] {
					if sandboxRestrictivenessRank(cand) < sandboxRestrictivenessRank(strictest) {
						strictest = cand
					}
				}
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("sandbox_mode '%s' is not permitted by requirements.toml; using '%s'.", cfg.SandboxMode, strictest))
				cfg.SandboxMode = strictest
			}
		}
	}

	if items, ok := doc.stringSliceVal("allowed_web_search_modes"); ok && len(items) > 0 {
		for _, item := range items {
			if t := strings.TrimSpace(item); t != "" {
				req.AllowedWebSearchModes = append(req.AllowedWebSearchModes, t)
			}
		}
	}

	if v, ok := doc.stringVal("additional_developer_instructions"); ok {
		if strings.TrimSpace(v) == "" {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: additional_developer_instructions cannot be blank", path))
		} else {
			req.AdditionalDeveloperInstructions = v
		}
	}

	if v, ok := doc.stringVal("enforce_residency"); ok && strings.TrimSpace(v) != "" {
		req.EnforceResidency = strings.TrimSpace(v)
	}

	if _, hasRules := doc.lookup("rules"); hasRules {
		req.HasRules = true
	}

	cfg.Requirements = req
}

// IsApprovalPolicyAllowed reports whether requirements.toml permits pol.
func (c CodexConfig) IsApprovalPolicyAllowed(pol ApprovalPolicy) bool {
	if len(c.Requirements.AllowedApprovalPolicies) == 0 {
		return true
	}
	return slices.Contains(c.Requirements.AllowedApprovalPolicies, string(pol))
}

// IsSandboxModeAllowed reports whether requirements.toml permits sb.
func (c CodexConfig) IsSandboxModeAllowed(sb SandboxMode) bool {
	if len(c.Requirements.AllowedSandboxModes) == 0 {
		return true
	}
	return slices.Contains(c.Requirements.AllowedSandboxModes, string(sb))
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

// ParseVerbosity normalizes and validates a model_verbosity value.
func ParseVerbosity(s string) (Verbosity, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "low":
		return VerbosityLow, true
	case "medium":
		return VerbosityMedium, true
	case "high":
		return VerbosityHigh, true
	default:
		return "", false
	}
}

// ParseReasoningSummary normalizes and validates a model_reasoning_summary value.
func ParseReasoningSummary(s string) (ReasoningSummary, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "auto":
		return ReasoningSummaryAuto, true
	case "concise":
		return ReasoningSummaryConcise, true
	case "detailed":
		return ReasoningSummaryDetailed, true
	case "none":
		return ReasoningSummaryNone, true
	default:
		return "", false
	}
}

// ParseApprovalsReviewer normalizes and validates an approvals_reviewer value.
func ParseApprovalsReviewer(s string) (ApprovalsReviewer, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "user", "manual":
		return ReviewerUser, true
	case "auto_review", "auto-review", "auto":
		return ReviewerAutoReview, true
	default:
		return "", false
	}
}

// GuardianApprovalEnabled reports whether Guardian automatic approval review is
// enabled (features.guardian_approval; enabled by default, codex 0.180).
func (c CodexConfig) GuardianApprovalEnabled() bool {
	if v, ok := c.Features["guardian_approval"]; ok {
		return v
	}
	return true
}

// EffectiveApprovalsReviewer resolves approvals_reviewer, defaulting to
// auto_review for eligible workspace-write OpenAI sessions (codex #68884).
func (c CodexConfig) EffectiveApprovalsReviewer() ApprovalsReviewer {
	if c.ApprovalsReviewerExplicit || c.ApprovalsReviewer != "" {
		if c.ApprovalsReviewer == ReviewerAutoReview {
			return ReviewerAutoReview
		}
		if c.ApprovalsReviewer == ReviewerUser {
			return ReviewerUser
		}
	}
	provider := strings.ToLower(strings.TrimSpace(c.ModelProvider))
	if provider != "" && provider != "openai" {
		return ReviewerUser
	}
	baseURL := strings.TrimSpace(c.OpenAIBaseURL)
	if baseURL != "" && !isOpenAIDefaultBaseURL(baseURL) {
		return ReviewerUser
	}
	if !c.GuardianApprovalEnabled() {
		return ReviewerUser
	}
	if c.ApprovalPolicy == ApprovalNever || c.ApprovalPolicy == ApprovalUntrusted {
		return ReviewerUser
	}
	if c.SandboxMode != SandboxWorkspaceWrite {
		return ReviewerUser
	}
	return ReviewerAutoReview
}

func isOpenAIDefaultBaseURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, "api.openai.com")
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

// ── Pure-Go TOML Parser (github.com/pelletier/go-toml/v2) ────────────────────

type tomlDoc struct {
	root map[string]any
}

// parseTOMLDocument parses raw TOML into a nested map using go-toml/v2.
// Syntax errors, duplicate keys, and invalid structures fail the whole file
// (matching codex-rs/config/src/loader/mod.rs:677-681,1989-2009).
func parseTOMLDocument(raw []byte) (*tomlDoc, error) {
	var root map[string]any
	if err := toml.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	if root == nil {
		root = map[string]any{}
	}
	return &tomlDoc{root: root}, nil
}

func (d *tomlDoc) lookup(path ...string) (any, bool) {
	if d == nil || d.root == nil || len(path) == 0 {
		return nil, false
	}
	var cur any = d.root
	for _, seg := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := m[seg]
		if !exists {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func (d *tomlDoc) stringVal(path ...string) (string, bool) {
	v, ok := d.lookup(path...)
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func (d *tomlDoc) stringSliceVal(path ...string) ([]string, bool) {
	v, ok := d.lookup(path...)
	if !ok {
		return nil, false
	}
	return tomlStringSlice(v)
}

func (d *tomlDoc) intVal(path ...string) (int64, bool) {
	v, ok := d.lookup(path...)
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case uint64:
		return int64(n), true
	default:
		return 0, false
	}
}

func (d *tomlDoc) boolVal(path ...string) (bool, bool) {
	v, ok := d.lookup(path...)
	if !ok {
		return false, false
	}
	b, ok := v.(bool)
	return b, ok
}

func (d *tomlDoc) subtables(path ...string) map[string]map[string]any {
	out := map[string]map[string]any{}
	v, ok := d.lookup(path...)
	if !ok {
		return out
	}
	tbl, ok := v.(map[string]any)
	if !ok {
		return out
	}
	for subName, subVal := range tbl {
		if fields, ok := subVal.(map[string]any); ok {
			out[subName] = fields
		}
	}
	return out
}

func tomlStringSlice(v any) ([]string, bool) {
	switch s := v.(type) {
	case []string:
		return s, true
	case []any:
		out := make([]string, 0, len(s))
		for _, el := range s {
			str, ok := el.(string)
			if !ok {
				return nil, false
			}
			out = append(out, str)
		}
		return out, true
	default:
		return nil, false
	}
}

func tomlStringMap(v any) (map[string]string, bool) {
	switch m := v.(type) {
	case map[string]string:
		return m, true
	case map[string]any:
		out := make(map[string]string, len(m))
		for k, val := range m {
			if sv, ok := val.(string); ok {
				out[k] = sv
			}
		}
		return out, true
	default:
		return nil, false
	}
}

// tomlMCPEnvVarNames parses Codex's `env_vars` array, which may contain either
// plain variable names or inline tables `{ name = "FOO", source = "local" }`
// (codex-rs/config/src/mcp_types.rs:101-139, rmcp-client/src/utils.rs:90-101).
// Entries with source = "remote" are skipped for local stdio MCP servers.
func tomlMCPEnvVarNames(v any) ([]string, bool) {
	if ss, ok := tomlStringSlice(v); ok {
		return ss, true
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(arr))
	for _, el := range arr {
		switch item := el.(type) {
		case string:
			if item != "" {
				out = append(out, item)
			}
		case map[string]any:
			name, _ := item["name"].(string)
			src, _ := item["source"].(string)
			if name != "" && src != "remote" {
				out = append(out, name)
			}
		}
	}
	return out, true
}

func tomlFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	case uint64:
		return float64(n), true
	default:
		return 0, false
	}
}
