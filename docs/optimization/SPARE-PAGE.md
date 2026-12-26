# A spare page for the first switch

Status: design, 2026-12-23. Nothing here is built.

## What it removes

A first switch is a switch to a workspace whose page is not loaded. Over 162 of
them that the user stayed on (logs read 2026-12-23), the median was 542 ms and
the 95th percentile 1,012 ms. The goal is 300 ms at the 95th percentile.

| Phase | p50 | p95 | With a spare page |
|---|---|---|---|
| Key press to the page's view created | 40 | 75 | the switch's own work stays, making the view goes |
| View created to its navigation | 53 | 100 | gone |
| Navigation to the page's first script | 140 | 236 | gone |
| First script to the feed asked for | 18 | 32 | stays |
| Feed asked for to its rows placed | 22 | 72 | stays |
| Rows placed to rows painted | 250 | 545 | stays; the one measuring pass cuts it |

So about 190 ms at the median goes. Nothing else on the list reaches those
three phases, since they are a process starting and a bundle being run.

## The design

Emacs keeps ONE page view already loaded and tied to no workspace. A switch to
an unloaded page takes it, and Emacs makes the next one when idle.

1. **The address.** The spare loads the same document and bundle at
   `http://page-<n>.localhost:<port>/?spare=1`, `<n>` never used twice by one
   Emacs. A host of its own keeps the reason each page has one today: WebKit
   allows six connections per host, over every page of it
   (`zettel-workspace--frontend-page-origin`).
2. **The page waits.** At `?spare=1` the bundle runs its imports and joins
   Emacs, and does not boot: no stream, no logger context, no request. A new
   message, `assign`, carries the query a workspace page's address holds
   today. The page puts that query in its own address with
   `history.replaceState`, then runs `boot()` as it is. A page reloaded later
   is a workspace page at its own address, so nothing else learns of spares.
3. **Emacs.** The spare is a view in a slot of its own, never in
   `zettel-workspace--webhost-views`, so no code that walks pages meets it.
   Taking it gives it the workspace's id and URL, renames its buffer and puts
   it in the table; from there it is the page `zettel-workspace--webhost-create-view`
   would have made. Its first draw, its bound and its hello are unchanged.
4. **Only the user's switch takes it.** A page the daemon's verdict loads in the
   background makes its own view, so the spare is there when a key is pressed.
5. **It is ended and made again** when the daemon's address or the page's build
   changes. An assignment therefore always reaches a page of the build and the
   daemon that own the workspace, or finds no spare and loads as today.

A switch with no spare standing is not a failure of the spare: it is the second
of two quick first switches, and loads its page as every one does now.

## What must change first

- **The footer's open panel is remembered in the page's `localStorage`**
  (`readSelection`, `webapp/src/footer/footer.ts`), which belongs to the host
  name. On a new host name each load forgets it. The choice moves to the
  daemon, per workspace, pushed with the footer, as the sidebar's preferences
  did. This is a contract change: the footer is `perf-webapp-memory`'s area and
  the stored state `perf-daemon-state`'s. Its shape is below.
- **The page's address is compared as text** to tell whether a page must be
  pointed elsewhere (`zettel-workspace--webhost-point`). It must compare the
  daemon and the workspace instead, since the host name no longer follows from
  the workspace.
- **The profile report's phases** between the view and the first script come from
  the document's own clock (`page.boot-timing`), which for a spare began long
  before the switch. The page records the assignment, and the report starts
  there.

## What it costs

One web content process with the bundle run and nothing drawn. Its memory is
not measured; a loaded page's process is the upper bound. It is one process
however many workspaces stand, and is made after a switch has settled, never
during one.

The owner's rule that no page is loaded ahead of need is about workspaces'
pages. A spare holds no workspace, no feed and no stream, so it is a different
trade, and whether the memory is worth it is `production-performance`'s to say.

## The footer's open panel, as the daemon would hold it

On paper only, for `perf-daemon-state` to read. What moves is the panel the
reader wants open, one value a workspace, which the page keeps today under
`zettel.footer.panel.<workspace id>`.

**Pushed with the footer.** `frontend.v1.FooterView` gains one field:

```protobuf
  // The panel the reader wants open. UNSET when they closed the section.
  optional FooterOpenPanel open_panel = 5;
```

```protobuf
// One expanded panel of the footer, named. THE ARM IS THE PANEL.
message FooterOpenPanel {
  oneof panel {
    FooterOpenTokens tokens = 1;
    FooterOpenAgents agents = 2;
    FooterOpenTasks tasks = 3;
    FooterOpenShells shells = 4;
    FooterOpenMonitors monitors = 5;
    FooterOpenCrons crons = 6;
    FooterOpenChildren children = 7;
    FooterOpenSubscriptions subscriptions = 8;
  }
}
```

Each arm's message is empty, as `frontend.v1.FooterExpandedFocus`'s are.

**Told by the page.** One new call, `zettel.v1.SetFooterOpenPanel`, carries the
workspace and either a `frontend.v1.FooterOpenPanel` or that the section was
closed. Its refusals are those every call naming a workspace has: unknown
workspace, a directory that disagrees, transferring away, not yet adopted.

**Stored.** One nullable value on the workspace's own record, unset meaning
closed. It is durable, since today's choice outlives a restart of the daemon,
and it goes with the workspace, which `localStorage`'s never did. It is written
only on a change, at a click's pace.

**Who wins.** The page draws its own click at once and reads `open_panel` only
from the first footer push after it boots. So a push already on its way when
the reader clicks never undoes the click, and nothing has to be ordered. The
three things that move the choice today (a click, a launch's focus, a switch to
the workspace) each tell the daemon where they write `localStorage` now, and
only when the value changed.

**The first load after it lands** finds no stored value, so a workspace's
footer opens closed once. The alternative is the page sending up what its
`localStorage` holds, which is code for one load of each page.

## How it is measured before it is built

`node test/switch-bench/run.mjs --spare`, run from `webapp/`, measures the tree
it stands in three ways, alternating in one run over the same served pages:

- **no spare**: as the bench does today;
- **spare ready**: a spare stands at every first switch, which hands it the
  page's address. Before the first switch it is watched while idle for 10 s,
  and the memory and the processor time it took are printed;
- **spare starting**: each first switch comes just as a spare is being made, once
  the page before it has settled, so it loads its own page while the spare loads
  beside it. A second switch quicker than that, made before the first page has
  drawn, finds no spare being made, and the bench does not measure it.

In every case a page is loaded and thrown away first, so no measured switch pays
for the program's first web view.

The bench holds the page's boot itself (`webapp/test/switch-bench/spare.ts`), so
no production source carries any of this. It gives the 50th and 95th percentile
of every phase.

**Measured** on 2026-12-25, once: 20 first switches a case over four served
pages, on a host at a load of about 15, with the feed's one measuring pass in
the tree and with descriptors built on first use, since dropped for saving
nothing (`proto/AGENTS.md`). In ms, p50 / p95:

| | no spare | spare ready | spare starting |
| --- | --- | --- | --- |
| switch to the page's boot | 141 / 178 | 12 / 15 | 142 / 238 |
| boot to rows placed | 35 / 53 | 36 / 52 | 32 / 60 |
| rows placed to painted | 120 / 155 | 121 / 152 | 119 / 145 |
| whole first switch | 296 / 356 | 165 / 200 | 299 / 370 |

A spare standing idle held 57 MB in its web content process and took 0.2 ms of
processor time a second. These leave out Emacs's own part of a switch, which the
bench does not have.
