# Step 1: for Glimmer

This repository is public, so this page describes behavior only. The demo uses Glimmer v0.48.0 through the public `inject/v2` and `inject/v2/observe` packages, wrapped by the small host in `demo/notes/supply`.

## What Glimmer provides

Glimmer v0.48.0's `inject/v2` describes an application as modules in containers, plans what a command needs before building anything, and runs it: it starts providers before their users, keeps a failed container and its cause, stops everything within a deadline, and lets children start and close under a parent. Its `observe` package gives each container its own logger, counters and health, including parts and children.

Neither package knows anything about windows or extensions. `cmd/demo.TestHostsImportNoWindow` checks that Glimmer's host packages and the demo's `supply` import neither the toolkit nor Lua; `TestWorkbenchImportsNoExtension` checks the workbench side.

## The demo's host and table

`demo/notes/supply` says how each notes service is supplied and runs the instances:

- `Row` names an instance and the module that supplies it. `InFile` supplies notes from a journal file; `FromServer` supplies them from a server.
- `Start` runs a root container and one child of it for each row, and keeps a handle for each. The root runs a command that waits until the host closes.
- `Stop` closes one child. `Restart` closes it and starts another under the same name. `Close` stops the containers and then the observer, and returns the error of the root run.
- A child that fails to start leaves its health as failed and does not stop the others; its name can be used again.
- `Health` and `Metrics` read the observer for the instances.

The demo's table, from `cmd/demo/main.go`:

```go
rows := []supply.Row{
	supply.InFile("Work", s.work, "the demo always keeps it in this process"),
	supply.InFile("Home", s.home, "the demo always keeps it in this process"),
	supply.FromServer("Shared", s.shared, "-shared is an address", s.every),
}
host, err := supply.Start(ctx, "demo", slog.NewTextHandler(os.Stderr, nil), rows...)
```

`go run ./cmd/demo -plan` builds the same rows as declared children in a new container and prints the plan without starting anything. "Work" and "Home" have the same service names and never meet. "Shared" is a server elsewhere, and no extension can tell the difference.
