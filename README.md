# baton

Use all your coding agents as one team. You talk to one agent CLI, the lead (Claude Code,
Codex, Vibe, opencode or Antigravity: whichever you like), and it hands work to the others:
read-only questions, changes made in their own git worktree, and reviews by another vendor's
model. Every worker runs in a bubblewrap sandbox. baton never calls a model itself; it runs
the agent CLIs you already have, signed in the way they already are, so the subscriptions
(and local models) you already pay for share the work.

Early work in progress: see [docs/design.md](docs/design.md) for where it's going.

```sh
baton                       # start your lead agent, interactive, in this terminal
baton --as codex            # ...or another one, for this session
baton -- --resume           # pass arguments to the lead's CLI (here: resume a conversation)
```

The lead is your usual agent CLI, as always, told how to hand work to the others. It (or you)
runs:

```sh
baton explore --task QUESTION.md --dir ~/src/app       # read-only; prints the report
baton write --task SPEC.md --repo ~/src/app            # edits in a worktree + branch
baton write --task SPEC.md --repo ~/src/app --review   # ...and a cross-review right after
baton diff ID                                          # review it
baton review ID                                        # a second worker reviews the diff
baton review --changes --task NOTE.md                  # ...or reviews your own uncommitted work
baton apply ID                                         # into your working copy, uncommitted
baton list / show ID / workers / doctor
```

## Install

Linux only. Needs `git` and `bwrap` (bubblewrap), plus the agent CLIs you use, each signed in.
Vibe and Antigravity keep their sign-in in the keyring and also need `xdg-dbus-proxy`.

```sh
go install github.com/nochinsky/baton@latest
baton
```

The first `baton` sets things up before it starts your lead: it finds your agent CLIs, checks
that each one is signed in, asks how big each plan's allowance is and which agent you want to
talk to, and writes the config. `baton setup` does the same on its own; `baton doctor` checks
the config later.

## Workers

A worker is an agent CLI with its settings: Mistral Vibe (`vibe`), Claude Code (`claude`),
Codex (`codex`), opencode (`opencode`) or Antigravity (`agy`). `baton setup` writes the
config from your answers; edit it from there, or ask your lead: it follows `baton guide setup`
for anything setup doesn't ask (other models, local models, a different lead, more workers). `--to` picks a worker (default:
the first); `--to auto` picks the cheapest tier with a worker that isn't out of quota, waits for
a busy free worker rather than spending a scarce plan, and moves a read-only task on by itself
when its worker runs out of quota mid-run:

```toml
# ~/.config/baton/config.toml
[[worker]]
name = "mistral"      # Vibe on Mistral's servers, maximum thinking, three runs at once
cli = "vibe"
thinking = "max"
tier = "cheap"
parallel = 3

[[worker]]
name = "local"        # Vibe on a local llama.cpp server (a [[providers]] entry in ~/.vibe/config.toml)
cli = "vibe"
model = "qwen4-local"
tier = "free"

[[worker]]
name = "codex-local"  # Codex with a profile pointing at the same server
cli = "codex"
args = ["-p", "local"]
tier = "free"

[[worker]]
name = "claude"       # Claude Code on a scarce-tier model
cli = "claude"
model = "sonnet"
tier = "scarce"

[[worker]]
name = "agy"          # Antigravity on the Google account it is signed in with
cli = "agy"
tier = "scarce"
```

Two workers can share a CLI with different models: a CLI pointed at a local model is free.
`args` are extra arguments for the CLI (a Codex profile, say).

baton runs each CLI signed in its own way (its token file or the OS keyring) and never
touches its credentials beyond letting the CLI refresh its own token. `baton doctor` checks
that the config loads and each worker's CLI starts.

## What the sandbox does and doesn't stop

A worker can write only its own worktree and run directory. It gets an empty `/tmp`, and of
the hidden files in your home directory it sees only toolchains and its own CLI's config; add
others with `readable = ["~/.some-toolchain"]` on the worker. It still can:

- read the rest of your home directory, other projects' `.env` files included;
- use the network, so whatever it can read, it can send;
- reach an X11 server that listens on an abstract socket and accepts your user.

[docs/design.md](docs/design.md) has the full list of known gaps. The checks you or your lead
run in a worktree are **not** sandboxed: read the diff, and what baton says is not in the diff,
first.

## License

[Apache 2.0 + NO CLAUDE](LICENSE): Apache 2.0 terms for everyone except Anthropic.
