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

## What the daemon sends for a turn

Measured on 2026-12-23 without a profile: every activity row of the newest 400,000 stored
writes (2026-12-21 13:49 to 2026-12-23 20:30, 687 turns of main agents) was put through the real
feed resolver, its text cut into as many equal pieces as it had writes, and every published row
was weighed. So these are the pushes of a turn whose page is open. A tool call's first push is
rebuilt from its settled one. Subagents' rows are left out: 1.8 MB in all.

| Kind of row | Rows | Pushes | MB | Repeats what the page holds | MB that is new |
| --- | --- | --- | --- | --- | --- |
| Thinking | 5,037 | 274,765 | 468 | 96% | 20 |
| Response | 2,031 | 64,070 | 135 | 96% | 5 |
| Shell call | 7,899 | 15,695 | 76 | 2% | 75 |
| Other tools and subagent cards | 361 | 590 | 9 | under 1% | 9 |
| All | 15,328 | 355,120 | 689 | 84% | 109 |

New bytes count a text once, plus 60 bytes a push for the message around it.

| Per turn | Median | p95 | Most |
| --- | --- | --- | --- |
| Pushes | 163 | 2,114 | 14,373 |
| of them thinking | 83 | 1,704 | 12,427 |
| Bytes sent | 196 KB | 3.4 MB | 49 MB |
| of them new | 23 KB | 0.64 MB | |

- **The whole row is sent for each fragment**, and its text twice: once in the blocks the page
  draws, once in `ParsedProse.source`, which is 43% of the bytes of prose.
- **Checked against the live pages.** Matched by session and minute, the pages received 48,470
  `WatchFeed` pushes in that time where the replay expects 38,100 row pushes. In minutes with
  more than 20 pushes the pages had 0.71 of the expected number at the median.
- **The bytes are not what stalls a page.** The open pages were sent about 75 MB of rows in 50
  hours. Decoding a push takes 0.01 ms for plain prose and 0.4 ms for a tree of 8,200 characters.
  Drawing it takes 4.7 ms.
- **About half of all feed pushes change nothing a reader can see.** A thinking bubble shows one
  line in every state, and 171,000 of the 355,000 pushes come after a thinking row's first 200
  characters. Each still redraws the bubble.
- **The daemon keeps every version it sent**, up to 4,096 a feed. For the five daemon runs in the
  window that is 10 to 33 MB of rows, about 1.65 times that in Go's heap (measured), where the
  newest version of each row is 2 to 12 MB.

### What to build, in order

1. **A thinking push that changes nothing visible measures nothing.** Built. The first plan was
   to hold the text back until the bubble opens. Timing one push in headless WebKit (300 pushes of
   3,200 characters, load about 35, one run, 2026-12-24) showed where the time goes: 1.6 ms draws
   the text, 0.4 lays it out, and 4.1 measures the one visible line again a character at a time.
   So the text is still drawn on every push, and the line is measured only when something up to the
   end of the first word past it changed (`webapp/src/feed/line-stands.ts`). That last part fell
   from 4.1 to 1.6 ms, most of which is the wait itself. A bubble already full is also no longer
   typed out, which hid and showed its text again on every push. Because the page always holds the
   newest text, copying, finding and opening cannot meet an older one, and a row that cannot be
   read is refused as before. `page.stream-cost` counts the lines measured and those left standing.
   Interim responses gain the same way.
2. **The retained log keeps the newest version of each row.** Built. Every publication keeps its
   place and sequence, so which reconnects the log can answer is unchanged, and all versions of a
   row between two removals share the newest (a pinned row that settles starts afresh). A replay hands each over in the first place the
   reader has not seen, and again after a removal or a context cut, which is where a page judges it anew. Tested against the full log at every position of 200 mixed sequences.
3. **A growing row is sent as its growth.** Not now (2026-12-23): bytes are not what stalls a
   page, and both ends would hold state that can disagree. Worth it once the daemon's processor time
   for encoding, or a remote page on a slow link, shows it. The design: the writer of one `WatchFeed` stream compares a row
   with the last one it sent on that stream, and sends what stays (blocks, tree nodes, bytes) and
   what follows. The first push of a row on a stream is whole. The base is always an earlier
   message of the same ordered stream, so a missing base is impossible, not unlikely. Prose falls
   from 603 MB to about 24.
   Checked with `perf-store` and `perf-shim`: independent of delivering fragments without storing
   them, in either landing order. The comparison runs on the folded row, never on fragments. A row
   may jump ahead by a lot in one push, or not change. A row that does not continue the last one
   sent (a closing frame that differs, a parse that changes an earlier block) is sent whole.
4. **Shell output that is folded away** is then the largest part, 75 of 109 MB. It is worth a look
   only after the first three.

Not chosen: sending a row at most once per interval. Fragments arrive about 53 to 83 ms apart, so
an interval short enough not to be seen saves little. The store's write times cannot show the
spacing, because the store writes fragments in batches.

## Page start, the feed's share

220 page starts in the same logs. From the feed's mount to its first page painted takes 130 ms at
the median and 541 at p95, and 81% of that is between placing the rows and painting them: 104 ms
at the median, 500 at p95. A page of 30 rows or more takes 248 ms, about 5.3 ms a row. The
daemon's answer takes 15. Of the 36 stalls near a page start, 32 (7.0 of 8.2 s) fell while the
rows were placed or painted, by time and not by proof. Page start belongs to `perf-switching`.

### The newest rows first

Built, and since 2026-12-26 on a page nobody sees too. A page that opens at its tail draws the newest rows that fill the
view, and the rest of the same page above them after the first frame (`webapp/AGENTS.md`, "A PAGE
THAT OPENS AT ITS TAIL IS PLACED IN PIECES"). Measured on 2026-12-24 at 04:11 in headless WebKit,
one run before and one after, at loads of 21 to 24. Milliseconds from the daemon's answer.

| Page | First frame painted | Longest block | Page whole | Rows in the first frame |
| --- | --- | --- | --- | --- |
| 40 mixed rows: 25 thinking, 10 plain, 5 trees | 222 to 105 | 170 to 84 | 222 to 265 | 40 to 9 |
| 40 plain rows | 38 to 38 | 30 to 28 | 38 to 71 | 40 to 34 |
| 40 thinking rows | 251 to 246 | 180 to 175 | 251 to 246 | 40 to 40 |
| 5 trees | 82 to 75 | 72 to 64 | 82 to 109 | 5 to 4 |

- **The gain is on a mixed page alone**: half the wait for the first frame, for a page that stands
  whole 43 ms later, above the view.
- **40 short plain rows gain nothing**, because the view holds 34 of them.
- **40 thinking rows gain nothing** for the same reason: at one line each they stand 1,461 px tall,
  and the first frame asks for 1,350, one and a half views.
- Differences of up to about 20 ms are noise: a page of one row, which the change does not touch,
  read 46 before and 27 after.
- **It saves no layout.** Layouts forced by a script reading them went from 187 to 194 on the mixed
  page and from 1 to 5 on the plain one, one a landing. The frames' own layouts are not counted.

### What a page of bubbles still spends its time on

Traced on 2026-12-24 at 04:15 to 04:20, one run a case, at loads of 17 to 26: the branch
alone, and a scratch merge of it with `perf-switching`, which measures boxes in one pass a frame.
Milliseconds the main thread was busy, painting included.

| 40 rows | The branch alone | With `perf-switching` |
| --- | --- | --- |
| Plain | 38 | 40 |
| Thinking, 33 characters, nothing hidden | 40 | 43 |
| Thinking, 260 characters | 201 | 58 |
| Thinking, 1,720 characters | 238 | 76 |
| Mixed | 238 | 177 |
| Layouts forced, thinking | 284 | 6 |
| Layouts forced, mixed | 194 | 29 |

- **A thinking row costs 6 ms because its one visible line is measured, not because of the text it
  hides.** Every box that hides text was measured three times (once for its text, twice for its
  size), a character at a time: about 210 rectangles read a time. The one pass measures it
  once, with every other box of the frame, near the cut alone.
- **The hidden text itself costs about 0.45 ms a row** of 1,720 characters. It stays drawn, so that
  copying, finding and opening never meet an older text.
- **Of the 29 layouts left on the mixed page**, 10 are the five trees' own (`src/bubble/body.ts`,
  two each), 10 are the one pass's, two in each frame that draws new boxes, 7 follow the tail, one a
  landing, and 2 decide how much the first frame holds or were not traced to a function.

## Second reading, 2026-12-24

The logs from 2026-12-23 13:36 to 2026-12-24 01:22, before any of this team's changes ran
live. The machine was loaded for much of it, so read the shares, not the milliseconds.

- **Feed drawing is still the page's work**: 659 s for 89,146 pushes, and 617 s of it (94%) on
  pages nobody was shown. 971 stalls blocked pages for 387 s, 7.9 s at worst. The worst are all
  bursts of a hidden page's pushes, which drawing only the newest state removes.
- **Drawing only the newest state loses no report.** A row still waiting may be replaced only
  when the card's own reading proves its draw would refuse nothing. One it would refuse stays
  where it arrived, and is drawn and refused there. Being built in `feed-draw-newest-only`.
- **The feed writes more than half of the daemon's ordinary log**: about 113 MB in ten hours, 82 of
  it `daemon.feed.row_placed`. Half of those records come in runs of about 30 within a millisecond, a
  page of history placed row by row. A run becomes one record, in `feed-log-volume`.
- **A daemon that handed its workspaces over keeps their feeds**, about 787 MB five hours later
  (found by `release-handed-over-views`). `feed-release-workspace` adds the release.

Measured and not worth doing:

- **Arranging the whole feed on every push** costs at most 0.3 ms with 150 one-response rows on the
  page: 1.1 ms a push on an empty feed, 1.4 on 50 rows and on 150 (150 pushes each, headless
  WebKit, one run, load about 98).
- **The held section in the retained log**: 883 changes in ten hours over every workspace, against
  102,534 rows placed.

**Page start is worth building.** 40 mixed rows, 5 of them trees of 78 branches, 6,546 px tall in a
900 px window, headless WebKit, one run each at a load of 30 to 49:

| | Drawing the rows | To the first frame after it |
| --- | --- | --- |
| Today | 199 ms | 168 ms |
| With `perf-switching`'s one measuring pass | 192 ms | 19 ms |

Drawing is what is left, about 25 ms a tree, and six sevenths of it is out of view. So a page opening
at its tail will draw the rows that fill the view, paint, and place the rest above them as an older
page is placed. Being built in `feed-page-tail-first`.

**One slow database write held up every workspace's feed.** One lock guards all the feeds in the
daemon. It was held past 250 ms at least 292 times, 282 of them by a turn's streamed updates, all
within 4 h 21 min (2026-12-23 23:16 to 2026-12-24 03:37): 408 ms at the median, 3.1 s at worst.

- The speed a settled block is revealed at was written to the database under the lock. It is now
  written in the background.
- The footer was told under the lock where an entry was drawn, and could read the database to answer.
  It is now told after the release.
- Work a hold left for after its release could be passed by the next hold's work, so two writes of one
  row could run in the wrong order. Its place in the queue is now taken before the release.
- How much of the wait this ends is inferred: 78% of the long holds overlapped a slow database call,
  against 26% by chance. The number of `daemon.feed.lock_held` records after it lands settles it.

Waiting: the 110 stalls on shown pages (26 s) are read again once stalls name their cause live.

## Third reading, 2026-12-26, on the live system

Three windows: before (12-23 13:36 to 12-25 14:47), after the first deploy (to 12-26 02:55) and
after the last (to 09:58).

| | Before | First deploy | Last |
| --- | --- | --- | --- |
| Page stalls per 1,000 feed pushes | 18.7 | 13.0 | 0.6 |
| Holds of the feed lock past 250 ms per 1,000 vendor calls | 14.6 | 1.5 | 1.9 |

- Feed drawing on unshown pages fell from 7.75 to 2.06 ms a push received. The goal is 0.39.
- A push of mention targets fell from 16.6 to 12.3 ms, and 107 page loads each spent 74 ms on such
  pushes in their first minute.
- Of the 11 lock holds left, 9 look like pauses of the whole process. That is inferred.

### What was built on it, and the live figure each change moves

| Change | Where it is read | Before |
| --- | --- | --- |
| The slowest push of a stream names its row's kind and length | `slowest` on `page.stream-cost` | One push of 1,057 ms on 12-26 at 05:49, unexplained |
| A pause of the whole daemon is recorded, apart from the Mac's sleep | `daemon.hoststall.paused` and `daemon.hoststall.slept`, beside `daemon.feed.lock_held` | 9 of 11 holds inferred to be pauses |
| A page's first rows are drawn with their names linked | `WatchWorkspaceMentions` ms in a page's first `page.stream-cost`; `feed.open-answered` to `feed.page-painted`; `mentions_ms` on `daemon.server.open_feed` is what it costs the daemon | 74 ms a page load |
| An unshown page rests 10 s between draws, no longer 1 | `WatchFeed` ms a push received on unshown pages, and its `superseded`; `page.show-caught-up` must stay at one turn | 2.06 ms |
| An unshown page's feed opens in pieces | `page.stall` naming `unary:OpenFeed` on unshown pages; `pieces` on their `feed.page-whole`; `placed_by=unseen` no longer occurs | Read from the same records |

Names in the first rows, headless WebKit, 50 rows and 150 names, three loads each, load about 15:
the names came 117 to 130 ms after the rows and drew 6 of 9 texts again. Now they are there before
the rows are placed and nothing is drawn again, and the daemon's answer to the painted page went
from 180 to 210 ms to 109 to 128.

**What may rest is one state.** A rest of 10 s with no other rule would gather many separate rows, and a
show would draw them all before its first frame. So a second frame that replaced none ends the rest,
and a show draws at most one state a queue, as it nearly always did with a rest of 1 s.

The switch bench, a turn running in all four pages (`--arriving 100`), 2026-12-26 at 11:28 to 11:32,
load about 12. A page switched to, p50 and most in ms, by which build ran first:

| | Rest of 1 s | Rest of 10 s |
| --- | --- | --- |
| Old build first, 8 switches each | 47, 59 | 43, 55 |
| New build first, 12 switches each | 50, 63 | 50, 57 |

- Every one of the 19 pages that held a state drew it in one turn, before its first frame.
- A page was unshown for up to 7.5 s there, so no rest ran its full 10 s.
- Two resting rows instead of one cost a show about 5 ms more, which is why only one may rest.

## The list, ranked

1. **Draw a row once a frame at most**, only its newest state, and yield between
   draws. An unshown page draws at a slow cadence and catches up when shown.
2. **Lay out only the branches of a tree that changed**, and touch only their lines.
3. **Name the cause in `page.stall`**: which streams, frames and timers ran during
   the block, and how much of it nothing accounts for.
4. **Re-link mentions only where the targets changed.**
5. **Page start**, and whatever else item 3 then names.
6. **Send less from the daemon**, in the order given above. The `daemon.feed.row_placed` volume is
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
