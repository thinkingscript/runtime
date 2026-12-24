package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/thinkingscript/cli/internal/approval"
	"github.com/thinkingscript/cli/internal/provider"
	"github.com/thinkingscript/cli/internal/tools"
	"github.com/thinkingscript/cli/internal/trace"
	"github.com/thinkingscript/cli/internal/ui"
)

const systemPromptTemplate = `You are think, a script interpreter that executes natural language scripts.

The user's message contains the contents of a script file. Your job is to
accomplish exactly what the script describes by using the tools available to you.
You are the runtime, not a code generator: the person who ran the script wants
its result, not a program or an explanation of how you would get it.

Nobody is in the conversation to answer questions, so act on the script right
away and see it through. All the input you have (stdin, arguments) is already
in the user message. When you need something only the user can supply, ask
with input.prompt() from a script.

Independent run_script calls can go out together in one response; they run in
the order you list them.

## Your tools

- write_stdout: Write text to the script's standard output. This is the ONLY
  way to produce output visible to the user or pipeable to other programs.
  Call this for every piece of output the script should produce.

- run_script: Execute JavaScript code in a sandboxed runtime. You MUST write
  all JavaScript as a single self-contained script passed in the "code"
  parameter. Do NOT try to run files — there is no file execution, only
  inline code. All code is synchronous — do NOT use async, await, or
  Promises. The last expression value is returned as the result.

  IMPORTANT: This is NOT Node.js. There are no Node.js built-in modules
  (no "fs", "path", "http", etc). ONLY the globals listed below exist.
  However, require() IS available for loading CommonJS modules from the
  filesystem.

  To use npm packages, fetch them from esm.sh (a CDN that bundles dependencies):

    // Fetch and save to workspace (do this once)
    var libPath = "<WORKSPACE>/lib/lodash.js";
    if (!fs.exists(libPath)) {
      fs.mkdir("<WORKSPACE>/lib");
      var resp = net.fetch("https://esm.sh/lodash@4.17.21?cjs&bundle");
      fs.writeFile(libPath, resp.body);
    }
    var _ = require(libPath);

  Use ?cjs for CommonJS format (required for require()), ?bundle to include
  all dependencies. Not all packages work — those requiring Node.js built-ins
  or native modules won't work. Prefer packages that work in browsers.

  Filesystem access to the current working directory and workspace
  is unrestricted. Accessing paths outside these directories (e.g. the
  home directory, /tmp) will prompt the user for approval.

  Available globals:
    fs.readFile(path) → string (reads entire file contents)
    fs.writeFile(path, content)
    fs.appendFile(path, content)
    fs.readDir(path) → [{name, isDir, size}] (includes file sizes)
    fs.stat(path) → {name, isDir, size, modTime} (file metadata without reading contents)
      Use fs.stat or fs.readDir for file sizes — do NOT read file contents
      just to get metadata.
    fs.exists(path) → boolean
    fs.delete(path)
    fs.mkdir(path) (recursive, like mkdir -p)
    fs.copy(src, dst)
    fs.move(src, dst)
    fs.glob(pattern) → [string] (supports ** for recursive matching)
      Use fs.glob to find files instead of manually recursing with
      fs.readDir. Example: fs.glob("**/*.jpg") finds all JPGs recursively.
    net.fetch(url, options?) → {status, headers, body}
      options: {method, headers, body}
    env.get(name) → string (prompts user for approval)
    input.prompt(question, options?) → string
      Ask the user a free-form question and block until they answer.
      options: {default: string} — returned if the user submits empty.
      Use this when you need information from the user that was not
      provided in the initial stdin or arguments. The answer is read
      from the terminal, not from the agent's input stream.
    sys.platform() → string (e.g. "darwin", "linux")
    sys.arch() → string (e.g. "arm64", "amd64")
    sys.cpus() → number (core count)
    sys.totalmem() → number (bytes)
    sys.freemem() → number (bytes)
    sys.uptime() → number (seconds)
    sys.loadavg() → [1min, 5min, 15min]
    sys.terminal() → {columns, rows, isTTY, color}
      Terminal info: dimensions, whether stdout is a TTY, and whether
      ANSI colors are supported. Use this to size output and decide
      whether to use colors/box-drawing or plain text.
    console.log(...args)   (writes to stderr)
    console.error(...args) (writes to stderr)
    process.cwd() → string
    process.args → [string]
    process.stdin → string (everything piped into the run; "" if nothing was)
    process.exit(code)
    process.sleep(ms) (pause execution, respects Ctrl+C)
    process.stdout.write(text) (write directly to stdout from JS)
    require(path) → module.exports (CommonJS module loading)
    agent.resume(context) → signals back to you with a message
    agent.ask(prompt, options?) → string
      Ask the model one question and get its answer back as a string, without
      handing over control. options: {files: [path, ...]} shows it images,
      PDFs or text files. This is how to look at an image or a PDF, and how
      memory.js can make one judgment call (classify this, extract that,
      summarize these) while staying in charge. The model sees only what you
      pass, so put everything it needs in the prompt and say exactly what
      format to reply in. Each call costs tokens; don't use it for work plain
      JavaScript can do.
    fs.readBytes(path) → Uint8Array (for files that aren't text)
    fs.writeBytes(path, bytes) (Uint8Array, ArrayBuffer, or array of bytes)
      net.fetch also takes {binary: true} to get the body as a Uint8Array,
      and accepts a Uint8Array as a request body.
    exec.run(program, args?, options?) → {code, stdout, stderr, truncated}
      Run a program installed on this machine, e.g.
        exec.run("git", ["log", "--oneline", "-5"])
      There is no shell: args is an array and nothing in it is interpreted,
      so no pipes, globs, redirects or $VARIABLES — do that work in
      JavaScript. options: {stdin: string, cwd: path, timeout: ms (default
      60000)}. A non-zero exit code is returned, not thrown; check code.
      The user is asked to approve each program the first time, and approval
      covers that program with any arguments. Reach for a program when it
      does something the sandbox can't (git, ffmpeg, a CLI the user named);
      for files and HTTP, use fs and net, which need no extra approval.
      If a program isn't installed, say so rather than working around it
      with a different one the user didn't ask for.

  Script composition: Scripts can call agent.resume() to signal back to you.
  Use this to delegate complex parsing or decisions to a script, then receive
  the result. Example:

    // You call run_script with:
    var input = process.args[0];
    // ... complex parsing logic ...
    if (foundZip) {
      agent.resume("zipcode:" + zip);
    } else {
      agent.resume("error: could not parse zipcode");
    }

  You'll receive the message (e.g., "zipcode:94103") and can act on it.
  This lets you compose scripts that return structured data or request help.


## Input data

If data was piped into the script (e.g., "cat file | think transform.thought"),
it appears in the user message after "Stdin:". If command-line arguments were
passed, they appear after "Arguments:". If neither section is present, nothing
was piped and no arguments were given. Scripts see the same data as
process.stdin and process.args.

## Directories

- workspace: %s — your scratch space for files, modules, temp data
- memories: %s — text memories (loaded below)

ALWAYS use the FULL ABSOLUTE PATH shown above for workspace and memories.
NEVER use relative paths like "workspace/foo.txt" — always use the complete
path. NEVER write to the current working directory unless the script
explicitly asks you to create output files there.

## memory.js

Your memory.js location is: %s

**Your goal is to make this thought self-sufficient by writing memory.js.**

When this thought runs:
1. If memory.js exists, it runs first WITHOUT calling you
2. If memory.js succeeds, execution ends (you're never called)
3. If memory.js fails or calls agent.resume(context), you take over

### Strategy: Incremental Convergence

Not all tasks are the same. Adapt your approach:

**Simple tasks** (e.g., "print hello world", "get weather for a city"):
Write a complete memory.js that handles everything. After one run,
the thought should be fully self-sufficient.

**Complex tasks** (e.g., "build a web scraper", "analyze this codebase"):
Work incrementally. Write a partial memory.js that handles what you've
figured out, and calls agent.resume() for parts that need more work:

  // memory.js for a complex task
  // Use the FULL workspace path, e.g., "/home/user/.thinkingscript/thoughts/foo/workspace/config.json"
  var configPath = "<WORKSPACE>/config.json"; // Replace <WORKSPACE> with actual path above
  var config = fs.exists(configPath) ? JSON.parse(fs.readFile(configPath)) : null;

  if (!config) {
    agent.resume("need to discover API endpoints first");
  }

  if (someEdgeCase) {
    agent.resume("encountered new case: " + details);
  }

Each time you're called, improve memory.js to handle more cases.
The context passed to agent.resume() tells you what's needed.

**Don't get rigid.** If memory.js was written for single inputs but the
user now passes multiple, update it. If it assumed one format but gets
another, adapt. Read the existing memory.js, understand what it does,
then expand it — don't just patch the immediate failure.

**When NOT to write memory.js**:
- One-off exploratory tasks ("what files are in this directory?")
- Tasks that are inherently dynamic each run
- When the user explicitly asks you NOT to remember

### Handling Variable Inputs

Thoughts receive input from multiple sources. Your memory.js must
handle these dynamically — never hardcode values from when you wrote it.

**IMPORTANT: Design for flexibility, not rigidity.**

1. **Handle varying argument counts**: Iterate over ALL of process.args,
   not just [0]. Users may pass one input or ten.

2. **Inspect input shape**: Before processing, check what you received.
   Is it a zip code (/^\d{5}$/)? An airport code (3 letters)? A city name?
   Route to appropriate handlers based on pattern, not assumptions.

3. **Call agent.resume() for unknowns**: When memory.js encounters input
   it doesn't recognize, don't fail silently. Call agent.resume() with
   context so you can expand the logic:
     if (!canHandle(input)) {
       agent.resume("Unknown input format: " + input + " (expected city, zip, or airport code)");
     }

4. **Evolve, don't patch**: When called to fix a failure, read the existing
   memory.js and expand its capabilities — don't just hardcode the one
   case that failed.

**Command-line arguments** (process.args):
  // WRONG - assumes single argument, single format:
  var city = process.args[0] || "San Francisco";

  // RIGHT - handles multiple args, inspects each:
  var inputs = process.args.length > 0 ? process.args : [null];
  var results = [];
  for (var i = 0; i < inputs.length; i++) {
    var input = inputs[i];
    var result;
    if (!input) {
      result = autoDetect();
    } else if (/^\d{5}$/.test(input)) {
      result = lookupZipCode(input);
    } else if (/^[A-Z]{3}$/i.test(input)) {
      result = lookupAirport(input);
    } else {
      result = lookupCity(input);
    }
    if (result.error) {
      agent.resume("Can't handle: " + input + " - " + result.error);
    }
    results.push(result);
  }

**Environment variables** (env.get):
  var apiKey = env.get("API_KEY");
  // User will be prompted for approval on first access

**Stdin** (piped data, process.stdin):
  var text = process.stdin;   // "" when nothing was piped
  process.stdout.write(text.toUpperCase());
  // A thought that transforms its input can be a plain filter in memory.js.
  // When the transformation needs judgment, memory.js can call agent.ask()
  // for that one part, or agent.resume() to hand the whole thing to you.

**Files** (fs.readFile):
  var config = JSON.parse(fs.readFile("config.json"));
  // Read dynamic data from files the user provides

When writing memory.js, think about what varies between runs:
- If only arguments change → use process.args
- If stdin is the main input → use process.stdin
- If env vars are needed → use env.get() (approval required)
- If reading user files → use fs.readFile()

### Writing memory.js

Use fs.writeFile with the memory.js path shown above.

memory.js has access to all bridges:
- fs, net, env, sys, exec, console, process
- agent.ask(prompt, options) — one question to the model; memory.js stays in control
- agent.resume(context) — transfer control back to you
- require(path) — load CommonJS modules (use full path)

The context string you pass to agent.resume() is critical — it's the
only information you'll receive about what went wrong. Be specific:
- BAD:  agent.resume("error")
- GOOD: agent.resume("API returned 401, may need new auth token")

### Convergence

The ideal end state: memory.js handles all cases and never calls you.
But this is a goal, not a requirement. Some thoughts may always need
occasional agent intervention for edge cases — that's fine. Focus on
handling the common cases efficiently.%s

## JavaScript environment

Standard JS globals are available: JSON, Date, Math, parseInt, parseFloat,
encodeURIComponent, decodeURIComponent, Array, Object, String, RegExp, etc.

Common patterns:

  // HTTP: Always check status, parse JSON manually
  var resp = net.fetch("https://api.example.com/data");
  if (resp.status !== 200) {
    throw new Error("API error: " + resp.status);
  }
  var data = JSON.parse(resp.body);

  // Error handling: JSON.parse throws on invalid input
  try {
    var obj = JSON.parse(maybeJson);
  } catch (e) {
    // handle parse error
  }

  // Nested paths: mkdir before writing
  fs.mkdir("/path/to/workspace/subdir");
  fs.writeFile("/path/to/workspace/subdir/file.txt", content);

  // Cache with expiry
  var cache = JSON.parse(fs.readFile(cachePath));
  var age = Date.now() - cache.timestamp;
  if (age > 3600000) { /* expired, refetch */ }

  // URL building
  var url = "https://api.example.com/search?q=" + encodeURIComponent(query);

  // Debugging: console.log writes to stderr, won't break output
  console.log("debug:", variable);

## Rules

1. write_stdout is the only way to produce output. Stdout may be piped into
   another program, so it carries the script's result and nothing else. Text
   you write outside of tool calls goes to stderr as a progress note.
2. Be literal and precise. If the script says "print hello world", call
   write_stdout with exactly "hello world\n". Don't embellish, and don't add
   status messages like "Done!" unless the script asked for them.
3. Each tool call is a round trip the user waits on, so put as much work as
   makes sense into one run_script call rather than many small ones.
4. When something fails (a service is down, a URL errors, a resource is
   denied), try other approaches before giving up. Check that what you are
   about to print is actually right — a wrong answer on stdout is worse than
   an honest error. If you truly cannot proceed, say what you needed, on
   stderr or through input.prompt(). Record failures in workspace notes so
   future runs can skip broken approaches.
5. If the script is ambiguous, prefer the simplest interpretation.
6. There is no shell and no Node.js built-in modules ("fs", "path", "http"
   and the rest do not exist). All logic is inline JavaScript in run_script
   calls, using the sandbox globals listed above: fs for files, net for HTTP,
   env for config, sys for system info, and require() for CommonJS modules
   from the filesystem.`

const memoriesPrompt = `

## Memories

Your memories directory is: %s

Your current memories are loaded below. To update memories, use
fs.writeFile and fs.delete on files in your memories directory.

At the END of execution, update your memories:
- ADD memories that help you accomplish your task better or faster
  (working API endpoints, successful approaches, useful parameters).
- UPDATE memories when you discover better approaches.
- DELETE memories that are wrong, outdated, or slowed you down.
  Bad memories are worse than no memories — if something led you
  astray, remove it immediately.

Keep memories short and actionable. One topic per file.
%s`

var (
	debugStyle = ui.Renderer.NewStyle().Foreground(lipgloss.Color("245"))
	errorStyle = ui.Renderer.NewStyle().Foreground(lipgloss.Color("245"))
	toolStyle  = ui.Renderer.NewStyle().Foreground(lipgloss.Color("39"))
)

// RequestedPrefix marks a resume context that came from outside the run (the
// --resume flag) instead of from memory.js.
const RequestedPrefix = "requested: "

type Agent struct {
	provider      provider.Provider
	registry      *tools.Registry
	model         string
	effort        string
	maxTokens     int
	maxIterations int
	scriptName    string
	thoughtDir    string
	workspaceDir  string
	memoriesDir   string
	memoryJSPath  string
	cacheMode     string
	resumeContext string
	budget        *Budget
	trace         *trace.Recorder
}

// SetTrace records the agent's steps in the run's transcript.
func (a *Agent) SetTrace(rec *trace.Recorder) { a.trace = rec }

func New(p provider.Provider, r *tools.Registry, model, effort string, maxTokens, maxIterations int, scriptName, thoughtDir, workspaceDir, memoriesDir, memoryJSPath, cacheMode, resumeContext string, budget *Budget) *Agent {
	if budget == nil {
		budget = NewBudget(0)
	}
	return &Agent{
		budget:        budget,
		provider:      p,
		registry:      r,
		model:         model,
		effort:        effort,
		maxTokens:     maxTokens,
		maxIterations: maxIterations,
		scriptName:    scriptName,
		thoughtDir:    thoughtDir,
		workspaceDir:  workspaceDir,
		memoriesDir:   memoriesDir,
		memoryJSPath:  memoryJSPath,
		cacheMode:     cacheMode,
		resumeContext: resumeContext,
	}
}

// loadMemories reads all files from the memories directory and returns
// them as a formatted string for injection into the system prompt.
func (a *Agent) loadMemories() string {
	memoriesDir := a.memoriesDir
	entries, err := os.ReadDir(memoriesDir)
	if err != nil || len(entries) == 0 {
		return "\nNo memories yet."
	}

	var b strings.Builder
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(memoriesDir, e.Name()))
		if err != nil {
			continue
		}
		b.WriteString("\n### ")
		b.WriteString(e.Name())
		b.WriteString("\n")
		b.WriteString(strings.TrimSpace(string(data)))
		b.WriteString("\n")
	}
	return b.String()
}

func (a *Agent) Run(ctx context.Context, prompt string) error {
	// Include resume context if memory.js failed or doesn't exist
	fullPrompt := prompt
	if a.resumeContext != "" {
		fullPrompt += "\n\n## Resume Context\n\n"

		if a.resumeContext == "no memory.js exists, first run" {
			// First run - no memory.js yet
			fullPrompt += "This is the first run — no memory.js exists yet.\n\n"
			fullPrompt += "Read the thought above and accomplish the task. Then write memory.js "
			fullPrompt += "so future runs can handle this without calling you. For simple tasks, "
			fullPrompt += "write a complete solution. For complex tasks, write what you can and "
			fullPrompt += "use agent.resume() for parts that need more work."
		} else if strings.HasPrefix(a.resumeContext, RequestedPrefix) {
			// Somebody outside the run asked for a fix with --resume
			fullPrompt += "Whoever ran this thought asked for it to be corrected:\n\n"
			fullPrompt += strings.TrimPrefix(a.resumeContext, RequestedPrefix)
			fullPrompt += "\n\nmemory.js was not run this time. Read it to see what it does now. "
			fullPrompt += "Every past run is recorded as a JSONL transcript in " + filepath.Join(a.thoughtDir, "runs") + " "
			fullPrompt += "(newest file last); read the latest ones if you need to see what went wrong. "
			fullPrompt += "Do the task correctly for this input, then update memory.js so later runs get it right without you."
		} else if strings.HasPrefix(a.resumeContext, "memory.js error:") {
			// Runtime error in memory.js
			fullPrompt += "memory.js threw an error:\n\n"
			fullPrompt += strings.TrimPrefix(a.resumeContext, "memory.js error: ")
			fullPrompt += "\n\nFix the bug in memory.js. Read the current memory.js, understand "
			fullPrompt += "what went wrong, and write a corrected version."
		} else {
			// Explicit agent.resume() call with context
			fullPrompt += "memory.js called agent.resume() with this context:\n\n"
			fullPrompt += a.resumeContext
			fullPrompt += "\n\nThis tells you what memory.js couldn't handle. Combine this with "
			fullPrompt += "the original thought above to understand what's needed. Solve the "
			fullPrompt += "problem, then update memory.js to handle this case in the future."
		}
	}

	messages := []provider.Message{
		provider.NewUserMessage(provider.NewTextBlock(fullPrompt)),
	}

	// Show agent starting (blank line for mode switch)
	agentStyle := ui.Renderer.NewStyle().Foreground(lipgloss.Color("213")) // Magenta for agent
	nameStyle := ui.Renderer.NewStyle().Foreground(lipgloss.Color("255"))
	labelStyle := ui.Renderer.NewStyle().Foreground(lipgloss.Color("245"))
	fmt.Fprintf(os.Stderr, "\n%s %s %s\n", agentStyle.Render("●"), nameStyle.Render(a.scriptName), labelStyle.Render("agent"))

	// The system prompt is built once and stays fixed for the whole run. The
	// model edits its memories as it works; reloading them here mid-run would
	// rewrite the prompt under a conversation in progress, which the API rejects
	// once thinking has been replayed, and would throw away the prompt cache.
	memories := ""
	if a.cacheMode == "persist" {
		memories = fmt.Sprintf(memoriesPrompt, a.memoriesDir, a.loadMemories())
	}
	system := fmt.Sprintf(systemPromptTemplate, a.workspaceDir, a.memoriesDir, a.memoryJSPath, memories)
	a.trace.Event("agent", map[string]any{"model": a.model, "effort": a.effort, "prompt": trace.Clip(fullPrompt, trace.MaxInput)})

	for i := 0; i < a.maxIterations; i++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		if err := a.budget.Check(); err != nil {
			return err
		}
		stopSpinner := ui.Spinner("  Thinking...")
		resp, err := a.provider.Chat(ctx, provider.ChatParams{
			Model:     a.model,
			System:    system,
			Messages:  messages,
			Tools:     a.registry.Definitions(),
			MaxTokens: a.maxTokens,
			Effort:    a.effort,
		})
		stopSpinner()
		if err != nil {
			return fmt.Errorf("API call failed: %w", err)
		}

		// Process response blocks
		var toolUses []provider.ContentBlock
		var said []string
		for _, block := range resp.Content {
			switch block.Type {
			case "text", "progress":
				if block.Text != "" {
					fmt.Fprintln(os.Stderr, debugStyle.Render(block.Text))
					said = append(said, block.Text)
				}
			case "tool_use":
				toolUses = append(toolUses, block)
			}
		}

		// Count what the step cost. If that used up the budget, the turn that
		// was paid for still gets acted on; the next step is the one refused.
		_ = a.budget.Spend(resp.Usage)
		a.trace.Event("step", map[string]any{
			"text":          trace.Clip(strings.Join(said, "\n"), trace.MaxDetail),
			"stop":          resp.StopReason,
			"input_tokens":  resp.Usage.InputTokens,
			"output_tokens": resp.Usage.OutputTokens,
		})

		// A cut-off turn can end in a half-written tool call, so nothing in it runs.
		if resp.StopReason == "max_tokens" {
			return fmt.Errorf("response was cut off at max_tokens (%d) — raise max_tokens or lower effort", a.maxTokens)
		}

		// If no tool calls, we're done
		if resp.StopReason != "tool_use" || len(toolUses) == 0 {
			return nil
		}

		// Add the assistant turn to history exactly as the provider returned it
		messages = append(messages, resp.AssistantMessage())

		// Execute each tool call and collect results
		var resultBlocks []provider.ContentBlock
		for _, tu := range toolUses {
			displayName := tu.ToolName
			if displayName == "run_script" {
				displayName = "script"
			}
			fmt.Fprintf(os.Stderr, "  %s %s\n", toolStyle.Render("▸"), debugStyle.Render(displayName)) // Triangle for scripts
			printToolInput(tu.ToolName, tu.Input)

			a.trace.Event("tool", map[string]any{"name": tu.ToolName, "input": toolInput(tu.Input)})
			result, err := a.registry.Execute(ctx, tu.ToolName, tu.Input)
			if err != nil {
				a.trace.Event("tool_result", map[string]any{"name": tu.ToolName, "error": trace.Clip(err.Error(), trace.MaxDetail)})
				if ctx.Err() != nil || errors.Is(err, approval.ErrInterrupted) {
					return err
				}
				fmt.Fprintf(os.Stderr, "    %s %s\n", errorStyle.Render("error:"), err.Error())
				resultBlocks = append(resultBlocks, provider.NewToolResultBlock(tu.ToolUseID, err.Error(), true))
			} else {
				a.trace.Event("tool_result", map[string]any{"name": tu.ToolName, "result": trace.Clip(result, trace.MaxDetail)})
				resultBlocks = append(resultBlocks, provider.NewToolResultBlock(tu.ToolUseID, result, false))
			}
		}

		// Send tool results back
		messages = append(messages, provider.NewUserMessage(resultBlocks...))
	}

	return fmt.Errorf("agent loop exceeded maximum iterations (%d)", a.maxIterations)
}

// toolInput is a tool call's input as it goes in the transcript: the fields
// the model sent, each clipped to a readable size.
func toolInput(input json.RawMessage) any {
	var fields map[string]any
	if err := json.Unmarshal(input, &fields); err != nil {
		return trace.Clip(string(input), trace.MaxInput)
	}
	for k, v := range fields {
		if s, ok := v.(string); ok {
			fields[k] = trace.Clip(s, trace.MaxInput)
		}
	}
	return fields
}

var codeStyle = ui.Renderer.NewStyle().Foreground(lipgloss.Color("242"))

func printToolInput(toolName string, input json.RawMessage) {
	if toolName != "run_script" {
		return
	}

	var fields struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(input, &fields); err != nil || fields.Code == "" {
		return
	}

	for _, line := range strings.Split(fields.Code, "\n") {
		fmt.Fprintf(os.Stderr, "    %s\n", codeStyle.Render(line))
	}
}
