# baton: design

A coordinating agent (Claude Code today, anything tomorrow) hands work to other agent CLIs:
cheap ones read and type, a different one reviews, and the scarce, expensive one decides.
`vibe-task` already does this for one worker (Mistral Vibe). baton is that, for any worker.

## What it is not

- **Not a terminal or a UI.** No TUI, no panes, no PTY scraping. Tern, Claude Squad and the
  rest already let a person run many agents side by side; baton is for an agent to do it.
- **Not an agent.** baton never calls a model itself. Every bit of thinking happens in a worker
  CLI or in the coordinator.
- **Not a sign-in broker.** It runs each official CLI unmodified, signed in the CLI's own way.
  It never reads, copies or forwards a CLI's credentials.
- **No daemon.** Each command runs and exits. State is plain files.

## Shape

One static Go binary, standard library plus `BurntSushi/toml`. Two ways in, one core:

- the command line: `baton explore | write | review | show | diff | apply | clean | list | workers`
- `baton mcp`: the same commands as MCP tools over stdio, so any harness can coordinate.

## Concepts

**Worker.** A named entry in `~/.config/baton/config.toml`: which CLI runs it, plus model,
thinking level, tier and how many may run at once. Two workers can use the same CLI: `local` is
Vibe pointed at the llama.cpp server, `mistral` is Vibe on Mistral's servers.

```toml
[[worker]]
name = "mistral"              # what --to takes
cli = "vibe"                  # adapter: vibe; later claude, codex, gemini, opencode
model = "mistral-5-0-flash"   # optional: the CLI's own default otherwise
thinking = "max"              # optional
tier = "cheap"                # free | cheap | scarce: the order routing tries them in
parallel = 3                  # runs at once, across every coordinator on the machine
```

With no config file, there is one worker: `mistral` (Vibe, its default model, 3 at once).

**Run.** One task given to one worker, in one of three modes:

| Mode | Worker may | Result |
|---|---|---|
| explore | read anything, write nothing | a report ending in `STATUS: done / partial / blocked` |
| write | write only its own git worktree | a branch `baton/<worker>/<id>` and its diff, plus a report |
| review | read the diff of a write run (milestone 3) | `VERDICT: ship / fix-first / rethink` and findings |

Runs live in `~/.local/state/baton/runs/<id>/` (task, prompt, report, `result.json`, the CLI's
raw output). Worktrees are in `~/.local/state/baton/worktrees/<id>/`. Finished runs are
forgotten after 14 days; a run whose worktree still exists never is.

**Adapter.** The only code that knows a particular CLI. It turns a run into a command line
(prompt file, working directory, read-only or not, turn/token/time budgets, model, thinking,
machine-readable output) and turns what the CLI wrote back into an outcome: report, token
usage, cost if the CLI reports it, why it stopped, and whether it failed for quota reasons.
It also says what the CLI needs inside the sandbox: its own state directories and the
environment variables it signs in with.

**Sandbox.** Every run is inside bubblewrap. The filesystem is read-only except the run's own
directory, a write run's worktree, and the worker CLI's own state. SSH and GPG keys, other
tools' credentials and browser profiles are hidden. Environment variables that look like
secrets are dropped, except the ones the worker's own adapter asks for.

**Worktree.** As in vibe-task. A write run starts from HEAD plus the current uncommitted
changes (or from `--base REF`). The worker never commits; baton commits its edits to the run's
branch. Nothing reaches the user's checkout until `apply`, which puts the diff in the working
copy unstaged and uncommitted. Gitignored `node_modules`, `.venv` and `venv` are linked in.

**Opting out.** `git config baton.<worker> false` in a repository refuses that worker there.

## Milestones

1. **vibe-task in Go** (done). The vibe adapter, explore, write (with `--continue`), show,
   diff, apply, clean, list, workers, the sandbox and the parallel limit. Then the
   mistral-delegate skill calls baton, and vibe-task and vibe-readonly are retired.
2. **More workers** (done). A claude adapter (`claude -p --output-format json`, prompt on
   stdin, hooks off, only its credentials file writable) and the `local` worker (Vibe with a
   llama.cpp provider: config only). `baton doctor` checks that each worker's CLI starts.
3. **Review.** `baton review ID [--by WORKER]` gives a write run's task and diff to a worker
   other than its author, read-only. `write --review` does it automatically after the write.
   The Claude Stop-hook review (mistral-autoreview) then becomes a thin caller of baton.
4. **Routing.** `--to auto` takes the first worker by tier (free, then cheap, then scarce) that
   allows the mode, has a free slot and isn't cooling down. A run that fails for quota or a rate
   limit puts its worker in a cooldown, and the task is retried on the next one. `baton usage`
   sums tokens and cost per worker per day from the runs.
5. **`baton mcp`.** The commands above as MCP tools.
6. **codex, gemini and opencode adapters**, once they're installed here.

## Open questions

- Is `baton mcp` worth doing before routing? With a skill, Claude Code drives the CLI fine.
- Should Claude be a worker at all, or only ever the coordinator?
