# The two web views that never end

Status: found and fixed on 2026-12-26. Each reload of the webapp left whole old
copies of it in these two views. Now the new document takes the old one's place.

## Which two they are

Emacs keeps two web views of its own for the whole session, each in a WebKit web
content process of its own that no workspace claims:

- **The sidebar** (`lisp/sidebar-view.el`, `?sidebar=1`), 488 MB at 10:18 on 2026-12-26.
- **The chrome view** (`lisp/webhost.el`, `?host=1`), 209 MB then. It draws the
  background behind the pages, a held-back page's load button and the cold gate.

The records name them. Process 87542 started at 14:22:50 on 12-25, the second
`elisp.webhost.created` was logged, and 87988 at 14:22:57, the second
`elisp.sidebar-view.created` was.

## What the live records showed

- **The size does not follow the age.** The sidebar began at about 155 MB, stood at
  260 to 335 through the night, and swung between 270 and 650 while in use.
- **It does not follow the content.** The sidebar holds 2,600 to 9,800 elements and
  the chrome view 33. From 02:28 to 09:11 the lid was closed, so the sidebar's
  document had drawn nothing (48 elements), and its process still held 236 to 335 MB
  through five more reloads.
- **Memory was there to give back.** At 20:52 all but one of the pages' processes shrank
  within a minute, the sidebar from 278 to 173 MB, with no reload.

## The cause

Emacs loaded each of the two views again at a new address, since the address states
the reload generation (`&reload=N`). WebKit keeps the last documents a view left for
another address, whole, so that going back is instant. Such a copy is the entire
webapp: its code, its data and its drawn rows. There were 26 reloads in those 20 hours.

A workspace page should not have this, because it loads again at its own address. The
sidebar loaded that way on the bench left one document alive and rested at 178 MB.

## The fix

`zettel-workspace--webview-load-document` has the document replace itself
(`location.replace`), so nothing is left to go back to. A view with no process, no page
yet, or a foreign site in it is navigated as before: there the script could be refused.

## Measured on a bench

A standalone program with one web view, not the active app, over a scripted daemon with
48 to 60 roster rows. The views, their sizes and the bundle are the real ones. "Documents"
counts the HTML documents alive in the process (`heap`).

| after five loads, at rest | as it was | replaced |
| --- | --- | --- |
| sidebar, 60 roster pushes after each load | 316 MB, 3 documents | 190 MB, 1 |
| chrome view | 146 to 225 MB, 4 documents | 86 to 110 MB, 2 |

- **The saving is 125 MB for the sidebar and 40 to 140 for the chrome view.**
- **A reload is as fast**: 130 and 140 ms to drawn rows, against 136 and 143 (32 loads).
- **Nothing else grows.** With WebKit's keeping of documents turned off, a sidebar rested at 168 MB after 2,000
  pushes and eight loads. 200 size changes and 60 theme changes added nothing to either view.

Not known: how long WebKit keeps a copy when nothing reloads, and what drives each swing
while the sidebar is in use. Three documents should let more garbage gather between
collections, so the swings should shrink too, but that is inferred.

## What is left, and not built

A fresh sidebar is about 140 MB and a fresh chrome view 105, against 16 for a blank page.
Both views load the workspace page's code too, which they never draw. Without it a bench
sidebar was about 40 MB smaller and the chrome view about 10. That is under the 100 MB
that would make it worth building.

## Reading the gain live

The views change at the first reload after Emacs has the new Lisp. A copy kept from
before it may stand until WebKit drops it, so the first clean reading is of an Emacs
started after the deploy.

1. Check the way of loading: `elisp.webview.document-load` says `how=replaced` for both
   views at each webapp reload. `navigated` there means the fix did not apply.
2. Find the two processes: the ones in `daemon.webfootprint` with no `workspace`, whose
   `elapsed` is about Emacs's own age.
3. Compare the same age of view, after several reloads. Before the fix, on 12-25 to 12-26:

| hours after Emacs started | sidebar, median | chrome view, median |
| --- | --- | --- |
| 0 to 1 | 264 MB | 112 MB |
| 1 to 4 | 369 MB | 145 MB |
| 4 to 8 | 302 MB | 138 MB |
| 8 to 12 | 305 MB | 117 MB |
| 12 to 18 | 279 MB | 150 MB |
| 18 to 20 | 330 MB | 176 MB |
