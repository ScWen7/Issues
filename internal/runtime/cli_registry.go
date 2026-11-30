package runtime

type cliFamily string

const (
	cliFamilyStreamJSON cliFamily = "stream-json"
	cliFamilyCodex      cliFamily = "codex"
	cliFamilyACP        cliFamily = "acp"
	cliFamilyProbeOnly  cliFamily = "probe-only"
)

type cliProviderSpec struct {
	id              string
	label           string
	binary          string
	family          cliFamily
	acpArgs         []string
	acpResumeMethod string
	staticEnv       []string
}

// cliRegistry is the single source of truth for supported local coding CLIs,
// unifying provider discovery and execution dispatch.
var cliRegistry = []cliProviderSpec{
	{id: "antigravity", label: "Antigravity", binary: "agy", family: cliFamilyACP, acpArgs: []string{"acp"}, acpResumeMethod: "session/load"},
	{id: "claude", label: "Claude Code", binary: "claude", family: cliFamilyStreamJSON},
	{id: "codex", label: "Codex CLI", binary: "codex", family: cliFamilyCodex},
	{
		id:              "codebuddy",
		label:           "CodeBuddy",
		binary:          "codebuddy",
		family:          cliFamilyACP,
		acpArgs:         []string{"--acp"},
		acpResumeMethod: "session/load",
		staticEnv: []string{
			"SERVER__PORT=0",
			"CODEBUDDY_BASH_AUTO_BACKGROUND_DISABLED=1",
			"CODEBUDDY_CODE_DISABLE_BACKGROUND_TASKS=1",
		},
	},
	{id: "devin", label: "Devin CLI", binary: "devin", family: cliFamilyACP, acpArgs: []string{"acp"}, acpResumeMethod: "session/load"},
	{id: "copilot", label: "GitHub Copilot", binary: "copilot", family: cliFamilyProbeOnly},
	{id: "opencode", label: "OpenCode", binary: "opencode", family: cliFamilyACP, acpArgs: []string{"acp"}, acpResumeMethod: "session/load"},
	{id: "qoder", label: "Qoder CLI", binary: "qoder", family: cliFamilyACP, acpArgs: []string{"--yolo", "--acp"}, acpResumeMethod: "session/resume"},
	{id: "qoderclicn", label: "Qoder CLI (CN)", binary: "qodercli", family: cliFamilyACP, acpArgs: []string{"--yolo", "--acp"}, acpResumeMethod: "session/resume"},
	{id: "cursor", label: "Cursor Agent", binary: "agent", family: cliFamilyStreamJSON},
	{id: "openclaw", label: "OpenClaw", binary: "openclaw", family: cliFamilyProbeOnly},
	{id: "kimi", label: "Kimi CLI", binary: "kimi", family: cliFamilyACP, acpArgs: []string{"acp"}, acpResumeMethod: "session/resume"},
	{id: "kiro", label: "Kiro CLI", binary: "kiro-cli", family: cliFamilyACP, acpArgs: []string{"acp"}, acpResumeMethod: "session/resume"},
	{id: "pi", label: "Pi", binary: "pi", family: cliFamilyProbeOnly},
	{id: "hermes", label: "Hermes", binary: "hermes", family: cliFamilyACP, acpArgs: []string{"acp"}, acpResumeMethod: "session/resume"},
	{id: "traecli", label: "Trae CLI", binary: "traecli", family: cliFamilyACP, acpArgs: []string{"acp", "serve"}, acpResumeMethod: "session/load"},
	{id: "qwen", label: "Qwen Code", binary: "qwen", family: cliFamilyStreamJSON},
	{id: "zcode", label: "ZCode", binary: "zcode", family: cliFamilyProbeOnly},
	{id: "muse", label: "Muse Code", binary: "muse", family: cliFamilyProbeOnly},
	{id: "dsh", label: "DeepSeek Harness", binary: "dsh", family: cliFamilyProbeOnly},
	{id: "grok", label: "Grok CLI", binary: "grok", family: cliFamilyACP, acpArgs: []string{"agent", "--always-approve", "stdio"}, acpResumeMethod: "session/load"},
	{id: "deveco", label: "DevEco CLI", binary: "deveco", family: cliFamilyProbeOnly},
	{id: "codearts", label: "CodeArts CLI", binary: "codearts", family: cliFamilyProbeOnly},
	{id: "dim", label: "Dim CLI", binary: "dim", family: cliFamilyACP, acpArgs: []string{"acp"}, acpResumeMethod: "session/load"},
	{id: "reasonix", label: "Reasonix", binary: "reasonix", family: cliFamilyACP, acpArgs: []string{"acp"}, acpResumeMethod: "session/resume"},
	{id: "zeroclaw", label: "ZeroClaw", binary: "zeroclaw", family: cliFamilyACP, acpArgs: []string{"acp"}, acpResumeMethod: "session/load"},
	{id: "mcode", label: "MCode", binary: "mcode", family: cliFamilyACP, acpArgs: []string{"acp"}, acpResumeMethod: "session/load"},
	{id: "qwenpaw", label: "QwenPaw", binary: "qwenpaw", family: cliFamilyACP, acpArgs: []string{"acp"}, acpResumeMethod: "session/load"},
}

func lookupProviderSpec(provider string) (cliProviderSpec, bool) {
	for _, spec := range cliRegistry {
		if spec.id == provider {
			return spec, true
		}
	}
	return cliProviderSpec{}, false
}

func executableProviderIDs() []string {
	out := make([]string, 0, len(cliRegistry))
	for _, spec := range cliRegistry {
		if spec.family != cliFamilyProbeOnly {
			out = append(out, spec.id)
		}
	}
	return out
}
