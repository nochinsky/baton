# AGENTS.md

Guidance for coding agents (Claude Code, Codex, Vibe, …) working on baton.

## What this is

A command line that lets one coding agent hand tasks to other agent CLIs (Mistral Vibe first),
each run in a bubblewrap sandbox, write tasks in their own git worktree and branch. One static
Go binary. Read `README.md` and `docs/design.md` first.

## Commands

```sh
go test ./...                 # unit tests; must pass with no network, no bwrap, no worker CLI
go test -race ./...           # as CI will run them
go vet ./... && gofmt -l .    # must print nothing
go run . list                 # run the checkout
```

Linux only.

## Rules

- **Standard library only**, plus `github.com/BurntSushi/toml`. No other dependencies.
- **Keep it small and simple.** Prefer deleting code to adding options. No new subcommand or
  flag without a clear need.
- **baton never calls a model.** All model work happens in a worker CLI. Never read, copy or
  forward a worker CLI's credentials; run the official CLI unmodified.
- **Every worker runs in the sandbox** (`internal/sandbox`). Never add a way to skip it outside
  tests.
- **Only adapters know a CLI.** Anything specific to Vibe (flags, exit codes, export format)
  lives in its adapter.
- **State is plain files** under the state directory. Changing a file format needs
  backward-compatible reading of the old one.
- **Tests:** a unit test for every logic change. Tests use `t.TempDir()` for state and
  repositories, never the real state directory, and a fake worker (the test binary plays the
  CLI) instead of a real one.
- Commits: no secrets, no personal paths in tracked files.
