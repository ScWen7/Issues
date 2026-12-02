package runtime

import (
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

const maxObservedPromptBytes = 128 * 1024

var sensitiveArgFlags = map[string]bool{
	"--token":          true,
	"--callback-token": true,
	"--api-key":        true,
	"--api_key":        true,
	"--apikey":         true,
	"--secret":         true,
	"--password":       true,
	"--auth":           true,
	"--authorization":  true,
	"--bearer":         true,
}

func isSensitiveKey(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, kw := range []string{"token", "secret", "password", "api_key", "api-key", "apikey", "authorization", "bearer", "cookie"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func redactSensitiveArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, len(args))
	redactNext := false
	for i, arg := range args {
		out[i] = arg
		arg = strings.TrimSpace(arg)
		if redactNext {
			out[i] = "***"
			redactNext = strings.EqualFold(arg, "Bearer")
			continue
		}
		if strings.HasPrefix(arg, "http://") || strings.HasPrefix(arg, "https://") {
			out[i] = redactURLQuerySecrets(arg)
			continue
		}
		prefix := ""
		if key, value, ok := strings.Cut(arg, "="); ok {
			if key == "--header" || key == "-H" {
				prefix, arg = key+"=", strings.TrimSpace(value)
			} else if !sensitiveArgFlags[strings.ToLower(key)] && !isSensitiveKey(key) &&
				(strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://")) {
				out[i] = key + "=" + redactURLQuerySecrets(value)
				continue
			}
		}
		key := arg
		sep := strings.IndexAny(arg, "=: \t")
		if sep > 0 {
			key = arg[:sep]
		}
		if !sensitiveArgFlags[strings.ToLower(key)] && !isSensitiveKey(key) {
			continue
		}
		if sep > 0 {
			out[i] = prefix + arg[:sep+1] + "***"
			value := strings.TrimSpace(arg[sep+1:])
			redactNext = (value == "" && arg[sep] != '=') || strings.EqualFold(value, "Bearer")
		} else {
			redactNext = true
		}
	}
	return out
}

func redactURLQuerySecrets(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "***"
	}
	if u.User != nil {
		if _, hasPass := u.User.Password(); hasPass {
			u.User = url.UserPassword(u.User.Username(), "***")
		}
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		u.RawQuery = "***"
		return u.String()
	}
	changed := false
	for k := range q {
		if isSensitiveKey(k) {
			q.Set(k, "***")
			changed = true
		}
	}
	if changed {
		u.RawQuery = q.Encode()
	}
	return u.String()
}

func redactExtraArgs(extraArgs []string) []string {
	return redactSensitiveArgs(extraArgs)
}

// summarizeInjectedMCPServers builds an inspectable summary of per-attempt MCP servers
// with credentials and environment values stripped/redacted.
func summarizeInjectedMCPServers(
	mcpConfig json.RawMessage,
	gateTool, planCatalogPath string,
) []map[string]any {
	trimmed := strings.TrimSpace(string(mcpConfig))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var parsed struct {
		McpServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if json.Unmarshal(mcpConfig, &parsed) != nil || len(parsed.McpServers) == 0 {
		return nil
	}
	names := make([]string, 0, len(parsed.McpServers))
	for name := range parsed.McpServers {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]map[string]any, 0, len(names))
	for _, name := range names {
		var srv struct {
			Type                     string            `json:"type"`
			Command                  string            `json:"command"`
			Args                     []string          `json:"args"`
			Env                      map[string]string `json:"env"`
			URL                      string            `json:"url"`
			DefaultToolsApprovalMode string            `json:"default_tools_approval_mode"`
		}
		if json.Unmarshal(parsed.McpServers[name], &srv) != nil {
			continue
		}

		transport := strings.TrimSpace(srv.Type)
		if transport == "" {
			if srv.URL != "" && srv.Command == "" {
				transport = "http"
			} else {
				transport = "stdio"
			}
		}
		source := "custom"
		if name == "agentplatform-gate" || name == "agentplatform-copilot" {
			source = "platform_builtin"
		}

		entry := map[string]any{
			"name":      name,
			"source":    source,
			"transport": transport,
		}
		if srv.Command != "" {
			entry["command"] = filepath.Base(srv.Command)
		}
		if len(srv.Args) > 0 {
			entry["args"] = redactSensitiveArgs(srv.Args)
		}
		if srv.URL != "" {
			entry["url"] = redactURLQuerySecrets(srv.URL)
		}
		if len(srv.Env) > 0 {
			envKeys := make([]string, 0, len(srv.Env))
			for k := range srv.Env {
				envKeys = append(envKeys, k)
			}
			sort.Strings(envKeys)
			entry["envKeys"] = envKeys
		}
		if srv.DefaultToolsApprovalMode == "approve" {
			entry["autoApprove"] = true
		}

		if name == "agentplatform-gate" {
			tools := make([]string, 0, 5)
			if gateTool != "" {
				tools = append(tools, gateTool)
			}
			hasKnowledgeCatalog := false
			hasSkillsCatalog := false
			for _, a := range srv.Args {
				if a == "--rules-catalog" {
					tools = append(tools, "read_rule")
				}
				if a == "--task-context" {
					tools = append(tools, "read_task_context")
				}
				if a == "--knowledge-catalog" {
					hasKnowledgeCatalog = true
				}
				if a == "--skills-catalog" {
					hasSkillsCatalog = true
				}
			}
			if hasKnowledgeCatalog {
				tools = append(tools, "search_knowledge", "read_knowledge", "flag_knowledge")
			}
			if hasSkillsCatalog {
				tools = append(tools, "list_skills", "read_skill")
			}
			if len(tools) > 0 {
				entry["tools"] = tools
			}
			if planCatalogPath != "" {
				entry["planCatalogEnabled"] = true
			}
		}
		out = append(out, entry)
	}
	return out
}

// extractDisallowedTools reads disabled tool names from --disallowedTools CLI flags.
func extractDisallowedTools(extraArgs []string, _ string) []string {
	if len(extraArgs) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	addTool := func(raw string) {
		for _, part := range strings.Split(raw, ",") {
			name := strings.TrimSpace(part)
			if name != "" && !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}

	inDisallowed := false
	for _, arg := range extraArgs {
		if strings.HasPrefix(arg, "--disallowedTools=") {
			inDisallowed = false
			addTool(strings.TrimPrefix(arg, "--disallowedTools="))
			continue
		}
		if strings.HasPrefix(arg, "--disallowed-tools=") {
			inDisallowed = false
			addTool(strings.TrimPrefix(arg, "--disallowed-tools="))
			continue
		}
		if arg == "--disallowedTools" || arg == "--disallowed-tools" {
			inDisallowed = true
			continue
		}
		if strings.HasPrefix(arg, "-") {
			inDisallowed = false
			continue
		}
		if inDisallowed {
			addTool(arg)
		}
	}
	return out
}

// discoverWorkspaceInjections performs a shallow, read-only scan of standard workspace
// instruction files and skill directories so execution traces reflect active workspace rules/skills.
func discoverWorkspaceInjections(cwd string) (skills []map[string]any, instructionFiles []string) {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return nil, nil
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return nil, nil
	}

	seenInstr := make(map[string]bool)
	addInstr := func(rel string) {
		rel = filepath.ToSlash(rel)
		if rel != "" && !seenInstr[rel] {
			seenInstr[rel] = true
			instructionFiles = append(instructionFiles, rel)
		}
	}

	rootCandidates := []string{
		"AGENTS.md",
		"CLAUDE.md",
		"GEMINI.md",
		"CODEX.md",
		".cursorrules",
		filepath.Join(".github", "copilot-instructions.md"),
	}
	for _, rel := range rootCandidates {
		if st, err := os.Stat(filepath.Join(cwd, rel)); err == nil && !st.IsDir() {
			addInstr(rel)
		}
	}

	ruleDirs := []string{
		filepath.Join(".claude", "rules"),
		filepath.Join(".codebuddy", "rules"),
		filepath.Join(".cursor", "rules"),
		filepath.Join(".agents", "rules"),
	}
	const maxRuleFiles = 20
	for _, dirRel := range ruleDirs {
		if len(instructionFiles) >= maxRuleFiles {
			break
		}
		entries, err := os.ReadDir(filepath.Join(cwd, dirRel))
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if len(instructionFiles) >= maxRuleFiles {
				break
			}
			if ent.IsDir() {
				continue
			}
			lower := strings.ToLower(ent.Name())
			if strings.HasSuffix(lower, ".md") || strings.HasSuffix(lower, ".mdc") {
				addInstr(filepath.Join(dirRel, ent.Name()))
			}
		}
	}

	skillDirs := []string{
		filepath.Join(".claude", "skills"),
		filepath.Join(".codebuddy", "skills"),
		filepath.Join(".agents", "skills"),
		filepath.Join(".codex", "skills"),
		filepath.Join(".cursor", "skills"),
	}
	const maxSkills = 30
	seenSkillPath := make(map[string]bool)
	for _, dirRel := range skillDirs {
		if len(skills) >= maxSkills {
			break
		}
		entries, err := os.ReadDir(filepath.Join(cwd, dirRel))
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if len(skills) >= maxSkills {
				break
			}
			entryAbs := filepath.Join(cwd, dirRel, ent.Name())
			if st, err := os.Stat(entryAbs); err != nil || !st.IsDir() {
				continue
			}
			skillFileRel := filepath.ToSlash(filepath.Join(dirRel, ent.Name(), "SKILL.md"))
			skillFileAbs := filepath.Join(entryAbs, "SKILL.md")
			if st, err := os.Stat(skillFileAbs); err != nil || st.IsDir() {
				continue
			}
			if seenSkillPath[skillFileRel] {
				continue
			}
			seenSkillPath[skillFileRel] = true
			name, desc := parseSkillFrontmatterSummary(skillFileAbs, ent.Name())
			item := map[string]any{
				"name":   name,
				"source": "workspace",
				"path":   skillFileRel,
			}
			if desc != "" {
				item["description"] = desc
			}
			skills = append(skills, item)
		}
	}

	return skills, instructionFiles
}

func parseSkillFrontmatterSummary(absPath, fallbackName string) (name, description string) {
	name = fallbackName
	f, err := os.Open(absPath)
	if err != nil {
		return name, ""
	}
	defer f.Close()

	buf, err := io.ReadAll(io.LimitReader(f, 2048))
	if err != nil || len(buf) == 0 {
		return name, ""
	}
	text := strings.ReplaceAll(string(buf), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return name, ""
	}
	rest := text[4:]
	endIdx := strings.Index(rest, "\n---")
	if endIdx < 0 {
		return name, ""
	}
	fm := rest[:endIdx]
	for _, line := range strings.Split(fm, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "name:") {
			if v := trimYAMLQuote(strings.TrimPrefix(trimmed, "name:")); v != "" {
				name = v
			}
		} else if strings.HasPrefix(trimmed, "description:") {
			if v := trimYAMLQuote(strings.TrimPrefix(trimmed, "description:")); v != "" {
				if utf8.RuneCountInString(v) > 160 {
					runes := []rune(v)
					v = string(runes[:160]) + "…"
				}
				description = v
			}
		}
	}
	return name, description
}

func trimYAMLQuote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

func truncatePromptUTF8(prompt string, maxBytes int) (text string, totalRunes int, truncated bool) {
	totalRunes = utf8.RuneCountInString(prompt)
	if maxBytes <= 0 || len(prompt) <= maxBytes {
		return prompt, totalRunes, false
	}
	cut := 0
	for cut < len(prompt) {
		_, size := utf8.DecodeRuneInString(prompt[cut:])
		if size <= 0 || cut+size > maxBytes {
			break
		}
		cut += size
	}
	return prompt[:cut], totalRunes, true
}
