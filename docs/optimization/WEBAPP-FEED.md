# Drawing the feed: what costs, and what is done about it

Led by `perf-webapp-feed`, a team of area 9. Read on 2026-12-23 from three days
of the webapp's logs (888 `page.stream-cost` windows, 335 `page.stall` records),
without a profile session. The new repository's records begin on 2026-12-23.

## What was found

- **Feed pushes take nearly all the drawing time**: 227 s for 48,167 pushes, 4.7 ms
  each. The next is `WatchWorkspaceMentions`, 30 s for 728 pushes, 41 ms each and
  1.6 s at most. Every other stream together is about 10 s.
- **82% of the feed's drawing is on pages the host was not showing**, 186 of 227 s.
- **A growing response is redrawn whole on every push.** Traced on 2026-12-23,
  19:10:02 to 19:10:06, in `first-output-joined-prompts`: about 330 pushes were
  drawn back to back in one block of 4,351 ms, against 4,776 ms of feed drawing in
  that minute. The gap between two draws grew from about 12 ms to 42 ms as the
  text did.
- **The page never yields while pushes are queued.** `FrameQueue.drain` hands them
  over in one chain of microtasks, so no frame is painted until the queue is empty,
  and every draw but the last is never seen.
- **Each draw forces a layout**, because following the tail reads and writes the
  scroll position after every push, on an unshown page too.
- **Mention targets re-link every drawn text on every push**, whatever changed.
- **Stalls, by what was nearest to them.** This is a match by time, not a proof:
  on an unshown page with no single slow push 203 stalls and 88 s, no cost record
  in the minute after 31 and 35 s, shown page 36 and 13 s, page start 38 and 9 s,
  mentions 21 and 4 s, a show or resize 6 and 1 s.

## What one push costs

One response growing over 300 pushes, drawn by the page's own `drawFeedResponse` in
headless WebKit on 2026-12-23, one run on a shared machine. Milliseconds a push.

| | Tree, 8,200 characters | Plain prose, 3,860 |
| --- | --- | --- |
| The draw, mean | 11.5 to 12.1 | 1.6 |
| The draw and the tail, last ten pushes | 21 | 2.5 |
| The tree's or the prose's HTML alone, no layout | 6.6 to 7.0 | 0.17 |
| Mentions linked in it, 150 names | 0.6 | 0.25 |
| Following the tail | 0.6 to 0.8 | 0.1 to 0.2 |
| Decoding | 0.15 | 0.01 |
| Strict check and deep compares | 0.2 | 0.03 |
| The daemon's parse, timed apart | 0.32 | 0.19 |

The machine was about to be overloaded when these were taken (20:35), so read them as
proportions. `tree-layout-incremental` measured its own at 21:31 and 22:19, one run each at a
load of about 30: 12.1 ms a push to 2.2 for a tree of 78 branches, and 22.3 to 1.9 over the
last ten. Plain prose read 1.8 before and 2.0 to 2.2 after, to be read again on a quiet host.

- **Laying out a metaprompt tree is the cost**: every branch is parsed, wrapped and
  measured again on every push, though only the last one changed.
- Rows already on the page add nothing measurable: 7,900 elements against 600.
- Not measured here: arranging the rows, and the painting after the draw.

## The list, ranked

1. **Draw a row once a frame at most**, only its newest state, and yield between
   draws. An unshown page draws at a slow cadence and catches up when shown.
2. **Lay out only the branches of a tree that changed**, and touch only their lines.
3. **Name the cause in `page.stall`**: which streams, frames and timers ran during
   the block, and how much of it nothing accounts for.
4. **Re-link mentions only where the targets changed.**
5. **Page start**, and whatever else item 3 then names.
6. **Send less from the daemon.** A push costs it a parse and a marshal of the whole
   response, small beside the page's draw. The `daemon.feed.row_placed` volume is
   worth a look on its own.

Dropped on the measurement: speeding up the strict check and the deep compares.

## Goals

- A tenth as many page stalls, and none over 0.25 s from drawing the feed.
- Feed drawing on unshown pages: a twentieth of today's.
- One push of a long response: under 4 ms, whatever its length.
- No stall of 0.1 s or more without a named cause.

## Times left out of every reading

- 2026-12-23, about 20:35 to 21:20: the machine was overloaded, so no timing taken then counts.
- 2026-12-23, from about 21:35 until the unfinished daemon handover ends: every metric of
  Emacs and of the web pages (process count, open files, memory) reads 0. Zero there means not
  measured, never saved.
