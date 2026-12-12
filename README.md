<div align="center">
  <img src="docs/assets/acorn-logo.png" alt="Acorn" width="200">

  <h1>Acorn</h1>

  <p><strong>The agent kernel of Oak, a desktop app for coding threads.</strong></p>

  <a href="https://github.com/ycvk/acorn/actions/workflows/ci.yml"><img src="https://github.com/ycvk/acorn/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue.svg" alt="License: Apache-2.0"></a>
</div>

Acorn is a Go module that runs agents for one person. Each run is one [Eino](https://github.com/cloudwego/eino) `ChatModelAgent` with checkpoints, so a run that stops for the owner's approval continues after a restart. Around it sit approval rules and action review, sub-runs, tools, skills, MCP providers, three model protocols, sourced memory, a scheduler for appointments and watches, and a knowledge base. Everything is stored in one SQLite file.

Acorn is being reshaped into the kernel of Oak, a macOS app where each thread works in its own git worktree. [ADR 0021](docs/adr/0021-oak-desktop-and-acorn-kernel.md) records the direction and its phases. Oak's window, in `internal/oak/ui` and started by `cmd/oak`, calls the services in `api` and `internal/oak/api` in process; `acorn run` runs one conversation turn from the terminal.

## Build and run

Prerequisites: Go 1.27, `golangci-lint` and `goimports`; Oak needs macOS 13 or later.

```bash
make oak-dev                                 # run Oak, rebuilt as its code changes
make oak-build                               # cmd/oak/dist/darwin-arm64/Oak.app
make build                                   # bin/acorn
./bin/acorn init -c configs/acorn.local.yaml
./bin/acorn doctor -c configs/acorn.local.yaml
./bin/acorn run -c configs/acorn.local.yaml --repo . "list the files in this repository"
```

Oak reads `~/.acorn/acorn.yaml` (`-c` names another) and keeps its data in `~/.acorn`, as the `acorn` command does.

The config refers to secrets as `${VAR}` and reads them from the environment. Unknown keys are rejected, so a typo is reported instead of ignored. A provider looks like this:

```yaml
providers:
  - name: primary
    api: responses            # responses, chat_completions or anthropic
    model: gpt-6-astra
    base_url: https://api.openai.com/v1
    api_key: ${OPENAI_API_KEY}
    enabled: true
```

Shell and file tools run in process, as the owner, on the Mac Oak runs on, in the environment the owner's login shell sets. Each thread starts its commands in its own directory, a coding thread's worktree. `git push` and `gh` commands that change GitHub wait for the owner's approval.

## Tests

```bash
make format-check && make lint && make test
make test-architecture         # dependency direction and boundary guards
go test -race ./...
```

| Path | What lives there |
| --- | --- |
| `cmd/oak`, `internal/oak/ui` | Oak: the app's entry and its window, drawn with [MyGo](https://mygo.run) |
| `cmd/acorn`, `internal/cli` | The `acorn` command |
| `internal/wire` | Composition root, the only place concrete implementations are built |
| the root package `acorn` | The kernel's assembly: `Open` builds what runs share on the product's store, `Start` takes the product's tools and hooks |
| `acorntest` | The scripted model and helpers that the kernel's and the product's end-to-end tests share |
| `api` | The kernel's services an interface calls, and what they project for it |
| `core` | The kernel's types and the interfaces other packages depend on |
| `runtime` | Runs: agent assembly, middleware, approval, event projection, and the extension the personal agent fills |
| `history`, `store` | Thread history and summaries; SQLite storage of threads, runs, skills and the sources memory is built on, with the kernel's schema module |
| `tools`, `skills` | The kernel's tools and skills |
| `local` | Commands, jobs, files, skill packages and their MCP servers, run in process on this Mac |
| `webaccess`, `mcp` | Web access, MCP providers |
| `internal/oak/...` | The product on the kernel: `coding` (coding threads, their worktrees and changes), `domain` types, `agent` (its run extension and tools), `memory`, `presence`, `knowledge`, `news`, `watch`, `wake`, `notify`, `views`, `settings`, its services in `api` and its tables in `store` |

## Documentation

- [Architecture decisions](docs/adr/README.md)
- [Architecture invariants](docs/architecture/INVARIANTS.md)
- [Engineering constraints](AGENTS.md)

## License

[Apache License 2.0](LICENSE)
