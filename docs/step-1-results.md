# Step 1: results

**Yes, for the demo.** It runs on Glimmer v0.48.0. The workbench knows nothing about notes. Three panels in Go and one extension in Lua bring everything the demo does, through four extension points. None of the conditions for stopping was met. Measured at the end of step 1, counting non-test Go, the workbench had 1,663 lines and the small host in `demo/notes/supply/host.go` had 139, together **1,802**. Up to about 3,200 was agreed for the corrections from the review.

The first review found four things to correct, and the demo was tried in a real window on a Mac. The second review passed the corrections and named some small points. All of that is in this version. Nobody has looked at it in a real window yet.

![The demo: Work on the left with a note open, Mentions on the right, asking which NOTE-1 is meant](step-1.png)

## What holds

| Proof | Where it is tested |
|---|---|
| 1, 2, 10, 11, 13 | in Glimmer |
| 3 a note replaced under a pressed button | `TestTargetReplacedDuringPress`, `notesui.TestNoteReplacedDuringPress` |
| 4 a panel closed before its answer | `TestAnswerAfterThePanelWasClosed`, `notesui.TestPanelClosedBeforeTheAnswer` |
| 5 the Lua extension unloaded | `noteslua.TestUnloadTakesTheLuaExtensionOnly` |
| 6 a failing extension | `TestFailingExtensionIsContained`, `luaext.TestScriptThatFailsIsContained` |
| 7, 8 embedded and remote, a lost answer | in Glimmer; here `supply`, `cmd/demo`, and `integration` with containers |
| 9 direct imports | `make lint` runs the library and Notes host rules in `.golangci.yml` |
| 12 a link in another extension's text | `noteslua.TestLinkInAnotherExtensionsText`, `TestLinkKeepsItsTarget` |

## What does not hold, or only in part

- **A Go extension can still end the program** with a panic in its own `OnPress`. A Lua extension cannot: the workbench makes every call into it and holds it to the limits below.
- **The label of a link shows only in the choices.** In the text a reference stays as it was written. The toolkit copies what it shows, so a shortened label would be copied too.
- **A Lua panel shows text and links, nothing else.** It has no buttons or fields, and Lua cannot ask for an effect. No proof needs that, but the first product probably will.
- **Links are left out where the Markdown is unclear**, for example in a paragraph with HTML or in `a**NOTE-1**b`. In about one of 9,000 texts of random marks, a link still showed as its source.
- **Links are worked out each time the window is drawn.** That is fine for a few texts. A long conversation needs a cache.
- **Only the first 64 KiB of a text are searched for links**, up to the end of a paragraph.
- **A panel scrolls as a whole.** A part that is to scroll by itself, such as a long list, needs a height of its own. Something that fills the panel, such as a conversation, has no way to ask for that yet.
- **The window is frozen while it closes.** Closing runs on the window's goroutine, so the window does not redraw or take clicks until the pending work has finished, however long that takes. After ten seconds the demo prints `shutdown incomplete` and goes on waiting.
- Links that authors write themselves do nothing when pressed.

## The extension points, for an author

An extension has a name and a `Start` function that registers everything. It can also name the side where its error shows if it fails before it has a panel. A service that is replaced means unloading its extension and loading it again, so an extension never sees two generations.

| | Go | Lua |
|---|---|---|
| Panel | `l.Panel(PanelOptions{ID, Title, Icon, Side, Build})`, then `Open`, `Close`, `SetCount` | `workbench.panel{id, title, icon, side, build}`, then `open`, `count` |
| Command | `l.Command(Command{Name, Shortcut, Run})` | `workbench.command{name, run}` |
| Link | `l.Link(Link{Pattern, Targets})` | `workbench.link{pattern, targets}` |
| Setting | `Declare(l, title, default)`, then `Value` | `workbench.setting(title, default)`, which returns a function |

- **Effects** go through `panel.Button` or `panel.Submit` with a `Request`. The workbench checks the target, does it once and shows the outcome. While a request for a target waits for its answer, the panel takes no other one for it.
- **Outcomes are kept.** An accepted one leaves by itself only if the opening of the panel that asked is still shown. Every other outcome stays until the user presses Dismiss, also when the panel was closed in the meantime. `Request.State` hears each change, whether the panel is open or not; `Request.Then` only while the view that asked is there.
- **A button drawn for old input does nothing.** Set `Request.Revision` to a number that changes whenever that input does.
- **Saving by itself.** `panel.SubmitAlways` sends while the panel is closed. An extension that holds unsent work registers `workbench.BeforeClose(l, waits)`, sends it from there and returns true while it still waits for an answer. The Notes panel does this for edited texts: one note is sent at a time, the newest text next, and only the user asks again after a lost answer. While the window closes it also waits for a note sent with Add note.
- **Closing the window.** The product calls `Close` and then `workbench.Drain`, in `gowaku.App.OnClose`. `Close` waits for what `BeforeClose` asks for, and `Drain` for every request and every `l.Go` worker, which have to return once their context ends or after a time of their own. A demo that takes more than ten seconds over this says `shutdown incomplete`, goes on waiting and exits with an error. A Notes panel returns from a release each changed text, and each note sent with Add note, that is not known to be saved; the demo prints them to stderr and exits with an error. A second SIGTERM or Ctrl+C while the window closes ends the demo at once and prints no texts. A new note that was never added is dropped.
- **Releases.** `workbench.OnEnd(l, release)` runs `release` once, when the loading fails, is unloaded or closes. `Drain` returns their errors.
- **A failure ends the loading.** A panic or a script error takes away the commands, links and counts, and cancels the context. The panels show what failed until the extension is unloaded.
- **Text with links** is `l.Prose(owner, text)`, or a row `{owner, text}` that a Lua panel returns. The owner is the extension the text belongs to. A link then leads only there. Without an owner, several places are offered as choices.
- **A target** is an extension, a panel and a record. The workbench ties it to the loading of that extension, which stands for the instance and its generation.
- **Slow work** goes into `l.Go`, and its results come back with `l.Update`. In Lua, the product supplies modules that answer at once, and `workbench.changed` hears when they have news.

`demo/notes/noteslua/links.lua` is a complete example in about 65 lines.

A script meets fixed limits. Each call into it may use at most 5,000,000 CPU units, 64 MiB of memory and one second. It has the basic functions without `dofile`, `loadfile` and `collectgarbage`, and the libraries `string`, `table`, `math` and `utf8`. It has no files, network or processes. A script that fails is not run again before it is loaded anew. A panel build returns at most 1,000 rows, with at most 262,144 bytes of text in one field and in all rows together; a text field such as a panel title, command name, link pattern or row text fails with an error above 262,144 bytes, and a setting title and its text default together hold at most 262,144 bytes. An error message is kept to 1,024 bytes. Going over a limit fails the script with an error, and the rest of the window stays usable.

## What is missing in the toolkit

1. The Markdown widget cannot add links to a text, or say which parts of it are prose. The workbench therefore reads the text with a second parser, [goldmark](https://github.com/yuin/goldmark), and writes the links into the source. This is a dependency the brief did not foresee.
2. A copy takes the text as shown. A piece of text cannot carry another one for the clipboard.
3. Links and buttons act on what they mean at release. Giving them a key made of their target works around it.
4. The error boundary does not cover callbacks.
5. On a Mac, shortcuts work with Cmd but are shown with Ctrl, also in the command palette, and the menu bar has no Edit menu.
6. Keyboard focus can leave the view: a scrolling view does not follow it. Tab can move to a button below the edge, and the view stays where it is.
7. A plain scrolling view cannot be scrolled with the keyboard. The wheel and the scroll bar move it, so a long text in a panel cannot be read past its edge without a pointer.

In the Lua runtime, the standard libraries can be loaded together only along with `require`. A runtime that is no longer used is never freed by itself, so the workbench removes its finalizer.

## Before step 2

- Decide what a Lua panel can show and ask for.
- Decide what the limit for the size is from here on.
- Decide how a panel can fill its height, for the conversation view.
