# baton

Hand work from one coding agent to others. A coordinating agent (Claude Code, say) gives a
task to a worker CLI (Mistral Vibe, a local model, another vendor's agent): a read-only
question, or a change made in its own git worktree for the coordinator to review and apply.
Every worker runs in a bubblewrap sandbox.

Early work in progress: see [docs/design.md](docs/design.md) for where it's going.

```sh
baton explore --task QUESTION.md --dir ~/src/app       # read-only; prints the report
baton write --task SPEC.md --repo ~/src/app            # edits in a worktree + branch
baton diff ID                                          # review it
baton review ID                                        # a second worker reviews the diff
baton apply ID                                         # into your working copy, uncommitted
```

Linux only. Needs `git` and `bwrap` (bubblewrap), plus the worker CLIs you use.

## Workers

Workers are named in `~/.config/baton/config.toml`; `--to` picks one (default: the first):

```toml
# ~/.config/baton/config.toml
[[worker]]
name = "local"        # Vibe on a local llama.cpp server (a [[providers]] entry in ~/.vibe/config.toml)
cli = "vibe"
model = "qwen4-local"
tier = "free"

[[worker]]
name = "mistral"
cli = "vibe"
thinking = "max"
parallel = 3

[[worker]]
name = "claude"
cli = "claude"
model = "sonnet"
tier = "scarce"
```

`local` is Vibe pointed at a local llama.cpp server, so it runs for free (tier `free`).
`mistral` is Vibe on Mistral's servers with maximum thinking, three runs at once.
`claude` is Claude Code on a scarce-tier model.

baton runs each CLI signed in its own way and never touches its credentials beyond letting
the CLI refresh its own token file. `baton doctor` checks that the config loads and each
worker's CLI starts.

## License

[Apache 2.0 + NO CLAUDE](LICENSE): Apache 2.0 terms for everyone except Anthropic.
