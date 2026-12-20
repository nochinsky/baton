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
baton apply ID                                         # into your working copy, uncommitted
```

Linux only. Needs `git` and `bwrap` (bubblewrap), plus the worker CLIs you use.

## License

[Apache 2.0 + NO CLAUDE](LICENSE): Apache 2.0 terms for everyone except Anthropic.
