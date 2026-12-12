<div align="center">
  <img src="docs/assets/acorn-logo.png" alt="Acorn" width="200">

  <h1>Acorn</h1>

  <p><strong>The agent kernel of Oak, a desktop app for coding threads.</strong></p>

  <a href="https://github.com/ycvk/acorn/actions/workflows/ci.yml"><img src="https://github.com/ycvk/acorn/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue.svg" alt="License: Apache-2.0"></a>
</div>

Acorn is a Go module that runs agents for one person; it has no program of its own. Each run is one [Eino](https://github.com/cloudwego/eino) `ChatModelAgent` with checkpoints, so a run that stops for the owner's approval continues after a restart. Around it sit approval rules and action review, sub-runs, tools, skills with their packages, MCP providers, three model protocols, commands and files run in process on the owner's computer, web access under one URL policy, and the storage of threads, runs and the sources memory is built on, in one SQLite file. [Oak](https://github.com/ycvk/oak) is the product built on it: the personal agent, the window and the `oakctl` command.

## Using the kernel

A product opens its store on the kernel's, then assembles the kernel in two steps:

```go
db, err := store.Open(cfg.Runtime.StorageDir)   // or a product store built on it
kernel, err := acorn.Open(ctx, cfg, db, acorn.Options{})
// Build the product's parts on kernel.Local(), kernel.Skills(),
// kernel.Context(), kernel.Fetcher() and kernel.ForgetBarrier().
err = kernel.Start(acorn.Hooks{
	Sessions:  db,
	Sources:   db,
	Settings:  settings,      // the owner's approval rules and time zone
	Summarize: summarize,     // writes thread summaries
	Forgetter: forgetter,     // forgets a thread the owner deletes
	// RegisterTools, Extension, AfterRun, Events and Ready are optional.
})
services := kernel.Services()   // threads, runs, events, approvals, skills
```

`Open` fails the runs the last process left running; `Close` stops the runs, then closes the runner factory and the host, and the product closes the store. The config is `config.Config`, whose sections a product embeds inline in its own config; the kernel has no default storage directory.

## Tests

Prerequisites: Go 1.27, `golangci-lint` and `goimports`.

```bash
make format-check && make lint && make test
make test-architecture         # dependency direction and boundary guards
go test -race ./...
```

The root package's end-to-end tests run the kernel against a scripted model from `acorntest`, which Oak's tests use as well.

| Path | What lives there |
| --- | --- |
| the root package `acorn` | The kernel's assembly: `Open`, `Start`, `Services`, `ContinueRuns`, `Close` |
| `acorntest` | The scripted model and helpers that end-to-end tests share |
| `api` | The kernel's services an interface calls, and what they project for it |
| `core` | The kernel's types and the interfaces other packages depend on |
| `config` | The kernel's config sections and their loading |
| `runtime` | Runs: agent assembly, middleware, approval, event projection, and the extension a product fills |
| `history`, `store` | Thread history and summaries; SQLite storage of threads, runs, skills and the sources memory is built on, with the kernel's schema module |
| `tools`, `skills` | The kernel's tools and skills |
| `local` | Commands, jobs, files, skill packages and their MCP servers, run in process on the owner's computer |
| `webaccess`, `mcp`, `review` | Web access, MCP providers, action review |
| `cron`, `redact`, `textedit` | Cron schedules, finding credentials memory must not keep, edits by old text |

## Documentation

- [Architecture decisions](docs/adr/README.md)
- [Architecture invariants](docs/architecture/INVARIANTS.md)
- [Engineering constraints](AGENTS.md)

## License

[Apache License 2.0](LICENSE)
