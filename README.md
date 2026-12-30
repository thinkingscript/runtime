# thinkingscript

A shebang interpreter for natural language scripts. Write what you want in plain English, make it executable, and run it.

```
#!/usr/bin/env think
Print "hello world" and exit
```

```bash
chmod +x hello.thought
./hello.thought
# => hello world
```

`think` sends your script to an LLM, which executes JavaScript in a sandboxed runtime to accomplish the task. Output goes to stdout, debug goes to stderr — scripts are fully pipeable.

## Quick Start

1. **Build**

```bash
make build
```

2. **Sign in**

```bash
./bin/thought login
```

A page opens in your browser where you pick a provider and connect it. That provider becomes the default for your thoughts, on its default model; pass `--model` to pick another. On a machine without a browser, add `--no-browser` to choose in the terminal.

| Provider | How it connects |
|----------|---------------------------|
| `openrouter` | Opens your browser to sign in to OpenRouter. No key to copy. One account covers models from OpenAI, Anthropic, Google and others, but your requests go through OpenRouter on the way. |
| `chatgpt` | **Continue with ChatGPT** on the OpenAI page (or `thought login chatgpt`): sign in at OpenAI and thoughts run on your ChatGPT Plus or Pro plan. No API key. Uses OpenAI's [Sign in with ChatGPT](https://developers.openai.com/siwc); [manage usage](https://chatgpt.com/settings/usage) in ChatGPT's settings. |
| `openai` | Opens the OpenAI API keys page; paste the key you create. Billed to your API account. |
| `anthropic` | Runs Anthropic's `ant auth login` browser sign-in when the `ant` CLI is installed; otherwise opens the API keys page for a paste. |

`thought login openrouter` skips the page and goes straight to that provider's sign-in. `thought setup` is the same thing under its older name.

Or skip sign-in and set an environment variable. OpenAI is the default agent:

```bash
export THINKINGSCRIPT__OPENAI__API_KEY=sk-...

# or OpenRouter
export THINKINGSCRIPT__AGENT=openrouter
export THINKINGSCRIPT__OPENROUTER__API_KEY=sk-or-...

# or Anthropic
export THINKINGSCRIPT__AGENT=anthropic
export THINKINGSCRIPT__ANTHROPIC__API_KEY=sk-ant-...
```

The providers' own `OPENAI_API_KEY` and `ANTHROPIC_API_KEY` variables work too when nothing else supplies a key.

3. **Run a script**

```bash
./bin/think examples/weather.md "San Francisco"
```

You can also run thoughts directly from a URL:

```bash
./bin/think https://example.com/weather.thought "NYC"
```

When running from a URL, `think` displays the thought content and asks for confirmation before executing.

## The Shebang

The first line `#!/usr/bin/env think` tells your OS to use think as the interpreter. Everything after the shebang (minus optional frontmatter) becomes the prompt sent to the LLM.

## Frontmatter

Scripts can include optional YAML frontmatter between `---` delimiters to configure behavior:

```
#!/usr/bin/env think
---
model: gpt-6-luna
effort: low
---

List all Go files in the current directory and count them.
```

All frontmatter fields are optional:

| Field | Description | Default |
|-------|-------------|---------|
| `agent` | Which agent definition to use (`openai`, `openrouter`, `anthropic`, or one of your own) | `openai`, or the provider of `model` when that is set |
| `model` | Override the agent's default model | Agent's model |
| `max_tokens` | Maximum tokens for one LLM response, thinking included | `64000` |
| `effort` | Thinking depth: `low`, `medium`, `high`, `xhigh`, `max` | `medium` |
| `permissions` | What the thought needs: `net` hosts, `env` variable names, `exec` programs | none |

### Declaring permissions

A thought can say up front what it needs, so whoever runs it approves the list once instead of being interrupted mid-run:

```
#!/usr/bin/env think
---
permissions:
  net: [api.github.com, "*.githubusercontent.com"]
  env: [GITHUB_TOKEN]
  exec: [git]
---

Summarize the pull requests waiting on me.
```

```
  ◆ PERMISSIONS  this thought asks for:

    connect to         api.github.com
    connect to         *.githubusercontent.com
    read the variable  GITHUB_TOKEN
    run the program    git

❯ 1 Allow all of these
  2 Ask me one at a time
  3 Don't run
```

Only what the policy hasn't already settled is shown, and a declaration never overrides an earlier "deny". Catch-alls (`*`, `*.com`) can't be declared.

Frontmatter is for what the *program* needs, so it travels with the thought to any machine. Things that belong to whoever is running it stay out of it on purpose: file paths, spending limits and unattended mode live in your config, environment and policy files.

## Models

| Agent | Default model | Other current models |
|-------|---------------|----------------------|
| `openai` (default) | `gpt-6.3-astra` | `gpt-6.2-sol`, `gpt-6.1-terra`, `gpt-6-luna` (cheapest) |
| `chatgpt` | `gpt-6.3-astra` if your plan lists it, else the first model it does | Whatever your ChatGPT plan offers |
| `openrouter` | `openai/gpt-6.3-astra` | Any `vendor/model` ID OpenRouter lists, e.g. `openai/gpt-6-luna`, `anthropic/claude-sonnet-5.6` |
| `anthropic` | `claude-opus-5-5` | `claude-sonnet-5-6`, `claude-haiku-5-5` (fastest, cheapest), `claude-opus-5-6`\*, `claude-fable-5-2`\* (most capable) |

Any model ID the provider accepts works in `model`. A thought whose frontmatter names a `gpt-…`, `claude-…` or `vendor/model` ID runs on that provider (OpenAI, Anthropic, OpenRouter) without an `agent` line; `agent: anthropic` alone runs it on the default Claude model.

The OpenAI agent uses the Responses API, so it also works with any server that speaks it. Point `api_base` (or `THINKINGSCRIPT__OPENAI__API_BASE`) at the server, for example a local one at `http://localhost:11434/v1`.

\* Anthropic serves Claude Opus 5.6 and Claude Fable 5.2 only to organizations with 30-day data retention turned on, so neither is a default here. Opt in per thought with `model:` if your organization allows it.

## Configuration

Configuration is resolved with three layers (highest precedence first):

### 1. Environment Variables

ENV vars use `THINKINGSCRIPT__` prefix with `__` as separator:

| ENV var | Description | Example |
|---------|-------------|---------|
| `THINKINGSCRIPT__AGENT` | Agent to use | `anthropic` |
| `THINKINGSCRIPT__MODEL` | Model override | `gpt-6.2-sol` |
| `THINKINGSCRIPT__MAX_TOKENS` | Max tokens | `32000` |
| `THINKINGSCRIPT__EFFORT` | Thinking depth (`low`–`max`) | `high` |
| `THINKINGSCRIPT__OPENAI__API_KEY` | OpenAI API key | `sk-...` |
| `THINKINGSCRIPT__OPENAI__API_BASE` | OpenAI base URL | `http://localhost:11434/v1` |
| `THINKINGSCRIPT__OPENROUTER__API_KEY` | OpenRouter API key | `sk-or-...` |
| `THINKINGSCRIPT__ANTHROPIC__API_KEY` | Anthropic API key | `sk-ant-...` |
| `THINKINGSCRIPT__BUDGET` | Most tokens one run may spend (`-1` for no limit) | `1000000` |
| `THINKINGSCRIPT__UNATTENDED` | Never prompt; deny what isn't already allowed | `1` |
| `THINKINGSCRIPT__RUNS` | Run transcripts kept per thought (`-1` to record none) | `20` |
| `THINKINGSCRIPT__CACHE` | Cache mode (see below) | `off` |
| `THINKINGSCRIPT_HOME` | Override home directory | `~/.mythinkingscript` |

Note: `THINKINGSCRIPT_HOME` uses a single underscore (it's a path, not a config override).

### 2. Script Frontmatter

See [Frontmatter](#frontmatter) above.

### 3. Home Folder (`~/.thinkingscript/`)

```
~/.thinkingscript/
├── config.json           # Global settings
├── policy.json           # Global default policy
├── agents/
│   ├── openai.json       # OpenAI agent definition
│   ├── chatgpt.json      # ChatGPT plan agent (written by thought login chatgpt)
│   ├── openrouter.json   # OpenRouter agent definition (written by thought login)
│   └── anthropic.json    # Anthropic agent definition
├── chatgpt/              # ChatGPT sign-in: tokens (0600) and this machine's ID
├── bin/                  # Installed thought binaries
├── thoughts/
│   └── <name>/
│       ├── policy.json   # Per-thought policy
│       ├── workspace/    # Per-thought working directory
│       ├── memories/     # Per-thought persistent memories
│       └── runs/         # Transcript of each recent run (JSON lines)
└── cache/<fingerprint>/  # Per-script cache (content-addressed)
    └── fingerprint
```

**`config.json`** — Global defaults:

```json
{
  "version": 1,
  "agent": "openai",
  "max_tokens": 64000,
  "max_iterations": 50,
  "effort": "medium",
  "budget": 1000000
}
```

**`agents/openai.json`** — Agent definition. `api_base` is optional:

```json
{
  "version": 1,
  "provider": "openai",
  "api_key": "sk-...",
  "model": "gpt-6.3-astra"
}
```

**`agents/anthropic.json`**:

```json
{
  "version": 1,
  "provider": "anthropic",
  "api_key": "sk-ant-...",
  "model": "claude-opus-5-5"
}
```

## Tools

The LLM has two tools available:

| Tool | Description |
|------|-------------|
| `write_stdout` | Write text to stdout (the only way to produce output) |
| `run_script` | Execute JavaScript in a sandboxed runtime |

The LLM's text responses go to stderr (debug). Only `write_stdout` produces actual output.

## Sandbox

The `run_script` tool executes JavaScript in a sandboxed [goja](https://github.com/dop251/goja) runtime with these globals:

| Global | Description |
|--------|-------------|
| `fs.readFile`, `fs.writeFile`, `fs.readDir`, etc. | Filesystem access |
| `fs.readBytes(path)`, `fs.writeBytes(path, bytes)` | Binary files, as `Uint8Array` |
| `net.fetch(url, options?)` | HTTP requests (`{binary: true}` for a `Uint8Array` body) |
| `exec.run(program, args?, options?)` | Run an installed program — see below |
| `agent.ask(prompt, {files}?)` | One question to the model, answer returned as a string |
| `agent.resume(context)` | Hand control to the agent |
| `input.prompt(question, options?)` | Ask the user a question |
| `env.get(name)` | Read environment variables |
| `sys.platform()`, `sys.arch()`, `sys.cpus()`, etc. | System info |
| `console.log`, `console.error` | Debug output (to stderr) |
| `process.cwd()`, `process.args`, `process.stdin`, `process.exit(code)` | Process info; `process.stdin` is everything piped into the run |
| `require(path)` | CommonJS module loading |

All JS is synchronous — no async/await/Promises.

That list is the whole standard library, and it is the perimeter: everything a thought does to the outside world goes through one of those calls, and each one that matters is gated by the policy. There is no plugin system. To extend a thought, `require()` a JavaScript module (downloaded with `net.fetch` if need be) or run a program with `exec.run`; either way the same gates apply.

### Running programs

```js
var r = exec.run("git", ["log", "--oneline", "-5"]);
if (r.code !== 0) throw new Error(r.stderr);
```

- **No shell.** `args` is a list and nothing in it is interpreted: no pipes, globs, redirects or `$VARIABLES`.
- **Approved per program.** The first use of each program prompts (`◆ EXEC git`). Approval covers that program with any arguments, so approving an interpreter or a downloader (`sh`, `python`, `curl`) is approving anything it can do, including things the path and network policies would otherwise stop.
- **By name or absolute path.** Approving `git` covers the `git` on your `PATH`, not some other file called git.
- **Bounded.** 60-second timeout by default (`{timeout: ms}`), output capped at 10 MB per stream, `{stdin, cwd}` supported.
- **No model credentials.** Programs inherit your environment minus API keys and `THINKINGSCRIPT_*` settings.

### Asking the model

`agent.ask` sends one question to the same model the thought runs on and returns the answer, without handing over control. It is how a script looks at an image or PDF, and how `memory.js` makes a single judgment call while staying in charge:

```js
var kind = agent.ask("Is this a receipt, an invoice or neither? One word.", {files: ["scan.pdf"]});
```

Files can be images (PNG, JPEG, GIF, WebP), PDFs or text. For any other binary format, read it with `fs.readBytes` and work on the bytes yourself.

## Limits

- **Budget.** One run may spend at most `budget` tokens (default 1,000,000) across every model call it makes. Set it in `config.json` or with `THINKINGSCRIPT__BUDGET`; `-1` removes the limit. A run that hits it stops with an error.
- **Unattended.** `think --unattended script.md` (or `THINKINGSCRIPT__UNATTENDED=1`) never prompts. Anything the policy doesn't already allow is denied, including a thought's declared permissions and `input.prompt`. Use it for cron and CI: approve what the thought needs once, interactively or with `thought policy add`, then run it unattended.

## Transcripts

Every run is recorded as a transcript in the thought's `runs/` folder: one JSON object per line, in the order things happened. It holds the input (arguments, stdin), the `memory.js` code that ran, every call it or the agent's scripts made to `fs`, `net`, `env`, `exec`, `agent`, `input` and `sys` with arguments, result and timing, the agent's notes, its tool calls and their results, what went to stdout, and how the run ended (`by` says whether `memory.js` handled it alone or the agent stepped in, with the tokens spent).

```bash
thought log weather            # latest run
thought log weather 2          # the run before it
thought log weather --list     # files, newest first

# what the last run printed
thought log weather | jq -r 'select(.event=="stdout").text'
```

A transcript is plain text on stdout, so any program can judge a run, including another thought. To have a thought corrected, hand the verdict back with `--resume`: it skips `memory.js` and gives the run to the thought's own agent with your note, and the agent fixes the output and then `memory.js`.

```bash
think --resume "temperatures should be in Celsius" weather.md Berlin
think --resume "$(thought log weather | think critique.md)" weather.md Berlin
```

### Thoughts that run thoughts

There is no test command, because a thought can do the job. `think` and `thought` are programs like any other, so a thought that is allowed to run them can drive other thoughts: run one, compare what it printed, read its transcript, and send it back with `--resume`. [`examples/test.md`](examples/test.md) is a test runner written that way:

```bash
think examples/test.md weather.md weather.cases/
```

Other programs never see your model credentials or thinkingscript settings. `think` and `thought` are the exception, and only the copies installed next to the running binary (a different program named `think` on `PATH` gets nothing). A nested run stays inside the run that started it:

- It can spend only what is left of the outer run's budget, and what it spends counts against it.
- It never prompts if the outer run is unattended.
- It is held to its own thought's policy, not the outer thought's.
- Thoughts nest at most 3 deep.
- `thought policy add` and `rm` refuse to run from inside a thought, so a thought can't grant itself access.

Values read with `env.get` are replaced by `[redacted env NAME]`. Long values are clipped (stdin, stdout and code at 256 KB; call arguments, results and the agent's notes at 8 KB) and binary data is recorded as its size. Each thought keeps its 20 latest runs; set `runs` in `config.json` or `THINKINGSCRIPT__RUNS` to change that. Transcripts contain whatever the run read and printed, so treat the folder like the data itself.

## Policy System

When the LLM wants to access something sensitive, a prompt appears:

```
  ◆ NET  api.github.com

❯ 1 Allow
  2 Deny
```

- **Allow**: persist the decision to the thought's `policy.json`
- **Deny**: reject and save; the LLM adapts and tries another approach
- **Non-interactive**: all sensitive actions are denied by default (safe for CI/pipes)

### Policy Files

Policies are JSON files that control what a thought can access:

```json
{
  "version": 1,
  "paths": {
    "default": "prompt",
    "entries": [
      {"path": "/Users/brad/projects", "mode": "rwd", "approval": "allow"}
    ]
  },
  "env": {
    "default": "prompt",
    "entries": [
      {"name": "HOME", "approval": "allow"},
      {"name": "AWS_*", "approval": "deny"}
    ]
  },
  "net": {
    "hosts": {
      "default": "prompt",
      "entries": [
        {"host": "*.github.com", "approval": "allow"}
      ]
    },
    "listen": {
      "default": "deny",
      "entries": []
    }
  },
  "exec": {
    "default": "prompt",
    "entries": [
      {"command": "git", "approval": "allow"}
    ]
  }
}
```

**Path modes:** `r` (read/list), `w` (write), `d` (delete). Combined like chmod: `rwd` for full access.

**Wildcards:** Env names support suffix wildcards (`AWS_*`). Hosts support prefix wildcards (`*.github.com`).

### Default Permissions

On first run, a thought automatically gets:
- **Workspace** (`~/.thinkingscript/thoughts/<name>/workspace/`): `rwd`
- **Memories** (`~/.thinkingscript/thoughts/<name>/memories/`): `rwd`
- **CWD**: `r` (read-only)

### Managing Policies

```bash
# List policy for a thought
thought policy ls weather

# Add entries
thought policy add path weather /Users/brad/data --mode rwd
thought policy add env weather HOME
thought policy add host weather "*.github.com"
thought policy add exec weather git

# Remove entries
thought policy rm path weather /Users/brad/data
thought policy rm env weather HOME
thought policy rm host weather "*.github.com"

# List global policy
thought policy ls
```

## Cache Modes

Controls how per-script cache is managed between runs. Caches are automatically invalidated when either the script content or the `think` binary changes.

| Mode | Description |
|------|-------------|
| `persist` (default) | Cache survives between runs |
| `ephemeral` | Cache works during the run but is wiped on exit |
| `off` | No cache at all |

```bash
THINKINGSCRIPT__CACHE=off think examples/weather.md "NYC"
```

## Cache Management

```bash
# Print cache directory for a script
thought cache ./hello.thought

# Clear cache for a specific script
thought cache --clear ./hello.thought

# Clear all caches
thought cache --clear-all
```

## Piping

stdout is sacred — only `write_stdout` tool output goes there. Scripts compose naturally with Unix pipes:

```bash
# Pipe data through an AI script
cat data.csv | ./summarize.thought > summary.txt

# Chain scripts
./generate-report.thought | ./format-output.thought
```

## Examples

### Hello World

```
#!/usr/bin/env think
Print "hello world" and exit
```

### Fetch Weather

```
#!/usr/bin/env think
Fetch the current weather for the city provided as an argument.
Print a brief summary including temperature and conditions.
```

```bash
./weather.thought "San Francisco"
```

### Process JSON

```
#!/usr/bin/env think
Read stdin as JSON, extract all "name" fields, and print them one per line.
```

```bash
cat users.json | ./extract-names.thought
```

### File Operations

```
#!/usr/bin/env think
List all .go files in the current directory, count them,
and print "Found N Go files" where N is the count.
```

## Building Standalone Binaries

```bash
# Build a thought into a standalone binary
thought build weather.thought -o weather

# Install to ~/.thinkingscript/bin/
thought install weather.thought
```

## Managing Installed Thoughts

```bash
# List all installed thoughts
thought ls

# Show details about a thought
thought info weather

# Run an installed thought
thought run weather "San Francisco"

# Get the path to a thought binary (for scripting)
thought bin weather

# Remove a thought (keeps data)
thought rm weather

# Remove a thought and its data
thought rm --force weather
```
