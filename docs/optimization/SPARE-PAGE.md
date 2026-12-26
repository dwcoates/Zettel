# A spare page for the first switch

Status: built, 2026-12-26. The contract is recorded in
`docs/protobuf-design/2026-12-26-spare-page.md`.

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
| Rows placed to rows painted | 250 | 545 | stays; the one measuring pass cut it |

So about 190 ms at the median goes. Nothing else on the list reaches those
three phases, since they are a process starting and a bundle being run.

## How it works

Emacs keeps ONE page view already loaded and tied to no workspace. A switch to
an unloaded page takes it, and Emacs makes the next one when idle.

1. **The address.** The spare loads the document and bundle every page loads, at
   `http://page-<n>.localhost:<port>/?spare=1`, `<n>` the lowest number no
   standing page is at. A host name of its own keeps the reason each page has
   one: WebKit allows six connections per host, over every page of it
   (`zettel-workspace--frontend-page-origin`). A page that was the spare keeps
   that host name for as long as its view stands.
2. **The page waits** (`webapp/src/host/spare.ts`). It runs its bundle and holds
   one page stream that subscribes nothing, by which the daemon counts it and it
   learns that its daemon is gone or serves another build. It does not boot. The
   message `assign` carries the query a workspace page's address holds. The page
   puts that query in its own address and boots as any page does, so a page
   reloaded later is a workspace page and nothing else learns of spares.
3. **Emacs** (`lisp/spare-page.el`). The spare is a view in a variable of its
   own, never in `zettel-workspace--webhost-views`, so no code that walks the
   workspaces' pages meets it. Taking it gives it the workspace's id, address
   and buffer name and puts it in the table. Its first draw, the bound on it and
   its hello are those of any new page view.
4. **Only a page the user is looking at the place of takes it**: a shown one, or
   one whose load button or gate was just answered. A page the daemon's verdict
   loads in the background makes its own view, so the spare is there when a key
   is pressed.
5. **It is made when nothing else is going on**: two seconds after the last
   input, with a page shown, every page's load over, the link settled, the lid
   open, at least one workspace that could take it, and the daemon's word that
   the machine is not short of memory (`AdmitSparePage`). All but the last is
   asked again once the daemon has answered. There is never more than one.
6. **It is ended, never mended**, when the link moves to another daemon, the
   webapp reloads, its stream ends, it loads again by itself, or it is not ready
   within 10 s. The next page drawn, shown or dropped, or the link moving, makes
   another. One that was lost is not made again at once, so one that is always
   lost cannot be made over and over.

A switch with no spare standing loads its page exactly as before. That is the
second of two quick first switches, or one while the machine is short of memory.

Two pages are compared by their daemon and their workspace, no longer by their
whole address, since the host name does not follow from the workspace any more
(`zettel-workspace--webhost-same-page-p`).

## The footer's open panel

The panel the reader left open was kept in the page's `localStorage`, which
belongs to the host name. The daemon keeps it now, one value a workspace, on the
workspace's record. A page is told it as it adopts its workspace, before its
footer is made, and tells each change with `SetFooterPanel`.

The daemon tells "never told" from "closed". A page at its workspace's own
address that finds it never told goes on with what its storage holds and tells
it once, so no footer opened closed after the deploy. Emacs may give the spare
only to a workspace whose choice was told, so no spare ever draws a choice it
does not know. A workspace's first load after the deploy is therefore its own
page's, and its later ones may be the spare. No case is left in which the choice
is lost.

## What it costs

One web content process with the bundle run and nothing drawn: about 57 MB, as
measured before it was built, and one process however many workspaces stand. The
owner approved it on 2026-12-26 for the figures measured then, below. The spare
as built adds 1 to 3 MB to that. Its processor time is about 40 ms once, after
its load, and nothing it repeats while it waits.

## How it is measured

In use, `zettel_latency_seconds` times every first switch as `switch_first`, and
those that took the spare as `switch_first_spare` too. `zettel_spare_pages`
counts the spares standing, apart from the workspaces' pages. The profile report
splits a switch that took the spare in a table of its own, from the instant the
page was given its workspace (`page.boot-timing`, `assigned_ms`).

`node test/switch-bench/run.mjs --spare`, run from `webapp/`, measures the tree
it stands in three ways, alternating in one run over the same served pages:

- **no spare**: every first switch loads its page;
- **spare ready**: a spare stands at every first switch, which hands it the
  page's address as Emacs does. Before the first switch it is watched while idle
  for 10 s, and the memory and the processor time it took are printed;
- **spare starting**: each first switch comes just as a spare is being made, once
  the page before it has settled, so it loads its own page while the spare loads
  beside it. A second switch quicker than that, made before the first page has
  drawn, finds no spare being made, and the bench does not measure it.

In every case a page is loaded and thrown away first, so no measured switch pays
for the program's first web view.

**Measured** before it was built, on 2026-12-25, with the page's wait held by the
bench: 20 first switches a case over four served pages, on a host at a load of
about 15. In ms, p50 / p95:

| | no spare | spare ready | spare starting |
| --- | --- | --- | --- |
| switch to the page's boot | 141 / 178 | 12 / 15 | 142 / 238 |
| boot to rows placed | 35 / 53 | 36 / 52 | 32 / 60 |
| rows placed to painted | 120 / 155 | 121 / 152 | 119 / 145 |
| whole first switch | 296 / 356 | 165 / 200 | 299 / 370 |

**Measured as built**, on 2026-12-26: 20 first switches a case over the same four
pages, at a load of 9 to 11. The screen was locked, so no page was given a
frame, and **the painting and the whole switch as built are not measured yet**.
The phases before the painting wait for no frame. In ms, p50 / p95:

| | no spare | spare ready | spare starting |
| --- | --- | --- | --- |
| switch to the page's boot | 168 / 260 | 6 / 9 | 165 / 213 |
| boot to rows placed | 46 / 87 | 41 / 56 | 46 / 90 |
| switch to rows placed | 212 / 347 | 48 / 62 | 211 / 276 |
| rows placed to painted | not measured | not measured | not measured |

A spare standing idle held 74 MB in the same runs. That is not the build: on the
same locked screen the branch that had measured 57 MB held 71, and this one with
the bench's own wait in place of the built one 72 to 73. The spare took 37 ms of
processor time over 60 s of standing idle and 40 ms over 10 s, so what it takes
is the end of its load.

To finish the measurement, run the bench again on an unlocked screen. After the
deploy the whole switch is also in `switch_first_spare` against `switch_first`.

The bench leaves out Emacs's own part of a switch, which it does not have.
