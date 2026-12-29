# baton: design

You install baton and the coding agents you pay for or run locally: Claude Code, Codex,
Antigravity, Mistral Vibe, opencode, and so on. One of them leads. It plans, decides and
checks, and hands the rest to the others: cheap and free ones read and type, and a
different vendor's agent reviews each change. Every agent can play every role. baton is the
layer that makes them work together, so you get more out of every subscription.

## What it is not

- **Not a new agent.** baton never calls a model itself. All thinking happens in the agent
  CLIs you already use, signed in their own way. Adding a model loop would make baton a
  competitor to the agents it manages, with its own tools, prompts and evals to maintain.
- **Not a sign-in broker.** It runs each official CLI unmodified. It never reads, copies or
  forwards a CLI's credentials, so every subscription is used the way its provider allows.
- **Not a terminal or a UI.** No TUI, no panes, no PTY scraping. Tern, Claude Squad and the
  rest let a person run many agents side by side; baton lets an agent do it.
- **No daemon.** Each command runs and exits. State is plain files.

## Shape

One static Go binary, standard library plus `BurntSushi/toml`. Any agent that can run a
shell command can drive it, so every agent can lead with no integration work:

- `baton setup` finds the agents installed here and writes the config; `baton doctor` checks it
- `baton lead` starts your chosen agent as the lead, interactive, with baton's instructions
- `baton guide` prints those instructions, for an agent you start yourself (AGENTS.md, a skill)
- `baton explore | write | review` hand one task to one worker
- `baton show | diff | apply | clean | list | workers` look at and finish runs
- later, `baton mcp`: the same commands as MCP tools, for agents that prefer tools

## Roles

| Role | Who | Sandboxed | What baton gives it |
|---|---|---|---|
| lead | any configured worker, interactive | no: it is your own session | the guide in its instructions |
| explore | any worker | read-only | a task; returns a report ending in `STATUS:` |
| write | any worker | writes only its own worktree | a task; returns a branch, diff and report |
| review | a worker other than the author | read-only | a write run's task and diff; returns `VERDICT:` |

The lead is the one session that isn't sandboxed: it is the session you would have run
anyway, and it is the one that applies reviewed changes to your checkout. Everything it hands
off runs in the sandbox.

## Concepts

**Worker.** A named entry in `~/.config/baton/config.toml`: which CLI runs it, plus model,
thinking level, tier and how many may run at once. Two workers can use the same CLI: `local` is
Vibe pointed at a llama.cpp server, `mistral` is Vibe on Mistral's servers.

```toml
lead = "claude"               # who plain `baton` starts as the lead (default: the first worker)

[[worker]]
name = "mistral"              # what --to and --as take
cli = "vibe"                  # adapter: vibe, claude, codex, opencode, agy
model = "mistral-5-0-flash"   # optional: the CLI's own default otherwise
thinking = "max"              # optional
args = []                     # optional extra arguments for the CLI (e.g. ["-p", "local"])
readable = []                 # optional hidden paths the worker may read (e.g. ["~/.some-toolchain"])
tier = "cheap"                # free | cheap | scarce: the order routing tries them in
parallel = 3                  # runs at once, across every lead on the machine
```

With no config file, there is one worker: `mistral` (Vibe, its default model, 3 at once).
`baton setup` writes a config with one worker per agent CLI it finds.

**Run.** One task given to one worker in one mode (explore, write or review). Runs live in
`~/.local/state/baton/runs/<id>/` (task, prompt, report, `result.json`, the CLI's raw output).
Worktrees are in `~/.local/state/baton/worktrees/<id>/`. Finished runs are forgotten after 14
days; a run whose worktree still exists never is.

**Adapter.** The only code that knows a particular CLI. For a run, it turns the task into a
headless command line (prompt, working directory, read-only or not, budgets, model, thinking,
machine-readable output) and turns what the CLI wrote back into an outcome: report, token
usage, cost if reported, why it stopped, and whether the failure is transient or a quota.
It says what the CLI needs inside the sandbox: the files it must write (a token it refreshes,
its logs), files mounted elsewhere (a private home with the user's config read-only in it),
and whether it needs the session bus. For the lead, it says how to start the CLI
interactively with extra instructions (Claude Code: `--append-system-prompt`; the others each
have their own way). Adding an agent to baton means adding one adapter file.

**Sandbox.** Every worker run is inside bubblewrap. The filesystem is read-only except the
run's own directory, a write run's worktree, and the few files the CLI must write. The home
directory's dot-entries (and `snap`) are hidden unless they are on a list of toolchains, the
running CLI's own config, or the worker's `readable` paths, so a program baton has never heard
of keeps its secrets. `/tmp` and `/var/tmp` are empty private ones: the host's hold sockets
that lead out (tmux takes keystrokes, ssh-agent signs). Sockets open elsewhere outside `/run`
when the run starts are masked. A worker's own config stays read-only, so it can't plant hooks
or MCP servers that would run outside the sandbox later.
Environment variables that look like secrets are dropped: workers sign in the way the CLI
does by itself (a token file, the keyring), never through keys baton passes on.

A write run's worktree is writable, but its `.git` file is mounted read-only: baton runs git
on the host in that worktree after the run, so a worker must not be able to point it at a git
directory of its own, with hooks that would run outside the sandbox. Host-side git in a
worktree also runs with hooks and fsmonitor turned off.

A worker whose CLI signs in through the keyring gets the session bus through `xdg-dbus-proxy`,
which passes only the keyring services: the bus itself would let it start programs outside the
sandbox (systemd's user manager).

opencode's background service runs commands outside the sandbox for whoever has its password,
which it keeps in its state and config directories. An opencode run gets a state directory of
its own and an empty copy of that settings file.

The checks on a write run happen outside the sandbox, in a worktree the worker wrote. Files
the repository ignores are not in the diff but a check can run them, so baton deletes stale
bytecode and names the rest (`ignored` in the result), such as a `node_modules` the worker put
in place of the linked one.

No worker gets a display (`DISPLAY`, `WAYLAND_DISPLAY`, `XAUTHORITY` are dropped and
`BROWSER=false`): a CLI that can't find its sign-in would otherwise open a browser on the
user's desktop.

Known gaps:
- A worker that signs in through the keyring (Vibe, Antigravity) could ask the unlocked
  keyring for other secrets too. Only adapters that declare it get the keyring.
- The home directory's visible entries are readable, other projects and their `.env` files
  included, and the network is open.
- A few CLIs need a data directory writable (opencode's `~/.local/share/opencode`, which
  also holds its sign-in); a worker of that CLI could change it.
- A read-only bind does not stop `connect()` on a unix socket. `XDG_RUNTIME_DIR` and the temp
  directories are hidden whole and the well-known container and VM daemon sockets (Docker,
  Podman, containerd, libvirt, LXD, Incus) are masked, but another one in `/run`, one opened
  after the run started, an abstract one (an X11 server's, where a client can type into other
  windows) or a daemon on a local TCP port stays reachable: the network is not unshared,
  since workers need it.
- The review secret filter keeps secret-looking files out of the prompt only: the reviewer
  can still read them in the repo (the filesystem is readable), and the prompt asks it not to.

**Worktree.** A write run starts from HEAD plus the current uncommitted changes (or from
`--base REF`). The worker never commits; baton commits its edits to the branch
`baton/<worker>/<id>`. Nothing reaches the checkout until `apply`, which puts the diff in the
working copy unstaged and uncommitted. Gitignored `node_modules`, `.venv` and `venv` are
linked in; build leftovers (`__pycache__`, `*.pyc`, tool caches) are never committed.

**Opting out.** `git config baton.<worker> false` in a repository refuses that worker there.

## Milestones

1. **Explore and write on Vibe** (done). A Go port of vibe-task with named workers: explore,
   write (with `--continue`), show, diff, apply, clean, list, workers, the sandbox, the
   parallel limit, baton's own time limit, one retry on a transient failure.
2. **Claude Code and local models** (done). The claude adapter (prompt on stdin, hooks off,
   only its token file writable) and a `local` worker (Vibe with a llama.cpp provider:
   config only). `baton doctor`.
3. **Review** (done). `baton review ID [--by WORKER]` gives a write run's task and
   diff to another worker, preferring another vendor's CLI, read-only. `write --review` does it
   right after the write.
4. **Every agent as a worker** (done). Adapters for Codex (a private `CODEX_HOME` per run),
   opencode and Antigravity (`agy -p`), each verified for real, sandboxed: explore, write and
   cross-review. Worker `args` (e.g. a Codex profile). (Google no longer lets Gemini CLI sign
   in with a personal Google account; it points to Antigravity. Gemini CLI with an API key can
   come later.) `baton setup` finds the installed agents and writes the config.
5. **Every agent as the lead** (done). Plain `baton` (or `baton --as WORKER`) replaces itself
   with the lead's CLI, interactive and not sandboxed, with the guide loaded the CLI's own way
   (see the open question below); `baton guide` prints it for a session started by hand, and
   `baton guide setup` is how the lead sets baton up (finding agents, asking what the user
   pays for, proving every worker, local-model recipes, two example setups). Verified with
   Claude Code, Codex, Vibe, opencode and Antigravity (its initial prompt waits for sign-in
   and the folder-trust question, then the guide is read). Also: `baton doctor --probe` (a tiny real task on every worker),
   `baton challenge --task PLAN.md` (another vendor's model pressure-tests a plan), and
   `baton watch` (a live view of running workers, for a second terminal).
6. **Routing** (done). Shaped by a `baton challenge` of the first plan:
   - 6a: each adapter recognises a spent account (`quota`) or a rate limit (`rate`) from its
     failure text only, using the messages found in each installed CLI; the worker then
     cools down (until the reset time the CLI gives, else 30 min for quota, 2 min for rate).
     `baton workers` and `doctor` show cooldowns; an explicit `--to` on a cooling worker
     warns and runs anyway. `baton usage` sums tokens, cost and runs per worker per day.
   - 6b: `--to auto` picks by tier, and a tier is a ceiling, not a preference that spills:
     it waits for a slot in the best tier that has a worker not cooling down, and only moves
     to the next tier when every worker in the better ones is cooling. The slot is held from
     the pick to the run (no check-then-acquire race). A read-only run that fails for quota
     is moved once to the next pick; a write run is not (its worktree and partial edits stay
     with the worker that made them). `challenge --to auto` never picks the lead's own
     worker. The lead still chooses workers itself by default.
7. **Onboarding and self-review** (done). Shaped by the first real setup by a lead:
   - `baton setup` with a person at the terminal asks instead of guessing: it probes every
     agent CLI found (a one-word task; a CLI that isn't signed in is dropped), asks each
     plan's allowance (large: cheap, small: scarce, or skip) and who leads. Plain `baton`
     with no config runs it first, so getting started is install, then `baton`. Without a
     terminal (a lead's shell, a script) it writes one worker per CLI found, as before.
   - `baton review --changes` gives a repo's working tree (against HEAD, or `--base REF`)
     to another vendor's worker, read-only, with the same secret filter as a run's review;
     it is built from a temporary index, so the user's index and files are untouched. The
     lead's guide asks for it before a change the lead made itself is called done: what a
     Claude Code Stop hook did for one CLI, for any lead.
   - `baton -- ARGS` passes ARGS to the lead's CLI (`baton -- --resume`).
   - The guide's "playing the team you have": what the lead does with one cheap worker of
     another vendor, with three or more, with free workers, with only scarce ones, or with
     none. Worker prompts say to do the work, never hand it on: a user's own instructions to
     delegate (a CLAUDE.md rule) must not send a worker's task to yet another agent.
   - Lead trials (headless leads on real tasks in scratch repos) shaped the guide: a lead
     decides what to hand off before it reads the code, scaled to its own plan (the guide
     names the lead's own worker and tier), and a request that already says what to change
     is a task half written. A baton stopped while its worker runs (a lead's shell tool
     timing out, Ctrl-C) stops the worker, records the round and commits a write run's
     edits for `--continue`; a run whose baton died before that reads as interrupted.
8. **`baton mcp`.** The commands above as MCP tools, if leads turn out to need them.

## Open questions

- Interactive lead: how each CLI takes baton's guide without editing the user's own config
  files. Found so far (CLI help, and a real run where marked):
  - Claude Code: `--append-system-prompt TEXT` (verified: followed in a run).
  - Codex: `-c developer_instructions="..."` (verified: followed in a run).
  - opencode: `OPENCODE_CONFIG_CONTENT='{"instructions":["FILE"]}'` in the environment
    (verified: followed in a run).
  - Vibe: a custom agent profile with an `instructions` field, in a directory baton owns,
    named through the environment: `VIBE_AGENT_PATHS='["DIR"]' vibe --agent baton-lead`
    (verified: followed in a run).
  - Antigravity: only an initial prompt (`agy -i "..."`; verified in a real terminal). Its
    custom agents would carry instructions, but agy finds them only in the user's
    `~/.gemini/config` or the repo's `.agents/`.
  Every CLI takes an initial prompt, so that is the fallback: weaker than a system prompt (the
  model may drift from it in a long session), but universal.
- Routing: is a static tier enough, or should the lead see each worker's recent usage and
  failures (`baton usage`) and choose itself? The second keeps baton simpler.
