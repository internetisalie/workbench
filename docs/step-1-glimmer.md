# Step 1: for Glimmer

This repository is public, so this page describes behavior only. The demo uses Glimmer v0.48.0 through the public `inject/v2` and `inject/v2/observe` packages, wrapped by the small host in `demo/notes/supply`.

## What Glimmer provides

Glimmer v0.48.0's `inject/v2` describes an application as modules in containers, plans what a command needs before building anything, and runs it: it starts providers before their users, keeps a failed container and its cause, bounds close observation by `StopTimeout` while continuing cleanup until admitted calls and stop hooks settle under their own budgets, and lets children start and close under a parent. Its `observe` package gives each container its own logger, counters and health, including parts and children.

`make lint` checks direct imports in Workbench. The Notes service host stays independent of the window and Lua. The library may use Glimmer but does not import the demo.

## The demo's host and table

`demo/notes/supply` says how each notes service is supplied and runs the instances:

- `Row` names an instance and the module that supplies it. `InFile` supplies notes from a journal file; `FromServer` supplies them from a server. `TimingModule` supplies the timeout function used by providers and plan inspection.
- `Start` validates row names and modules, checks local `InFile` rows for distinct underlying files (`os.SameFile`) before locking their descriptors exclusively, and runs a root container and one child for each row. Structural placement, file-conflict and handle-open errors fail `Start` after releasing partial resources; ordinary file open and journal parse errors remain visible as failed row health while sibling instances continue.
- `Stop` closes one child. `Restart` serializes per instance, stops the existing child first, preserves stop failures without starting a replacement, and reacquires file ownership before repairing or starting a local replacement.
- `Close` initiates one shared shutdown where each caller waits independently up to its context or close deadline without blocking behind another caller. Containers, admitted calls and stores settle once, preserving final stop errors and observed overruns before the observer closes.
- Journal startup checks raw UTF-8, LF/CRLF framing, bare carriage returns and exact case-sensitive JSON keys and bounds before truncating a clean unterminated tail; invalid framing or fields fail without truncation or partial publication. Writes serialize without holding a mutex across disk I/O and poison further appends after an uncertain write or sync until reopen; reads return copied lists and let caller cancellation or an earlier deadline win during waits.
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

`go run ./cmd/demo -plan` places `TimingModule` alongside the observer, builds the same rows as declared children in a new container, prints the plan without starting anything, checks every written byte and joins write, plan and cleanup errors. "Work" and "Home" have the same service names and never meet. "Shared" is a server elsewhere, and no extension can tell the difference.
