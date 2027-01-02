# Checking Workbench

Run these commands from the repository root on Linux x86-64. Install GNU Make
4.2 or newer, Git, a C compiler for the race detector, jq and mise (the
bootstrap version and archive checksum are in `.github/workflows/ci.yml`).
Review `mise.toml` before trusting it. You need network access for tools,
Go modules and the Go vulnerability database.

```sh
mise trust
mise install --locked
make check-public
```

**Public checks** use the same `make check-public` as GitHub. Formatting covers
the repository. Make lists packages without loading imports and leaves out only
the consumers that need private Glimmer: `cmd/demo`, `cmd/notes-server` and
`demo/notes/supply`. Everything else is checked, the SQLite database in
`demo/database` and the notebooks on it in `demo/notes/notebooks` included. New
packages in the main module join automatically. Run this target on its own,
without a private checkout.

**Full checks** require a clean Git checkout of Glimmer in `../glimmer` at the
tag required by `go.mod`, including the tag itself. Use an account with access
to the integration module's dependencies and a running Docker daemon that can
pull `alpine:3.22`. Run `make check` (the default) before proposing a release.
It checks the entire working tree, including both commands, the window and
service wiring, and the separate Notes integration module. Both modules must
resolve the same Glimmer release and the integration test must use this copy
of Workbench. A public pass alone does not qualify a release. Neither command
publishes anything.

## Running a single step

The Makefile owns the commands. `mise.toml` and `mise.lock` select the tool
versions. Use the full prerequisites for individual steps other than formatting.

| Target | Check |
| --- | --- |
| `fmt-check` | Check Go formatting. Use `make fmt` to apply the changes. |
| `vet` | Run Go vet alone. |
| `lint` | Run `vet` first, then golangci-lint. The direct import rules live in `.golangci.yml`. |
| `build` | Compile with CGO disabled. |
| `deps` | Run govulncheck including test imports. Full checks also verify the module caches. |
| `test-unit` | Run the main module's uncached race tests, including headless window tests. |
| `test-integration` | Run the tagged Notes tests with a real server in Docker as your UID and GID. |

`make test` runs both suites. The `-report` targets are the same runs, not a
second test pass. Each writes Go test events (`unit.json`, `integration.json`)
and CTRF (`unit.ctrf.json`, `integration.ctrf.json`) even on test failure.
Look in `reports/public/` for public results or download the `public-unit`
artifact from GitHub. `unit.reruns` records bounded retries. Keep full results
in `reports/`, including the window capture `demo.png`, private.
