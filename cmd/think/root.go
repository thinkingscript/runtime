package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"
	"github.com/thinkingscript/cli/internal/agent"
	"github.com/thinkingscript/cli/internal/approval"
	"github.com/thinkingscript/cli/internal/config"
	"github.com/thinkingscript/cli/internal/login"
	"github.com/thinkingscript/cli/internal/provider"
	"github.com/thinkingscript/cli/internal/sandbox"
	"github.com/thinkingscript/cli/internal/script"
	"github.com/thinkingscript/cli/internal/tools"
	"github.com/thinkingscript/cli/internal/trace"
	"github.com/thinkingscript/cli/internal/ui"
	"golang.org/x/term"
)

var rootCmd = &cobra.Command{
	Use:          "think <script> [args...]",
	Short:        "A shebang interpreter for natural language scripts",
	Long:         "think runs natural language .thought scripts by sending them to an LLM that uses tools to accomplish the described task.",
	Args:         cobra.MinimumNArgs(1),
	RunE:         runScript,
	SilenceUsage: true,
}

func execute(ctx context.Context) {
	if err := rootCmd.ExecuteContext(ctx); err != nil {
		os.Exit(1)
	}
}

var (
	unattendedFlag bool
	resumeFlag     string
)

func init() {
	rootCmd.Flags().SetInterspersed(false)
	rootCmd.Flags().BoolVar(&unattendedFlag, "unattended", false, "Never prompt: deny anything the policy doesn't already allow (also THINKINGSCRIPT__UNATTENDED=1)")
	rootCmd.Flags().StringVar(&resumeFlag, "resume", "", "Skip memory.js and hand the run to the agent with this note, e.g. what the last run got wrong")
}

// unattended reports whether this run must not ask anybody anything.
func unattended() bool {
	if unattendedFlag {
		return true
	}
	switch strings.ToLower(os.Getenv("THINKINGSCRIPT__UNATTENDED")) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// cacheMode returns the cache behavior: "persist" (default), "ephemeral", or "off".
func cacheMode() string {
	switch strings.ToLower(os.Getenv("THINKINGSCRIPT__CACHE")) {
	case "off", "none", "disable":
		return "off"
	case "ephemeral", "tmp":
		return "ephemeral"
	default:
		return "persist"
	}
}

func runScript(cmd *cobra.Command, args []string) (runErr error) {
	scriptPath := args[0]
	mode := cacheMode()

	// Parse script
	parsed, err := script.Parse(scriptPath)
	if err != nil {
		return err
	}

	// Resolve configuration
	resolved := config.Resolve(parsed.Config)

	// Ensure home directory exists
	if err := config.EnsureHomeDir(); err != nil {
		return fmt.Errorf("setting up home directory: %w", err)
	}

	// Set up cache directory
	cacheDir := config.CacheDir(parsed.Fingerprint)

	if mode == "off" {
		// No persistent cache — always start fresh, clean up on exit
		os.RemoveAll(cacheDir)
		defer os.RemoveAll(cacheDir)
	}

	// Check fingerprint and manage cache
	if config.CheckFingerprint(cacheDir, parsed.Fingerprint) {
		// Cache is valid, reuse approvals
	} else {
		// Cache is stale or doesn't exist — wipe and recreate
		os.RemoveAll(cacheDir)
		if err := os.MkdirAll(cacheDir, 0700); err != nil {
			return fmt.Errorf("creating cache dir: %w", err)
		}
		if err := config.WriteFingerprint(cacheDir, parsed.Fingerprint); err != nil {
			return fmt.Errorf("writing fingerprint: %w", err)
		}
	}

	if mode == "ephemeral" {
		defer os.RemoveAll(cacheDir)
	}

	// Read stdin if piped
	stdinData := ""
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return fmt.Errorf("reading stdin: %w", err)
		}
		stdinData = string(data)
	}

	// Set up sandbox paths — resolve to absolute so the LLM sees full paths
	workDir, _ := os.Getwd()
	thoughtDir, _ := filepath.Abs(config.ThoughtDir(scriptPath))
	workspaceDir, _ := filepath.Abs(config.WorkspaceDir(scriptPath))
	memoriesDir, _ := filepath.Abs(config.MemoriesDir(scriptPath))
	memoryJSPath, _ := filepath.Abs(config.MemoryJSPath(scriptPath))
	os.MkdirAll(workspaceDir, 0700)
	os.MkdirAll(memoriesDir, 0700)

	// Record the run. The transcript is everything another program (or this
	// thought's own agent) needs to see what happened: the input, each thing
	// memory.js and the agent did, and what came out.
	var rec *trace.Recorder
	if mode == "persist" && resolved.Runs > 0 {
		if r, err := trace.Open(filepath.Join(thoughtDir, "runs"), resolved.Runs); err == nil {
			rec = r
			defer rec.Close()
		}
	}
	rec.Event("run", map[string]any{
		"thought": config.ThoughtName(scriptPath),
		"script":  scriptPath,
		"args":    args[1:],
		"stdin":   trace.Clip(stdinData, trace.MaxInput),
		"cwd":     workDir,
		"time":    time.Now().UTC().Format(time.RFC3339),
		"model":   resolved.Model,
	})
	handledBy := "memory.js"
	budget := agent.NewBudget(resolved.Budget)
	defer func() {
		end := map[string]any{"ok": runErr == nil, "by": handledBy, "tokens": budget.Used()}
		if runErr != nil {
			end["error"] = runErr.Error()
		}
		rec.Event("end", end)
		// Tell the thought that started this one what it cost.
		if path := os.Getenv(usageFileEnv); path != "" {
			os.WriteFile(path, []byte(strconv.FormatInt(budget.Used(), 10)), 0600)
		}
	}()
	nested := nestedRuns(budget)

	// Set up approval system
	globalPolicyPath, _ := filepath.Abs(filepath.Join(config.HomeDir(), "policy.json"))
	approver := approval.NewApprover(thoughtDir, globalPolicyPath)
	defer approver.Close()
	approver.SetUnattended(unattended())

	// Bootstrap default policy entries for workspace, memories, and CWD
	approver.BootstrapDefaults(workspaceDir, memoriesDir, workDir)

	// Ask once, up front, for everything the thought declares it needs.
	if parsed.Config != nil {
		declared := approval.Declared(parsed.Config.Permissions)
		if err := approver.ApproveDeclared(declared); err != nil {
			if errors.Is(err, approval.ErrDeclined) {
				return fmt.Errorf("not run: its permissions were declined")
			}
			return err
		}
	}

	// One budget covers every model call of the run: agent.ask from memory.js,
	// the agent's steps, and agent.ask from the agent's scripts. The provider
	// is only created when something first needs the model, so a thought that
	// memory.js handles alone needs no credentials.
	var (
		providerOnce sync.Once
		theProvider  provider.Provider
		providerErr  error
	)
	getProvider := func() (provider.Provider, error) {
		providerOnce.Do(func() { theProvider, providerErr = createProvider(resolved) })
		return theProvider, providerErr
	}
	ask := agent.NewAsker(getProvider, resolved.Model, resolved.Effort, resolved.MaxTokens, budget)

	// Try memory.js first (static execution without agent)
	resumeContext := ""
	if resumeFlag != "" {
		resumeContext = agent.RequestedPrefix + resumeFlag
	} else if _, err := os.Stat(memoryJSPath); err == nil {
		code, err := os.ReadFile(memoryJSPath)
		if err != nil {
			resumeContext = fmt.Sprintf("failed to read memory.js: %s", err)
		} else {
			// SECURITY: ThoughtDir is readable but NOT writable (protects policy.json)
			// Only memory.js, workspace, and memories are writable
			sb, err := sandbox.New(sandbox.Config{
				AllowedPaths:  []string{workDir, thoughtDir, workspaceDir, memoriesDir},
				WritablePaths: []string{workspaceDir, memoriesDir, memoryJSPath},
				WorkDir:       workDir,
				Stderr:        os.Stderr,
				Args:          args[1:],
				Stdin:         stdinData,
				Nested:        nested,
				Trace:         rec,
				ApprovePath:   approver.ApprovePath,
				ApproveEnv:    approver.ApproveEnvRead,
				ApproveNet:    approver.ApproveNet,
				ApproveExec:   approver.ApproveExec,
				Ask:           ask,
			})
			if err != nil {
				resumeContext = fmt.Sprintf("failed to create sandbox: %s", err)
			} else {
				// Show memory.js execution
				scriptName := config.ThoughtName(scriptPath)
				dotStyle := ui.Renderer.NewStyle().Foreground(lipgloss.Color("82")) // Green for memory.js
				nameStyle := ui.Renderer.NewStyle().Foreground(lipgloss.Color("255"))
				fileStyle := ui.Renderer.NewStyle().Foreground(lipgloss.Color("245"))
				fmt.Fprintf(os.Stderr, "%s %s %s\n", dotStyle.Render("■"), nameStyle.Render(scriptName), fileStyle.Render("memory.js"))

				rec.Event("memory.js", map[string]any{"code": trace.Clip(string(code), trace.MaxInput)})
				stopSpinner := ui.Spinner("Working...")
				result, err := sb.Run(cmd.Context(), string(code))
				stopSpinner()

				if err == nil {
					// Success! memory.js handled everything
					if result != "" {
						fmt.Fprint(os.Stdout, result)
						rec.Event("stdout", map[string]any{"text": trace.Clip(result, trace.MaxInput)})
					}
					return nil
				}

				// Check if it's a resume request or an error
				var resumeErr *sandbox.ResumeError
				if errors.As(err, &resumeErr) {
					resumeContext = resumeErr.Context
					rec.Event("resume", map[string]any{"context": resumeContext})
					// Show resume indicator (indented under memory.js)
					resumeStyle := ui.Renderer.NewStyle().Foreground(lipgloss.Color("214"))
					contextStyle := ui.Renderer.NewStyle().Foreground(lipgloss.Color("245"))
					if resumeContext != "" {
						fmt.Fprintf(os.Stderr, "  %s %s\n", resumeStyle.Render("↳ resumed:"), contextStyle.Render(resumeContext))
					} else {
						fmt.Fprintf(os.Stderr, "  %s\n", resumeStyle.Render("↳ resumed"))
					}
				} else {
					resumeContext = fmt.Sprintf("memory.js error: %s", err)
					rec.Event("error", map[string]any{"text": err.Error()})
					// Show error indicator (indented under memory.js)
					errorStyle := ui.Renderer.NewStyle().Foreground(lipgloss.Color("196"))
					fmt.Fprintf(os.Stderr, "  %s %s\n", errorStyle.Render("↳ error:"), err.Error())
				}
			}
		}
	} else {
		resumeContext = "no memory.js exists, first run"
	}

	handledBy = "agent"

	// Set up tool registry
	registry := tools.NewRegistry(approver, ask, workDir, thoughtDir, workspaceDir, memoriesDir, memoryJSPath, scriptPath)
	registry.SetTrace(rec)
	registry.SetStdin(stdinData)
	registry.SetNested(nested)

	// Create provider
	p, err := getProvider()
	if err != nil {
		return err
	}

	// Build prompt: script content + stdin + CLI arguments
	prompt := parsed.Prompt
	if stdinData != "" {
		prompt += "\n\nStdin:\n" + stdinData
	}
	if len(args) > 1 {
		prompt += "\n\nArguments: " + strings.Join(args[1:], " ")
	}

	// Run agent loop
	a := agent.New(p, registry, resolved.Model, resolved.Effort, resolved.MaxTokens, resolved.MaxIterations, scriptPath, thoughtDir, workspaceDir, memoriesDir, memoryJSPath, mode, resumeContext, budget)
	a.SetTrace(rec)
	runErr = a.Run(cmd.Context(), prompt)
	if used := budget.Used(); used > 0 {
		dim := ui.Renderer.NewStyle().Foreground(lipgloss.Color("240"))
		line := fmt.Sprintf("  %d tokens", used)
		if resolved.Agent == config.ChatGPTAgent {
			line += " · using your ChatGPT plan"
		}
		fmt.Fprintln(os.Stderr, dim.Render(line))
	}
	return runErr
}

const (
	usageFileEnv = "THINKINGSCRIPT__USAGE_FILE"
	depthEnv     = "THINKINGSCRIPT__DEPTH"
	maxDepth     = 3
)

// nestedRuns is how a thought runs another thought with exec.run("think", …).
// The nested run is the same runtime on the same machine, so it gets the same
// settings and sign-in, but it stays inside this run's limits: it can spend
// only what is left of the budget, what it spends is counted here, it never
// prompts if this run doesn't, and thoughts can't nest without end.
func nestedRuns(budget *agent.Budget) func() ([]string, func(), error) {
	return func() ([]string, func(), error) {
		depth, _ := strconv.Atoi(os.Getenv(depthEnv))
		if depth >= maxDepth {
			return nil, nil, fmt.Errorf("thoughts are nested %d deep, which is the limit", depth)
		}
		if err := budget.Check(); err != nil {
			return nil, nil, err
		}
		usage, err := os.CreateTemp("", "think-usage-*")
		if err != nil {
			return nil, nil, err
		}
		usage.Close()

		var env []string
		for _, kv := range os.Environ() {
			if name, _, _ := strings.Cut(kv, "="); sandbox.SecretEnv(name) {
				env = append(env, kv)
			}
		}
		// Later entries win, so these override anything inherited above.
		env = append(env,
			fmt.Sprintf("THINKINGSCRIPT__BUDGET=%d", budget.Remaining()),
			fmt.Sprintf("%s=%d", depthEnv, depth+1),
			usageFileEnv+"="+usage.Name(),
		)
		if unattended() {
			env = append(env, "THINKINGSCRIPT__UNATTENDED=1")
		}
		done := func() {
			if data, err := os.ReadFile(usage.Name()); err == nil {
				if n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err == nil && n > 0 {
					budget.Add(n)
				}
			}
			os.Remove(usage.Name())
		}
		return env, done, nil
	}
}

// missingCredentials reports whether a run is certain to fail for lack of
// credentials, so a first-time user gets pointed at sign-in instead of an API
// error. It only says yes when nothing the SDKs would pick up is present.
func missingCredentials(cfg *config.ResolvedConfig) bool {
	if cfg.APIKey != "" {
		return false
	}
	switch {
	case cfg.Agent == config.ChatGPTAgent:
		_, err := login.ChatGPT{Dir: config.ChatGPTDir()}.Load()
		return err != nil
	case cfg.Agent == "openrouter":
		// Never let the SDK fall back to an OpenAI key here.
		return true
	case cfg.Provider == "openai":
		// A custom base is usually a local server that needs no key.
		return cfg.APIBase == "" && os.Getenv("OPENAI_API_KEY") == ""
	case cfg.Provider == "anthropic":
		if os.Getenv("ANTHROPIC_API_KEY") != "" || os.Getenv("ANTHROPIC_AUTH_TOKEN") != "" {
			return false
		}
		// A profile stored by `ant auth login`.
		dir := os.Getenv("ANTHROPIC_CONFIG_DIR")
		if dir == "" {
			if home, err := os.UserHomeDir(); err == nil {
				dir = filepath.Join(home, ".config", "anthropic")
			}
		}
		_, err := os.Stat(dir)
		return err != nil
	}
	return false
}

func createProvider(cfg *config.ResolvedConfig) (provider.Provider, error) {
	if missingCredentials(cfg) {
		return nil, fmt.Errorf("not signed in to %s — run `thought login %s` to connect", cfg.Agent, cfg.Agent)
	}
	if cfg.Agent == config.ChatGPTAgent {
		// Signed in with ChatGPT: a short-lived token, renewed here when needed.
		token, err := login.ChatGPT{Dir: config.ChatGPTDir()}.AccessToken(context.Background())
		if err != nil {
			return nil, err
		}
		return provider.NewChatGPTPlanProvider(token), nil
	}
	switch cfg.Provider {
	case "anthropic":
		return provider.NewAnthropicProvider(cfg.APIKey), nil
	case "openai":
		return provider.NewOpenAIProvider(cfg.APIKey, cfg.APIBase), nil
	default:
		return nil, fmt.Errorf("unsupported provider: %s", cfg.Provider)
	}
}
