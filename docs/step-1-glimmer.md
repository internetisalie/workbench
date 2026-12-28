# Step 1: for Glimmer

What the component host adds to Glimmer, and what the demo uses from Glimmer v0.48.0. This repository is public, so the page describes behavior only. The demo uses the public `inject/v2` and `observe` packages through `demo/notes/supply`.

## What it adds

An application writes one table with a row for each component instance. From that, the host:

- checks the whole table before anything runs, and prints it: what supplies each service, why, and what is missing;
- gives every instance a private container and starts providers before their users;
- refuses a loop of required links, and allows one with an optional link;
- contains a component that fails to start, together with those that require it;
- stops everything within one deadline, never closes a store under a running call, and says what is still running;
- tells apart a call that was never let in, one that was answered, and one that was interrupted;
- keeps logs, counters and health apart by component, instance and generation.

It knows nothing of windows or extensions, and a test in this repository checks its imports.

## The example

The demo's table, from `cmd/demo/main.go`:

```go
rows := []supply.Row{
	supply.InFile("Work", s.work, "the demo always keeps it in this process"),
	supply.InFile("Home", s.home, "the demo always keeps it in this process"),
	supply.FromServer("Shared", s.shared, "-shared is an address", s.every),
}
host, err := supply.Start(ctx, "demo", slog.NewTextHandler(os.Stderr, nil), rows...)
```

`go run ./cmd/demo -plan` prints the plan and starts nothing. "Work" and "Home" have the same service names and never meet. "Shared" is a server elsewhere, and no extension can tell the difference. Glimmer has a smaller example of its own, with a command-line program.

## What a change in Glimmer would look like

The host is a new package beside the existing ones. It needs no change to them, and works around these gaps:

1. **A container cannot hold something it does not own.** Whatever is put in is also started and stopped by it. The host hands out a link instead of the value. An option to put in a borrowed value would make that unnecessary for required services.
2. **A stop hook is not told the deadline.** The host stops waiting for it, but cannot ask it to hurry. An optional stop hook that takes a context would close this.

A third, smaller one is in the pull request. Both changes would be additions, so existing components would stay as they are.

## To decide

Whether Glimmer takes the package, and in what form. Until then the workbench builds on the branch, and its CI cannot run the tests that need it.
