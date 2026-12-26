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
