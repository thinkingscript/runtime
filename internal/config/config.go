package config

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	DefaultAgent = "openai"
	// DefaultModel is the Anthropic default. Opus 5.5 rather than 5.6: 5.6 (like
	// Fable 5.2) is only served to organizations with 30-day data retention on.
	DefaultModel       = "claude-opus-5-5"
	DefaultOpenAIModel = "gpt-6.3-astra"
	// OpenRouter serves many providers' models through one account, over the
	// same Responses API the openai provider speaks.
	OpenRouterAPIBase      = "https://openrouter.ai/api/v1"
	DefaultOpenRouterModel = "openai/gpt-6.3-astra"
	// Responses stream, so the limit can leave real room for thinking plus a
	// long script in one turn.
	DefaultMaxTokens     = 64000
	DefaultMaxIterations = 50
	// DefaultEffort keeps everyday thoughts snappy and cheap. Thoughts that need
	// more can raise it in frontmatter; the model still thinks adaptively either way.
	DefaultEffort = "medium"
	// DefaultBudget caps the tokens one run may spend across all its model
	// calls. Generous for a normal thought, but it stops a runaway one.
	DefaultBudget = 1_000_000
	// DefaultRuns is how many run transcripts each thought keeps.
	DefaultRuns = 20
)

type Config struct {
	Version       int    `json:"version"`
	Agent         string `json:"agent"`
	MaxTokens     int    `json:"max_tokens"`
	MaxIterations int    `json:"max_iterations"`
	Effort        string `json:"effort"`
	// Budget is the most tokens one run may spend. 0 means the default and a
	// negative number means no limit.
	Budget int64 `json:"budget,omitempty"`
	// Runs is how many run transcripts each thought keeps. 0 means the
	// default and a negative number turns recording off.
	Runs int `json:"runs,omitempty"`
}

type AgentConfig struct {
	Version  int    `json:"version"`
	Provider string `json:"provider"`
	APIKey   string `json:"api_key"`
	APIBase  string `json:"api_base"`
	Model    string `json:"model"`
}

type ScriptConfig struct {
	Agent     string `json:"agent" yaml:"agent"`
	Model     string `json:"model" yaml:"model"`
	MaxTokens *int   `json:"max_tokens" yaml:"max_tokens"`
	Effort    string `json:"effort" yaml:"effort"`
	// Permissions is what the thought says it needs. Only things that mean the
	// same on every machine belong here; see Permissions.
	Permissions Permissions `json:"permissions" yaml:"permissions"`
}

// Permissions a thought declares in its frontmatter, so the user can approve
// them in one go instead of being interrupted mid-run. Limits, paths and
// anything else particular to one machine are deliberately not declarable:
// those are settings of whoever runs the thought.
type Permissions struct {
	Net  []string `json:"net" yaml:"net"`   // hosts, e.g. api.github.com or *.github.com
	Env  []string `json:"env" yaml:"env"`   // names of environment variables
	Exec []string `json:"exec" yaml:"exec"` // programs, e.g. git
}

// ResolvedConfig holds the final merged configuration.
type ResolvedConfig struct {
	Agent         string // name of the agent these settings came from
	Provider      string
	APIKey        string
	APIBase       string
	Model         string
	MaxTokens     int
	MaxIterations int
	Effort        string
	Budget        int64 // tokens per run; <= 0 means no limit
	Runs          int   // transcripts kept per thought; <= 0 means don't record
}

func HomeDir() string {
	if v := os.Getenv("THINKINGSCRIPT_HOME"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".thinkingscript")
	}
	return filepath.Join(home, ".thinkingscript")
}

func EnsureHomeDir() error {
	home := HomeDir()
	dirs := []string{
		home,
		filepath.Join(home, "agents"),
		filepath.Join(home, "bin"),
		filepath.Join(home, "cache"),
		filepath.Join(home, "thoughts"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0700); err != nil {
			return fmt.Errorf("creating directory %s: %w", d, err)
		}
	}
	return nil
}

// ThoughtName derives a human-readable name from a script path or URL.
// "examples/weather.md" → "weather", "https://example.com/weather.md?v=2" → "weather"
func ThoughtName(scriptPath string) string {
	name := scriptPath
	if u, err := url.Parse(scriptPath); err == nil && u.Scheme != "" {
		name = path.Base(u.Path)
	} else {
		name = filepath.Base(scriptPath)
	}
	ext := filepath.Ext(name)
	return strings.TrimSuffix(name, ext)
}

// BinDir returns the directory for installed thought binaries.
func BinDir() string {
	return filepath.Join(HomeDir(), "bin")
}

// ThoughtDir returns the per-thought data directory for a given script.
func ThoughtDir(scriptPath string) string {
	return filepath.Join(HomeDir(), "thoughts", ThoughtName(scriptPath))
}

// WorkspaceDir returns the workspace directory for a given script.
// This is the agent's scratch space for files, modules, temp data, etc.
func WorkspaceDir(scriptPath string) string {
	return filepath.Join(ThoughtDir(scriptPath), "workspace")
}

// MemoryJSPath returns the path to memory.js for a given script.
// This is the static script that runs first before calling the agent.
func MemoryJSPath(scriptPath string) string {
	return filepath.Join(ThoughtDir(scriptPath), "memory.js")
}

// MemoriesDir returns the memories directory for a given script.
// Memories are stored by thought name, not content hash, so they
// survive script edits and binary rebuilds.
func MemoriesDir(scriptPath string) string {
	return filepath.Join(ThoughtDir(scriptPath), "memories")
}

func LoadConfig() *Config {
	cfg := &Config{
		Version:       1,
		Agent:         DefaultAgent,
		MaxTokens:     DefaultMaxTokens,
		MaxIterations: DefaultMaxIterations,
		Effort:        DefaultEffort,
	}

	path := filepath.Join(HomeDir(), "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg
	}
	_ = json.Unmarshal(data, cfg)

	if cfg.Agent == "" {
		cfg.Agent = DefaultAgent
	}
	if cfg.MaxTokens == 0 {
		cfg.MaxTokens = DefaultMaxTokens
	}
	if cfg.MaxIterations == 0 {
		cfg.MaxIterations = DefaultMaxIterations
	}
	if cfg.Effort == "" {
		cfg.Effort = DefaultEffort
	}
	return cfg
}

// builtinAgents are the agents that work without a file in agents/. A file
// with the same name overrides any of these fields.
var builtinAgents = map[string]AgentConfig{
	"openai":     {Provider: "openai", Model: DefaultOpenAIModel},
	"anthropic":  {Provider: "anthropic", Model: DefaultModel},
	"openrouter": {Provider: "openai", APIBase: OpenRouterAPIBase, Model: DefaultOpenRouterModel},
	// A ChatGPT plan, through OpenAI's Sign in with ChatGPT. It speaks the
	// same Responses API but is paid for by the plan, not an API key.
	ChatGPTAgent: {Provider: "openai", Model: DefaultOpenAIModel},
}

// ChatGPTAgent is the agent that runs on the user's ChatGPT plan.
const ChatGPTAgent = "chatgpt"

// ChatGPTDir is where the ChatGPT sign-in keeps its credentials.
func ChatGPTDir() string { return filepath.Join(HomeDir(), "chatgpt") }

// BuiltinAgent returns the built-in definition of an agent, if it has one.
func BuiltinAgent(name string) (AgentConfig, bool) {
	a, ok := builtinAgents[name]
	return a, ok
}

// DefaultModelFor returns the model an agent uses when none is configured.
func DefaultModelFor(agentName string) string {
	if a, ok := builtinAgents[agentName]; ok {
		return a.Model
	}
	return DefaultOpenAIModel
}

// SaveConfig writes the global config with 0600 permissions.
func SaveConfig(cfg *Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling config: %w", err)
	}
	if err := os.WriteFile(filepath.Join(HomeDir(), "config.json"), data, 0600); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	return nil
}

func LoadAgent(name string) *AgentConfig {
	agent := &AgentConfig{}
	path := filepath.Join(HomeDir(), "agents", name+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		return agent
	}
	_ = json.Unmarshal(data, agent)
	return agent
}

// SaveAgent writes an agent config to the agents directory with 0600 permissions.
func SaveAgent(name string, agent *AgentConfig) error {
	dir := filepath.Join(HomeDir(), "agents")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("creating agents directory: %w", err)
	}
	data, err := json.MarshalIndent(agent, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling agent config: %w", err)
	}
	path := filepath.Join(dir, name+".json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		return fmt.Errorf("writing agent config: %w", err)
	}
	return nil
}

// Resolve merges config layers: defaults < config.yaml < agent.yaml < frontmatter < env vars
func Resolve(scriptCfg *ScriptConfig) *ResolvedConfig {
	cfg := LoadConfig()

	// Determine agent name: env > frontmatter > config
	agentName := cfg.Agent
	if scriptCfg != nil && scriptCfg.Agent != "" {
		agentName = scriptCfg.Agent
	} else if scriptCfg != nil && scriptCfg.Model != "" {
		// A thought that names a model but no agent runs on that model's
		// provider, whatever the default agent is.
		// (Someone on a ChatGPT plan keeps using it for the GPT models.)
		if a := agentForModel(scriptCfg.Model); a != "" && !(a == "openai" && agentName == ChatGPTAgent) {
			agentName = a
		}
	}
	if v := getEnv("AGENT"); v != "" {
		agentName = v
	}

	agent := LoadAgent(agentName)

	resolved := &ResolvedConfig{
		Provider:      agent.Provider,
		APIKey:        agent.APIKey,
		APIBase:       agent.APIBase,
		Model:         agent.Model,
		MaxTokens:     cfg.MaxTokens,
		MaxIterations: cfg.MaxIterations,
		Effort:        cfg.Effort,
		Budget:        cfg.Budget,
	}
	if resolved.Budget == 0 {
		resolved.Budget = DefaultBudget
	}
	// The budget is the runner's setting: config and environment only.
	if v := getEnv("BUDGET"); v != "" {
		var n int64
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n != 0 {
			resolved.Budget = n
		}
	}

	// Like the budget, transcripts are the runner's setting.
	resolved.Runs = cfg.Runs
	if resolved.Runs == 0 {
		resolved.Runs = DefaultRuns
	}
	if v := getEnv("RUNS"); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
			resolved.Runs = n
		}
	}

	// Fill what the agent file left out from the built-in agent of that name.
	builtin := builtinAgents[agentName]
	if resolved.Provider == "" {
		resolved.Provider = builtin.Provider
	}
	if resolved.Provider == "" {
		resolved.Provider = "openai"
	}
	if resolved.APIBase == "" {
		resolved.APIBase = builtin.APIBase
	}
	if resolved.Model == "" {
		resolved.Model = builtin.Model
	}
	if resolved.Model == "" {
		resolved.Model = DefaultOpenAIModel
	}

	// Apply frontmatter overrides
	if scriptCfg != nil {
		if scriptCfg.Model != "" {
			resolved.Model = scriptCfg.Model
		}
		if scriptCfg.MaxTokens != nil {
			resolved.MaxTokens = *scriptCfg.MaxTokens
		}
		if scriptCfg.Effort != "" {
			resolved.Effort = scriptCfg.Effort
		}
	}

	// Apply env var overrides
	if v := getEnv("MODEL"); v != "" {
		resolved.Model = v
	}
	if v := getEnv("MAX_TOKENS"); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n > 0 {
			resolved.MaxTokens = n
		}
	}
	if v := getEnv("EFFORT"); v != "" {
		resolved.Effort = v
	}
	if v := getEnv("ANTHROPIC__API_KEY"); v != "" {
		resolved.APIKey = v
	}
	// OpenRouter speaks the OpenAI protocol but has its own key, and an OpenAI
	// key must never be sent to it (or the other way round).
	if agentName == "openrouter" {
		if v := getEnv("OPENROUTER__API_KEY"); v != "" {
			resolved.APIKey = v
		}
	} else if agentName == ChatGPTAgent {
		// Signed in with ChatGPT: there is no key, and an API key in the
		// environment must not replace the plan.
		resolved.APIKey, resolved.APIBase = "", ""
	} else if resolved.Provider == "openai" {
		if v := getEnv("OPENAI__API_KEY"); v != "" {
			resolved.APIKey = v
		}
		if v := getEnv("OPENAI__API_BASE"); v != "" {
			resolved.APIBase = v
		}
	}
	resolved.Agent = agentName

	return resolved
}

// agentForModel names the built-in agent that serves a model ID, or "" when
// the ID doesn't say.
func agentForModel(model string) string {
	switch {
	case strings.Contains(model, "/"):
		// "vendor/model" is how OpenRouter names models.
		return "openrouter"
	case strings.HasPrefix(model, "claude-"):
		return "anthropic"
	case strings.HasPrefix(model, "gpt-"):
		return "openai"
	}
	return ""
}

func getEnv(key string) string {
	return os.Getenv("THINKINGSCRIPT__" + key)
}

// CacheDir returns the cache directory path for a given fingerprint.
// Same content produces the same cache dir regardless of source (file or URL).
// The fingerprint is already a hex-encoded hash, so we truncate rather than re-hash.
func CacheDir(fingerprint string) string {
	short := fingerprint
	if len(short) > 32 {
		short = short[:32]
	}
	return filepath.Join(HomeDir(), "cache", short)
}

// Fingerprint computes a SHA-256 hash of the given data combined with the
// running binary's own content. This ensures caches invalidate when either
// the script or the think binary changes.
func Fingerprint(data []byte) string {
	h := sha256.New()
	h.Write(data)
	if exe, err := os.Executable(); err == nil {
		if bin, err := os.ReadFile(exe); err == nil {
			h.Write(bin)
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// CheckFingerprint verifies if the cached fingerprint matches. Returns true if valid.
func CheckFingerprint(cacheDir, currentFingerprint string) bool {
	data, err := os.ReadFile(filepath.Join(cacheDir, "fingerprint"))
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(data)) == currentFingerprint
}

// WriteFingerprint stores the fingerprint in the cache directory.
func WriteFingerprint(cacheDir, fingerprint string) error {
	return os.WriteFile(filepath.Join(cacheDir, "fingerprint"), []byte(fingerprint), 0644)
}
