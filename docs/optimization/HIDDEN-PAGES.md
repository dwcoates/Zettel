# Taking hidden pages out of their window

Status: measured on 2026-12-26 and not built. It saves memory, but it slows the
switch back to the page and stops Emacs while the page returns.

## The idea

Emacs hides a page by moving its view off screen. The view stays in the window,
so WebKit takes the page for visible and never clears it. Taken out of the
window, the page is hidden to WebKit, which then gives back what it can. The plan
was to do that to a page hidden for some minutes, past the time the four pages
left last keep their drawn layers, and to put it back before it is shown.

## What was measured

Webapp of master at `a5149d4f87`, so with the freed children and the kept layers.
A standalone program with one web view a page, over the retention server
(`webapp/test/retention/serve.ts`), showing three real feed pages of 17 to 56
rows. Every page was told it keeps no layers and was sent a row every 10 s. The
program was not the active app, and WebKit's check for a covered window was off,
since the owner's windows covered it. The host was at a load of 14 to 27, so a
95th percentile here says little.

### Memory

Out of the window for about 3 minutes, one run of each page, in MB:

| | page 1 | page 2 | page 3 |
| --- | --- | --- | --- |
| stays in its window | 121 | 127 | 113 |
| out of its window | 91 | 91 | 86 |

Most of it comes only with WebKit's second clearing, about two minutes after the
page left. A minute after it left, the saving was 11 to 17 MB.

**Going out for a few seconds and coming back no longer saves anything**: 0 to
2 MB after 7 s out, on built pages of 50 and 200 rows. On 2026-12-24 it had
saved about 45 MB, before the two changes above. The page would have to stay out.

### The switch back

21 switches a case, after the page was hidden for 2 minutes or more:

| | stays in its window | out of its window |
| --- | --- | --- |
| memory at the switch, mean | 135 MB | 99 MB |
| switch to the first frame, p50 | 62 ms | 73 ms |
| the same, upper quartile | 70 ms | 142 ms |
| longest stop of the program's main thread, p50 / p95 / max | 5 / 5 / 5 ms | 16 / 94 / 254 ms |

The stop is the reason, and in Emacs it is a stop of the whole editor, typing
included. The cause is inferred, not traced here: a program's main thread waits for
the page's process when its view joins a window, for up to a quarter of a second. `lisp/panels.el` records the
same wait in Emacs, 15 to 100 ms, and keeps the feed's window through a switch to
avoid it. An earlier run, with pages hidden for 40 s, had equal medians (54 and
49 ms), the same 251 ms at worst and a saving of 18 MB.

Once shown, the pages themselves drew as fast (61 and 56 ms at the median).

### Processor time

A page out of its window took more, not less: 0.9 to 1.1 s over 170 s, against
0.6 to 0.7 s. Part of it is the clearing, about 0.1 s each time.

### What a page out of its window misses

Nothing was found missing in these runs: every row sent was there at the show,
and its timers went on once a second, as those of a hidden page in the window did
here. Focus, drag and drop and what a page reports as seen were not tried.

## Why it stopped here

The goal is less memory with no switch slower. The stop is WebKit's own wait at
the moment a view joins a window, so no change to when Emacs asks for it removes
it: put back early, it interrupts typing in place of the switch.

## The two goals, read from the live system on 2026-12-26

Every figure in this section is live, from the daemon's once-a-minute record of
each web content process (`daemon.webfootprint`). Everything above is from a
bench. The freed children landed at 08:18 on 2026-12-26 and the spare page, the
last of this work's neighbors, at 09:26.

| | 2026-12-17 to 12-23 | the 24 h before the landing | 08:30 to 10:18, after it |
| --- | --- | --- | --- |
| all web content processes, mean | 1.58 GB | 2.32 GB | 3.01 GB |
| the same, p95 | 4.11 GB | 6.15 GB | 5.17 GB |
| processes, mean | 10.6 | 12.8 | 16.4 |
| workspace pages loaded over 10 min, mean | 181 MB | 188 MB | 212 MB |
| the same, readings under 125 MB | 30% | 21% | none of 414 |

A page loaded over 10 minutes includes the one shown, since the records before
the landing do not tell it apart. After the landing it can be: pages hidden for
over 10 minutes held 214 MB on average, and 169 MB from 09:38 on. None of the 371
readings was under 125 MB.

- **All pages together under 0.7 GB: NOT MET.** The mean went up, not down.
- **A page not shown under 125 MB: NOT MET.**
- **What of it is this work's: nothing that can be seen.** The freed children save
  61 MB on a bench page after 1,200 pushes in an inactive window, and no live
  figure shows it.
- **How far the last column can be trusted.** It is under two hours, in which the
  webapp was reloaded five times. Each reload loads pages anew, and 9.9 of the
  16.4 processes were under 10 minutes old. So it does not show that the landing
  made pages heavier. It does show that neither goal is near.

What holds the rest:

- **Two views that are never ended** held 0.6 GB between them from 09:38 on, most of
  the goal by themselves: 488 and 209 MB at 10:18, both 20 hours old. They belong
  to no workspace: they are the sidebar and the view behind the pages. Each webapp
  reload left whole old documents in them, fixed since (`STANDING-VIEWS.md`).
- **The number of pages**: 11 loaded on average. At 125 MB each they alone would
  be 1.4 GB, so the first goal cannot be met by smaller pages without fewer of
  them.
- **Pages just loaded**, 1.6 GB of the 3.0 in that window, from the day's landings.
