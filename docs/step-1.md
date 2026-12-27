# Workbench, step 1: a small app that proves the boundary

This page is your brief. Everything you need is in it and in the two attached repositories.

## The question it answers

Can a desktop application be put together from a workbench that knows nothing about the product, plus extensions that bring everything the product does?

Step 1 answers it with a demo app. The first real product, a much larger desktop application, moves onto the workbench later and feature by feature, if the answer is yes.

## Proposed answers to open points

Checking this brief against the code showed places where the two do not fit, and the decisions on links and on the notes code leave two details open. **Every answer in this section is a proposal and none is confirmed yet.** The text concerned points here. Once an answer is confirmed it moves into that text and leaves this list.

**P1. Loops** (proposal). The registry below refuses every loop, while proof 11 needs one with an optional link to work.

- A requirement is marked required or optional. Only a loop made of required links alone is refused.
- Starting and stopping order follow the required links only.
- A component gets an optional service as a handle, not as a value. Calls through it are refused until the provider is ready and again once it is withdrawn, so it may not be relied on during start.
- Withdrawing a provider also withdraws those that require it. Those with an optional link go on, degraded.
- There are no separate grants. The product's table names, for each service a component takes from another instance, the instance that supplies it. Without that entry nothing outside the instance can be reached, so the entry is the grant.
- If the provider of an optional link is missing, the plan shows that and the start goes on; a missing required one still stops everything (proof 13).

**P2. Deadline for shutdown** (proposal). The registry's `Close` and `Disable` wait without limit for calls and stop hooks. They get a deadline instead. One deadline covers the whole shutdown, not each component. When it passes, shutdown returns an error naming what is still running. A store is never closed under a running call: its cleanup goes on in the background, still happens once, and the component is not reported as stopped before that. No replacement on the same store starts until then. A stop hook is not told the deadline: the host stops waiting for it, but cannot ask it to hurry.

**P3. An answer that arrives during shutdown** (proposal). The registry drops it, also when it is a success, and returns the same error as for a call it never let in. A saved note would look refused.

- Never let in: **refused**. Nothing happened.
- Let in, and the answer arrives: it is delivered as it is, so a saved note is **accepted**.
- Let in, and the call fails while its provider is withdrawn: a different error, and for an effect the outcome is **unknown**, with its operation number.
- An embedded store keeps operation numbers together with its notes, so that asking again with the same number after a restart gives the recorded result and stores nothing twice.

**P4. A press on a link or button whose target changes** (proposal). Gowaku's Markdown links and its `Pressable` act on release, with the target that is current then. Tried with `gowakutest`: with the target switched between press and release, both acted on the new one. Proofs 3 and 12 forbid that. A `Listener` around them cannot note the target at the press, because a press taken by the link or button never reaches it. So the workbench gives the widget an identity made from its fixed targets (full ID, instance, generation) with `core.Keyed`. When a target changes, the widget is replaced and the old press ends with it. In the same trial nothing happened on release, and a fresh press acted on the new target. The host's own check of the target stays. Gowaku is not changed.

**P5. Gowaku's Markdown is a module of its own** (proposal). It needs its own `replace` line, at the same commit as the toolkit: `github.com/bankai-tensei/gowaku/markdown` by `github.com/internetisalie/gowaku/markdown` at `v0.3.1-0.20261225120006-954caf34ec12`. The two together build and run. Both ask for Go 1.27.3, so that is the lowest version for the workbench, not 1.27.

**P6. `NOTE-12` in a text that belongs to no instance, when exactly one instance has that note** (proposal). The link opens it directly. The decision covers only the case where more than one has it.

**P7. Proofs 7 and 8 again in the workbench** (proposal). The component host's pull request runs them against its own small test version. The real notes component, server and client come with the first workbench pull request, so both proofs run again there, against that code.

**P8. A component that fails to start** (proposal). The registry then closes everything it had started and returns no registry, while proof 1 needs "Home" to work on. A failing start is contained instead: it takes down its own instance and those that require it, and health reports it.

## What the workbench is

| Part | Owns | Does not know |
|---|---|---|
| **Component host** | one private container and one private service registry per component instance; start, ready, stop, one deadline for shutdown | windows, extensions |
| **Workbench** | the window, left and right rail, panels, commands, focus, settings, loading and unloading extensions | what any extension is about |
| **Extension** | its panels, commands and data | other extensions, except through what they export |
| **Product** (`cmd/demo`) | which components and extensions are in it, and their settings | nothing is hidden from it: it is the one place that wires things together |

**The component host is built in Glimmer.** Composing an application out of components is Glimmer's job, for desktop applications, servers and command-line tools alike. It is written there, on a branch from the newest version, imports neither the workbench nor the toolkit and uses no words of either. Glimmer decides whether and in what form it is merged; nothing is pushed to its main branch and no version is tagged. The workbench (window, panels, extension points) lives in its own repository and builds on that branch.

There are two kinds of extension. A **Go extension** is chosen when the product is built. A **Lua extension** is loaded while it runs. Both register through the same extension points. A feature may use both: a Go provider for data and effects, a Lua view for what is shown.

## Services: in the app or elsewhere

A service has one interface and two ways to provide it. The product chooses per service, from its settings:

```text
extension ── uses ──► Notes interface ──┬── embedded: component in this process, its own store
                                        └── remote:   client component, talks to a server
```

Both are components with a private container and registry. The extension is the same code in both cases and never learns an address. What differs is visible in the interface, not hidden by it:

- **State.** Every service has a health state, such as starting, ready, unreachable or stopped. A panel shows it. Unreachable is never shown as an empty list.
- **Outcome.** An effect is accepted, refused or unknown. Unknown happens when the answer of a remote service is lost. It carries its own operation number, and asking again uses that same number, the same content and the same provider. The same number with other content is refused.
- **Changes.** The interface hands out a list with its position and then every change after it, so that an embedded and a remote service are followed in the same way and a reconnect misses nothing. If the position is too old, the service says so and the client starts from a new list.
- **Lifetime.** The product starts and stops an embedded service. For a remote one it owns only the client; quitting never stops the server.
- **No silent switch.** If the chosen provider is away, the feature says so. The workbench never falls back to the other kind, and changing the choice never moves an effect that is under way.

An embedded service may need another one. The product passes it a narrow interface; it does not matter which kind stands behind it.

## Telemetry and health

The application owns collecting, keeping and showing. Each component gets its own logger, counters, timers and health node from its private container, labelled with component, instance and generation. Nothing is taken from a global.

- Two instances may use the same names; their numbers stay apart. A replaced instance starts from zero, and late reports of the old one are dropped.
- Slow or failing collection never delays a component.

**Ownership is a tree, health is a graph.** The application owns its components, and a component owns its parts (its store, its connection, a worker). The tree says who closes what and is the form in which health is shown. Starting follows the required links, a provider before its users, and stopping goes the other way round. Health itself follows who depends on whom: several components may use the same service, and two may use each other.

```text
demo
├── Work      ready
│   └── store     ready
├── Home      degraded
│   └── index     failed (optional)
└── Shared    unreachable
    └── connection   last answer 40 s ago
```

- Each node reports only about itself: starting, ready, degraded, unreachable, failed, stopped, with a reason and the time it was checked. A report that is too old counts as unknown, not as ready.
- A link to a part or to a used service is required or optional. A required one that fails takes its user with it, an optional one makes it degraded. The reason names the node where it started.
- The state of a component is worked out from what each node it can reach reports **about itself**, never from another component's worked-out state. Otherwise two components that use each other would keep each other degraded after the cause is gone.
- If a failed node can be reached over a required path and over an optional one, the required one decides.
- A loop needs at least one optional link. A loop of required links can never start; the plan refuses it (how: P1).
- A shared service is one node with several links to it.
- A component reports only for itself and its parts. The application reads the whole graph.
- Health reports; it does not start, stop or restart anything.

The state a panel shows for a service, under "Services" above, is that service's node.

## Extension points in step 1

Four, and no more:

1. **Panel**: a rail button with an icon, a title and an optional count, and a panel that opens and closes. The count works while the panel is closed.
2. **Command**: a name, an optional shortcut and an action.
3. **Link**: a matcher, a label and an opener for references in text, such as `NOTE-12`.
4. **Settings**: declared values with types and defaults, shown by the workbench.

More about links, since they cross from one extension into another:

- A link is recognised in prose in any view, also in text that another extension shows. Matching is local, on text of bounded length. Code and links the author wrote themselves are left out, overlapping matches are settled the same way every time, and Copy gives the original text.
- A matcher gets the context of the text read-only, for example to shorten a label. What it returns is a fixed target: the full ID, the service instance and its generation.
- `NOTE-12` can exist in several instances. The link opens the note of the instance the text belongs to, and the owner of the text names that instance in its context. If the text belongs to none and more than one instance has that note, the link shows the choices and opens nothing by itself; each choice is a fixed target. (Exactly one instance has it: P6.)
- Links are worked out again when an extension is loaded or unloaded and when a service is bound, replaced or becomes unavailable. A press that began on an old link never opens its replacement (P4).

## Rules

- **An extension asks, the host acts.** Anything with an effect outside the window is a request with a fixed target. The host checks that the target is still the one shown, does it once and reports accepted, refused or unknown (during shutdown: P3). An unknown result is never retried by itself. Going somewhere is such a request too: the host opens the owning panel at exactly that record, also when the panel was closed, and changes nothing about the record by doing so.
- **No lookup across instances.** A missing service is an error in that component, also when another one has a service of the same name.
- **A late result never changes the view.** A result carries the load and the panel it was asked for. If either is gone, the update of the view is dropped. The outcome of an effect is not: it is kept outside the panel and is there when the panel is opened again.
- **A failing extension is contained.** Its panel says what failed; the rest works on.
- **No product words** in the workbench or the component host.
- **One way to resolve.** Which provider stands behind a service is decided in one table in the product. The component host extends what Glimmer has (container, start and stop) and does not bring a second way to look things up; where it needs one, that is written down as a gap in Glimmer.
- **The plan can be read before anything starts:** for each service, what will supply it, why it was chosen and what is missing.

## The demo

- `notes`: a Go component that keeps short notes in a file. It runs **twice**, as "Work" and "Home", with the same service names and different files. A third, "Shared", is remote: a small server in a container of its own, reached through a client component with the same interface.
- The `notes` component, its server and its client live in this repository, under the demo. Glimmer gets only a small test version of its own, as much as its proofs need, including the command-line program of proof 13.
- A Go extension that shows any of the three in a panel, with a count, and adds a note through the host.
- A Lua extension that recognises `NOTE-12` in text and opens it, and has a panel of its own.

## Proof

Each of these is an automated test, and each must fail when the rule it checks is taken out:

1. Let "Work"'s store fail to open: "Work" reports the failed store, "Home" works on. (A store that was never wired in is proof 13.)
2. Stop "Work" during a call: new calls are refused, the running one ends, the store is closed once.
3. Replace the note under a button that is pressed but not released: nothing is written to the new note.
4. Close a panel before its answer arrives: the panel stays closed, and the outcome is shown when it is opened again.
5. Unload the Lua extension: its button, command and link are gone; the Go extension is untouched.
6. An extension that fails while starting or drawing leaves the window usable.
7. The same set of behaviour tests runs against an embedded and a remote `notes`, unchanged.
8. Cut the connection to "Shared" after it has stored a note but before it answers: the result is unknown, asking again with the same number stores nothing twice, and "Work" and "Home" are untouched. Until it is back, the panel says unreachable and keeps the last list, marked as old.
9. A check of the imports: the component host imports no window code, and the workbench imports no extension.
10. "Work" and "Home" count the same thing under the same name: the numbers stay apart, a restarted "Work" begins at zero, and a blocked collector delays neither.
11. Health: a failing optional part makes only its branch degraded, a failing required part takes its component down, "Home" is not touched, and the root names the part where it started. A report that is not renewed becomes unknown. Two components that use each other, one link optional, both return to ready when the cause is gone; with both links required the plan is refused.
12. `NOTE-12` exists in "Work" and in "Home" and is recognised in a text inside another extension's panel. Switch from one to the other between press and release: nothing opens. A fresh press opens the right note in its own panel, which was closed. In a text that belongs to neither, the link shows both and opens nothing until one is chosen.
13. A command-line program without a window prints the plan and the health of every component and runs the embedded and the remote service from one table. It lives in Glimmer and uses the small test version of `notes` there. A missing binding stops it before anything has started.

Proofs 7 and 8 are integration tests: the test uses the `containers` library to start the server, stop it, restart it on the same address and clean up afterwards. All others are ordinary tests and need no Docker.

Everything about the window is tested with the toolkit's own test package, `gowakutest`: it runs the widget tree without a window or a GPU, presses, types, and finds controls by role and label. One picture of the demo window, from its `SaveScreenshot`.

## Order

1. **First, one check of the place itself:** can a test start a container here? If not, say so and go on; proofs 7 and 8 then run against the server as an ordinary process and are repeated with containers at the review.
2. Component host with the small embedded and remote test version of `notes` and the command-line program, proofs 1, 2, 7, 8 (without the panel), 10, 11 and 13.
3. Workbench with the demo's `notes` component, server and client and the Go extension, proofs 3, 4 and 6, and the panel of proof 8 (proofs 7 and 8 again: P7).
4. Lua extension, proofs 5 and 12; then proof 9 and the picture.

One pull request for each of 2, 3 and 4: 2 in Glimmer, as a draft, 3 and 4 in the workbench. Nothing is merged by the session.

Both repositories are attached to the session. The workbench uses the checked-out Glimmer folder through a `replace` line, since its import path is not reachable from there. The workbench repository can be read by anyone: no Glimmer source is copied into it.

The workbench's CI has no access to Glimmer and no token for it. It runs only what works without Glimmer: Go builds and tests packages that do not import it even when its folder is missing, as long as they are named one by one, while `./...` fails. In step 1, tests that need Glimmer run in the session, and the pull request names the commands and their results.

## Given

- The component registry of the first product, about 325 lines of Go, at the end of this brief, as the starting point. P1, P2, P3 and P8 say where it has to change.
- Glimmer for starting and stopping and for containers: a fresh container per component instance, never a clone. Only the product imports Glimmer's process start; the component host says exactly which part of Glimmer it uses, which it had to add and why.
- `containers` v0.10.0 for the integration tests, from its public repository, in the tests only.
- The interface toolkit Gowaku and the Lua runtime golua, both from their public forks, unchanged. Something missing there is reported, not patched.

## Not in step 1

Trusting a project before running its code, tracing across services, export of telemetry, changes to Glimmer's telemetry repository (what it would need is written down), a store of extensions to install, a database, sign-ins to a remote service, services shared between applications, and any code from the first product other than the registry.

## When to stop and report

- An extension point needs a fifth kind.
- The extension has to know whether its service is embedded or remote.
- The workbench would have to know what an extension is about.
- Go code of the workbench and component host together passes about 3,000 lines without tests.

The result is a page: what holds, what does not, what the four extension points look like for the author of an extension, and what is missing in the toolkit. A second page is written for Glimmer: what the component host adds to it, with the example, and what a change in Glimmer would have to look like.

## Afterwards

The result is reviewed independently before anything depends on it. Step 2 puts the first product's right rail and panels on the workbench. If that works only by rewriting its conversation view, the plan is reconsidered.

## How to work

- Attached: `internetisalie/workbench` (public, new) and `internetisalie/glimmer` (private). If one is missing, stop and say so.
- In Glimmer, branch from the newest version tag. Follow that repository's own instructions, layout, lint and tests. Open a draft pull request; never push to `main`, never tag.
- In the workbench, work on branches and open pull requests; merge nothing. This page is `docs/step-1.md` there; correct it where the work shows it to be wrong, and say so in the pull request.
- The workbench is public. No Glimmer source, no private repository content and no credentials go into its files, commits or pull requests.
- Go modules: `github.com/bankai-tensei/gowaku` is replaced by `github.com/internetisalie/gowaku` at `v0.3.1-0.20261225120006-954caf34ec12`; the Lua runtime is `github.com/internetisalie/golua` at `v0.5.0-internetisalie.7`; `code.internetisalie.net/glimmer` is replaced by the attached folder, `code.internetisalie.net/containers` by `github.com/internetisalie/containers` at `v0.10.0`. Go 1.27, `CGO_ENABLED=0`. For Gowaku's Markdown module and the exact Go version see P5.
- Keep it small. Prefer deleting to adding, and no feature that no proof needs.
- After each pull request, stop and write five lines: what holds, what surprised you, what is next. Go on without waiting unless one of the stop conditions applies.
- Report what you saw, not what should be true. A proof that was not run is named as not run.

## The component registry to start from

This is the code as it was supplied. P1, P2, P3 and P8 propose changes to it; they are not made here.

`component.go`:

```go
// Package component binds trusted Go components within one host generation.
// A plugin can contribute several components, one per named service. The host
// supplies registrations, including a separate grant list for each component.
// A requirement alone grants nothing. Only the host holds the registry and
// decides which services, if any, become tools or worker bindings.
//
// Start builds a new registry. Close the old generation before replacing it;
// calls against an old registry can never resolve to a replacement. Cancellation
// signals work to stop; the host must still call Close to drain and release it.
// Use Call around the whole operation, including the owner's claim of queued
// work. Hosts remain responsible for budgets, serialization and external effects.
//
// # Host-owned shutdown
//
// Start and Stop hooks and Call callbacks must never synchronously run a
// lifecycle operation (Disable or Close) on the same registry, even for an
// independent service. They must also never wait for another goroutine to
// perform it. Close can be waiting for the hook or callback before it reaches
// that service. Instead, signal the host without blocking and return. The
// host can process requests after the call or hook returns, coalesce redundant
// requests during shutdown and wait for Close before starting a replacement.
package component

import (
	"context"
	"fmt"
	"slices"
)

// Service identifies a contract. A registry admits one provider per name
// and requires an exact, positive major version match.
type Service struct {
	Name  string
	Major int
}

func (s Service) String() string { return fmt.Sprintf("%s@%d", s.Name, s.Major) }

// Bindings contains exactly the declared dependencies. A component may use
// these native Go values until its Stop returns. Pass call contexts through
// to dependencies and join any background work before returning from Stop.
type Bindings map[Service]any

// Component declares one service. Start receives its lifetime context.
// Hooks must return errors normally, including for partial initialization.
type Component struct {
	Provides Service
	Requires []Service
	Start    func(context.Context, Bindings) (Instance, error)
}

// Instance supplies the contract's Go value. Start rejects nil, including
// typed nils, before binding the value to any consumer. Optional Stop runs once,
// even if returned alongside a startup error. Like Start, it must follow the
// package's host-owned shutdown rules.
type Instance struct {
	Value any
	Stop  func() error
}

// Registration pairs a plugin declaration with the host's authorization.
// Extra grants never appear in Bindings.
type Registration struct {
	Component Component
	Grants    []Service
}

// Provide registers an existing non-nil host value with no lifecycle hooks.
func Provide(key Service, value any) Registration {
	return Registration{Component: Component{
		Provides: key,
		Start: func(context.Context, Bindings) (Instance, error) {
			return Instance{Value: value}, nil
		},
	}}
}

// Resolve the entire graph before any hook runs. Walk in registration and
// requirement order so independent branches never depend on map iteration.
func resolve(regs []Registration) ([]Component, error) {
	providers := make(map[string]Registration, len(regs))
	for _, reg := range regs {
		key := reg.Component.Provides
		if key.Name == "" || key.Major < 1 || reg.Component.Start == nil {
			return nil, fmt.Errorf("component: invalid provider %s", key)
		}
		if _, exists := providers[key.Name]; exists {
			return nil, fmt.Errorf("component: duplicate provider for %s", key)
		}
		providers[key.Name] = reg
	}

	var order []Component
	visiting, ready := map[Service]bool{}, map[Service]bool{}
	var visit func(Registration) error
	visit = func(reg Registration) error {
		c := reg.Component
		if visiting[c.Provides] {
			return fmt.Errorf("component: dependency cycle at %s", c.Provides)
		}
		if ready[c.Provides] {
			return nil
		}
		visiting[c.Provides] = true
		c.Requires = slices.Clone(c.Requires)
		for _, dep := range c.Requires {
			provider, ok := providers[dep.Name]
			switch {
			case !ok:
				return fmt.Errorf("component: %s requires missing %s", c.Provides, dep)
			case provider.Component.Provides != dep:
				return fmt.Errorf("component: %s requires %s, incompatible provider %s", c.Provides, dep, provider.Component.Provides)
			case !slices.Contains(reg.Grants, dep):
				return fmt.Errorf("component: %s has no grant for %s", c.Provides, dep)
			}
			if err := visit(provider); err != nil {
				return err
			}
		}
		delete(visiting, c.Provides)
		ready[c.Provides] = true
		order = append(order, c)
		return nil
	}
	for _, reg := range regs {
		if err := visit(reg); err != nil {
			return nil, err
		}
	}
	return order, nil
}
```

`registry.go`:

```go
package component

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
)

// ErrUnavailable indicates an absent, disabled or expired service.
var ErrUnavailable = errors.New("component: service unavailable")

// Registry is a single generation. Its methods and Call are concurrency-safe.
// Service implementations must support the host's chosen concurrency.
type Registry struct {
	mu    sync.Mutex // admission, final claims and withdrawal only
	nodes map[Service]*node
	order []*node
}

type node struct {
	key      Service
	requires []Service
	ctx      context.Context
	cancel   context.CancelFunc
	instance Instance
	calls    sync.WaitGroup
	disabled bool
	stopped  chan struct{}
	stopErr  error // readable after stopped closes
}

// Start validates every registration, starts providers before consumers and
// publishes only a complete registry. Ties follow registration and requirement
// order. Failure rolls back in reverse order.
func Start(ctx context.Context, regs ...Registration) (*Registry, error) {
	order, err := resolve(regs)
	if err != nil {
		return nil, err
	}
	r := &Registry{nodes: make(map[Service]*node)}
	for _, c := range order {
		if err := ctx.Err(); err != nil {
			return nil, errors.Join(err, r.Close())
		}
		b := make(Bindings, len(c.Requires))
		for _, dep := range c.Requires {
			b[dep] = r.nodes[dep].instance.Value
		}
		n := &node{key: c.Provides, requires: c.Requires, stopped: make(chan struct{})}
		n.ctx, n.cancel = context.WithCancel(ctx)
		r.nodes[n.key] = n
		r.order = append(r.order, n)
		n.instance, err = c.Start(n.ctx, b)
		if err == nil && nilService(n.instance.Value) {
			err = errors.New("missing service value")
		}
		if err != nil {
			return nil, errors.Join(fmt.Errorf("start %s: %w", n.key, err), r.Close())
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, r.Close())
	}
	return r, nil
}

// An interface holding a typed nil would pass a plain comparison with nil.
func nilService(value any) bool {
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice, reflect.UnsafePointer:
		return v.IsNil()
	default:
		return false
	}
}

// Available is a snapshot for host presentation. Call checks again.
func (r *Registry) Available(key Service) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.nodes[key]
	return n != nil && !n.disabled && n.ctx.Err() == nil
}

// Call borrows a service for one invocation. Do not retain the service or
// detach work from invoke. The invocation context inherits the caller's
// values and deadline and is also canceled on withdrawal. A withdrawal that
// wins the final claim discards even a successful reply (ErrUnavailable).
// Callbacks run without registry locks. They must never call or wait for
// Disable or Close on this registry.
func Call[S, T any](ctx context.Context, r *Registry, key Service, invoke func(context.Context, S) (T, error)) (T, error) {
	var zero T
	r.mu.Lock()
	n := r.nodes[key]
	if n == nil || n.disabled {
		r.mu.Unlock()
		return zero, ErrUnavailable
	}
	n.calls.Add(1)
	r.mu.Unlock()
	defer n.calls.Done()

	service, ok := n.instance.Value.(S)
	if !ok {
		return zero, fmt.Errorf("component: unexpected service type for %s", key)
	}
	call, cancel := context.WithCancel(ctx)
	defer cancel()
	unlink := context.AfterFunc(n.ctx, cancel)
	defer unlink()
	if n.ctx.Err() != nil {
		return zero, ErrUnavailable
	}
	if err := call.Err(); err != nil {
		return zero, err
	}
	value, err := invoke(call, service)
	r.mu.Lock()
	defer r.mu.Unlock()
	if n.disabled || n.ctx.Err() != nil {
		return zero, ErrUnavailable
	}
	if canceled := call.Err(); canceled != nil {
		return zero, canceled
	}
	if err != nil {
		return zero, err
	}
	return value, nil
}

// Disable withdraws key and all transitive dependents atomically, cancels
// their calls and waits for reverse-order cleanup. Only the host should
// initiate shutdown. No hook or callback on this registry may call or wait
// for Disable, even for an independent key.
func (r *Registry) Disable(key Service) error {
	if r.nodes[key] == nil {
		return ErrUnavailable
	}
	return r.shutdown(&key)
}

// Close disables all services. Repeated shutdowns join the same cleanup.
// No hook or callback on this registry may call or wait for Close.
func (r *Registry) Close() error { return r.shutdown(nil) }

func (r *Registry) shutdown(root *Service) error {
	// A concurrent shutdown may already own part of this branch. Join its
	// cleanup in dependency order before stopping any shared provider.
	affected := make(map[Service]bool)
	owned := make(map[*node]bool)
	r.mu.Lock()
	for _, n := range r.order {
		if root == nil || n.key == *root || slices.ContainsFunc(n.requires, func(s Service) bool { return affected[s] }) {
			affected[n.key] = true
			owned[n] = !n.disabled
			n.disabled = true
		}
	}
	r.mu.Unlock()
	for _, n := range slices.Backward(r.order) {
		if owned[n] {
			n.cancel()
		}
	}
	var errs []error
	for _, n := range slices.Backward(r.order) {
		if !affected[n.key] {
			continue
		}
		if owned[n] {
			n.calls.Wait()
			if stop := n.instance.Stop; stop != nil {
				if err := stop(); err != nil {
					n.stopErr = fmt.Errorf("stop %s: %w", n.key, err)
				}
			}
			n.instance = Instance{} // retained generations need no service values
			close(n.stopped)
		} else {
			<-n.stopped
		}
		if n.stopErr != nil {
			errs = append(errs, n.stopErr)
		}
	}
	return errors.Join(errs...)
}
```
