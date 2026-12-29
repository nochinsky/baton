# baton: setting it up

Read this when the user asks you to set up baton, add or remove a worker, change who leads,
or point an agent at a local model. You can do all of it; the user should only have to
answer questions you can't answer yourself.

## The rule that matters

- **baton's own config is yours to edit**: `config.toml` in baton's config directory (the
  first line of `baton doctor` shows the path). Back it up first to a new, dated name, never
  over an earlier backup: `cp -n config.toml config.toml.bak-$(date +%Y%m%d-%H%M%S)`.
- **Another CLI's own config is not**: `~/.codex/`, `~/.vibe/`, `~/.config/opencode/`,
  `~/.claude/`, `~/.gemini/`. Those can run code (hooks, MCP servers, credential commands).
  Show the user the exact change and get a yes before writing it. Never touch their
  sign-in files.
- Never print, copy or move an API key. Configs refer to a key file or the keyring.

## 1. Find out what is there

```sh
baton doctor            # config, git, bubblewrap, each worker's CLI
baton workers           # the configured workers
command -v claude codex vibe opencode agy
```

No config yet? `baton setup` from your shell (no terminal, so no questions) writes one with
a worker per CLI found and guessed tiers; replace the guesses with the user's answers below.
A config the user made with `baton setup` in their own terminal already has their answers
on plans and the lead: don't ask those again, change only what they ask for.

Also check for a local model server if the user mentions one (or if one answers):
`curl -s http://127.0.0.1:8080/v1/models` (llama.cpp's default port; ask for the address).

## 2. Ask only what you can't find out

- Which subscriptions they pay for, and how much room each usually has. This decides the
  tiers: `free` (a local model), `cheap` (a large allowance they rarely run out of),
  `scarce` (a small or expensive one).
- Who should lead: the agent they like to talk to, usually their strongest model.
- For a local server: its address, the model id, where its key file is (if it has one),
  its context size.

## 3. Write the config

```toml
lead = "claude"              # who plain `baton` starts (default: the first worker)

[[worker]]
name = "mistral"             # what --to, --by and --as take; [a-z0-9-]+
cli = "vibe"                 # vibe, claude, codex, opencode, agy
model = "..."                # optional: the CLI's own default otherwise
thinking = "high"            # optional; "off" means no thinking flag
args = ["-p", "local"]       # optional extra arguments for the CLI (e.g. a Codex profile)
tier = "cheap"               # free | cheap | scarce
parallel = 3                 # runs at once, machine-wide
```

Guidelines:
- One worker per way of running a CLI: the same CLI can appear twice, e.g. Vibe on Mistral's
  servers (`cheap`) and Vibe on a local model (`free`).
- `parallel`: 1 for a local model on one GPU; 2–3 for a subscription.
- Put the worker you hand most work to first: it is the default `--to`.
- The lead is also a worker entry: it can be handed reviews from the others.

## 4. Prove every worker

For each worker, a tiny real task:

```sh
printf '# Ping\n\nReply with the word OK.\n' > /tmp/ping.md
baton explore --to NAME --task /tmp/ping.md --dir "$(mktemp -d)"
```

`status: done` and a report saying OK means it works. Otherwise read the error:

| Error looks like | What to do |
|---|---|
| not logged in / sign in / 401 | the user runs that CLI once by hand and signs in; then retry |
| keyring has not answered / timeout | transient; retry once |
| model not found / unavailable | check the model name with the CLI's own model list |
| command not found | the CLI isn't installed or not on PATH |
| needs xdg-dbus-proxy | the user installs that package (Vibe and Antigravity sign in through the keyring) |
| a file in the home directory not found that is there | the sandbox hides it: add it to the worker's `readable = ["~/.some-dir"]` if it holds no secrets |
| quota / rate limit / 429 | the account is spent for now: keep the worker, say so |

Remove a worker that can't be made to work, and tell the user why.

## 5. Report

Show the final `baton workers` table, who leads, and anything the user must do (sign in
somewhere, approve a config change).

## Local models

baton runs whatever model the CLI is configured for, so a local model is a CLI setting plus a
worker entry. The server must speak the OpenAI API (llama.cpp's `llama-server`, vLLM and
others do). In the snippets, replace URL, MODEL_ID, CONTEXT, COMPACT and KEY_FILE. These edit the
CLI's own config: show them to the user first.

**Vibe** (`~/.vibe/config.toml`, append):
```toml
[[providers]]
name = "local"
api_base = "URL"                     # e.g. http://127.0.0.1:8080/v1
api_style = "openai"
credential_command = ["head", "-1", "KEY_FILE"]   # omit if the server has no key

[[models]]
name = "MODEL_ID"
provider = "local"
alias = "local-model"
max_context_length = CONTEXT
auto_compact_threshold = COMPACT     # about 3/4 of CONTEXT: compact before the model degrades
```
Worker: `cli = "vibe"`, `model = "local-model"`, `tier = "free"`, `parallel = 1`.

**Codex** (`~/.codex/config.toml`, append the provider; profiles live in their own file):
```toml
[model_providers.local]
name = "local model"
base_url = "URL"
wire_api = "responses"               # the server must support /v1/responses (llama.cpp does)

[model_providers.local.auth]         # omit if the server has no key
command = "head"
args = ["-1", "KEY_FILE"]
```
and `~/.codex/local.config.toml`:
```toml
model_provider = "local"
model = "MODEL_ID"
model_context_window = CONTEXT
model_auto_compact_token_limit = COMPACT   # about 3/4 of CONTEXT
```
Worker: `cli = "codex"`, `args = ["-p", "local"]`, `tier = "free"`, `parallel = 1`.

**opencode** (`~/.config/opencode/opencode.json`, add under `provider`):
```json
"local": {
  "npm": "@ai-sdk/openai-compatible",
  "name": "local model",
  "options": { "baseURL": "URL", "apiKey": "{file:KEY_FILE}" },
  "models": { "MODEL_ID": { "limit": { "context": CONTEXT, "output": 32768 } } }
}
```
Worker: `cli = "opencode"`, `model = "local/MODEL_ID"`, `tier = "free"`, `parallel = 1`.

Several workers on one local server all share its GPU: keep their total `parallel` at what
the server can run at once (usually 1).

## Two example setups

Take ideas from these; mix them.

**A. Subscription stacker.** Several paid plans, no local model. The strongest model leads;
the plan with the most room does the bulk work; the others review, so a second vendor checks
every change.
```toml
lead = "claude"

[[worker]]
name = "mistral"        # large allowance: most explore and write work
cli = "vibe"
thinking = "high"
tier = "cheap"
parallel = 3

[[worker]]
name = "codex"          # reviews and second opinions
cli = "codex"
tier = "scarce"
parallel = 2

[[worker]]
name = "claude"         # the lead; also reviews the others' work
cli = "claude"
tier = "scarce"
parallel = 2
```

**B. Local-first.** A local model server does the grunt work for free; paid plans lead and
review only.
```toml
lead = "codex"

[[worker]]
name = "local"          # bulk reading, mechanical edits, tests: free
cli = "opencode"
model = "local/MODEL_ID"
tier = "free"
parallel = 1

[[worker]]
name = "codex"          # the lead
cli = "codex"
tier = "scarce"
parallel = 2

[[worker]]
name = "agy"            # reviews the local model's work, another vendor
cli = "agy"
tier = "scarce"
parallel = 1
```

In both: hand work to the first worker by default, use `--review` (or `baton review`) on
anything that matters, and keep the scarce plans for what needs them.

## Changing who leads

`lead = "NAME"` in the config for good; `baton --as NAME` for one session. The new lead
reads the same guide.
