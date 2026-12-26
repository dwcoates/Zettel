# Zettel Emacs's own init

What `emacs/early-init.el` and `emacs/init.el` cost before any of Zettel's Lisp
loads, what was done about it, and what was left alone.

Measured 2026-12-24 on the owner's Mac (High Power Mode, load average 34 to
135), Emacs 30.2 as Zettel builds it.

## Result

Everything below counts the process's own instructions, which another program's
load does not change. An empty batch Emacs that reads only `early-init.el`
takes 1.73 G and 0.13 s of CPU, and "net" is what is above that.

| Start | Before | After | Net before | Net after | Left |
|---|---|---|---|---|---|
| The packages have native code (every session after the first) | 5.33 to 5.51 G, 0.40 to 0.42 s | 2.64 to 2.67 G, 0.20 to 0.22 s | 3.67 G, 0.28 s | 0.92 G, 0.08 s | 25% |
| The packages are bytecode (the first session after an install) | 3.69 to 3.75 G, 0.26 to 0.27 s | 2.64 to 2.65 G, 0.19 to 0.20 s | 1.99 G, 0.14 s | 0.92 G, 0.07 s | 46% |
| As above, and Emacs has no stubs yet (the first start of all) | 4.7 G, 2.1 s | 2.64 to 2.65 G, 0.19 to 0.20 s | 2.97 G, 2.0 s | 0.92 G, 0.07 s | 31% |

- The goal was a third or less. The everyday start meets it, and so does the
  first of all. The first session's later starts do not.
- Emacs collected garbage 6 times (44 ms) in the everyday start and now does
  twice (15 ms): once in `early-init.el`, and once when the limit is put back.
  The limit is put back before the person's files, so what they and Zettel load
  is collected as it always was.
- Preparing takes 1.4 s, once for each set of files.
- The native code goes in at the first pause: 61 libraries, 0.19 s of CPU in
  all, about 3 ms a library, with a pause of 50 ms between two.

Each number is three runs in a row, before and after on the same host, in the
same minute. They are batch runs. No window was opened, so what a frame, the
server and the window system add is not in them, and was not changed.

## What it cost, by part

The everyday packages as bytecode, stubs already compiled, in millions of
instructions:

| Part | Cost |
|---|---|
| The user's configuration and the log's sites (two files, uncompiled) | 213 |
| The packages (18 autoloads files) | 199 |
| Recent files, history, places, reverting | 288 |
| The theme | 255 |
| How it looks and edits | 70 |
| Evil | 1097 |
| Evil's collection | 15 |
| Ivy and counsel | 113 |
| Company | 22 |
| The leader's keys | 45 |

Four things that come out the same every time stood behind most of it:

- **Opening native files.** Each costs 20 to 23 M, more than reading the same
  library's bytecode. An everyday start opened about 60.
- **Finding a stub's file.** Evil advises six primitives, and native code
  passes by the advice of a primitive that has no stub. Emacs keeps each stub
  in a file, and loads its whole native compiler to work out the file's name:
  460 M. With no file yet, it compiles them: 2 s.
- **Compiling one method dispatcher**, for which it loads the byte compiler.
- **Searching for libraries.** The load path is 45 directories once the
  packages are on it: 270 M over a start.

## What was done

`emacs/zettel-prepared.el` says how a start uses what was prepared, and
`emacs/zettel-prepare.el` how it is made. Each step on the bytecode packages,
in the prototype:

| Step | Whole start |
|---|---|
| Before | 3728 M |
| No garbage collected while it runs | 3419 M |
| The init files compiled | 3346 M |
| One autoloads file, compiled | 3237 M |
| The theme's macro expanded ahead | 3209 M |
| The stubs in one file, the dispatcher compiled | 2952 M |
| The libraries loaded by their full names | 2691 M |

Loading them as bytecode, with the native code left for a pause, is what brings
the everyday start down to the same number.

**What changes for the person.** After each of the two inits, every variable,
function, autoload with its docstring, property, face and feature was written
out and compared. The differences:

- The compilers and their helpers (`bytecomp`, `comp`, `cl-macs`, `gv`, `rx`,
  `icons`, `warnings`) are not loaded. Each is still loaded by its first use.
- The libraries' functions are bytecode until the first pause.
- Emacs's own libraries among them (`which-key`, `recentf` and others) come with
  native files that cannot be loaded late, so Emacs compiles each again, once,
  in the background, as it does the packages. A person who turned that compiling
  off, or has no compiler for it, keeps bytecode there.

A function that the person, or a package, redefined or removed before the pause
stays as they left it. One that two of these libraries define, or one defines
twice, keeps its bytecode, since Emacs cannot tell which definition stands.

**Loading a package later was judged and left out.** Every one the defaults turn
on is a mode that acts on the first key or file, so its cost would only move to
that key.

**What is stale never runs.** The index holds a hash of every file the prepared
ones were made from: the init directory, the checkout's files that init loads,
the theme and its macros, the person's own `packages.json`, and any library that
is neither Emacs's nor a package's. For each package, the person's own too, it
holds the autoloads and the installer's stamp, which names the commit and the
Emacs build. It also names the Emacs build, the checkout, the load path and the
prepared files themselves. A start works all of that out again, for 37 M, and
runs from its sources when anything differs.

A package edited by hand after it was installed is the one thing it does not
see: the installer's stamp stands for the package's files. The libraries
themselves are never copied, but the list of them, the stubs and the method
dispatchers could be out of date then. One whose compiled file was removed by
hand stops the start, saying it cannot open that file. Removing the package's
directory and running `zettel-emacs-refresh` installs it and prepares again.

## A dumped image: rejected

Emacs can write its state after init to a file and start from that.

- **With the stubs in it, it does not start.** Emacs looks for the stubs' native
  code inside the app's bundle, does not find it there, and stops.
- **Without the stubs it saves only loading.** It takes 1.76 G to an empty
  prompt, but modes, hooks and the theme still have to be turned on, and the end
  of init comes at 2.99 G. The prepared start reaches it at 2.65 G.
- It is a 29 MB file tied to one Emacs binary, one set of packages and one
  checkout, and it holds the code itself, where a prepared start holds no copy
  of a library.

## What remains

Of the 0.92 G net, in millions: finding what was prepared 50, the environment
and the packages 100, file modes 68, the theme and looks 193, Evil 238, its
collection 62, ivy and counsel 90, company and the keys 68, and the one
collection of garbage at the end 58. Nearly all of it is the libraries' own
code. No part repeats work any more.

A landing that changes a file under `emacs/`, or one of the three `lisp/` files
init loads, makes the next start run from its sources, once.

## How to measure it again

With `CHECKOUT` a checkout, and `HOME_DIR` a Zettel home of its own, never the
installed one, whose `emacs/packages/` was cloned from an install (`cp -c -R`)
and whose `state/env` holds `("PATH=/opt/homebrew/bin:/usr/bin:/bin")`:

```bash
EMACS="/Applications/Zettel Emacs.app/Contents/MacOS/emacs"

# Prepare. Leave it out to measure a start from the sources.
env -i HOME="$HOME" ZETTEL_HOME="$HOME_DIR" PATH=/usr/bin:/bin "$EMACS" \
  --init-directory "$HOME_DIR/emacs" --batch \
  --load "$CHECKOUT/emacs/early-init.el" --load "$CHECKOUT/emacs/zettel-prepare.el" \
  --eval '(zettel-prepare-command)'

# One start up to Zettel, which is stood in for. Leave out the load of init.el
# for the empty Emacs.
env -i HOME="$HOME" ZETTEL_HOME="$HOME_DIR" PATH=/usr/bin:/bin /usr/bin/time -l "$EMACS" \
  --batch --init-directory "$CHECKOUT/emacs" --load "$CHECKOUT/emacs/early-init.el" \
  --eval "(provide 'zettel)" --eval '(setq after-init-time nil)' \
  --load "$CHECKOUT/emacs/init.el" --eval '(setq kill-emacs-hook nil)'
```

`instructions retired` is the count above, and `user` plus `sys` the CPU time.
`after-init-time` is unset because magit's autoloads ask whether init is over.
