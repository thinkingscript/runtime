package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	anthropicoption "github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/charmbracelet/huh"
	"github.com/openai/openai-go/v4"
	openaioption "github.com/openai/openai-go/v4/option"
	"github.com/spf13/cobra"
	"github.com/thinkingscript/cli/internal/config"
	"github.com/thinkingscript/cli/internal/login"
	"github.com/thinkingscript/cli/internal/ui"
)

var (
	setupProviderFlag string
	setupAPIKeyFlag   string
	setupModelFlag    string
	loginModelFlag    string
	noBrowserFlag     bool
)

var setupCmd = &cobra.Command{
	Use:          "setup",
	Short:        "Choose a provider, sign in, and pick a default model",
	RunE:         runSetup,
	SilenceUsage: true,
}

var loginCmd = &cobra.Command{
	Use:   "login [chatgpt|openrouter|openai|anthropic]",
	Short: "Sign in to a model provider through your browser",
	Long: `Sign in to a model provider and make it the default for your thoughts.

With no argument, a page opens in your browser where you choose a provider
and connect it. Name a provider to go straight to its sign-in.

  openrouter  One browser sign-in, then models from OpenAI, Anthropic, Google
              and others, routed through OpenRouter.
  chatgpt     Sign in with ChatGPT and run thoughts on your Plus or Pro plan.
  openai      Opens the API keys page; paste the key you create.
  anthropic   Signs in through Anthropic's ant CLI when it is installed,
              otherwise opens the API keys page.`,
	Args:         cobra.MaximumNArgs(1),
	ValidArgs:    loginNames,
	RunE:         runLogin,
	SilenceUsage: true,
}

// providerInfo is what setup and login need to know about each provider.
type providerInfo struct {
	label          string
	choice         string // how it reads in the terminal provider menu
	blurb          string // how it reads on the sign-in page
	keyPlaceholder string
	keysPage       string // where the user creates an API key by hand
	models         []huh.Option[string]
}

var providerOrder = []string{"openrouter", "openai", "anthropic"}

// loginNames is everything `thought login <name>` accepts: the providers on
// the page plus the ChatGPT plan, which the page offers under OpenAI.
var loginNames = []string{config.ChatGPTAgent, "openrouter", "openai", "anthropic"}

var providers = map[string]providerInfo{
	"openrouter": {
		label:          "OpenRouter",
		choice:         "OpenRouter — sign in with your browser; one account for every model",
		blurb:          "Sign in and you're done. One account runs models from OpenAI, Anthropic, Google and more, with no key to copy.",
		keyPlaceholder: "sk-or-...",
		keysPage:       "https://openrouter.ai/keys",
		models: []huh.Option[string]{
			huh.NewOption("GPT-6.3 Astra (recommended)", "openai/gpt-6.3-astra"),
			huh.NewOption("GPT-6.2 Sol (balanced)", "openai/gpt-6.2-sol"),
			huh.NewOption("GPT-6.1 Terra (fast)", "openai/gpt-6.1-terra"),
			huh.NewOption("GPT-6 Luna (cheapest)", "openai/gpt-6-luna"),
			huh.NewOption("Claude Opus 5.5", "anthropic/claude-opus-5.5"),
			huh.NewOption("Claude Sonnet 5.6", "anthropic/claude-sonnet-5.6"),
		},
	},
	config.ChatGPTAgent: {
		label:  "ChatGPT",
		choice: "ChatGPT — sign in and use your Plus or Pro plan",
		blurb:  "Sign in with ChatGPT and run thoughts on your Plus or Pro plan. No API key.",
	},
	"openai": {
		label:          "OpenAI",
		choice:         "OpenAI — paste an API key",
		blurb:          "Use the GPT models straight from OpenAI with an API key from your OpenAI account.",
		keyPlaceholder: "sk-...",
		keysPage:       "https://platform.openai.com/api-keys",
		models: []huh.Option[string]{
			huh.NewOption("GPT-6.3 Astra (recommended)", "gpt-6.3-astra"),
			huh.NewOption("GPT-6.2 Sol (balanced)", "gpt-6.2-sol"),
			huh.NewOption("GPT-6.1 Terra (fast)", "gpt-6.1-terra"),
			huh.NewOption("GPT-6 Luna (cheapest)", "gpt-6-luna"),
		},
	},
	"anthropic": {
		label:          "Anthropic",
		choice:         "Anthropic — sign in with the ant CLI, or paste an API key",
		blurb:          "Use the Claude models straight from Anthropic.",
		keyPlaceholder: "sk-ant-...",
		keysPage:       "https://platform.claude.com/settings/keys",
		models: []huh.Option[string]{
			huh.NewOption("Claude Opus 5.5 (recommended)", "claude-opus-5-5"),
			huh.NewOption("Claude Sonnet 5.6 (balanced)", "claude-sonnet-5-6"),
			huh.NewOption("Claude Haiku 5.5 (fastest, cheapest)", "claude-haiku-5-5"),
			huh.NewOption("Claude Opus 5.6 (newest Opus; needs 30-day data retention)", "claude-opus-5-6"),
			huh.NewOption("Claude Fable 5.2 (most capable; needs 30-day data retention)", "claude-fable-5-2"),
		},
	},
}

func init() {
	setupCmd.Flags().StringVar(&setupProviderFlag, "provider", "", "Provider to use: openrouter, openai or anthropic")
	setupCmd.Flags().StringVar(&setupAPIKeyFlag, "api-key", "", "API key for the provider (skips the browser)")
	setupCmd.Flags().StringVar(&setupModelFlag, "model", "", "Model to use (e.g. gpt-6.3-astra)")
	loginCmd.Flags().StringVar(&loginModelFlag, "model", "", "Default model to use after signing in")
	for _, c := range []*cobra.Command{setupCmd, loginCmd} {
		c.Flags().BoolVar(&noBrowserFlag, "no-browser", false, "Choose a provider in the terminal instead of on a browser page")
	}
}

// runLogin signs in and keeps whatever model was already configured, so it is
// the one-command way to get going.
func runLogin(cmd *cobra.Command, args []string) error {
	name := ""
	if len(args) == 1 {
		name = args[0]
	}
	return connect(cmd.Context(), name, "", loginModelFlag, false)
}

func runSetup(cmd *cobra.Command, args []string) error {
	name := setupProviderFlag
	if name == "" && setupAPIKeyFlag != "" {
		// A bare --api-key has always meant the default provider.
		name = config.DefaultAgent
	}
	return connect(cmd.Context(), name, setupAPIKeyFlag, setupModelFlag, true)
}

// connect gets credentials for a provider, saves its agent file, and makes it
// the default agent. Empty arguments are asked for or defaulted.
func connect(ctx context.Context, name, apiKey, model string, askModel bool) error {
	if err := config.EnsureHomeDir(); err != nil {
		return fmt.Errorf("initializing home directory: %w", err)
	}

	// With nothing named, the user chooses on a page in their browser, which
	// also connects the provider and picks the model.
	signedIn := false
	if name == "" && apiKey == "" && !noBrowserFlag {
		choice, err := choosePage(ctx, model)
		if err != nil {
			return err
		}
		name = choice.Provider
		if model == "" { // an explicit --model outranks the page's menu
			model = choice.Model
		}
		if choice.UseCLI && name == "openai" {
			// "Continue with ChatGPT" on the OpenAI page.
			name = config.ChatGPTAgent
		} else if choice.UseCLI {
			signedIn = antLogin(ctx)
		} else {
			apiKey, signedIn = choice.APIKey, true
		}
	}
	if name == "" {
		var err error
		name, err = promptProvider(config.LoadConfig().Agent)
		if err != nil {
			return err
		}
	}
	info, ok := providers[name]
	if !ok {
		return fmt.Errorf("unknown provider %q (use %s)", name, strings.Join(loginNames, ", "))
	}
	if name == config.ChatGPTAgent {
		return connectChatGPT(ctx, model)
	}
	builtin, _ := config.BuiltinAgent(name)
	existing := config.LoadAgent(name)
	apiBase := existing.APIBase
	if apiBase == "" {
		apiBase = builtin.APIBase
	}

	interactive := apiKey == "" || signedIn
	if !signedIn && apiKey == "" {
		var err error
		apiKey, err = signIn(ctx, name, info, existing.APIKey)
		if err != nil {
			return err
		}
	}

	if model == "" {
		model = existing.Model
		if model == "" {
			model = config.DefaultModelFor(name)
		}
		if askModel && interactive && !signedIn {
			var err error
			model, err = promptModel(info, model)
			if err != nil {
				return err
			}
		}
	}

	if !validateCredentials(ctx, name, apiKey, apiBase, model) {
		fmt.Fprintln(os.Stderr, "\n  Could not confirm that these credentials can use "+model+".")
		if !interactive {
			fmt.Fprintln(os.Stderr, "  Saving anyway (network may be unavailable).")
		} else {
			saveAnyway, err := promptSaveAnyway()
			if err != nil {
				return err
			}
			if !saveAnyway {
				fmt.Fprintln(os.Stderr, "  Cancelled; nothing was saved.")
				return nil
			}
		}
	}

	agent := &config.AgentConfig{
		Version:  1,
		Provider: builtin.Provider,
		APIKey:   apiKey,
		APIBase:  existing.APIBase,
		Model:    model,
	}
	if err := config.SaveAgent(name, agent); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}

	// The provider just connected becomes the default agent.
	cfg := config.LoadConfig()
	cfg.Agent = name
	if err := config.SaveConfig(cfg); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}

	fmt.Fprintf(os.Stderr, "\n  Connected to %s, using %s.\n", info.label, model)
	fmt.Fprintf(os.Stderr, "  Saved to %s\n", filepath.Join(config.HomeDir(), "agents", name+".json"))
	fmt.Fprintf(os.Stderr, "  Try it out: think https://thinkingscript.com/hi.txt\n")
	return nil
}

// connectChatGPT signs in with ChatGPT, picks a model the plan offers, and
// makes the plan the default way to run thoughts.
func connectChatGPT(ctx context.Context, model string) error {
	session := login.ChatGPT{Dir: config.ChatGPTDir(), Open: login.OpenBrowser, Out: os.Stderr}
	_, firstTime := session.Load()
	creds, err := session.Login(ctx)
	if errors.Is(err, login.ErrChatGPTPlanDeclined) {
		return errors.New("you're signed in, but ThinkingScript wasn't allowed to use your ChatGPT plan — run `thought login chatgpt` again and allow it, or connect a provider with an API key")
	}
	if err != nil {
		return err
	}

	// Use the model asked for or already configured if the plan offers it,
	// otherwise the first one the plan lists.
	if model == "" {
		model = config.LoadAgent(config.ChatGPTAgent).Model
	}
	if model == "" {
		model = config.DefaultModelFor(config.ChatGPTAgent)
	}
	if offered, err := login.ChatGPTModels(ctx, "", creds.AccessToken); err == nil && len(offered) > 0 {
		found := false
		for _, m := range offered {
			found = found || m.ID == model
		}
		if !found {
			fmt.Fprintf(os.Stderr, "  Your plan doesn't list %s; using %s.\n", model, offered[0].ID)
			model = offered[0].ID
		}
	}

	if err := config.SaveAgent(config.ChatGPTAgent, &config.AgentConfig{Version: 1, Provider: "openai", Model: model}); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}
	cfg := config.LoadConfig()
	cfg.Agent = config.ChatGPTAgent
	if err := config.SaveConfig(cfg); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}

	who := creds.Email
	if who == "" {
		who = "your ChatGPT account"
	}
	fmt.Fprintf(os.Stderr, "\n  Signed in as %s, using %s.\n", who, model)
	if firstTime != nil {
		fmt.Fprintln(os.Stderr, "  You're using your ChatGPT plan: thoughts you run now spend from it.")
	}
	fmt.Fprintf(os.Stderr, "  Manage usage: %s\n", login.ChatGPTUsageURL)
	fmt.Fprintf(os.Stderr, "  Try it out: think https://thinkingscript.com/hi.txt\n")
	return nil
}

// signIn gets credentials the best way each provider offers. An empty key with
// a nil error means the provider's own tooling now holds the credentials.
func signIn(ctx context.Context, name string, info providerInfo, existingKey string) (string, error) {
	switch name {
	case "openrouter":
		// A real browser sign-in: no key to copy.
		key, err := login.OpenRouter{
			KeyLabel: "thinkingscript",
			Open:     login.OpenBrowser,
			Out:      os.Stderr,
		}.Login(ctx)
		if err == nil {
			return key, nil
		}
		if errors.Is(err, context.Canceled) {
			return "", err
		}
		fmt.Fprintf(os.Stderr, "  Browser sign-in didn't finish: %v\n  You can paste a key instead.\n\n", err)

	case "anthropic":
		if antLogin(ctx) {
			return "", nil
		}
	}

	// No sign-in flow for third-party tools here: open the page where the key
	// is made and take it by paste.
	fmt.Fprintf(os.Stderr, "\n  Opening %s so you can create an API key.\n  If it doesn't open, visit: %s\n\n", info.label, info.keysPage)
	_ = login.OpenBrowser(info.keysPage)
	return promptAPIKey(info, existingKey)
}

// antLogin runs Anthropic's own browser sign-in, which lives in its ant CLI.
// The SDK reads the profile ant stores, so there is no key for us to keep.
// It reports false when ant isn't installed or the sign-in didn't finish.
func antLogin(ctx context.Context) bool {
	ant, err := exec.LookPath("ant")
	if err != nil {
		return false
	}
	fmt.Fprintln(os.Stderr, "\n  Signing in with Anthropic's ant CLI...")
	c := exec.CommandContext(ctx, ant, "auth", "login")
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stderr, os.Stderr
	if err := c.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "  ant sign-in didn't finish. You can paste a key instead.")
		return false
	}
	return true
}

// choosePage opens the browser page where the user picks a provider.
func choosePage(ctx context.Context, model string) (*login.Choice, error) {
	_, haveAnt := exec.LookPath("ant")
	var list []login.Provider
	for _, name := range providerOrder {
		info := providers[name]
		p := login.Provider{
			Name:           name,
			Label:          info.label,
			Blurb:          info.blurb,
			Flow:           "key",
			KeysPage:       info.keysPage,
			KeyPlaceholder: info.keyPlaceholder,
			Selected:       config.DefaultModelFor(name),
		}
		if name == "openrouter" {
			p.Flow = "openrouter"
		}
		if name == "anthropic" && haveAnt == nil {
			p.CLISignIn = "Sign in with Anthropic"
		}
		if name == "openai" {
			p.CLISignIn = "Continue with ChatGPT"
			p.CLINote = "Use your Plus or Pro plan. No API key."
		}
		// Pre-select the model this agent already uses, or one named with
		// --model when this provider offers it.
		if existing := config.LoadAgent(name).Model; existing != "" {
			p.Selected = existing
		}
		listed := false
		for _, o := range info.models {
			p.Models = append(p.Models, login.Model{ID: o.Value, Label: o.Key})
			listed = listed || o.Value == p.Selected
			if o.Value == model {
				p.Selected, listed = model, true
			}
		}
		if !listed {
			// Keep a hand-configured model selectable.
			p.Models = append([]login.Model{{ID: p.Selected, Label: p.Selected + " (current)"}}, p.Models...)
		}
		list = append(list, p)
	}
	return login.Chooser{
		Providers: list,
		KeyLabel:  "thinkingscript",
		Open:      login.OpenBrowser,
		Out:       os.Stderr,
	}.Choose(ctx)
}

func promptProvider(current string) (string, error) {
	name := current
	if _, ok := providers[name]; !ok {
		name = config.DefaultAgent
	}
	options := make([]huh.Option[string], 0, len(loginNames))
	for _, p := range loginNames {
		options = append(options, huh.NewOption(providers[p].choice, p))
	}
	sel := huh.NewSelect[string]().
		Title("Provider").
		Description("Whose models should run your thoughts?").
		Options(options...).
		Value(&name)

	form := huh.NewForm(huh.NewGroup(sel)).WithOutput(os.Stderr)
	if err := form.Run(); err != nil {
		return "", fmt.Errorf("prompt cancelled")
	}
	return name, nil
}

func promptAPIKey(info providerInfo, existing string) (string, error) {
	var apiKey string
	placeholder := info.keyPlaceholder
	description := "Paste your " + info.label + " API key"
	if existing != "" {
		if len(existing) > 11 {
			placeholder = existing[:7] + strings.Repeat("*", len(existing)-11) + existing[len(existing)-4:]
		} else {
			placeholder = strings.Repeat("*", len(existing))
		}
		description = "Paste a new API key or press Enter to keep the existing one"
	}

	input := huh.NewInput().
		Title("API Key").
		Description(description).
		Placeholder(placeholder).
		EchoMode(huh.EchoModePassword).
		Value(&apiKey)

	form := huh.NewForm(huh.NewGroup(input)).WithOutput(os.Stderr)
	if err := form.Run(); err != nil {
		return "", fmt.Errorf("prompt cancelled")
	}

	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" && existing != "" {
		return existing, nil
	}
	if apiKey == "" {
		return "", fmt.Errorf("API key is required")
	}
	return apiKey, nil
}

// promptModel offers the provider's models with current pre-selected.
func promptModel(info providerInfo, current string) (string, error) {
	model := current
	options := info.models
	known := false
	for _, o := range options {
		known = known || o.Value == current
	}
	if !known {
		// Keep a hand-configured model selectable.
		options = append([]huh.Option[string]{huh.NewOption(current+" (current)", current)}, options...)
	}

	sel := huh.NewSelect[string]().
		Title("Model").
		Description("Choose a default model").
		Options(options...).
		Value(&model)

	form := huh.NewForm(huh.NewGroup(sel)).WithOutput(os.Stderr)
	if err := form.Run(); err != nil {
		return "", fmt.Errorf("prompt cancelled")
	}

	return model, nil
}

// validateCredentials makes one free request to confirm the credentials work
// and, where the provider can say, that they reach the chosen model.
func validateCredentials(ctx context.Context, name, apiKey, apiBase, model string) bool {
	stop := ui.Spinner("Checking credentials...")
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	var err error
	switch name {
	case "openrouter":
		// OpenRouter reports on the key itself; its model IDs contain a slash
		// and don't fit the models lookup.
		var req *http.Request
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(apiBase, "/")+"/key", nil)
		if err != nil {
			return false
		}
		req.Header.Set("Authorization", "Bearer "+apiKey)
		var resp *http.Response
		resp, err = http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
			return resp.StatusCode == http.StatusOK
		}
	case "anthropic":
		// With no key, the SDK uses the profile the ant CLI stored.
		opts := []anthropicoption.RequestOption{}
		if apiKey != "" {
			opts = append(opts, anthropicoption.WithAPIKey(apiKey))
		}
		client := anthropic.NewClient(opts...)
		_, err = client.Models.Get(ctx, model, anthropic.ModelGetParams{})
	default:
		opts := []openaioption.RequestOption{openaioption.WithAPIKey(apiKey)}
		if apiBase != "" {
			opts = append(opts, openaioption.WithBaseURL(apiBase))
		}
		client := openai.NewClient(opts...)
		_, err = client.Models.Get(ctx, model)
	}
	return err == nil
}

func promptSaveAnyway() (bool, error) {
	var save bool
	confirm := huh.NewConfirm().
		Title("Save anyway?").
		Description("The credentials could not be checked. Save them anyway?").
		Affirmative("Yes").
		Negative("No").
		Value(&save)

	form := huh.NewForm(huh.NewGroup(confirm)).WithOutput(os.Stderr)
	if err := form.Run(); err != nil {
		return false, fmt.Errorf("prompt cancelled")
	}
	return save, nil
}
