package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// ThinkingLevelOption describes one runtime-native reasoning/thinking effort option.
type ThinkingLevelOption struct {
	Value       string `json:"value"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// ModelThinkingCatalog reports the thinking levels supported by a specific model.
type ModelThinkingCatalog struct {
	SupportedLevels []ThinkingLevelOption `json:"supportedLevels"`
	DefaultLevel    string                `json:"defaultLevel,omitempty"`
}

// ProviderModelOption describes one selectable model discovered for a local coding CLI.
type ProviderModelOption struct {
	ID        string                `json:"id"`
	Label     string                `json:"label"`
	IsDefault bool                  `json:"isDefault,omitempty"`
	Thinking  *ModelThinkingCatalog `json:"thinking,omitempty"`
}

// ProviderHealth reports whether a local CLI provider binary is installed, its path,
// its detected version/default model, and its discovered model catalog.
type ProviderHealth struct {
	ReadOnlySupported bool                  `json:"readOnlySupported"`
	Provider          string                `json:"provider"`
	Label             string                `json:"label"`
	Binary            string                `json:"binary"`
	Available         bool                  `json:"available"`
	BinaryPath        string                `json:"binaryPath,omitempty"`
	Version           string                `json:"version,omitempty"`
	DefaultModel      string                `json:"defaultModel,omitempty"`
	Models            []ProviderModelOption `json:"models,omitempty"`
	ThinkingLevels    []ThinkingLevelOption `json:"thinkingLevels,omitempty"`
	Executable        bool                  `json:"executable"`
	Hint              string                `json:"hint,omitempty"`
}

// AliasOption describes one selectable model alias merged from global + project configs.
type AliasOption struct {
	Alias     string           `json:"alias"`
	Label     string           `json:"label"`
	Spec      domain.ModelSpec `json:"spec"`
	Available bool             `json:"available"`
}

// RuntimeProvidersResponse powers the dynamic CLI/model picker and local CLI health panel.
type RuntimeProvidersResponse struct {
	Providers       []ProviderHealth `json:"providers"`
	Aliases         []AliasOption    `json:"aliases"`
	Source          string           `json:"source,omitempty"`
	RunnerHostnames []string         `json:"runnerHostnames,omitempty"`
}

type cachedProviderEntry struct {
	health      ProviderHealth
	fingerprint string
	scannedAt   time.Time
	isFallback  bool
}

var (
	probeCacheMu      sync.RWMutex
	probeFlight       *providerScan
	probeCacheEntries = make(map[string]cachedProviderEntry)
	semverExtractRe   = regexp.MustCompile(`v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)`)
)

func resetProviderProbeCache() {
	probeCacheMu.Lock()
	probeCacheEntries = make(map[string]cachedProviderEntry)
	probeCacheMu.Unlock()
}

func cutEnvKV(entry string) (string, string, bool) {
	return strings.Cut(entry, "=")
}

func resolveLocalBinary(binary string) (string, bool) {
	home, _ := os.UserHomeDir()
	return resolveLocalBinaryWithHome(binary, home)
}

func resolveLocalBinaryWithHome(binary, home string) (string, bool) {
	binary = strings.TrimSpace(binary)
	if binary == "" {
		return "", false
	}
	if p, err := exec.LookPath(binary); err == nil && p != "" {
		if isExecutableFile(p) {
			return p, true
		}
	}

	var candidateDirs []string
	seen := make(map[string]bool)
	addDir := func(dir string) {
		dir = filepath.Clean(strings.TrimSpace(dir))
		if dir == "" || dir == "." || seen[dir] {
			return
		}
		seen[dir] = true
		candidateDirs = append(candidateDirs, dir)
	}

	if home != "" {
		for _, rel := range []string{
			".local/bin",
			".codebuddy/bin",
			".opencode/bin",
			".npm-global/bin",
			".volta/bin",
			".bun/bin",
			"Library/pnpm",
		} {
			addDir(filepath.Join(home, rel))
		}
		for _, nvmBin := range nvmNodeBinDirs(home) {
			addDir(nvmBin)
		}
	}
	addDir("/opt/homebrew/bin")
	addDir("/usr/local/bin")

	for _, dir := range candidateDirs {
		cand := filepath.Join(dir, binary)
		if isExecutableFile(cand) {
			return cand, true
		}
	}
	return "", false
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode()&0o111 != 0
}

func nvmNodeBinDirs(home string) []string {
	nodeRoot := filepath.Join(home, ".nvm", "versions", "node")
	entries, err := os.ReadDir(nodeRoot)
	if err != nil {
		return nil
	}
	type nodeDir struct {
		name string
		ver  [3]int
	}
	var dirs []nodeDir
	for _, ent := range entries {
		if !ent.IsDir() || !strings.HasPrefix(ent.Name(), "v") {
			continue
		}
		dirs = append(dirs, nodeDir{
			name: ent.Name(),
			ver:  parseNVMNodeSemver(ent.Name()),
		})
	}
	if len(dirs) == 0 {
		return nil
	}
	sort.Slice(dirs, func(i, j int) bool {
		for k := 0; k < 3; k++ {
			if dirs[i].ver[k] != dirs[j].ver[k] {
				return dirs[i].ver[k] > dirs[j].ver[k]
			}
		}
		return dirs[i].name > dirs[j].name
	})

	defaultPrefix := ""
	if rawAlias, err := os.ReadFile(filepath.Join(home, ".nvm", "alias", "default")); err == nil {
		defaultPrefix = strings.TrimPrefix(strings.TrimSpace(string(rawAlias)), "v")
	}

	var ordered []string
	if defaultPrefix != "" {
		for _, d := range dirs {
			verStr := strings.TrimPrefix(d.name, "v")
			if verStr == defaultPrefix || strings.HasPrefix(verStr, defaultPrefix+".") {
				ordered = append(ordered, filepath.Join(nodeRoot, d.name, "bin"))
			}
		}
	}
	for _, d := range dirs {
		verStr := strings.TrimPrefix(d.name, "v")
		if defaultPrefix != "" && (verStr == defaultPrefix || strings.HasPrefix(verStr, defaultPrefix+".")) {
			continue
		}
		ordered = append(ordered, filepath.Join(nodeRoot, d.name, "bin"))
	}
	return ordered
}

func parseNVMNodeSemver(name string) [3]int {
	trimmed := strings.TrimPrefix(strings.TrimSpace(name), "v")
	parts := strings.SplitN(trimmed, ".", 3)
	var out [3]int
	for i := 0; i < len(parts) && i < 3; i++ {
		numStr := parts[i]
		if idx := strings.IndexFunc(numStr, func(r rune) bool { return r < '0' || r > '9' }); idx >= 0 {
			numStr = numStr[:idx]
		}
		out[i], _ = strconv.Atoi(numStr)
	}
	return out
}

func binaryFingerprint(binPath string) string {
	binPath = strings.TrimSpace(binPath)
	if binPath == "" {
		return ""
	}
	var linkMtime int64
	if linfo, err := os.Lstat(binPath); err == nil {
		linkMtime = linfo.ModTime().UnixNano()
	} else {
		linkMtime = -1
	}
	resolved, err := filepath.EvalSymlinks(binPath)
	if err != nil || resolved == "" {
		resolved = binPath
	}
	var targetMtime, targetSize int64 = -1, -1
	if rinfo, err := os.Stat(resolved); err == nil {
		targetMtime = rinfo.ModTime().UnixNano()
		targetSize = rinfo.Size()
	}
	return fmt.Sprintf("%s|%d|%s|%d|%d", binPath, linkMtime, resolved, targetMtime, targetSize)
}

func prependDirToPATH(env []string, dir string) []string {
	dir = filepath.Clean(strings.TrimSpace(dir))
	if dir == "" || dir == "." {
		return env
	}
	out := make([]string, 0, len(env)+1)
	foundPATH := false
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || k != "PATH" {
			out = append(out, entry)
			continue
		}
		foundPATH = true
		parts := filepath.SplitList(v)
		already := false
		for _, p := range parts {
			if p != "" && filepath.Clean(p) == dir {
				already = true
				break
			}
		}
		if already {
			out = append(out, entry)
		} else if strings.TrimSpace(v) == "" {
			out = append(out, "PATH="+dir)
		} else {
			out = append(out, "PATH="+dir+string(os.PathListSeparator)+v)
		}
	}
	if !foundPATH {
		out = append(out, "PATH="+dir)
	}
	return out
}

// LocalCLIAvailability only resolves executables. Model discovery starts the native CLIs separately.
func LocalCLIAvailability() []ProviderHealth {
	home, _ := os.UserHomeDir()
	providers := make([]ProviderHealth, len(cliRegistry))
	for i, desc := range cliRegistry {
		path, available := resolveLocalBinaryWithHome(desc.binary, home)
		providers[i] = ProviderHealth{
			ReadOnlySupported: desc.ReadOnlySupported, Provider: desc.id, Label: desc.label, Binary: desc.binary, BinaryPath: path, Available: available,
			Executable: desc.family != cliFamilyProbeOnly,
		}
	}
	return providers
}

// ProbeLocalProviders discovers all installed coding CLIs and queries their real
// model catalogs concurrently using native CLI protocol probes with fingerprint-aware caching.
func ProbeLocalProviders(global AliasConfig, projectAliases map[string]domain.ModelSpec) RuntimeProvidersResponse {
	return ProbeLocalProvidersWithOptions(context.Background(), global, projectAliases, false)
}

func ProbeLocalProvidersWithOptions(
	ctx context.Context,
	global AliasConfig,
	projectAliases map[string]domain.ModelSpec,
	forceRefresh bool,
) RuntimeProvidersResponse {
	providers := getCachedOrScanProviders(ctx, forceRefresh)
	httpProvider := ProviderHealth{Provider: httpLLMProvider, Label: "HTTP LLM API", ReadOnlySupported: true, Executable: true, Available: llmBaseURL() != ""}
	if !httpProvider.Available {
		httpProvider.Hint = "设置 AGENTPLATFORM_LLM_BASE_URL 后可用"
	}
	providers = append(slices.Clip(providers), httpProvider)
	return BuildRuntimeProvidersResponse(providers, global, projectAliases, "local", nil)
}

// BuildRuntimeProvidersResponse combines scanned provider health with mapped alias options.
// primary takes precedence over fallbackAliases when computing each alias's local availability.
func BuildRuntimeProvidersResponse(
	providers []ProviderHealth,
	primary AliasConfig,
	fallbackAliases map[string]domain.ModelSpec,
	source string,
	runnerHostnames []string,
) RuntimeProvidersResponse {
	availMap := make(map[string]bool, len(providers)+1)
	for _, p := range providers {
		availMap[p.Provider] = p.Available && p.Executable
	}
	availMap["mock"] = true

	merged := make(map[string]domain.ModelSpec)
	for k, v := range fallbackAliases {
		if v.Provider != "" {
			merged[k] = v
		}
	}
	for k, v := range primary.Aliases {
		if v.Provider != "" {
			merged[k] = v
		}
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	aliases := make([]AliasOption, 0, len(keys))
	for _, k := range keys {
		spec := merged[k]
		label := spec.Provider
		if spec.Model != "" {
			label = spec.Provider + " · " + spec.Model
		}
		provider := spec.Provider
		if isHTTPLLM(provider) {
			provider = httpLLMProvider
		}
		avail, known := availMap[provider]
		if !known {
			_, avail = resolveLocalBinary(spec.Provider)
		}
		aliases = append(aliases, AliasOption{
			Alias:     k,
			Label:     label,
			Spec:      spec,
			Available: avail,
		})
	}

	return RuntimeProvidersResponse{
		Providers:       providers,
		Aliases:         aliases,
		Source:          source,
		RunnerHostnames: runnerHostnames,
	}
}

type providerScan struct {
	force  bool
	done   chan struct{}
	result []ProviderHealth
}

func getCachedOrScanProviders(ctx context.Context, forceRefresh bool) []ProviderHealth {
	probeCacheMu.Lock()
	if scan := probeFlight; scan != nil {
		probeCacheMu.Unlock()
		select {
		case <-scan.done:
			// A forced caller that joined a cached scan still needs a fresh probe.
			if forceRefresh && !scan.force {
				return getCachedOrScanProviders(ctx, true)
			}
			return scan.result
		case <-ctx.Done():
			return nil
		}
	}
	scan := &providerScan{done: make(chan struct{}), force: forceRefresh}
	probeFlight = scan
	probeCacheMu.Unlock()

	scan.result = scanProviders(ctx, forceRefresh)
	probeCacheMu.Lock()
	probeFlight = nil
	close(scan.done)
	probeCacheMu.Unlock()
	return scan.result
}

func scanProviders(ctx context.Context, forceRefresh bool) []ProviderHealth {
	home, _ := os.UserHomeDir()
	now := time.Now()

	entries := make([]cachedProviderEntry, len(cliRegistry))
	reused := make([]bool, len(cliRegistry))
	local := LocalCLIAvailability()
	fingerprints := make([]string, len(cliRegistry))

	probeCacheMu.RLock()
	for i, desc := range cliRegistry {
		fp := binaryFingerprint(local[i].BinaryPath)
		fingerprints[i] = fp

		cached, exists := probeCacheEntries[desc.id]
		if forceRefresh || !exists || cached.fingerprint != fp {
			continue
		}
		ttl := 5 * time.Minute
		if cached.isFallback {
			// Give a slow CLI a short retry interval across page reloads.
			ttl = 30 * time.Second
		}
		if now.Sub(cached.scannedAt) < ttl {
			entries[i] = cached
			reused[i] = true
		}
	}

	probeCacheMu.RUnlock()

	var wg sync.WaitGroup
	for i, desc := range cliRegistry {
		if reused[i] {
			continue
		}
		binPath := local[i].BinaryPath
		fp := fingerprints[i]
		if binPath == "" {
			entries[i] = cachedProviderEntry{
				health:      local[i],
				fingerprint: "",
				scannedAt:   now,
			}
			continue
		}

		wg.Add(1)
		go func(idx int, d cliProviderSpec, bin, fprint string) {
			defer wg.Done()
			version := detectProviderVersion(ctx, bin)
			defModel, models, cliLevels, isFallback := discoverProviderModels(ctx, d.id, bin, home)
			entries[idx] = cachedProviderEntry{
				health: ProviderHealth{
					Provider:          d.id,
					ReadOnlySupported: d.ReadOnlySupported,
					Label:             d.label,
					Binary:            d.binary,
					Available:         true,
					BinaryPath:        bin,
					Version:           version,
					DefaultModel:      defModel,
					Models:            models,
					ThinkingLevels:    cliLevels,
					Executable:        d.family != cliFamilyProbeOnly,
				},
				fingerprint: fprint,
				scannedAt:   time.Now(),
				isFallback:  isFallback,
			}
		}(i, desc, binPath, fp)
	}
	wg.Wait()

	probeCacheMu.Lock()
	for i, desc := range cliRegistry {
		if !reused[i] && ctx.Err() == nil {
			probeCacheEntries[desc.id] = entries[i]
		}
	}
	probeCacheMu.Unlock()

	// Sort: installed CLIs first (preserving registry order), then uninstalled.
	ordered := make([]ProviderHealth, 0, len(entries))
	for _, e := range entries {
		if e.health.Available {
			ordered = append(ordered, e.health)
		}
	}
	for _, e := range entries {
		if !e.health.Available {
			ordered = append(ordered, e.health)
		}
	}
	return ordered
}

func detectProviderVersion(ctx context.Context, binPath string) string {
	verCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	cmd := exec.CommandContext(verCtx, binPath, "--version")
	configureManagedCmd(cmd)
	cmd.Cancel = func() error {
		killProcessGroup(cmd, 0)
		return nil
	}
	cmd.Dir = safeTempDir()
	cmd.Env = buildSanitizedCLIEnv(nil, filepath.Dir(binPath))
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return ""
	}
	return parseDetectedVersion(string(out))
}

func parseDetectedVersion(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if m := semverExtractRe.FindStringSubmatch(raw); len(m) == 2 {
		return m[1]
	}
	firstLine := raw
	if idx := strings.IndexAny(firstLine, "\r\n"); idx >= 0 {
		firstLine = firstLine[:idx]
	}
	firstLine = strings.TrimSpace(strings.TrimPrefix(firstLine, "v"))
	if len(firstLine) > 48 {
		firstLine = firstLine[:48]
	}
	return firstLine
}

func formatThinkingLabel(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "none":
		return "None"
	case "off":
		return "Off"
	case "minimal":
		return "Minimal"
	case "low":
		return "Low"
	case "medium":
		return "Medium"
	case "high":
		return "High"
	case "xhigh":
		return "Extra high"
	case "max":
		return "Max"
	case "ultra":
		return "Ultra"
	default:
		return v
	}
}

func discoverProviderModels(ctx context.Context, provider, binPath, home string) (string, []ProviderModelOption, []ThinkingLevelOption, bool) {
	seen := make(map[string]int)
	var list []ProviderModelOption
	defaultModel := ""
	var cliLevels []ThinkingLevelOption
	isFallback := false

	add := func(id, label string, isDefault bool, thinking *ModelThinkingCatalog) {
		id = strings.TrimSpace(id)
		if id == "" || id == "gpt-reserve" {
			return
		}
		if idx, exists := seen[id]; exists {
			if list[idx].Thinking == nil && thinking != nil {
				list[idx].Thinking = thinking
			}
			if isDefault && defaultModel == "" {
				defaultModel = id
			}
			return
		}
		if label == "" {
			label = id
		}
		if isDefault && defaultModel == "" {
			defaultModel = id
		}
		seen[id] = len(list)
		list = append(list, ProviderModelOption{
			ID:        id,
			Label:     label,
			IsDefault: isDefault,
			Thinking:  thinking,
		})
	}

	discCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	spec, hasSpec := lookupProviderSpec(provider)
	switch {
	case hasSpec && spec.family == cliFamilyACP:
		if acpDef, acpModels, acpLevels, err := discoverACPModelsLive(discCtx, binPath, spec.acpArgs, spec.staticEnv...); err == nil && len(acpModels) > 0 {
			if acpDef != "" {
				defaultModel = acpDef
			}
			for _, m := range acpModels {
				add(m.ID, m.Label, m.IsDefault, m.Thinking)
			}
			cliLevels = append(cliLevels, acpLevels...)
		} else if provider == "antigravity" {
			if agyModels, agyErr := discoverAntigravityModelsCLI(discCtx, binPath); agyErr == nil && len(agyModels) > 0 {
				for _, m := range agyModels {
					add(m.ID, m.Label, m.IsDefault, m.Thinking)
				}
			} else {
				isFallback = true
			}
		} else {
			isFallback = true
		}

	case provider == "codex":
		if codexModels, err := discoverCodexModelsCLI(discCtx, binPath); err == nil && len(codexModels) > 0 {
			for _, m := range codexModels {
				add(m.ID, m.Label, m.IsDefault, m.Thinking)
			}
		} else {
			isFallback = true
		}

	case provider == "claude":
		if claudeDef, claudeModels, err := discoverClaudeModelsCLI(discCtx, binPath); err == nil && len(claudeModels) > 0 {
			if claudeDef != "" {
				defaultModel = claudeDef
			}
			for _, m := range claudeModels {
				add(m.ID, m.Label, m.IsDefault, m.Thinking)
			}
		} else {
			isFallback = true
		}
	}

	// 2. Augment / fallback with fast local non-secret config readers so user's configured default is honored.
	if home != "" {
		switch provider {
		case "codex":
			if raw, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml")); err == nil {
				for _, line := range strings.Split(string(raw), "\n") {
					t := strings.TrimSpace(line)
					if codexAnyTableHeaderRe.MatchString(t) {
						break
					}
					if strings.HasPrefix(t, "model") {
						if parts := strings.SplitN(t, "=", 2); len(parts) == 2 && strings.TrimSpace(parts[0]) == "model" {
							val := strings.Trim(strings.TrimSpace(parts[1]), `"'`)
							if val != "" {
								defaultModel = val
							}
						}
					}
				}
			}
			if raw, err := os.ReadFile(filepath.Join(home, ".codex", "models_cache.json")); err == nil {
				var cache struct {
					Models []struct {
						Slug                    string `json:"slug"`
						DisplayName             string `json:"display_name"`
						DefaultReasoningLevel   string `json:"default_reasoning_level"`
						SupportedReasoningLevel []struct {
							Effort      string `json:"effort"`
							Description string `json:"description"`
						} `json:"supported_reasoning_levels"`
					} `json:"models"`
				}
				if json.Unmarshal(raw, &cache) == nil {
					for _, m := range cache.Models {
						var mt *ModelThinkingCatalog
						if len(m.SupportedReasoningLevel) > 0 {
							lvs := make([]ThinkingLevelOption, 0, len(m.SupportedReasoningLevel))
							for _, lv := range m.SupportedReasoningLevel {
								if ef := strings.TrimSpace(lv.Effort); ef != "" {
									lvs = append(lvs, ThinkingLevelOption{
										Value:       ef,
										Label:       formatThinkingLabel(ef),
										Description: strings.TrimSpace(lv.Description),
									})
								}
							}
							if len(lvs) > 0 {
								mt = &ModelThinkingCatalog{
									SupportedLevels: lvs,
									DefaultLevel:    strings.TrimSpace(m.DefaultReasoningLevel),
								}
							}
						}
						add(m.Slug, m.DisplayName, m.Slug == defaultModel, mt)
					}
				}
			}
		case "codebuddy":
			if raw, err := os.ReadFile(filepath.Join(home, ".codebuddy", "settings.json")); err == nil {
				var cfg struct {
					Model string `json:"model"`
				}
				if json.Unmarshal(raw, &cfg) == nil && cfg.Model != "" {
					defaultModel = strings.TrimSpace(cfg.Model)
					add(defaultModel, defaultModel, true, nil)
				}
			}
		case "claude":
			if raw, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json")); err == nil {
				var cfg struct {
					Model string `json:"model"`
				}
				if json.Unmarshal(raw, &cfg) == nil && cfg.Model != "" {
					defaultModel = strings.TrimSpace(cfg.Model)
					add(defaultModel, defaultModel, true, nil)
				}
			}
		case "opencode":
			if raw, err := os.ReadFile(filepath.Join(home, ".config", "opencode", "opencode.json")); err == nil {
				var cfg struct {
					Provider map[string]struct {
						Models map[string]struct {
							Name string `json:"name"`
						} `json:"models"`
					} `json:"provider"`
				}
				if json.Unmarshal(raw, &cfg) == nil {
					pKeys := make([]string, 0, len(cfg.Provider))
					for pk := range cfg.Provider {
						pKeys = append(pKeys, pk)
					}
					sort.Strings(pKeys)
					for _, pk := range pKeys {
						for mk, mv := range cfg.Provider[pk].Models {
							add(pk+"/"+mk, mv.Name, false, nil)
						}
					}
				}
			}
		}
	}

	// Mark default flag consistently.
	if defaultModel == "" && len(list) > 0 {
		defaultModel = list[0].ID
		list[0].IsDefault = true
	} else if defaultModel != "" {
		for i := range list {
			list[i].IsDefault = list[i].ID == defaultModel
		}
	}

	// Derive provider-level ThinkingLevels fallback from default (or first thinking-capable) model
	// so selecting "CLI default model" still exposes the CLI's native effort picker.
	if len(cliLevels) == 0 {
		for _, m := range list {
			if m.IsDefault && m.Thinking != nil && len(m.Thinking.SupportedLevels) > 0 {
				cliLevels = append([]ThinkingLevelOption(nil), m.Thinking.SupportedLevels...)
				break
			}
		}
	}
	if len(cliLevels) == 0 {
		for _, m := range list {
			if m.Thinking != nil && len(m.Thinking.SupportedLevels) > 0 {
				cliLevels = append([]ThinkingLevelOption(nil), m.Thinking.SupportedLevels...)
				break
			}
		}
	}

	return defaultModel, list, cliLevels, isFallback
}

func parseCodebuddyACPSessionNew(rawResult json.RawMessage) (string, []ProviderModelOption, []ThinkingLevelOption) {
	return parseACPSessionNewModels(rawResult)
}

func discoverCodexModelsCLI(ctx context.Context, binPath string) ([]ProviderModelOption, error) {
	cmd := exec.CommandContext(ctx, binPath, "debug", "models")
	configureManagedCmd(cmd)
	cmd.Cancel = func() error {
		killProcessGroup(cmd, 0)
		return nil
	}
	cmd.Dir = safeTempDir()
	cmd.Env = buildSanitizedCLIEnv(nil, filepath.Dir(binPath))
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("codex debug models: %w", err)
	}
	return parseCodexDebugModelsOutput(out)
}

func parseCodexDebugModelsOutput(raw []byte) ([]ProviderModelOption, error) {
	var parsed struct {
		Models []struct {
			Slug                    string `json:"slug"`
			DisplayName             string `json:"display_name"`
			Visibility              string `json:"visibility"`
			DefaultReasoningLevel   string `json:"default_reasoning_level"`
			SupportedReasoningLevel []struct {
				Effort      string `json:"effort"`
				Description string `json:"description"`
			} `json:"supported_reasoning_levels"`
		} `json:"models"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(raw), &parsed); err != nil {
		return nil, fmt.Errorf("parse codex debug models: %w", err)
	}
	models := make([]ProviderModelOption, 0, len(parsed.Models))
	for _, m := range parsed.Models {
		slug := strings.TrimSpace(m.Slug)
		if slug == "" || strings.EqualFold(m.Visibility, "hide") {
			continue
		}
		label := strings.TrimSpace(m.DisplayName)
		if label == "" {
			label = slug
		}
		var mt *ModelThinkingCatalog
		if len(m.SupportedReasoningLevel) > 0 {
			lvs := make([]ThinkingLevelOption, 0, len(m.SupportedReasoningLevel))
			for _, lv := range m.SupportedReasoningLevel {
				ef := strings.TrimSpace(lv.Effort)
				if ef == "" {
					continue
				}
				lvs = append(lvs, ThinkingLevelOption{
					Value:       ef,
					Label:       formatThinkingLabel(ef),
					Description: strings.TrimSpace(lv.Description),
				})
			}
			if len(lvs) > 0 {
				mt = &ModelThinkingCatalog{
					SupportedLevels: lvs,
					DefaultLevel:    strings.TrimSpace(m.DefaultReasoningLevel),
				}
			}
		}
		models = append(models, ProviderModelOption{
			ID:       slug,
			Label:    label,
			Thinking: mt,
		})
	}
	return models, nil
}

func discoverClaudeModelsCLI(ctx context.Context, binPath string) (string, []ProviderModelOption, error) {
	reqPayload, _ := json.Marshal(map[string]any{
		"type":       "control_request",
		"request_id": "ap-list-models",
		"request":    map[string]any{"subtype": "list_models"},
	})
	cmd := exec.CommandContext(ctx,
		binPath,
		"--print",
		"--verbose",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--strict-mcp-config",
	)
	configureManagedCmd(cmd)
	cmd.Cancel = func() error {
		killProcessGroup(cmd, 0)
		return nil
	}
	cmd.Dir = safeTempDir()
	cmd.Env = buildSanitizedCLIEnv(nil, filepath.Dir(binPath))
	cmd.Stdin = bytes.NewReader(append(reqPayload, '\n'))
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		return "", nil, fmt.Errorf("claude list_models: %w", err)
	}
	return parseClaudeListModelsOutput(out)
}

func parseClaudeListModelsOutput(raw []byte) (string, []ProviderModelOption, error) {
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	type claudeModelRow struct {
		Value                 string   `json:"value"`
		ResolvedModel         string   `json:"resolvedModel"`
		DisplayName           string   `json:"displayName"`
		SupportsEffort        bool     `json:"supportsEffort"`
		SupportedEffortLevels []string `json:"supportedEffortLevels"`
		Disabled              bool     `json:"disabled"`
	}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var env struct {
			Type     string `json:"type"`
			Response struct {
				Subtype   string `json:"subtype"`
				RequestID string `json:"request_id"`
				Error     string `json:"error"`
				Response  struct {
					Models []claudeModelRow `json:"models"`
				} `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(line), &env) != nil || env.Type != "control_response" {
			continue
		}
		if env.Response.RequestID != "" && env.Response.RequestID != "ap-list-models" {
			continue
		}
		if env.Response.Subtype != "success" {
			return "", nil, fmt.Errorf("claude list_models failed: %s", env.Response.Error)
		}
		var defaultModel string
		seenID := make(map[string]struct{}, len(env.Response.Response.Models))
		models := make([]ProviderModelOption, 0, len(env.Response.Response.Models))
		for _, m := range env.Response.Response.Models {
			if m.Disabled {
				continue
			}
			id := strings.TrimSpace(m.ResolvedModel)
			if id == "" {
				id = strings.TrimSpace(m.Value)
			}
			if m.Value == "default" {
				if id != "" && id != "default" {
					defaultModel = id
				}
				continue
			}
			if id == "" {
				continue
			}
			if _, exists := seenID[id]; exists {
				continue
			}
			seenID[id] = struct{}{}
			lbl := strings.TrimSpace(m.DisplayName)
			if lbl == "" {
				lbl = id
			}
			var mt *ModelThinkingCatalog
			if len(m.SupportedEffortLevels) > 0 {
				lvs := make([]ThinkingLevelOption, 0, len(m.SupportedEffortLevels))
				for _, ef := range m.SupportedEffortLevels {
					ef = strings.TrimSpace(ef)
					if ef == "" {
						continue
					}
					lvs = append(lvs, ThinkingLevelOption{
						Value: ef,
						Label: formatThinkingLabel(ef),
					})
				}
				if len(lvs) > 0 {
					mt = &ModelThinkingCatalog{SupportedLevels: lvs}
				}
			}
			models = append(models, ProviderModelOption{
				ID:        id,
				Label:     lbl,
				IsDefault: defaultModel != "" && id == defaultModel,
				Thinking:  mt,
			})
		}
		if defaultModel != "" {
			for i := range models {
				if models[i].ID == defaultModel {
					models[i].IsDefault = true
				}
			}
		}
		if len(models) == 0 {
			return "", nil, fmt.Errorf("claude list_models returned no enabled models")
		}
		return defaultModel, models, nil
	}
	return "", nil, fmt.Errorf("claude list_models returned no control_response")
}

func discoverAntigravityModelsCLI(ctx context.Context, binPath string) ([]ProviderModelOption, error) {
	cmd := exec.CommandContext(ctx, binPath, "models")
	configureManagedCmd(cmd)
	cmd.Cancel = func() error {
		killProcessGroup(cmd, 0)
		return nil
	}
	cmd.Dir = safeTempDir()
	cmd.Env = buildSanitizedCLIEnv(nil, filepath.Dir(binPath))
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("agy models: %w", err)
	}
	var models []ProviderModelOption
	for _, rawLine := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "Fetching") {
			continue
		}
		id, label, hasTab := strings.Cut(line, "\t")
		if !hasTab {
			continue
		}
		id = strings.TrimSpace(id)
		label = strings.TrimSpace(label)
		if id == "" {
			continue
		}
		if label == "" {
			label = id
		}
		models = append(models, ProviderModelOption{ID: id, Label: label})
	}
	return models, nil
}
