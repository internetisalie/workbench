# Step 1: results

**Yes, for the demo.** The workbench knows nothing about notes. Three panels in Go and one extension in Lua bring everything the demo does, through four extension points. None of the conditions for stopping was met. The size is close to one: the workbench has 1,525 lines and the component host 1,448, together **2,973 of about 3,000**.

This has not been reviewed yet, and nobody has seen the demo in a real window: the session that built it has no GPU.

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
| 9 imports | `TestWorkbenchImportsNoExtension`, `cmd/demo.TestComponentHostImportsNoWindow` |
| 12 a link in another extension's text | `noteslua.TestLinkInAnotherExtensionsText`, `TestLinkKeepsItsTarget` |

## What does not hold, or only in part

- **A Go extension can still end the program** with a panic in its own `OnPress`. A Lua extension cannot, because the workbench makes every call into it.
- **The label of a link shows only in the choices.** In the text a reference stays as it was written. The toolkit copies what it shows, so a shortened label would be copied too.
- **A Lua panel shows text and links, nothing else.** It has no buttons or fields, and Lua cannot ask for an effect. No proof needs that, but the first product probably will.
- **Links are left out where the Markdown is unclear**, for example in a paragraph with HTML or in `a**NOTE-1**b`. In about one of 14,000 texts of random marks, a link still showed as its source.
- **Links are worked out each time the window is drawn.** That is fine for a few texts. A long conversation needs a cache.
- Links that authors write themselves do nothing when pressed.

## The extension points, for an author

An extension has a name and a `Start` function that registers everything. A service that is replaced means unloading its extension and loading it again, so an extension never sees two generations.

| | Go | Lua |
|---|---|---|
| Panel | `l.Panel(PanelOptions{ID, Title, Icon, Side, Build})`, then `Open`, `Close`, `SetCount` | `workbench.panel{id, title, icon, side, build}`, then `open`, `count` |
| Command | `l.Command(Command{Name, Shortcut, Run})` | `workbench.command{name, run}` |
| Link | `l.Link(Link{Pattern, Targets})` | `workbench.link{pattern, targets}` |
| Setting | `Declare(l, title, default)`, then `Value` | `workbench.setting(title, default)`, which returns a function |

- **Effects** go through `panel.Button` or `panel.Submit` with a `Request`. The workbench checks the target, does it once and shows the outcome.
- **Text with links** is `l.Prose(owner, text)`, or a row `{owner, text}` that a Lua panel returns. The owner is the extension the text belongs to. A link then leads only there. Without an owner, several places are offered as choices.
- **A target** is an extension, a panel and a record. The workbench ties it to the loading of that extension, which stands for the instance and its generation.
- **Slow work** goes into `l.Go`, and its results come back with `l.Update`. In Lua, the product supplies modules that answer at once, and `workbench.changed` hears when they have news.

`demo/notes/noteslua/links.lua` is a complete example in about 50 lines. Each call into Lua has a limit on computing and memory, and Lua has no files or network.

## What is missing in the toolkit

1. The Markdown widget cannot add links to a text, or say which parts of it are prose. The workbench therefore reads the text with a second parser, [goldmark](https://github.com/yuin/goldmark), and writes the links into the source. This is a dependency the brief did not foresee.
2. A copy takes the text as shown. A piece of text cannot carry another one for the clipboard.
3. Links and buttons act on what they mean at release. Giving them a key made of their target works around it.
4. The error boundary does not cover callbacks.

In the Lua runtime, the standard libraries can be loaded together only along with `require`. The workbench loads them one by one instead.

## Before step 2

- Decide what a Lua panel can show and ask for.
- Decide whether 3,000 lines stay the limit: 27 are left.
- Look at the demo in a real window.
