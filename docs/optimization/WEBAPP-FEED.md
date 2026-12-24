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

## The list, ranked

1. **Draw a row once a frame at most**, only its newest state, and yield between
   draws. An unshown page draws at a slow cadence and catches up when shown.
2. **Name the cause in `page.stall`**: which streams, frames and timers ran during
   the block, and how much of it nothing accounts for.
3. **Re-link mentions only where the targets changed.**
4. **Redraw only the part of a response that changed**: blocks and tree lines whose
   source is the same keep their HTML, their measured widths and their nodes.
5. **Send less from the daemon**: a newer state of a row replaces an undelivered
   one in a tail, so a long response is not marshaled once a fragment. Cut the
   `daemon.feed.row_placed` volume with it.
6. **The work every push repeats over the whole feed**: arranging all rows, the
   ended-turn sweep, the latest-prompt mark, the strict check, two deep compares.
7. **Page start**, once item 2 says what blocks it.

## Goals

- A tenth as many page stalls, and none over 0.25 s from drawing the feed.
- Feed drawing on unshown pages: a twentieth of today's.
- One push of a long response: under 4 ms, whatever its length.
- No stall of 0.1 s or more without a named cause.
