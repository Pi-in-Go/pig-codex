package pigcodex

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/MichaelKinsy/PiG/extensions/sdk"
)

const agentPluginSchemaV1 = "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json"

// CodexPluginSkill describes a SKILL.md discovered inside a Codex plugin.
type CodexPluginSkill struct {
	Name        string `json:"name"`
	PluginName  string `json:"pluginName"`
	Path        string `json:"path"`
	Description string `json:"description,omitempty"`
}

// CodexPlugin describes an installed Codex / Agent / Claude / Cursor plugin
// discovered under $CODEX_HOME/plugins/.
type CodexPlugin struct {
	Name        string                     `json:"name"`
	Version     string                     `json:"version,omitempty"`
	Description string                     `json:"description,omitempty"`
	Format      string                     `json:"format"` // "agent-v1" | "codex" | "claude" | "cursor"
	Marketplace string                     `json:"marketplace,omitempty"`
	RootDir     string                     `json:"rootDir"`
	Manifest    string                     `json:"manifest"`
	Skills      []CodexPluginSkill         `json:"skills,omitempty"`
	MCPServers  map[string]MCPServerConfig `json:"mcpServers,omitempty"`
	Commands    []string                   `json:"commands,omitempty"`
}

// DiscoverCodexPlugins scans $CODEX_HOME/plugins/cache/<marketplace>/<plugin>/<version>/
// and $CODEX_HOME/plugins/ for installed Codex plugins supporting:
//  1. <root>/plugin.json (Agent Plugins v1 schema)
//  2. <root>/.codex-plugin/plugin.json
//  3. <root>/.claude-plugin/plugin.json
//  4. <root>/.cursor-plugin/plugin.json
func DiscoverCodexPlugins(codexHome string) []CodexPlugin {
	if strings.TrimSpace(codexHome) == "" {
		return nil
	}
	pluginsRoot := filepath.Join(codexHome, "plugins")
	info, err := os.Stat(pluginsRoot)
	if err != nil || !info.IsDir() {
		return nil
	}

	seenRoots := map[string]bool{}
	var plugins []CodexPlugin

	tryDir := func(dir, marketplace string) {
		clean := filepath.Clean(dir)
		if seenRoots[clean] {
			return
		}
		if p, ok := loadCodexPluginFromDir(clean, marketplace); ok {
			seenRoots[clean] = true
			plugins = append(plugins, p)
		}
	}

	// 1. Standard install cache: $CODEX_HOME/plugins/cache/<marketplace>/<plugin>/<version>/
	cacheDir := filepath.Join(pluginsRoot, "cache")
	if markets, err := os.ReadDir(cacheDir); err == nil {
		for _, mkt := range markets {
			if !mkt.IsDir() || strings.HasPrefix(mkt.Name(), ".") {
				continue
			}
			mktPath := filepath.Join(cacheDir, mkt.Name())
			pluginEntries, err := os.ReadDir(mktPath)
			if err != nil {
				continue
			}
			for _, pe := range pluginEntries {
				if !pe.IsDir() || strings.HasPrefix(pe.Name(), ".") {
					continue
				}
				pPath := filepath.Join(mktPath, pe.Name())
				// Support either <plugin>/<version>/ or direct <plugin>/
				if _, ok := findPluginManifest(pPath); ok {
					tryDir(pPath, mkt.Name())
					continue
				}
				versions, err := os.ReadDir(pPath)
				if err != nil {
					continue
				}
				// Pick newest version directory by name descending if multiple versions exist,
				// or scan all version directories with valid manifests.
				var verDirs []string
				for _, ve := range versions {
					if ve.IsDir() && !strings.HasPrefix(ve.Name(), ".") {
						verDirs = append(verDirs, filepath.Join(pPath, ve.Name()))
					}
				}
				sort.Sort(sort.Reverse(sort.StringSlice(verDirs)))
				for _, vd := range verDirs {
					tryDir(vd, mkt.Name())
				}
			}
		}
	}

	// 2. Direct plugin directories under $CODEX_HOME/plugins/<name>/ (skip cache & data).
	if entries, err := os.ReadDir(pluginsRoot); err == nil {
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			if e.Name() == "cache" || e.Name() == "data" {
				continue
			}
			tryDir(filepath.Join(pluginsRoot, e.Name()), "")
		}
	}

	sort.Slice(plugins, func(i, j int) bool {
		if plugins[i].Name != plugins[j].Name {
			return plugins[i].Name < plugins[j].Name
		}
		return plugins[i].Version > plugins[j].Version
	})
	return plugins
}

type manifestCandidate struct {
	path   string
	format string
}

func findPluginManifest(rootDir string) (manifestCandidate, bool) {
	// 1. Agent Plugins v1: <root>/plugin.json (regular non-symlink file with $schema)
	agentPath := filepath.Join(rootDir, "plugin.json")
	if fi, err := os.Lstat(agentPath); err == nil && fi.Mode().IsRegular() {
		if raw, err := os.ReadFile(agentPath); err == nil {
			var probe struct {
				Schema string `json:"$schema"`
			}
			if json.Unmarshal(raw, &probe) == nil && strings.TrimSpace(probe.Schema) == agentPluginSchemaV1 {
				return manifestCandidate{path: agentPath, format: "agent-v1"}, true
			}
		}
	}

	// 2..4. Legacy manifest directories in upstream priority order.
	legacy := []struct {
		rel    string
		format string
	}{
		{filepath.Join(".codex-plugin", "plugin.json"), "codex"},
		{filepath.Join(".claude-plugin", "plugin.json"), "claude"},
		{filepath.Join(".cursor-plugin", "plugin.json"), "cursor"},
	}
	for _, item := range legacy {
		p := filepath.Join(rootDir, item.rel)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return manifestCandidate{path: p, format: item.format}, true
		}
	}
	return manifestCandidate{}, false
}

func loadCodexPluginFromDir(rootDir, marketplace string) (CodexPlugin, bool) {
	cand, ok := findPluginManifest(rootDir)
	if !ok {
		return CodexPlugin{}, false
	}
	raw, err := os.ReadFile(cand.path)
	if err != nil {
		return CodexPlugin{}, false
	}

	var manifest struct {
		Name        string          `json:"name"`
		Version     string          `json:"version"`
		Description string          `json:"description"`
		Skills      json.RawMessage `json:"skills"`
		MCPServers  json.RawMessage `json:"mcpServers"`
		Commands    json.RawMessage `json:"commands"`
		Interface   *struct {
			DisplayName      string `json:"displayName"`
			ShortDescription string `json:"shortDescription"`
		} `json:"interface"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return CodexPlugin{}, false
	}

	name := strings.TrimSpace(manifest.Name)
	if name == "" && manifest.Interface != nil {
		name = strings.TrimSpace(manifest.Interface.DisplayName)
	}
	if name == "" {
		name = filepath.Base(rootDir)
	}
	desc := strings.TrimSpace(manifest.Description)
	if desc == "" && manifest.Interface != nil {
		desc = strings.TrimSpace(manifest.Interface.ShortDescription)
	}

	p := CodexPlugin{
		Name:        name,
		Version:     strings.TrimSpace(manifest.Version),
		Description: desc,
		Format:      cand.format,
		Marketplace: marketplace,
		RootDir:     rootDir,
		Manifest:    cand.path,
		MCPServers:  map[string]MCPServerConfig{},
	}

	// Skills discovery: configured paths + default skills/ + migrated-command-skills/ (legacy).
	skillDirs := parseStringOrSlice(manifest.Skills)
	if len(skillDirs) == 0 {
		skillDirs = []string{"skills"}
	}
	if cand.format != "agent-v1" {
		skillDirs = append(skillDirs, filepath.Join(".codex-plugin", "migrated-command-skills"))
	}
	p.Skills = discoverPluginSkills(rootDir, name, skillDirs, cand.format != "agent-v1")

	// MCP servers: inline object or relative path from manifest, plus default .mcp.json.
	loadPluginMCPServers(rootDir, manifest.MCPServers, p.MCPServers)
	if len(p.MCPServers) == 0 {
		p.MCPServers = nil
	}

	// Commands discovery: configured paths or default commands/.
	cmdDirs := parseStringOrSlice(manifest.Commands)
	if len(cmdDirs) == 0 {
		cmdDirs = []string{"commands"}
	}
	p.Commands = discoverPluginCommands(rootDir, cmdDirs)

	return p, true
}

func parseStringOrSlice(raw json.RawMessage) []string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal([]byte(trimmed), &s) == nil && strings.TrimSpace(s) != "" {
			return []string{strings.TrimSpace(s)}
		}
		return nil
	}
	if trimmed[0] == '[' {
		var arr []string
		if json.Unmarshal([]byte(trimmed), &arr) == nil {
			var out []string
			for _, item := range arr {
				if t := strings.TrimSpace(item); t != "" {
					out = append(out, t)
				}
			}
			return out
		}
	}
	return nil
}

func discoverPluginSkills(rootDir, pluginName string, relDirs []string, recursive bool) []CodexPluginSkill {
	seen := map[string]bool{}
	var skills []CodexPluginSkill

	addSkillDir := func(skillDir string) {
		skillFile := filepath.Join(skillDir, "SKILL.md")
		fi, err := os.Stat(skillFile)
		if err != nil || fi.IsDir() {
			return
		}
		clean := filepath.Clean(skillDir)
		if seen[clean] {
			return
		}
		seen[clean] = true
		skillName := filepath.Base(clean)
		desc := readSkillFrontmatterDescription(skillFile)
		skills = append(skills, CodexPluginSkill{
			Name:        skillName,
			PluginName:  pluginName,
			Path:        clean,
			Description: desc,
		})
	}

	for _, rel := range relDirs {
		base := resolvePluginSubpath(rootDir, rel)
		if base == "" {
			continue
		}
		fi, err := os.Stat(base)
		if err != nil || !fi.IsDir() {
			continue
		}
		if !recursive {
			entries, err := os.ReadDir(base)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
					addSkillDir(filepath.Join(base, e.Name()))
				}
			}
			continue
		}
		_ = filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if !d.IsDir() && d.Name() == "SKILL.md" {
				addSkillDir(filepath.Dir(path))
			}
			return nil
		})
	}

	sort.Slice(skills, func(i, j int) bool {
		return skills[i].Name < skills[j].Name
	})
	return skills
}

func readSkillFrontmatterDescription(skillFile string) string {
	raw, err := os.ReadFile(skillFile)
	if err != nil {
		return ""
	}
	text := string(raw)
	if !strings.HasPrefix(text, "---") {
		return ""
	}
	rest := text[3:]
	idx := strings.Index(rest, "\n---")
	if idx < 0 {
		return ""
	}
	fm := rest[:idx]
	for _, line := range strings.Split(fm, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(strings.ToLower(trimmed), "description:") {
			val := strings.TrimSpace(trimmed[len("description:"):])
			val = strings.Trim(val, `"'`)
			return val
		}
	}
	return ""
}

func loadPluginMCPServers(rootDir string, raw json.RawMessage, dst map[string]MCPServerConfig) {
	mergeFromJSON := func(data []byte) {
		var wrapper struct {
			MCPServers map[string]MCPServerConfig `json:"mcpServers"`
		}
		if err := json.Unmarshal(data, &wrapper); err == nil && len(wrapper.MCPServers) > 0 {
			for k, v := range wrapper.MCPServers {
				dst[k] = v
			}
			return
		}
		var direct map[string]MCPServerConfig
		if err := json.Unmarshal(data, &direct); err == nil {
			for k, v := range direct {
				if v.Command != "" || v.URL != "" {
					dst[k] = v
				}
			}
		}
	}

	// Default .mcp.json in plugin root.
	defaultMCP := filepath.Join(rootDir, ".mcp.json")
	if data, err := os.ReadFile(defaultMCP); err == nil {
		mergeFromJSON(data)
	}

	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return
	}
	if trimmed[0] == '"' {
		var rel string
		if json.Unmarshal([]byte(trimmed), &rel) == nil {
			if p := resolvePluginSubpath(rootDir, rel); p != "" {
				if data, err := os.ReadFile(p); err == nil {
					mergeFromJSON(data)
				}
			}
		}
		return
	}
	if trimmed[0] == '{' {
		mergeFromJSON([]byte(trimmed))
	}
}

func discoverPluginCommands(rootDir string, relDirs []string) []string {
	seen := map[string]bool{}
	var cmds []string
	for _, rel := range relDirs {
		base := resolvePluginSubpath(rootDir, rel)
		if base == "" {
			continue
		}
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			ext := strings.ToLower(filepath.Ext(e.Name()))
			if ext != ".md" && ext != ".txt" && ext != "" {
				continue
			}
			name := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
			if name != "" && !seen[name] {
				seen[name] = true
				cmds = append(cmds, name)
			}
		}
	}
	sort.Strings(cmds)
	return cmds
}

// resolvePluginSubpath resolves a relative path inside rootDir, rejecting
// directory traversal outside rootDir.
func resolvePluginSubpath(rootDir, rel string) string {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return ""
	}
	if filepath.IsAbs(rel) {
		return ""
	}
	cleanRoot := filepath.Clean(rootDir)
	joined := filepath.Clean(filepath.Join(cleanRoot, rel))
	if joined != cleanRoot && !strings.HasPrefix(joined, cleanRoot+string(filepath.Separator)) {
		return ""
	}
	return joined
}

// ── Runtime Plugin Commands & Prompt Integration ─────────────────────────────

func (s *codexRuntime) discoverPlugins() []CodexPlugin {
	s.mu.RLock()
	codexHome := s.cfg.CodexHome
	s.mu.RUnlock()
	if codexHome == "" {
		home, _ := os.UserHomeDir()
		codexHome = ResolveCodexHome(home)
	}
	plugins := DiscoverCodexPlugins(codexHome)
	s.mu.Lock()
	s.plugins = slices.Clone(plugins)
	s.mu.Unlock()
	return plugins
}

func (s *codexRuntime) cmdPlugins(ctx sdk.Context) error {
	plugins := s.discoverPlugins()
	if ctx.HasUI() {
		opts := make([]string, 0, max(1, len(plugins)))
		if len(plugins) == 0 {
			opts = append(opts, "No marketplace plugins available  No plugins are available in the discovered marketplaces")
		} else {
			for _, p := range plugins {
				desc := p.Description
				if desc == "" {
					desc = p.Format
				}
				opts = append(opts, fmt.Sprintf("%-28s  %s", p.Name, desc))
			}
		}
		title := fmt.Sprintf("Plugins\nBrowse plugins from available marketplaces.\nInstalled %d of %d available plugins.", len(plugins), len(plugins))
		_, _, _ = ctx.Select(title, opts)
		return nil
	}
	if len(plugins) == 0 {
		return sendCommandOutput(ctx, "No Codex plugins installed.")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Installed Codex Plugins (%d):\n", len(plugins))
	for _, p := range plugins {
		ver := ""
		if p.Version != "" {
			ver = " v" + p.Version
		}
		mkt := ""
		if p.Marketplace != "" {
			mkt = " [" + p.Marketplace + "]"
		}
		fmt.Fprintf(&b, "\n  %s%s (%s)%s\n", p.Name, ver, p.Format, mkt)
		if p.Description != "" {
			fmt.Fprintf(&b, "    %s\n", p.Description)
		}
		if len(p.Skills) > 0 {
			names := make([]string, 0, len(p.Skills))
			for _, sk := range p.Skills {
				names = append(names, sk.Name)
			}
			fmt.Fprintf(&b, "    Skills:   %s\n", strings.Join(names, ", "))
		}
		if len(p.MCPServers) > 0 {
			names := make([]string, 0, len(p.MCPServers))
			for k := range p.MCPServers {
				names = append(names, k)
			}
			sort.Strings(names)
			fmt.Fprintf(&b, "    MCP:      %s\n", strings.Join(names, ", "))
		}
		if len(p.Commands) > 0 {
			fmt.Fprintf(&b, "    Commands: %s\n", strings.Join(p.Commands, ", "))
		}
	}
	return sendCommandOutput(ctx, strings.TrimRight(b.String(), "\n"))
}

func (s *codexRuntime) pluginSkillsSummary() string {
	s.mu.RLock()
	plugins := slices.Clone(s.plugins)
	s.mu.RUnlock()
	if len(plugins) == 0 {
		return ""
	}
	var items []string
	for _, p := range plugins {
		for _, sk := range p.Skills {
			if sk.Description != "" {
				items = append(items, fmt.Sprintf("- %s/%s: %s (%s)", p.Name, sk.Name, sk.Description, sk.Path))
			} else {
				items = append(items, fmt.Sprintf("- %s/%s (%s)", p.Name, sk.Name, sk.Path))
			}
		}
	}
	if len(items) == 0 {
		return ""
	}
	sort.Strings(items)
	return "Active Codex plugin skills:\n" + strings.Join(items, "\n")
}
