;;; test-helpers.el --- Shared test infrastructure for Zettel -*- lexical-binding: t; -*-

;;; Commentary:

;; Shared stub layer and test utilities for all Zettel test files.
;; Each per-module test file requires this before defining tests:
;;
;;   (require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))
;;
;; REQUIRED, NEVER LOADED: this file loads every production module, about 0.7s
;; of CPU, and one batch process holds many test files.  Loading it from each
;; of the 109 files cost 83s of a full run's 162s (2026-12-23).  A process loads
;; all its files before it runs any test, so what one file's top level
;; redefines stays redefined for every other file's tests.
;; `test-rules-suites.el' holds every file to this.

;;; Code:

(require 'ert)
(require 'cl-lib)
(require 'subr-x)

;;;; ---- Batch-only contract ----
;;
;; This file is BATCH-ONLY scaffolding (`emacs -batch -Q -l ert ...').
;; Loaded into a live interactive Emacs — e.g. by a blanket hot-reload
;; of touched .el files — its load-time side effects would poison the
;; running session: every external-boundary wrapper replaced with an
;; error guard, `ZETTEL_STATE_DIR' pointed at a throwaway temp dir,
;; file logging disabled, the whole module reloaded under a stubbed
;; `file-notify-add-watch' (killing live watchers), and async merge
;; dispatch forced synchronous.  That exact incident occurred: the web
;; frontend died with "daemon never became ready: EXTERNAL BOUNDARY
;; UNMOCKED" after test-helpers.el was hot-loaded into the main Emacs.
;;
;; Every such side effect below is therefore gated on `noninteractive'.
;; In an interactive session this file loads as an inert no-op (the
;; fboundp/boundp-guarded stubs aside) and announces itself instead.
(unless noninteractive
  (display-warning
   'zettel-workspace-test
   (concat "test-helpers.el loaded in an INTERACTIVE session — "
           "batch-only test scaffolding skipped (boundary guards, "
           "state-dir redirect, module reload, log/merge/defer "
           "overrides).  Run the suite via `emacs -batch' instead.")
   :warning))

;;;; ---- Background priority ----
;;
;; Every test run happens at the host's BACKGROUND priority, so test load
;; can never starve the owner's live runtime (daemon, shim, store,
;; sidecar, Emacs).  `bin/background.sh' demotes a run and exports
;; ZETTEL_BACKGROUND_PRIORITY; a bare `emacs -batch -l lisp/test-*.el'
;; skips it, so the batch harness refuses to load without the marker
;; rather than run at normal priority.  Reading the environment is all
;; this does: the priority itself is the helper's to set and verify.

(defun zettel-workspace-test--require-background-priority (marker batch-p)
  "Signal unless a BATCH-P run carries the background-priority MARKER.
MARKER is the value of ZETTEL_BACKGROUND_PRIORITY.  An interactive
load (BATCH-P nil) is already inert and is never refused."
  (when (and batch-p (or (null marker) (string-empty-p marker)))
    (error (concat "Zettel tests REFUSED TO START: tests run only at "
                   "background priority, through bin/background.sh.  Run "
                   "`bin/background.sh emacs -batch -Q -l ert -l "
                   "lisp/test-<module>.el -f ert-run-tests-batch-and-exit' "
                   "from .  "
                   "ZETTEL_BACKGROUND_PRIORITY is unset, so this run "
                   "was never demoted"))))

(zettel-workspace-test--require-background-priority
 (getenv "ZETTEL_BACKGROUND_PRIORITY") noninteractive)

;;;; ---- Stub layer ----
;; Provide no-op stubs for vterm/evil/persp APIs so we can load
;; loader.el in a vanilla Emacs -Q environment.

;; No vterm stubs: Zettel has no vterm frontend, so no production code
;; path reaches a `vterm-*' symbol.  A test that still calls one is testing
;; a frontend that no longer exists, and the resulting void-function is the
;; correct, loud answer.

;; general-override-mode-map stub — keybindings.el installs override chords
;; into this keymap at load time, so the variable must exist before that
;; load runs.
(unless (boundp 'general-override-mode-map)
  (defvar general-override-mode-map (make-sparse-keymap) "Stub."))

;; evil stubs
(unless (fboundp 'evil-insert-state)
  (defun evil-insert-state () "Stub." nil))
(unless (boundp 'evil-insert-state-exit-hook)
  (defvar evil-insert-state-exit-hook nil "Stub hook."))
(unless (boundp 'evil-escape-inhibit)
  (defvar evil-escape-inhibit nil "Stub."))
(unless (fboundp 'evil-window-left)
  (defun evil-window-left (&rest _args) "Stub." nil))
(unless (fboundp 'evil-define-key)
  (defun evil-define-key (&rest _args) "Stub." nil))

;; magit stubs
(unless (fboundp 'magit-current-section)
  (defun magit-current-section () "Stub." nil))
(unless (fboundp 'magit-file-at-point)
  (defun magit-file-at-point () "Stub." nil))
(unless (fboundp 'magit-toplevel)
  (defun magit-toplevel () "Stub." nil))
(unless (fboundp 'magit-section-match)
  (defun magit-section-match (_type) "Stub." nil))
(unless (fboundp 'magit-status)
  (defun magit-status (&rest _args) "Stub." nil))
(unless (fboundp 'magit-visit-thing)
  (defun magit-visit-thing (&rest _args) "Stub." nil))
(unless (fboundp 'magit-diff-visit-file)
  (defun magit-diff-visit-file (&rest _args) "Stub." nil))
(unless (fboundp 'magit-diff-visit-worktree-file)
  (defun magit-diff-visit-worktree-file (&rest _args) "Stub." nil))
(unless (fboundp 'magit-diff-visit-file-other-window)
  (defun magit-diff-visit-file-other-window (&rest _args) "Stub." nil))
(unless (fboundp 'magit-insert-tags-header)
  (defun magit-insert-tags-header (&rest _args) "Stub." nil))
(unless (fboundp 'magit-refresh)
  (defun magit-refresh (&rest _args) "Stub." nil))
(unless (fboundp 'magit-format-ref-labels)
  (defun magit-format-ref-labels (string) "Stub: identity." string))

;; magit variable stubs — this harness says magit is loaded (below), so the
;; bodies magit.el defers until then run at load and reference these.
(unless (boundp 'magit-no-confirm)
  (defvar magit-no-confirm nil "Stub."))
(unless (boundp 'magit-diff-visit-previous-blob)
  (defvar magit-diff-visit-previous-blob nil "Stub."))
(unless (boundp 'magit-section-initial-visibility-alist)
  (defvar magit-section-initial-visibility-alist nil "Stub."))
(unless (boundp 'magit-status-headers-hook)
  (defvar magit-status-headers-hook nil "Stub: simulated magit headers hook."))
(unless (boundp 'magit-display-buffer-function)
  (defvar magit-display-buffer-function nil "Stub."))

;; The `magit-add-section-hook' call magit.el defers until magit has loaded
;; runs at load, so the hook variable, its anchor entry, and
;; the registration helper must all exist at load time.
(unless (fboundp 'magit-insert-unpushed-to-upstream-or-recent)
  (defun magit-insert-unpushed-to-upstream-or-recent (&rest _args) "Stub." nil))
(unless (boundp 'magit-status-sections-hook)
  (defvar magit-status-sections-hook
    (list 'magit-insert-unpushed-to-upstream-or-recent)
    "Stub: simulated magit status-sections hook."))
(unless (fboundp 'magit-add-section-hook)
  (defun magit-add-section-hook (hook function &optional _at _append _local)
    "Stub: append FUNCTION to HOOK (ignores AT/APPEND positioning)."
    (add-hook hook function t)))

;; magit keymap stubs — magit.el's deferred `define-key' calls run at load,
;; so these must exist.
(unless (boundp 'magit-unstaged-section-map)
  (defvar magit-unstaged-section-map (make-sparse-keymap) "Stub."))
(unless (boundp 'magit-staged-section-map)
  (defvar magit-staged-section-map (make-sparse-keymap) "Stub."))
(unless (boundp 'magit-untracked-section-map)
  (defvar magit-untracked-section-map (make-sparse-keymap) "Stub."))
(unless (boundp 'magit-mode-map)
  (defvar magit-mode-map (make-sparse-keymap) "Stub."))
(unless (boundp 'magit-file-section-map)
  (defvar magit-file-section-map (make-sparse-keymap) "Stub."))
(unless (boundp 'magit-hunk-section-map)
  (defvar magit-hunk-section-map (make-sparse-keymap) "Stub."))
(unless (boundp 'magit-status-mode-map)
  (defvar magit-status-mode-map (make-sparse-keymap) "Stub."))
(unless (boundp 'magit-diff-section-base-map)
  (defvar magit-diff-section-base-map (make-sparse-keymap) "Stub."))
(unless (boundp 'magit-diff-section-map)
  (defvar magit-diff-section-map (make-sparse-keymap) "Stub."))

(provide 'magit)
(provide 'magit-diff)

;; eieio stubs — the source uses eieio-oref (the runtime function
;; underlying the `oref' macro) so it can be stubbed in tests.
(unless (fboundp 'eieio-oref)
  (defun eieio-oref (_obj _slot)
    "Stub: return nil."
    nil))

;; persp-mode stubs
(unless (boundp 'persp-mode)
  (defvar persp-mode nil "Stub."))
(unless (boundp 'persp-names-cache)
  (defvar persp-names-cache nil "Stub: simulated persp-mode names cache."))
(unless (boundp 'persp-nil-name)
  (defvar persp-nil-name "main" "Stub: simulated persp-mode nil-persp name."))
(unless (fboundp 'persp-persps)
  (defun persp-persps () "Stub." nil))
(unless (fboundp 'persp-add-new)
  (defun persp-add-new (_name) "Stub." nil))
(unless (fboundp 'persp-frame-switch)
  (defun persp-frame-switch (_name) "Stub." nil))
(unless (fboundp 'hack-dir-local-variables-non-file-buffer)
  (defun hack-dir-local-variables-non-file-buffer () "Stub." nil))
(unless (fboundp 'persp-contain-buffer-p)
  (defun persp-contain-buffer-p (_buf _persp) "Stub." nil))
(unless (fboundp 'persp-remove-buffer)
  (defun persp-remove-buffer (_buf &optional _persp) "Stub." nil))
(unless (fboundp 'get-current-persp)
  (defun get-current-persp (&rest _) "Stub: the test workspace." "test-ws"))
(unless (fboundp 'safe-persp-name)
  (defun safe-persp-name (persp) "Stub." persp))

;; filenotify stub (prevent side effects at load time).  Batch-gated:
;; stubbing `file-notify-add-watch' in a live session would silently
;; kill every watcher registered while the stub is active.
(require 'filenotify)
(when noninteractive
  (unless (fboundp 'file-notify-add-watch--orig)
    ;; Save original and replace with no-op during test loading
    (defalias 'file-notify-add-watch--orig #'file-notify-add-watch)
    (defun file-notify-add-watch--test-stub (_dir _flags _callback)
      "Stub: no-op for tests."
      nil)
    (advice-add 'file-notify-add-watch :override #'file-notify-add-watch--test-stub)))

;; `string-search' is an Emacs 28.1 built-in; the batch Emacs used to run
;; the suite may be older (e.g. 27.1), where several test-status.el tabline
;; assertions call it and would otherwise abort with `void-function
;; string-search'.  Polyfill it with the same literal, case-sensitive
;; semantics (index of the first NEEDLE occurrence in HAYSTACK at or after
;; START, or nil) so the assertions actually run.  Guarded by `fboundp' so
;; the native builtin always wins on Emacs 28+.
(require 'cl-lib)
(unless (fboundp 'string-search)
  (defun string-search (needle haystack &optional start)
    "Polyfill for Emacs 28+ `string-search'.
Return the index of the first occurrence of NEEDLE in HAYSTACK, searching
from START (default 0), or nil when NEEDLE does not occur."
    (cl-search needle haystack :start2 (or start 0))))

;; In batch mode, Emacs uses a tiny terminal frame (typically 9 rows x 10 cols).
;; Tests that create real windows (split-window, display-buffer-in-side-window)
;; fail when window-min-height / window-min-width enforce larger minimum sizes
;; than the tiny frame allows.  Lowering both to 1 lets the frame be split into
;; as many sub-windows as needed for layout-level tests without changing any
;; behavioural logic (the minimums only gate whether a split is geometrically
;; possible).
(when noninteractive
  (setq-default window-min-height 1)
  (setq-default window-min-width  1))

(defun zettel-workspace-test--inert-timer (&rest _)
  "Return a fresh timer object that is not scheduled on any timer list.
Used as the `:override' for `run-with-timer' / `run-with-idle-timer'
while the module loads, so load-time arming produces a REAL timer object
— which `zettel-workspace--register-timer' requires — without ever scheduling
work in the batch process.  Ignores every argument by design."
  (timer-create))

;; EVERY TEMP FILE THIS BATCH PROCESS MAKES lives under one private root,
;; removed when Emacs exits.  `temporary-file-directory' and TMPDIR both move
;; to it, so a `make-temp-file' a test never deletes, a production path that
;; makes its own directory under the temp root (the prompt summary's), and
;; org-babel's own temp directories all land inside it rather than in the
;; user's shared temp directory, which leaked test directories once grew to
;; 856,127 entries and made every create in it stall for seconds.  Under
;; `bin/test-all.sh' the unit's own TMPDIR root holds this one in turn.
;; Batch-gated like everything below: a live session's temp files are its own.
(defvar zettel-workspace-test--temp-root nil
  "This batch process's private temp root, or nil outside batch.")

(defun zettel-workspace-test--delete-temp-root ()
  "Delete this process's private temp root.  Runs on `kill-emacs-hook'.
A failure is printed to stderr rather than swallowed: the root then holds a
file the run made unremovable, which the person reading the run must see."
  (when (and zettel-workspace-test--temp-root (file-directory-p zettel-workspace-test--temp-root))
    (condition-case err
        (delete-directory zettel-workspace-test--temp-root t)
      (error
       (princ (format "zettel-tests: ERROR: could not remove the batch temp root %s: %S\n"
                      zettel-workspace-test--temp-root err)
              #'external-debugging-output)))))

(defun zettel-workspace-test--private-dir (name)
  "Return the path of NAME, a directory in this process's private temp root."
  (expand-file-name name zettel-workspace-test--temp-root))

(defun zettel-workspace-test--begin-process ()
  "Give this batch process a private temp root, and point its environment there.
EVERY PATH OF THIS PROCESS'S OWN IS UNDER THE ROOT, and nothing else tells
one process's paths from another's: a preloaded image is carried into a new
process by moving what names the image's root
\(`zettel-workspace-test--adopt-image')."
  (setq zettel-workspace-test--temp-root (make-temp-file "zettel-workspace-ert-" t))
  (setq temporary-file-directory (file-name-as-directory zettel-workspace-test--temp-root))
  (setenv "TMPDIR" temporary-file-directory)
  (setenv "ZETTEL_STATE_DIR" (zettel-workspace-test--private-dir "zettel-workspace-test-state"))
  (add-hook 'kill-emacs-hook #'zettel-workspace-test--delete-temp-root))

(defvar zettel-workspace--log-level-clock)

(defun zettel-workspace-test--arm-debug-logging ()
  "Open this process's debug window, for core.el to read when it loads.
Keeps debug-file assertions stable across module reloads: core.el re-reads
the environment on every load.  Debug is a window, never a standing level
\(proto/vocab/log-level-window.json); this process gets the longest.

THE WINDOW IS READ AGAINST THE INSTANT IT WAS ARMED, NOT THE WALL CLOCK: a
batch process runs many tests, and how long it has run says nothing about
any one of them, so its debug files must not stop part way through
\(2026-10-21: a suite starved to 498s read `info' in a debug-file test).
The window still obeys the vocabulary's bound; a test that moves time binds
`zettel-workspace--log-level-clock' itself."
  (let ((armed (truncate (float-time))))
    (setenv "ZETTEL_LOG_LEVEL" "debug")
    (setenv "ZETTEL_LOG_LEVEL_UNTIL" (number-to-string (+ armed 300)))
    (setq zettel-workspace--log-level-clock (lambda () armed))))

;; ONCE PER PROCESS: every test file loads this one, and a second root made
;; under the first would move `temporary-file-directory' between files, so a
;; path one file computed at load would no longer match the same path asked
;; for later.
(when (and noninteractive (null zettel-workspace-test--temp-root))
  (zettel-workspace-test--begin-process))

;; Isolate Zettel's canonical state dir to a throwaway temp location
;; for the ENTIRE test session, BEFORE the module loads.  `core.el'
;; resolves `zettel-workspace--global-state-dir' from the
;; `ZETTEL_STATE_DIR' override, falling back to `<state directory>';
;; pointing that env var at a temp dir here ensures module state writes never
;; touch the developer's real `<state directory>' tree — which, if created by a test
;; run, would otherwise block the one-time legacy migration on the next
;; interactive reload.  Individual tests that assert specific state-dir
;; paths rebind `process-environment' locally and are unaffected.
;; Batch-gated: in a live session this redirect would send every state
;; write (logs and per-workspace state) to the temp dir, and
;; the module reload below would re-bake load-time path constants from
;; it — both halves of the observed live-session poisoning.
(when noninteractive
  (let ((test-state-dir (zettel-workspace-test--private-dir "zettel-workspace-test-state")))
    (setenv "ZETTEL_STATE_DIR" test-state-dir)
    (zettel-workspace-test--arm-debug-logging)
    ;; The global Emacs sink's default is baked from the state root when
    ;; `core.el' loads.  Pre-bind its defcustom to this process's state dir
    ;; so concurrent ERT processes cannot contend for one append-file lock.
    (setq zettel-workspace-log-file-name
          (expand-file-name "global-emacs.log" test-state-dir)))

  ;; Suppress timers at load time.  Both the periodic (`run-with-timer')
  ;; and idle (`run-with-idle-timer') registrations that fire at module
  ;; load are overridden so no real timer leaks into the batch test
  ;; process.
  ;;
  ;; The override returns a real but NEVER-SCHEDULED timer object rather
  ;; than nil: module-load arming now goes through
  ;; `zettel-workspace--register-timer', whose TIMER argument is an invariant it
  ;; signals on.  A `timer-create' object satisfies that contract, is in
  ;; neither `timer-list' nor `timer-idle-list' (so
  ;; `zettel-workspace--timer-armed-p' correctly reports it as un-armed), and
  ;; still fires nothing.
  ;;
  ;; The override is a NAMED function, not an anonymous lambda, so
  ;; `advice-remove' below can actually match and remove it.
  (defvar zettel-workspace-test--orig-run-with-timer (symbol-function 'run-with-timer))
  (defvar zettel-workspace-test--orig-run-with-idle-timer (symbol-function 'run-with-idle-timer))
  (advice-add 'run-with-timer :override #'zettel-workspace-test--inert-timer)
  (advice-add 'run-with-idle-timer :override #'zettel-workspace-test--inert-timer)

  ;; Load every module.  loader.el itself, never zettel.el, which loads
  ;; nothing in the plain Emacs a suite may run in.
  (load (expand-file-name "loader.el" (file-name-directory
                                           (or load-file-name buffer-file-name)))
        nil t)

  ;; This harness has no perspectives to switch between, only a list of
  ;; names, so a switch does nothing here.  test-perspectives.el, which gives
  ;; it some, tests the real function.
  (defalias 'zettel-workspace-test--real-perspectives-switch
    (symbol-function 'zettel-perspectives-switch))
  (defalias 'zettel-perspectives-switch #'ignore)

  ;; Remembering a project asks git for its root and writes the user's list.
  (setq zettel-perspectives-remember-project-function #'ignore)

  ;; Restore run-with-timer / run-with-idle-timer after loading
  (advice-remove 'run-with-timer #'zettel-workspace-test--inert-timer)
  (advice-remove 'run-with-idle-timer #'zettel-workspace-test--inert-timer)

  ;; Restore file-notify-add-watch after loading
  (advice-remove 'file-notify-add-watch #'file-notify-add-watch--test-stub))

;; Make `zettel-workspace--defer-to-main-thread' synchronous in tests.  In
;; production the helper schedules its thunk via `run-at-time' so the work
;; lands on the main thread even when called from the worker thread spawned
;; by `zettel-workspace--workspace-merge-async'.  For tests, the deferral just
;; hides UI ops behind a timer that never fires (tests don't drain the
;; timer queue), so override to run THUNK immediately and let assertions
;; observe the resulting state.  Individual tests that specifically need to
;; verify deferral semantics (rather than the deferred work itself) can
;; rebind via `cl-letf' to capture the thunk without invoking it.
;; Batch-gated for the same reload-surviving-advice reason as the
;; merge-async override above.
(when noninteractive
  (advice-add 'zettel-workspace--defer-to-main-thread :override
              (lambda (thunk) (funcall thunk))))

;; Point the built-webapp directory at a throwaway temp dir carrying a
;; `.build-id' stamp, for the ENTIRE batch session.
;;
;; `zettel-workspace--frontend-build-id' reads that stamp out of `webapp/dist'
;; and SIGNALS when it is absent, which is right in production (a URL
;; without the artifact's identity is the stale-cache bug) and fatal here:
;; every webview URL a test builds then depends on whether whoever ran the
;; suite happened to have built the webapp, so the frontend URL tests pass
;; in a developer's worktree and fail in a fresh checkout, a temporary
;; merge-rebase worktree, and CI alike.
;;
;; The redirect is of the DIRECTORY, not of `zettel-workspace--frontend-build-id'
;; itself: the production function still runs and still reads a real stamp
;; off disk, so its owner's suite keeps exercising the missing-stamp and
;; well-formed-stamp paths by rebinding this same variable.  Overriding the
;; function would have taken the reader out of the suite.
;;
;; Batch-gated like the state-dir redirect above: in a live session this
;; would address the webview at a temp directory the daemon serves nothing
;; from.
(when (and noninteractive (boundp 'zettel-workspace--frontend-webapp-dir))
  (let ((test-webapp-dir (zettel-workspace-test--private-dir "zettel-test-webapp")))
    (make-directory test-webapp-dir t)
    (with-temp-file (expand-file-name ".build-id" test-webapp-dir)
      (insert "test-build-id\n"))
    (setq zettel-workspace--frontend-webapp-dir test-webapp-dir)))

;; Composers are born unspellchecked in tests.  Every composer a test
;; creates through production (a roster push, an opened tab) would otherwise
;; reach the guarded PATH lookup for hunspell and start flyspell.  The spell
;; suite (test-spell.el) binds this back to t and stubs those boundaries.
(when (and noninteractive (boundp 'zettel-workspace-input-spellcheck))
  (setq zettel-workspace-input-spellcheck nil))

;; Composers mark no entries in tests.  Every composer a test creates
;; through production would otherwise compile the prompt grammar into the
;; developer's cache with `cc'.  The entries suite (test-prompt-entries.el)
;; binds this back to t and stubs the build and `treesit'.
(when (and noninteractive (boundp 'zettel-workspace-input-entry-marking))
  (setq zettel-workspace-input-entry-marking nil))

;; Disable file-logging during tests so the unconditional file-write path
;; (always-on after the core.el log refactor) does not append every
;; test-emitted line to the user's real OS-temporary Zettel logfile.
;; Tests that specifically exercise the file-write path bind this back
;; locally and redirect `zettel-workspace-log-file-name' to a temp path.
(when (and noninteractive (boundp 'zettel-workspace-log-to-file))
  (setq zettel-workspace-log-to-file nil
        ;; A record is written each time it is logged, so a test that turns the
        ;; file on reads every record it caused, whatever another test logged
        ;; in the last minute.  test-log-repeats.el opens it again.
        zettel-workspace-log-repeats--closed t
        zettel-workspace-log-file-level 'debug
        ;; The harness's debug is a fixed setting: no test's level ends
        ;; because the suite ran long.
        zettel-workspace--log-level-expires-at nil))

;; Unit tests run without a live perspective unless a case constructs one.
;; Mark that harness-wide scope explicitly central so incidental diagnostics
;; from pure helpers do not masquerade as failed workspace attribution.  Tests
;; of the resolver bind this back to nil and exercise the production invariant.
(when (and noninteractive (boundp 'zettel-workspace--log-context-workspace))
  (setq zettel-workspace--log-context-workspace zettel-workspace--global-log-scope))

(defmacro zettel-workspace-test--with-log-sink-on (&rest body)
  "Run BODY with the durable log sink ENABLED, writing to a throwaway file.
The `setq' immediately above turns `zettel-workspace-log-to-file' off for every
noninteractive run.  The harness marks incidental test logging explicitly
central; cases exercising workspace routing bind their own scope and sink.

Any test asserting durable output MUST wrap itself in this."
  (declare (indent 0))
  `(let ((sink (make-temp-file "zettel-workspace-test-log-sink-")))
     (unwind-protect
         (let ((zettel-workspace-log-to-file t)
               (zettel-workspace-log-file-name sink)
               (zettel-workspace-log-file-level 'debug))
           (cl-letf (((symbol-function 'message) #'ignore))
             ,@body))
       (when (file-exists-p sink) (delete-file sink)))))

;; Workspace live-log buffers are a UI sink, analogous to the durable file
;; sink disabled immediately above.  Suppress that sink across the generic
;; batch harness so tests of unrelated buffer/perspective behavior observe
;; only the side effects of their subject.  test-core.el's dedicated live-log
;; tests bind this back to t and exercise the production path directly.
(when (and noninteractive
           (boundp 'zettel-workspace--workspace-log-buffer-enabled))
  (setq zettel-workspace--workspace-log-buffer-enabled nil))

(defun zettel-workspace-test--resolve-log-workspace-with-disabled-sinks
    (original ws fmt)
  "Skip workspace sink resolution when the batch harness disabled every sink.
Call ORIGINAL with WS and FMT whenever either structured sink is active, so all
dedicated persistence and routing tests exercise production unchanged."
  (if (and noninteractive
           (not zettel-workspace-log-to-file)
           (not zettel-workspace--workspace-log-buffer-enabled))
      (list :central "batch harness disabled every structured record sink")
    (funcall original ws fmt)))

(when noninteractive
  (advice-add 'zettel-workspace--resolve-log-workspace :around
              #'zettel-workspace-test--resolve-log-workspace-with-disabled-sinks))

;;;; ---- External-boundary guards ----
;;
;; The production module (loaded above) defines every external-process
;; wrapper in `zettel-workspace--external-boundary-functions'.  Replace each
;; with a guard that ERRORS if called during a test run — tests must
;; `cl-letf' over the wrapper before exercising any production path
;; that reaches it.  Without this, a test could silently shell out to
;; real `git'/`gh'/etc. and either pollute external state (the
;; original `branch-a` etc. incident) or pass for the wrong reason.
;;
;; This is the runtime half of the policy in AGENTS.md "No External
;; Processes or External State in Tests".  The static half is
;; `.claude/check-external-boundaries.sh' (pre-commit-installed lint).
;;
;; Idempotent — only installs once per Emacs session.
(defvar zettel-workspace-test--external-guards-installed nil
  "Non-nil after `zettel-workspace-test--install-external-guards' has fired.")

(defvar zettel-workspace-test--external-original-functions nil
  "Alist of (SYMBOL . ORIGINAL-FUNCTION) captured before guard install.
Read by `zettel-workspace-test--verify-external-guards-installed' to assert
each registered wrapper was actually reassigned away from its real
implementation, and by any test that genuinely needs the real wrapper
back (rare; usually a smell — see AGENTS.md).")

(defvar zettel-workspace-test--external-guard-functions nil
  "Alist of (SYMBOL . GUARD-FUNCTION) as installed over each registry entry.
Read by `zettel-workspace-test--reinstall-external-guards' to re-`fset' the
SAME guard a production-file re-load overwrote, without re-capturing
`zettel-workspace-test--external-original-functions' (whose entries must stay
the REAL implementations, not a previously-installed guard).")

(defun zettel-workspace-test--make-external-guard (fn-name)
  "Return the unmocked-call guard function installed over FN-NAME."
  (lambda (&rest args)
    ;; Fail-open OUTSIDE batch: a guard reaching a live interactive
    ;; session is a harness leak (install refuses outside batch, so
    ;; this should be impossible), and erroring there breaks the
    ;; user's editor.  Warn loudly and delegate to the captured
    ;; original so the session keeps working.  Inside batch the guard
    ;; errors exactly as before.
    (if (not noninteractive)
        (let ((orig (cdr (assq fn-name zettel-workspace-test--external-original-functions))))
          (unless orig
            (error "Zettel test guard: `%s' invoked in an interactive session with no captured original to delegate to" fn-name))
          (display-warning
           'zettel-workspace-test
           (format "external-boundary guard for `%s' invoked in an interactive session — delegating to the real implementation (harness leak; report this)" fn-name)
           :warning)
          (apply orig args))
      (error
       (concat
        "EXTERNAL BOUNDARY UNMOCKED: `%s' called with %S during a test run.\n"
        "Per AGENTS.md \"No External Processes or External State in Tests\",\n"
        "every external-boundary wrapper MUST be stubbed via `cl-letf'\n"
        "before the production code under test reaches it.\n"
        "\n"
        "REQUIRED REMEDIATION (one of these two; no other option exists):\n"
        "  (a) Add the stub: `((symbol-function '%s)\n"
        "                      (lambda (&rest _args) <fixture>))`\n"
        "      to the failing test's `cl-letf' bindings.\n"
        "  (b) Delete the test if its only purpose is to exercise the\n"
        "      external boundary itself (per AGENTS.md \"We test lisp,\n"
        "      not external code\" — such tests do not belong in ERT).\n"
        "\n"
        "BYPASSING IS FORBIDDEN.  Do NOT route around this guard via\n"
        "`--no-verify', `ignore-errors', `condition-case' that swallows\n"
        "the signal, restoring the original `symbol-function' inside the\n"
        "test, advice that no-ops the guard, or any other technique.\n"
        "If you find yourself reasoning \"just this once\", stop and\n"
        "apply remediation (a) or (b) instead.")
       fn-name args fn-name))))

(defun zettel-workspace-test--install-external-guards ()
  "Replace every symbol in `zettel-workspace--external-boundary-functions'
with a guard that errors if invoked.  Captures the original function
of each symbol into `zettel-workspace-test--external-original-functions'
so the install can be verified after the fact by
`zettel-workspace-test--verify-external-guards-installed' (proves the
`fset' actually took for every registry entry), and the installed guard
into `zettel-workspace-test--external-guard-functions' so a later re-load of a
production file can be re-armed by
`zettel-workspace-test--reinstall-external-guards'.

Refuses to run outside batch: the `fset's would replace the LIVE
session's external wrappers, breaking every path that shells out or
talks HTTP (the \"daemon never became ready\" incident)."
  (unless noninteractive
    (error (concat "zettel-workspace-test--install-external-guards: refusing in an "
                   "interactive session — the guards would clobber the live "
                   "session's external-boundary wrappers")))
  (unless zettel-workspace-test--external-guards-installed
    (when (boundp 'zettel-workspace--external-boundary-functions)
      (dolist (sym zettel-workspace--external-boundary-functions)
        ;; Capture the real impl FIRST so we can verify replacement
        ;; afterwards (and so a rare test that needs the real impl
        ;; back has a documented escape hatch).
        (push (cons sym (and (fboundp sym) (symbol-function sym)))
              zettel-workspace-test--external-original-functions)
        (let ((guard (zettel-workspace-test--make-external-guard sym)))
          (push (cons sym guard) zettel-workspace-test--external-guard-functions)
          (fset sym guard))))
    (setq zettel-workspace-test--external-guards-installed t)))

(defun zettel-workspace-test--reinstall-external-guards ()
  "Re-arm the external-boundary guards after a production file was re-loaded.
`zettel-workspace-test--install-external-guards' installs once per Emacs
session, so ANY later re-load of a production file silently DISARMS the
guards for every wrapper that file `defun's: the re-`defun' overwrites
the guard with the real implementation, and the install will not fire
again.  A test that re-loads a production file to exercise its load MUST
call this afterwards — otherwise every later test of its process executes
UNGUARDED and can silently reach the real `git' / `gh' / daemon.

Re-`fset's the guard recorded in
`zettel-workspace-test--external-guard-functions'
for every registry entry, then verifies the result so a re-arm that fails
to take is loud rather than silent."
  (unless noninteractive
    (error (concat "zettel-workspace-test--reinstall-external-guards: refusing in an "
                   "interactive session — the guards would clobber the live "
                   "session's external-boundary wrappers")))
  (unless zettel-workspace-test--external-guards-installed
    (error (concat "zettel-workspace-test--reinstall-external-guards: guards were never "
                   "installed — nothing to re-arm (install runs at test-helpers load)")))
  (dolist (cell zettel-workspace-test--external-guard-functions)
    (fset (car cell) (cdr cell)))
  (zettel-workspace-test--verify-external-guards-installed))

(defun zettel-workspace-test--verify-external-guards-installed ()
  "Sanity-check that every symbol in
`zettel-workspace--external-boundary-functions'
has actually been reassigned away from its captured original.
Signals `error' loudly listing every symbol whose `symbol-function'
still matches the captured pre-guard implementation — that condition
means the install loop missed an entry (registry/install bug), and
running tests under that state would silently let production code
shell out to the real binary."
  (let ((missed nil))
    (when (boundp 'zettel-workspace--external-boundary-functions)
      (dolist (sym zettel-workspace--external-boundary-functions)
        (let* ((cell (assq sym zettel-workspace-test--external-original-functions))
               (orig (cdr cell))
               (current (and (fboundp sym) (symbol-function sym))))
          (cond
           ((null cell)
            ;; Symbol was registered but never seen by the install loop.
            (push (cons sym 'never-captured) missed))
           ((eq orig current)
            ;; Symbol still bound to its real implementation — guard `fset` did not take.
            (push (cons sym 'guard-not-installed) missed))))))
    (when missed
      (error
       (concat
        "External-boundary guards INVARIANT VIOLATED.  The test harness "
        "tried to replace every wrapper in `zettel-workspace--external-boundary-functions' "
        "with an unmocked-call guard, but the following entries are still bound "
        "to their original implementation (or were skipped entirely): %S.  "
        "Refusing to run tests in this state because production code would "
        "silently shell out to real external binaries.")
       missed))))

;; Batch-gated: installing the guards is the single most destructive
;; side effect this file has when leaked into a live session.
;;
;; RE-ARM on every load, not just the first.  A process loads this file
;; once, but test-test-helpers.el loads it again as its subject, and its body
;; then re-`load's `loader.el' (and with it every production module) — which
;; re-`defun's the external-boundary wrappers and overwrites the guards.
;; The install is once-per-session, so without the re-arm every later test of
;; that process would be free to shell out to the real `git' / `gh' or HTTP
;; the developer's live daemon.
(when noninteractive
  (if zettel-workspace-test--external-guards-installed
      (zettel-workspace-test--reinstall-external-guards)
    (zettel-workspace-test--install-external-guards))
  ;; Eager verification: if the install missed anything, abort BEFORE any
  ;; test gets a chance to silently shell out.  Failure here means a
  ;; bug in the install loop, the registry, or someone clobbered the
  ;; guards between install and now.
  (zettel-workspace-test--verify-external-guards-installed))

;;;; ---- The preloaded image ----

;; Loading the modules costs a process 0.7s to 1.2s, and a full run has some
;; twenty processes (2026-12-23).  So testrun loads this file once, dumps that
;; Emacs (tools/test/runner/ert/image.el), and starts the run's processes from the
;; image, which takes about 0.14s.
;;
;; AN IMAGE CARRIES NO PATH OF THE PROCESS IT WAS MADE IN.  All of them are
;; under that process's temp root, so adopting the image moves them to the new
;; process's own, and an image that names the root anywhere the move does not
;; reach is refused when it is made, never discovered by a test writing into
;; another process's directory.

(defvar zettel-workspace-test--image-files nil
  "What this image's temp root held, as (RELATIVE . BYTES), or nil in no image.
BYTES is nil for a directory, which the root itself is, as \"\".")

(defvar zettel-workspace-test--image-variables nil
  "The variables whose value is a string naming this image's temp root.")

(defvar zettel-workspace-test--image-primitives nil
  "The primitives this image's load redefined, as (NAME . PRIMITIVE).")

(defvar zettel-workspace-test--image-made-at nil
  "The `float-time' this image was made at.")

(defun zettel-workspace-test--root-files ()
  "Return what the temp root holds, as `zettel-workspace-test--image-files'."
  (let ((root (file-name-as-directory zettel-workspace-test--temp-root)))
    (cons (list "")
          (mapcar (lambda (path)
                    (cons (file-relative-name path root)
                          (unless (file-directory-p path)
                            (with-temp-buffer
                              (set-buffer-multibyte nil)
                              (insert-file-contents-literally path)
                              (buffer-string)))))
                  (directory-files-recursively root "" t)))))

(defun zettel-workspace-test--names-root-p (object root &optional seen)
  "Whether a string naming ROOT is reachable from OBJECT.
Symbols are not walked into: each is walked as itself.  SEEN holds what
earlier walks for ROOT visited, which this one passes by and adds to."
  (let ((seen (or seen (make-hash-table :test 'eq)))
        (stack (list object)))
    (catch 'found
      (while stack
        (let ((it (pop stack)))
          (cond
           ((stringp it) (when (string-search root it) (throw 'found t)))
           ((or (symbolp it) (numberp it) (gethash it seen)))
           (t
            (puthash it t seen)
            (cond
             ((consp it) (push (car it) stack) (push (cdr it) stack))
             ((hash-table-p it)
              (maphash (lambda (key value) (push key stack) (push value stack)) it))
             ((or (vectorp it) (recordp it) (closurep it))
              (dotimes (i (length it)) (push (aref it i) stack))))))))
      nil)))

(defun zettel-workspace-test--root-references (root &optional symbols)
  "Return where the loaded state names ROOT, as (MOVABLE . STUCK).
SYMBOLS are the ones looked at, every symbol when nil.
MOVABLE are the variables whose value is a string naming it.  STUCK are
descriptions of every other place: inside a variable's structure, a function,
or a symbol's properties.  The environment is read anew when Emacs starts, so
its variables are neither."
  (let ((movable nil) (stuck nil) (seen (make-hash-table :test 'eq)))
    (mapc
     (lambda (sym)
       (unless (memq sym '(process-environment initial-environment))
         (let ((value (and (default-boundp sym) (default-value sym))))
           (cond
            ((stringp value) (when (string-search root value) (push sym movable)))
            ((zettel-workspace-test--names-root-p value root seen)
             (push (format "the value of %s" sym) stuck)))
           (when (zettel-workspace-test--names-root-p (symbol-function sym) root seen)
             (push (format "the function %s" sym) stuck))
           (when (zettel-workspace-test--names-root-p (symbol-plist sym) root seen)
             (push (format "the properties of %s" sym) stuck)))))
     (or symbols
         (let ((all nil))
           (mapatoms (lambda (sym) (push sym all)))
           all)))
    (cons movable stuck)))

(defun zettel-workspace-test--prepare-image (primitives)
  "Make this process ready to be dumped as the image other processes adopt.
PRIMITIVES are those the load redefined, as (NAME . PRIMITIVE).
Signals when the loaded state names this process's temp root somewhere
`zettel-workspace-test--adopt-image' would not move.

What this process holds of its own log files is let go of first: the records
a later one could repeat, whose counts are written, then the files it proved.
Each was proven by its inode, and the process adopting the image writes files
of its own."
  (zettel-workspace-log-repeats-flush-all)
  (clrhash zettel-workspace--log-files-taken-up)
  (pcase-let ((`(,movable . ,stuck)
               (zettel-workspace-test--root-references zettel-workspace-test--temp-root)))
    (when stuck
      (error "zettel-tests: an image cannot carry this process's own paths, which are in %s"
             (string-join (sort stuck #'string<) ", ")))
    (setq zettel-workspace-test--image-variables movable
          zettel-workspace-test--image-files (zettel-workspace-test--root-files)
          zettel-workspace-test--image-primitives primitives
          zettel-workspace-test--image-made-at (float-time))))

(defun zettel-workspace-test--redefine-primitives (primitives)
  "Give each of PRIMITIVES, (NAME . PRIMITIVE), its own redefinition again.
Emacs makes native code call a redefinition only while a primitive is
replaced, so one that came with the image reaches interpreted callers alone."
  (pcase-dolist (`(,name . ,primitive) primitives)
    (let ((definition (symbol-function name)))
      (unless (eq definition primitive)
        (fset name primitive)
        (fset name definition)))))

(defun zettel-workspace-test--adopt-image ()
  "Make the image this process started from its own.
Gives the process its own temp root and environment, moves every path of the
image's to it, writes there the files the image's root held, makes native
code see the primitives the load redefined, and starts the load's timers now."
  (unless zettel-workspace-test--image-files
    (error "zettel-tests: this process did not start from a prepared image"))
  (let ((root zettel-workspace-test--temp-root)
        (files zettel-workspace-test--image-files))
    ;; The image's is its maker's, long gone: Emacs reads this process's own.
    (setq temporary-file-directory (custom--standard-value 'temporary-file-directory))
    (zettel-workspace-test--begin-process)
    (zettel-workspace-test--arm-debug-logging)
    (dolist (sym zettel-workspace-test--image-variables)
      (set-default sym (string-replace root zettel-workspace-test--temp-root (default-value sym))))
    (pcase-dolist (`(,relative . ,bytes) files)
      (let ((path (expand-file-name relative zettel-workspace-test--temp-root)))
        (make-directory (if bytes (file-name-directory path) path) t)
        (when bytes
          (let ((coding-system-for-write 'no-conversion))
            (write-region bytes nil path nil 'silent)))))
    (zettel-workspace-test--redefine-primitives zettel-workspace-test--image-primitives)
    ;; Each falls due as long after this start as it did after the load.
    (let ((age (- (float-time) zettel-workspace-test--image-made-at)))
      (dolist (timer timer-list)
        (timer-inc-time timer age)))
    (setq zettel-workspace-test--image-files nil
          zettel-workspace-test--image-variables nil
          zettel-workspace-test--image-primitives nil
          zettel-workspace-test--image-made-at nil)))

;;;; ---- Test utilities ----

(defun zettel-workspace-test--fake-webview-factory (log-sym)
  "Return a boundary mock for `zettel-workspace--frontend-make-webview-buffer'.
Records each mounted URL onto the (special) variable LOG-SYM and hands
back an ordinary buffer — batch Emacs has no xwidget support, so no
webview can actually be created.  The buffer carries the \"WebKit: \"
header-line that `xwidget-webkit-mode' installs, so any mount path's
clearing of it is observable.

Shared by every webview consumer's tests, so no two of them drift apart
in what they pretend a webview is."
  (lambda (url)
    (push url (symbol-value log-sym))
    (let ((buf (generate-new-buffer "*fake-webview*")))
      (with-current-buffer buf
        (setq-local header-line-format (list "WebKit: " "claude-repl")))
      buf)))

(defmacro zettel-workspace-test--with-clean-state (&rest body)
  "Execute BODY with fresh Zettel global state.

`zettel-workspace-default-frontend' is scratch-bound here, at the choke point
every test already passes through, because the selection commands ADOPT
their choice as the default new workspaces are born with
\(`zettel-workspace--frontend-adopt-default') — a plain `setq' on a global.
A BODY that drives `zettel-workspace-select-frontend' /
`zettel-workspace-switch-frontend' therefore leaks its choice into every later
test in load order, and every workspace carrying no `:frontend' of its
own resolves through that global.  Binding it per-test closes the whole
class: leaking a scratch frontend name makes later tests ERROR
\(unregistered), and leaking a real one (`gui') is worse — it silently
re-routes their frontend resolution instead."
  (declare (indent 0))
  `(let ((zettel-workspace--workspaces (make-hash-table :test 'equal))
         ;; A running recency walk (workspace.el): a walk one test began
         ;; must not lead the next one's recency order.
         (zettel-workspace--recency-walk-landing nil)
         (zettel-workspace--recency-walk-origin nil)
         ;; Logging's per-directory canonical spellings: a directory a test
         ;; created and removed must not stay resolved into the next test.
         (zettel-workspace--log-dir-truenames (make-hash-table :test 'equal))
         ;; The page views' desired state and views (webhost.el): a page a
         ;; test held, or a view it made, must not be held into the next test.
         ;; Decisions recorded on change (core.el): a decision one test made
         ;; must not silence the same record in the next.
         (zettel-workspace--log-decisions (make-hash-table :test 'equal))
         ;; The daemon's record of the composer's taken completions
         ;; (host.el): a push one test applied must not order the next
         ;; one's completions.
         (zettel-workspace-host--composer-selections nil)
         ;; Each workspace's page reports in flight (page-report.el): a
         ;; report one test left unanswered must not hold the next one's.
         (zettel-workspace-page-report--lines (make-hash-table :test 'equal))
         (zettel-workspace--webhost-buffer nil)
         (zettel-workspace--webhost-pages (make-hash-table :test 'equal))
         (zettel-workspace--webhost-shown nil)
         (zettel-workspace--webhost-left nil)
         (zettel-workspace--webhost-views (make-hash-table :test 'equal))
         (zettel-workspace--webhost-incoming (make-hash-table :test 'equal))
         ;; The spare page (spare-page.el): none stands and none is asked for,
         ;; and an occasion to make one arms nothing.
         (zettel-workspace--webhost-spare nil)
         (zettel-workspace-spare-page--asking nil)
         (zettel-workspace-spare-page-arm-function #'ignore)
         (zettel-workspace--webhost-chrome-selection nil)
         (zettel-workspace--webhost-gate-height nil)
         (zettel-workspace--webhost-gates-admitted (make-hash-table :test 'equal))
         (zettel-workspace--webhost-held-ingress (make-hash-table :test 'equal))
         (zettel-workspace--webhost-held-back (make-hash-table :test 'equal))
         (zettel-workspace--held-ingress-pushed (make-hash-table :test 'equal))
         (zettel-workspace--webhost-reload-timer nil)
         (zettel-workspace--webhost-build nil)
         (zettel-workspace--webhost-url nil)
         (zettel-workspace--webhost-reloaded-for-call nil)
         ;; The sidebar's web view (sidebar-view.el): a row one test marked
         ;; shown, or a daemon it pointed the sidebar at, must not carry over.
         (zettel-workspace--sidebar-view-buffer nil)
         (zettel-workspace--sidebar-view-url nil)
         (zettel-workspace--sidebar-view-shown nil)
         (zettel-workspace--sidebar-view-daemon-origin nil)
         (zettel-workspace--sidebar-view-reloaded-for-call nil)
         (zettel-workspace--webhost-sidebar-offset 0)
         ;; Repo-fold set: global UI state, so a test that folds a repo
         ;; would otherwise leak that fold into every later test's
         ;; tab-bar render.
         (zettel-workspace--folded-repos (make-hash-table :test 'equal))
         ;; Frame-owned render identities and the hot-path log dedupe
         ;; signature are renderer globals.  Neither may leak between tests.
         (zettel-workspace--tabline-render-identities (make-hash-table :test 'eq))
         (zettel-workspace--tabbar-observation-states
          (make-hash-table :test 'eq))
         (zettel-workspace--tabbar-diagnostic-until nil)
         (zettel-workspace--tabbar-frame-parameter-audit-active nil)
         (zettel-workspace--tabline-last-truncation nil)
         (zettel-workspace--sync-timer nil)
         (zettel-debug nil)
         (zettel-workspace-default-frontend zettel-workspace-default-frontend)
         ;; NO SNAPSHOT STATE.  The durable Emacs workspace-roster snapshot
         ;; is gone -- the daemon is the source of which workspaces exist,
         ;; and Emacs opens tabs from the roster stream -- so there is no
         ;; snapshot file to redirect and no load/save gate to reset.
         ;; `zettel-workspace--opened-recent-cycle' replaces the old restored-set
         ;; global: it is the walk state of the most-recent-workspace cycle,
         ;; and a test that advances the cycle would otherwise decide where
         ;; a LATER test's cycle starts.
         (zettel-workspace--opened-recent-cycle nil)
         ;; Reset workspace-state update timer state so each test starts
         ;; from a clean slate: counter at 0, no chain in flight, async
         ;; spread disabled (tests want synchronous iteration so they
         ;; can read state immediately after the call).
         (zettel-workspace--update-tick-counter 0)
         (zettel-workspace--update-in-flight nil)
         (zettel-workspace--update-chain-timer nil)
         (zettel-workspace--update-spread-sync t)
         ;; Pending-open placeholders (open-progress.el).  A test that drives
         ;; the `SPC o c' entry point leaves an entry here, and the entry is
         ;; precisely the guard that makes a LATER open dispatch nothing — so
         ;; leaking it would make the next test's toggle branch depend on
         ;; suite order.  Its buffers and escalation timers are reaped below.
         (zettel-workspace--open-progress (make-hash-table :test 'equal))
         ;; The arrival gate (panels.el).  `--panels-arrivals-armed' is the
         ;; session-wide fact that the startup roster has been delivered, and
         ;; the reasons table is the verb-to-arrival handoff: a test that
         ;; reconciles a roster or drives a create would otherwise decide
         ;; whether a LATER test's arrival opens panels at all.
         (zettel-workspace--panels-arrivals-armed nil)
         (zettel-workspace--panels-arrival-reasons (make-hash-table :test 'equal))
         ;; The opens still waited for (open-latency.el): one a test left
         ;; under way must not be measured by the next one's arrival.
         (zettel-workspace-open-latency--started nil)
         ;; The opens (open-tabs.el) are process-wide and hold every tab
         ;; until the daemon answers it open: a test reconciling a roster
         ;; runs with the startup OVER and every open answered ready at once
         ;; (`zettel-workspace-test--open-tabs-answer-ready'), unless it stages
         ;; its own.
         (zettel-workspace-open-tabs--state (make-hash-table :test 'equal))
         (zettel-workspace-open-tabs--waits (make-hash-table :test 'equal))
         (zettel-workspace-open-tabs--waiting-due-ms nil)
         (zettel-workspace-open-tabs--reattached-while-asked (make-hash-table :test 'equal))
         (zettel-workspace-open-tabs--page-waits (make-hash-table :test 'equal))
         (zettel-workspace-open-tabs--rows nil)
         ;; The pieces a push leaves for later turns (pieces.el): each runs as
         ;; it is queued, so a test reads what a push came to; a test of the
         ;; turns themselves stages its own arm function.
         (zettel-workspace-pieces--waiting nil)
         ;; The dials whose request is not written yet (connect.el).
         (zettel-workspace-connect--dials nil)
         ;; What the minute's pushes cost, by kind (push-cost.el).
         (zettel-workspace-push-cost--tally nil)
         (zettel-workspace-pieces-arm-function #'zettel-workspace-pieces--run-turn)
         (zettel-workspace-open-tabs--startup 'done)
         (zettel-workspace-open-tabs--startup-selected nil)
         (zettel-workspace-open-tabs-sender #'zettel-workspace-test--open-tabs-answer-ready)
         (zettel-workspace-roster--walked nil)
         (zettel-workspace-roster--walked-hidden nil)
         (zettel-workspace-roster--reconciled nil)
         (zettel-workspace-roster--tab-numbers nil)
         (zettel-workspace-roster--unnumbered-tabs nil))
     (unwind-protect
         (progn ,@body)
       (maphash (lambda (_ws entry)
                  (when-let ((timer (plist-get entry :timer)))
                    (when (timerp timer) (cancel-timer timer)))
                  (when-let ((buf (plist-get entry :buffer)))
                    (when (buffer-live-p buf) (kill-buffer buf))))
                zettel-workspace--open-progress)
       nil)))

(defun zettel-workspace-test--open-tabs-answer-ready (workspaces on-frame _on-close)
  "Stand in for the daemon: answer every one of WORKSPACES open, at once.
ON-FRAME takes each `opened' frame, as the daemon's stream would hand it;
each carries the row the roster already indexed for its workspace.
Answers a cancel that has nothing left to end: every open is answered."
  (dolist (workspace workspaces)
    (funcall on-frame (list :arm :opened
                            :value (list :workspace (plist-get workspace :workspace)
                                         :at-ms 0
                                         :outcome
                                         (list :arm :ready
                                               :value (list :row (gethash (plist-get (plist-get workspace :workspace) :id)
                                                                          zettel-workspace-roster--rows-by-id)))))))
  #'ignore)

(defmacro zettel-workspace-test--with-mocked-git-probes (&rest body)
  "Execute BODY with the git-probe external-boundary wrappers stubbed.

Any test whose subject reaches `zettel-workspace--git-string' or
`zettel-workspace--git-string-quiet' must mock both wrappers or trip the
runtime boundary guard.

This macro stubs both wrappers to return the empty string, which
causes the probe's downstream `expand-file-name CHERRY_PICK_HEAD' +
`file-exists-p' to resolve nil, so the probe reports `no cherry-pick
in flight' deterministically without shelling out.  Nest an inner
`cl-letf' inside BODY for any test-specific stubs.

Extracted to consolidate the (formerly duplicated) 4-line `cl-letf'
block that previously appeared verbatim at every site needing this
mock pair."
  (declare (indent 0) (debug t))
  `(cl-letf (((symbol-function 'zettel-workspace--git-string)
              (lambda (&rest _args) ""))
             ((symbol-function 'zettel-workspace--git-string-quiet)
              (lambda (&rest _args) "")))
     ,@body))

(defun zettel-workspace-test--seed-file (path content)
  "Write CONTENT (string) to PATH, creating any needed parent dirs.
Used by tests that need to seed a fixture file at a path whose parent
directory doesn't exist yet (e.g. the relocated `<root>/.claude/emacs/'
data dir).  Avoids `with-temp-file's bare write that would otherwise
fail with `file-missing'."
  (let ((dir (file-name-directory path)))
    (when (and dir (not (file-directory-p dir)))
      (make-directory dir t)))
  (with-temp-file path (insert content)))

(defun zettel-workspace-test--reap-process (process)
  "Kill PROCESS's whole process group, then delete PROCESS.
A stub script's children OUTLIVE a kill aimed at the script's own pid:
`sh' runs `sleep 30' as a child, SIGKILL takes the shell, and the orphaned
`sleep' keeps every fd it inherited open for the rest of its life -- the
daemon's stdio log among them, which held the run's RAM disk busy past
teardown.  `make-process' starts every child in a session of its own, so
the group is exactly PROCESS and its descendants, and signalling it reaps
them all whatever the script does.  A group that is already empty answers
-1, which is the outcome wanted, not a failure.
PROCESS must be a subprocess, never a network connection: a connection
has no pid and no group."
  (when (process-live-p process)
    (signal-process (- (process-id process)) 'SIGKILL))
  (when (processp process)
    (delete-process process)))

;;;; ---- Generated protocol vocabulary ----
;;
;; The Emacs frontend hand-declares protocol spellings (frame oneof arms,
;; command oneof arms, `PromptOrigin' value names) that the protos already
;; own.  The generated bindings under `proto/gen/' are checked in, so a test
;; can read the REAL vocabulary out of them instead of restating it a third
;; time: a rename in the proto that a hand-written list did not follow then
;; fails the suite rather than drifting until a frame is refused at runtime.
;;
;; Go is the reader of record because its struct tags carry BOTH the proto
;; field name and the protojson (lowerCamelCase) name the wire actually uses.

(defconst zettel-workspace-test--module-dir
  (file-name-directory (or load-file-name buffer-file-name))
  "Absolute path of the `lisp/' directory this harness and the sources live in.")

(defconst zettel-workspace-test--module-root
  (file-name-as-directory
   (expand-file-name ".." (file-name-directory (or load-file-name buffer-file-name))))
  "Absolute path of the repository's root directory.
One level above `zettel-workspace-test--module-dir': the elisp lives in
`lisp/', while `proto/', `prompts/', `webapp/', `bin/' and friends sit at
the root.")

(defun zettel-workspace-test--code-match-lines (file regexp)
  "Return the lines of FILE where REGEXP matches in code, in file order.
A match inside a comment or a string (a docstring) is not code and is left
out.  The one scan of the module's source rule tests that forbid a call."
  (with-temp-buffer
    (set-syntax-table emacs-lisp-mode-syntax-table)
    (insert-file-contents file)
    (goto-char (point-min))
    (let ((lines nil))
      (while (re-search-forward regexp nil t)
        (unless (nth 8 (save-excursion (syntax-ppss (match-beginning 0))))
          (push (line-number-at-pos (match-beginning 0)) lines)))
      (nreverse lines))))

(defconst zettel-workspace-test--render-colors-path
  (expand-file-name "proto/vocab/render-colors.json" zettel-workspace-test--module-root)
  "Absolute path of the checked-in cross-language color contract.
Every suite that reads render-colors.json names it through this, so no two
read different copies.")

(defun zettel-workspace-test--generated-go-text (relative)
  "Return the text of RELATIVE under the checked-in `proto/gen/go/' tree.
Signals when the file is absent — a missing generated binding means the
vocabulary assertions would silently assert nothing."
  (let ((path (expand-file-name (concat "proto/gen/go/" relative)
                                zettel-workspace-test--module-root)))
    (unless (file-readable-p path)
      (error "Zettel test: generated proto binding not readable: %s" path))
    (with-temp-buffer
      (insert-file-contents path)
      (buffer-string))))

(defun zettel-workspace-test--generated-oneof-arms (relative message)
  "Return the protojson names of MESSAGE's oneof arms in generated Go RELATIVE.
protoc-gen-go emits one wrapper struct per arm, named MESSAGE_Arm, whose
single field carries the protobuf tag.  The tag's `json=' half is the
lowerCamelCase name the wire uses; a single-word arm has no `json=' half,
and its `name=' half IS the protojson name.  The field may sit behind the
proto comment protoc-gen-go carries over, so the scan runs to the first
tag inside the struct body rather than to the next line."
  (let ((text (zettel-workspace-test--generated-go-text relative))
        (re (concat "^type " (regexp-quote message)
                    "_[A-Za-z0-9]+ struct {[^}]*?,name=\\([a-z0-9_]+\\)"
                    "\\(?:,json=\\([A-Za-z0-9]+\\)\\)?"))
        (start 0)
        names)
    (while (string-match re text start)
      (push (or (match-string 2 text) (match-string 1 text)) names)
      (setq start (match-end 0)))
    (delete-dups names)))

(defun zettel-workspace-test--generated-message-fields (relative message)
  "Return the protojson names of MESSAGE's fields in generated Go RELATIVE.
A pin built on this fails when the proto gains a field its codec does not
know, oneof arm or not.  Two kinds of field make up the set:
- the tagged fields inside `type MESSAGE struct { ... }': each carries a
  `protobuf:\"...,name=X[,json=Y]...\"' tag, and the protojson name is Y
  when present, else X.  A proto3 `optional' field is tagged `oneof' too,
  but it sits here in the struct, with no MESSAGE_Arm wrapper;
- the oneof arms, from `zettel-workspace-test--generated-oneof-arms': a oneof is
  an untagged interface field in the struct (`Wifi isMESSAGE_Wifi'), whose
  arms carry their tags in their own wrapper structs.
Signals when MESSAGE's struct is absent from RELATIVE, since an empty set
would make every pin built on it pass vacuously."
  (let* ((text (zettel-workspace-test--generated-go-text relative))
         (head (concat "^type " (regexp-quote message) " struct {\n"))
         (start (or (string-match head text)
                    (error "Zettel test: no struct %s in %s" message relative)))
         (end (or (string-match "^}" text (match-end 0))
                  (error "Zettel test: struct %s in %s does not close" message relative)))
         (body (substring text start end))
         (re "protobuf:\"[^\"]*?,name=\\([a-z0-9_]+\\)\\(?:,json=\\([A-Za-z0-9]+\\)\\)?")
         (pos 0)
         names)
    (while (string-match re body pos)
      (push (or (match-string 2 body) (match-string 1 body)) names)
      (setq pos (match-end 0)))
    (delete-dups (append names (zettel-workspace-test--generated-oneof-arms relative message)))))

(defun zettel-workspace-test--generated-enum-names (relative prefix)
  "Return every PREFIX-prefixed enum value name spelled in generated file RELATIVE."
  (let ((text (zettel-workspace-test--generated-go-text relative))
        (re (concat "\\_<" (regexp-quote prefix) "[A-Z0-9_]+\\_>"))
        (start 0)
        names)
    (while (string-match re text start)
      (push (match-string 0 text) names)
      (setq start (match-end 0)))
    (delete-dups names)))

(defun zettel-workspace-test--page-unloading-reporter (answer on-report on-pending)
  "A stand-in for `zettel-workspace-host-report-page-unloading' answering as ANSWER
says.
ANSWER is called with no argument for each report and answers `reported'
(success at once), `refused' (failure at once) or `pending' (held: ON-PENDING
is called with the list (WS ON-REPORTED ON-NOT-REPORTED)).  ON-REPORT is
called with WS before the answer.  Answers t, sent, as the real report does.
THE ONE such stand-in for a three-way answer (test-rules-suites.el holds the
suites to it)."
  (lambda (ws on-reported on-not-reported)
    (funcall on-report ws)
    (pcase (funcall answer)
      ('reported (funcall on-reported))
      ('refused (funcall on-not-reported))
      ('pending (funcall on-pending (list ws on-reported on-not-reported)))
      (other (error "Unknown page-unloading answer %S" other)))
    t))

(defconst zettel-workspace-test--log-echo-regexp
  "\\`[0-9][0-9]:[0-9][0-9]:[0-9][0-9]\\.[0-9][0-9][0-9] \\[zettel\\] "
  "Matches a log record as the batch logger echoes it through `message'.
The prefix is `zettel-workspace--build-log-text's: the record's time, then
\"[zettel] \", at every level (a warning's level follows the prefix).")

(defun zettel-workspace-test--user-said (text)
  "Return the decoded `UserSaid' plist of the one text block TEXT, as the composer
builds it.
THE ONE such fixture every suite builds a typed prompt with
(test-rules-suites.el holds every suite to it)."
  (list :content (list :blocks (list (list :arm :text :value (list :text text))))))

(defun zettel-workspace-test--said (messages)
  "Return MESSAGES without the log records the batch logger echoed among them.
In batch every log record is also a `message', so a suite that records
`message' to read what the user was told reads the log's echoes too.  Order
is kept.  THE ONE such filter every suite uses (test-rules-suites.el holds
every suite to it)."
  (cl-remove-if (lambda (m) (string-match-p zettel-workspace-test--log-echo-regexp m))
                messages))

(defun zettel-workspace-test--remapped-backgrounds (face)
  "Return every :background the current buffer remaps FACE to, newest first.
Read from `face-remapping-alist', so a remap stacked on another shows as
two.  THE ONE such reader every suite uses (test-rules-suites.el holds
every suite to it)."
  (delq nil (mapcar (lambda (spec) (and (listp spec) (plist-get spec :background)))
                    (cdr (assq face face-remapping-alist)))))

(defvar zettel-workspace-test--clock 0.0
  "The instant `zettel-workspace--now' answers inside
`zettel-workspace-test--with-clock'.")

(defmacro zettel-workspace-test--with-clock (start &rest body)
  "Run BODY with `zettel-workspace--now' answering `zettel-workspace-test--clock',
from START.
BODY steps time by setting `zettel-workspace-test--clock'.  THE ONE settable
clock every suite uses (test-rules-suites.el holds every suite to it)."
  (declare (indent 1))
  `(let ((zettel-workspace-test--clock ,start))
     (cl-letf (((symbol-function 'zettel-workspace--now) (lambda () zettel-workspace-test--clock)))
       ,@body)))

(defvar zettel-workspace-test--composer-selection-reports nil
  "Every `ReportComposerSelection' request a test's composer made, newest first.
Each is the request plist `(:selection (:arm KIND :value (:name NAME)))'.")

(defun zettel-workspace-test--fake-composer-selection-daemon (_conn request &rest keys)
  "Answer REQUEST, a `ReportComposerSelection', as the daemon does.
Records REQUEST into `zettel-workspace-test--composer-selection-reports', pushes
the restated record (the taken name moved to the front of its kind) into
`zettel-workspace-host--composer-selections' as the host stream's push would,
and
answers success through KEYS' `:on-response'."
  (push request zettel-workspace-test--composer-selection-reports)
  (let* ((selection (plist-get request :selection))
         (field (pcase (plist-get selection :arm)
                  (:command :commands) (:workspace :workspaces) (:channel :channels)))
         (name (plist-get (plist-get selection :value) :name)))
    (setq zettel-workspace-host--composer-selections
          (plist-put (copy-sequence zettel-workspace-host--composer-selections) field
                     (cons name (remove name (plist-get zettel-workspace-host--composer-selections field))))))
  (funcall (plist-get keys :on-response) (list :arm :success :value nil)))

(defmacro zettel-workspace-test--with-composer-selections (record &rest body)
  "Run BODY with RECORD as the daemon's composer selections, behind a fake daemon.
RECORD is the `HostComposerSelections' plist `(:commands :workspaces
:channels)' the host stream last pushed.  Taking a candidate reaches
`zettel-workspace-test--fake-composer-selection-daemon', which records the
report
into `zettel-workspace-test--composer-selection-reports' and pushes the restated
record.  THE ONE fake of the composer selections every completion suite
uses."
  (declare (indent 1))
  `(let ((zettel-workspace-host--composer-selections ,record)
         (zettel-workspace-test--composer-selection-reports nil))
     (cl-letf (((symbol-function 'zettel-workspace-host-conn-or-primary) (lambda (_ws) 'conn))
               ((symbol-function 'zettel-workspace-rpc-report-composer-selection)
                #'zettel-workspace-test--fake-composer-selection-daemon))
       ,@body)))

(defmacro zettel-workspace-test--record-into (place)
  "A stand-in for a logging rung that records each record's text into PLACE.
The lambda takes the rung emitter's arguments (SCOPE SITE &rest VALUES),
renders the record's message and pushes it onto PLACE, so PLACE holds the
records newest first.  Stub a rung by its emitter:
\((symbol-function \='zettel-workspace--emit-error)
\(zettel-workspace-test--record-into errors)).  THE ONE such recorder every suite
uses (test-rules-suites.el holds every suite to it)."
  `(lambda (_scope site &rest values)
     (push (zettel-workspace-log-site-render site values) ,place)))

(defmacro zettel-workspace-test--record-leveled-into (place level)
  "A stand-in for a logging rung that records each record as (LEVEL . TEXT) into
PLACE.
`zettel-workspace-test--record-into' with the rung's LEVEL kept, for a case that
reads which rung a record went to: stub each rung with its own LEVEL, as
in ((symbol-function ='zettel-workspace--emit-warn)
(zettel-workspace-test--record-leveled-into records ='warn)).  PLACE holds the
records newest first.  THE ONE such recorder every suite uses
(test-rules-suites.el holds every suite to it)."
  `(lambda (_scope site &rest values)
     (push (cons ,level (zettel-workspace-log-site-render site values)) ,place)))

(defmacro zettel-workspace-test--fatal-into (place)
  "A stand-in for `zettel-workspace--emit-fatal' that records into PLACE, then
signals.
Like `zettel-workspace-test--record-into', it pushes each record's text onto
PLACE, newest first; then it signals an `error' carrying that text, as
the real rung aborts its caller.  THE ONE such stand-in every suite uses
(test-rules-suites.el holds every suite to it)."
  `(lambda (_scope site &rest values)
     (let ((text (zettel-workspace-log-site-render site values)))
       (push text ,place)
       (error "%s" text))))

(defvar zettel-workspace-test--popups-shown nil
  "Buffers handed to `zettel-workspace-popup-show' inside
`zettel-workspace-test--recording-popups', newest first.")

(defmacro zettel-workspace-test--recording-popups (&rest body)
  "Run BODY with `zettel-workspace-popup-show' recorded rather than performed.
Every buffer it is handed lands in `zettel-workspace-test--popups-shown', and it
answers the selected window showing that buffer, as a working popup does.  The
popup itself is
popup.el's subject (test-popup.el); batch Emacs has no frame to show one
in, so every other suite records at this boundary."
  (declare (indent 0))
  `(let ((zettel-workspace-test--popups-shown nil))
     (cl-letf (((symbol-function 'zettel-workspace-popup-show)
                (lambda (buffer)
                  (push buffer zettel-workspace-test--popups-shown)
                  (set-window-buffer (selected-window) buffer)
                  (selected-window))))
       ,@body)))

(defmacro zettel-workspace-test--with-temp-dir (var prefix &rest body)
  "Bind VAR to a fresh temporary directory for BODY, deleted afterwards.
The directory's name starts with PREFIX, VAR holds it as a directory name
\(with its trailing slash), and it is deleted with everything in it however
BODY exits.  THE ONE temporary-directory fixture every suite uses
\(test-rules-suites.el holds every suite to it)."
  (declare (indent 2) (debug (symbolp form body)))
  `(let ((,var (file-name-as-directory (make-temp-file ,prefix t))))
     (unwind-protect (progn ,@body)
       (delete-directory ,var t))))

(defun zettel-workspace-test--cancel-all-timers ()
  "Cancel every registered timer and empty both timer registries."
  (mapc #'cancel-timer zettel-workspace--timers)
  (setq zettel-workspace--timers nil
        zettel-workspace--keyed-timers nil))

(defun zettel-workspace-test--write-bytes (file content)
  "Write CONTENT to FILE as its UTF-8 bytes, creating its directory."
  (make-directory (file-name-directory file) t)
  (with-temp-buffer
    (set-buffer-multibyte nil)
    (insert (encode-coding-string content 'utf-8))
    (let ((coding-system-for-write 'no-conversion))
      (write-region (point-min) (point-max) file nil 'silent))))

(defun zettel-workspace-test--module-sources ()
  "Every module source in `lisp/', suites (`test-*.el') aside.
THE ONE list every source scan reads (test-rules-suites.el holds the scans
to it).  Suites are out of scope by design: a suite declares and uses its
own batch-only scaffolding, which no rule about module code governs."
  (cl-remove-if (lambda (file) (string-prefix-p "test-" (file-name-nondirectory file)))
                (directory-files zettel-workspace-test--module-dir t "\\`[^.].*\\.el\\'")))

(defun zettel-workspace-test--compile-as-worker (module files &optional foreign)
  "Compile MODULE in this process, as a worker of the elisp cache does.
FILES, ((FILE-NAME . CONTENT) ...), is all the compile is given, and FOREIGN
the macros it refuses.  Returns (STATUS . BYTES), BYTES nil when nothing was
written."
  ;; So the bindings of its variables below are dynamic.
  (require 'bytecomp)
  (zettel-workspace-test--with-temp-dir root "zettel-workspace-worker"
    (let* ((output (expand-file-name "compiled" root))
           (command-line-args-left (list (directory-file-name root) module output (prin1-to-string foreign)))
           (load-path load-path) (load-prefer-newer load-prefer-newer)
           (enable-dir-local-variables t)
           (inhibit-automatic-native-compilation t)
           (byte-compile-dest-file-function nil) (byte-compile-dynamic-docstrings t)
           (inhibit-message t)
           ;; The worker's own Emacs ends with its refusals; this one goes on.
           (refused (mapcar (lambda (macro)
                              (let ((name (intern (car macro)))) (cons name (symbol-function name))))
                            foreign)))
      (dolist (file files)
        (zettel-workspace-test--write-bytes (expand-file-name (car file) root) (cdr file)))
      (unwind-protect
          (let ((status (catch 'exit
                          (cl-letf (((symbol-function 'kill-emacs) (lambda (status) (throw 'exit status))))
                            (zettel-elisp-cache-worker)))))
            (cons status (and (file-exists-p output) (zettel-elisp-cache--file-bytes output))))
        (pcase-dolist (`(,name . ,definition) refused) (fset name definition))))))

(defun zettel-workspace-test--file-forms (file)
  "Every top-level form of FILE, read as data, in order.
Reading rather than matching text means a comment or a docstring is never
mistaken for code, and a form split across lines is still one form."
  (with-temp-buffer
    (insert-file-contents file)
    (goto-char (point-min))
    (let (forms)
      (condition-case nil
          (while t (push (read (current-buffer)) forms))
        (end-of-file nil))
      (nreverse forms))))

(defmacro zettel-workspace-test--with-temp-buffer (name &rest body)
  "Create (or reuse) buffer NAME, execute BODY, kill buffer only if we created it.
If NAME already refers to a live buffer when the macro runs (e.g. `*scratch*',
which the test runner itself lives in during aggregate runs), the macro must
NOT kill it on exit — killing the pre-existing buffer swaps ert out of its
current buffer and leaves `default-directory' pointing somewhere arbitrary
(often the Emacs binary's directory on macOS), which breaks any later test
that shells out to git from the cwd."
  (declare (indent 1))
  (let ((buf-sym (make-symbol "buf"))
        (pre-sym (make-symbol "pre-existed")))
    `(let* ((,pre-sym (get-buffer ,name))
            (,buf-sym (or ,pre-sym (get-buffer-create ,name))))
       (unwind-protect
           (with-current-buffer ,buf-sym
             ,@body)
         (unless ,pre-sym
           (when (buffer-live-p ,buf-sym)
             (kill-buffer ,buf-sym)))))))

;;;; ---- Visible-in-report sanity test for the registry+guard scheme ----
;;
;; The eager call to `zettel-workspace-test--verify-external-guards-installed'
;; above already aborts test-helpers load if the invariant is violated.
;; This `ert-deftest' duplicates that check inside the ert harness so
;; the assertion shows up in the test report as a discrete green/red
;; line — operators reading a CI failure log see immediately whether
;; the guard machinery is intact.
;;
;; Naming: leading `AAA-' makes the test sort BEFORE every other
;; `zettel-workspace-test-*' under default ert alphabetical ordering (`A' < `a'
;; in ASCII), so a broken install fails the very first line of the report.

;; Guard registration: the aggregator loads test-helpers.el once per
;; test file; modern ert errors on `ert-deftest' re-definition.  Set a
;; flag the first time we run and skip the definition on subsequent
;; loads.
(defvar zettel-workspace-test--AAA-test-registered nil
  "Non-nil once the AAA sanity ert-deftest below has been registered.")

;; Batch-gated alongside the install itself: registering this test in a
;; live session would only plant a false alarm in a later `M-x ert' run
;; (the guards are — correctly — not installed there).
(when (and noninteractive (not zettel-workspace-test--AAA-test-registered))
  (setq zettel-workspace-test--AAA-test-registered t)
  (ert-deftest zettel-workspace-test-AAA-external-guards-installed-globally ()
    "Every symbol in `zettel-workspace--external-boundary-functions' must be
reassigned to the unmocked-call guard before any test runs.  Fails
the report explicitly if the install loop missed an entry."
    (should zettel-workspace-test--external-guards-installed)
    (should zettel-workspace--external-boundary-functions)
    (dolist (sym zettel-workspace--external-boundary-functions)
      (let* ((cell (assq sym zettel-workspace-test--external-original-functions))
             (orig (cdr cell))
             (current (and (fboundp sym) (symbol-function sym))))
        ;; A pre-install original was captured for this symbol.
        (should cell)
        ;; The current binding is NOT the captured original — i.e. the
        ;; guard actually took.
        (should-not (eq orig current))))))

;;;; ---- Driving `zettel-workspace--with-deferred-quit' from a batch test --------
;;
;; Every guarded critical section is tested the same two ways: a quit that
;; ARRIVES while the section runs must be left armed rather than taken, and a
;; quit ALREADY pending when the section starts must not stop the section
;; from finishing.  Hand-rolling either recipe is easy to get subtly wrong in
;; a way that still passes, so both live here instead.
;;
;; THE DISARM IS THE WHOLE DIFFICULTY.  `quit-flag' left set when the
;; `inhibit-quit' binding pops is taken IMMEDIATELY -- inside the test, not
;; inside the subject -- which aborts the run with a bare `(quit)' and no
;; assertion.  Both macros therefore clear the flag INSIDE the `inhibit-quit'
;; scope, before either binding pops.
;;
;; AND THE DISARM CANNOT USE `unwind-protect'.  Emacs consumes a set
;; `quit-flag' as the protected body is left -- the cleanup already observes
;; the flag as nil -- and takes the quit once the cleanup returns, so an
;; `unwind-protect' both loses the observation and fires the quit it was
;; written to prevent.  The body is therefore run under `condition-case', its
;; error held, the flag read and cleared, and the error re-signalled after:
;; the reading happens on the normal path, and a signalling body still leaves
;; no live quit behind for the next test to inherit.

(defmacro zettel-workspace-test--quit-deferred-p (&rest body)
  "Run BODY under `inhibit-quit'; return non-nil if it left a quit armed.
BODY is the Act of a deferral test: it calls the guarded entry point,
with whatever mock stands in for the C-g already installed by the
caller.  `quit-flag' is bound locally, so a quit BODY requests is
observed here and never escapes into the ert runner.

Returns t when the quit was still pending as BODY returned -- the
observation the command loop would have made -- and nil when the quit
was taken or never requested."
  (declare (indent 0) (debug (body)))
  (let ((armed (make-symbol "armed"))
        (err (make-symbol "err")))
    `(let ((,armed nil))
       (let ((quit-flag nil))
         (let ((inhibit-quit t))
           ;; `condition-case' rather than `unwind-protect': see above.
           (let ((,err (condition-case e (progn ,@body nil) (error e))))
             (setq ,armed (and quit-flag t)
                   quit-flag nil)
             (when ,err (signal (car ,err) (cdr ,err))))))
       ,armed)))

(defmacro zettel-workspace-test--with-pending-quit (&rest body)
  "Run BODY under `inhibit-quit' with a quit ALREADY requested.
Stands for the C-g the user pressed just as the guarded section began.
BODY's value is returned, and the pending quit is cleared before the
`inhibit-quit' binding pops, so the quit never lands in the test.

Use when the assertion is that the section COMPLETED despite the quit;
use `zettel-workspace-test--quit-deferred-p' when the assertion is that the
quit survived the section."
  (declare (indent 0) (debug (body)))
  (let ((value (make-symbol "value"))
        (err (make-symbol "err")))
    `(let ((quit-flag nil))
       (let ((inhibit-quit t))
         (setq quit-flag t)
         ;; `condition-case' rather than `unwind-protect': see above.
         (let* ((,err nil)
                (,value (condition-case e (progn ,@body)
                          (error (setq ,err e) nil))))
           (setq quit-flag nil)
           (when ,err (signal (car ,err) (cdr ,err)))
           ,value)))))

;;;; ---- Roster lists ----
;;
;; THE ONE PLACE A DECODED FIXTURE ROSTER GETS ITS FAMILIES AND ITS TABS.  The
;; shared `RosterRow' holds no family: each list wraps it in its own row type
;; (`RosterOpenRow' with its tab, `RosterBacklogRow', `RosterMergedRow',
;; `RosterClosedRow') and nests the family there, so a fixture records a
;; row's children beside it (`zettel-workspace-test--with-family') and every suite
;; wraps its rows through these.

(defvar zettel-workspace-test--families (make-hash-table :test #'eq :weakness 'key)
  "Each fixture row's children, as its builder was told them.")

(defun zettel-workspace-test--with-family (row children)
  "Record CHILDREN as fixture ROW's family, for the list wrappers.  Answer ROW."
  (puthash row children zettel-workspace-test--families)
  row)

(defun zettel-workspace-test--open-row (row)
  "Return fixture ROW as a decoded `RosterOpenRow', its family nested as open rows.
Its tab is FOLDED until `zettel-workspace-test--number-tabs' numbers it, as the
daemon numbers it."
  (list :row row
        :tab (list :tab (list :arm :folded :value nil))
        :children (mapcar #'zettel-workspace-test--open-row
                          (gethash row zettel-workspace-test--families))))

(defun zettel-workspace-test--open-rows (rows)
  "Return fixture ROWS as decoded `RosterOpenRow's, in order."
  (mapcar #'zettel-workspace-test--open-row rows))

(defun zettel-workspace-test--space (row name kind members &optional collapsed)
  "Return fixture ROW as a decoded open row leading a space NAME of KIND.
EVERY SPACE IS ITS LEAD'S ROW (`frontend.v1.RosterOpenRow.space'): KIND is
the decoded `RosterOpenRowSpace' kind oneof, MEMBERS the decoded open rows
under it, in drawn order.  The lead takes no tab (`untabbed'), as the
daemon answers today.  COLLAPSED non-nil makes the daemon hold the space
folded."
  (list :row row
        :tab (list :tab (list :arm :untabbed :value nil))
        :children members
        :children-fold (and members
                            (list :fold (list :arm (if collapsed :collapsed :expanded) :value nil)))
        :space (list :name (list :text name) :kind kind)))

(defun zettel-workspace-test--repository-space (row name ref members &optional collapsed)
  "Return fixture ROW leading repository REF's space NAME, MEMBERS under it.
See `zettel-workspace-test--space'; COLLAPSED folds the repository."
  (zettel-workspace-test--space
   row name
   (list :arm :repository
         :value (list :key (list :repository ref)
                      :divergence (list :state (list :arm :pending :value nil))))
   members collapsed))

(defun zettel-workspace-test--subsection-space (row name id members &optional collapsed)
  "Return fixture ROW leading subsection ID's space NAME, MEMBERS under it.
See `zettel-workspace-test--space'; COLLAPSED folds the subsection."
  (zettel-workspace-test--space
   row name (list :arm :subsection :value (list :key (list :subsection-id id)))
   members collapsed))

(defun zettel-workspace-test--stamp-visibility (row drawn)
  "Answer fixture ROW carrying its visibility, as the daemon would stamp it.
DRAWN is whether the tab bar draws the row.  The selection is `:selected',
a drawn row that is not closed `:unselected-visible', and every other
`:not-visible' (`wsm.Workspace.Visibility'); a fixture that states
`:visibility' itself keeps it.  A COPY is stamped, never ROW itself, so a
row a test reuses across pushes is stamped afresh by each, as the daemon
stamps every push."
  (if (plist-member row :visibility)
      row
    (let ((current (eq (plist-get (plist-get row :current) :current) t))
          (closed (eq (plist-get (plist-get row :finished) :finished) t)))
      (append row (list :visibility (cond (current :selected)
                                          ((and drawn (not closed)) :unselected-visible)
                                          (t :not-visible)))))))

(defun zettel-workspace-test--backlog-rows (rows)
  "Return fixture ROWS as a decoded `RosterBacklogRows', each row alone.
A backlogged row is visible only while it is the selection
\(`zettel-workspace-test--stamp-visibility'), and nests no family
\(`frontend.v1.RosterBacklogRow')."
  (list :rows (mapcar (lambda (row)
                        (when (gethash row zettel-workspace-test--families)
                          (error "A backlogged fixture row nests children, which the backlog cannot carry"))
                        (list :row (zettel-workspace-test--stamp-visibility row nil)))
                      rows)))

(defun zettel-workspace-test--merged-rows (rows)
  "Return fixture ROWS as a decoded `RosterMergedRows'."
  (list :rows (mapcar (lambda (row) (list :row row)) rows)))

(defun zettel-workspace-test--merged-answer (token rows &optional omitted)
  "Return a decoded `ListMergedWorkspacesResponse' success holding fixture ROWS.
TOKEN is the merged set it names.  OMITTED, when given, is how many merged
workspaces follow ROWS, which makes it the `more' extent; nil makes it the
last."
  (list :arm :success
        :value (list :revision (list :revision token)
                     :extent (if omitted
                                 (list :arm :more
                                       :value (list :rows (zettel-workspace-test--merged-rows rows)
                                                    :omitted omitted))
                               (list :arm :last
                                     :value (list :rows (zettel-workspace-test--merged-rows rows)))))))

(defun zettel-workspace-test--finished-rows (rows)
  "Return fixture ROWS as a decoded `RosterFinishedRows'."
  (list :rows (mapcar (lambda (row) (list :row row)) rows)))

(declare-function zettel-workspace-roster-row-kin "zettel-workspace-roster" (wrapped))

(defun zettel-workspace-test--number-tabs (spaces)
  "Number the tabs of the open rows of SPACES, the repositories' leads.
The Open section's walk: repository by repository, each row before its
kin (`zettel-workspace-roster-row-kin'): 1, 2, ... for every row no fold covers,
a folded tab for every row a fold covers, exactly as the daemon numbers
them.  A row's children fold covers every row beneath it, EXCEPT a
subsection's header, which no fold above it covers and whose rows answer
only to its own fold and the folds beneath it.  An untabbed row (a space's
header whose lead takes no tab) keeps its tab and takes no number.  Each
row's visibility is stamped as the daemon stamps it
\(`zettel-workspace-test--stamp-visibility'): a numbered tab's row is visible,
any other only while it is the selection.
Answers SPACES."
  (let ((next 0))
    (cl-labels ((untabbed-p (open) (eq (plist-get (plist-get (plist-get open :tab) :tab) :arm) :untabbed))
                (subsection-header-p (open)
                  (memq (plist-get (plist-get (plist-get open :space) :kind) :arm)
                        '(:subsection :one-shots :merge-queue)))
                (collapsed-p (open)
                  (eq (plist-get (plist-get (plist-get open :children-fold) :fold) :arm) :collapsed))
                (visit (open folded)
                  (let* ((folded (and folded (not (subsection-header-p open))))
                         (untabbed (untabbed-p open)))
                    (plist-put open :row (zettel-workspace-test--stamp-visibility
                                          (plist-get open :row) (not (or folded untabbed))))
                    (unless untabbed
                      (plist-put open :tab
                                 (list :tab (if folded
                                                (list :arm :folded :value nil)
                                              (list :arm :numbered :value (list :number (cl-incf next)))))))
                    (dolist (child (zettel-workspace-roster-row-kin open))
                      (visit child (or folded (collapsed-p open)))))))
      (dolist (lead spaces)
        (visit lead nil))))
  spaces)

(defun zettel-workspace-test--composer-marked (tag)
  "Return the text of every overlay carrying TAG in the current buffer, in order.
The one reader of a composer mark kind's words (composer-mark.el), so every
kind's suite reads its marks the same way."
  (mapcar (lambda (ov) (buffer-substring-no-properties (overlay-start ov) (overlay-end ov)))
          (sort (cl-remove-if-not (lambda (ov) (overlay-get ov tag))
                                  (overlays-in (point-min) (point-max)))
                (lambda (a b) (< (overlay-start a) (overlay-start b))))))

;;;; ---- Shared by a suite and the rule tests (test-rules-*.el) ----
;;
;; A helper both a suite and a rule file read lives here, the one file every
;; ERT chunk loads, rather than in either: the `ert-rules' suite loads no
;; module suite.

(defun zettel-workspace-test--production-lisp-files ()
  "Return the hand-written production Elisp files subject to source lints.
The logging and module-wide rules (test-rules-logging.el,
test-rules-modules.el) both scan them."
  (seq-filter
   (lambda (path)
     (not (string-prefix-p "test-" (file-name-nondirectory path))))
   (directory-files zettel-workspace-test--module-dir t "\\.el\\'")))

(defun zettel-workspace-test-input-help--binding-commands (binding)
  "Return the commands BINDING's row lists: one, or its list.
test-input-help.el and its rules in test-rules-views.el both read it."
  (let ((command (car binding)))
    (if (listp command) (copy-sequence command) (list command))))

(defconst zettel-workspace-test-input-help--absent-packages '(magit magit-diff)
  "The features help topics require that a test's Emacs does not have.
Named, not probed for: a probe would also pass over a module file that is
missing.")

(defun zettel-workspace-test-input-help--topic-commands (&optional loadable-only)
  "Return every command the help topics name.
LOADABLE-ONLY leaves out the topics that require a package of
`zettel-workspace-test-input-help--absent-packages'."
  (delete-dups
   (mapcan (lambda (topic)
             (when (or (not loadable-only)
                       (not (cl-intersection (plist-get topic :requires)
                                             zettel-workspace-test-input-help--absent-packages)))
               (mapcan #'zettel-workspace-test-input-help--binding-commands (plist-get topic :bindings))))
           (copy-sequence zettel-workspace-input-help-topics))))

;;;; ---- The web views (webhost.el, spare-page.el) ----

;; Every page view is a stand-in: a temporary buffer whose xwidget is a symbol,
;; its scripts recorded and its messages delivered by hand.

(defvar zettel-workspace-test-wh--calls nil
  "Scripts the host was sent, as (SCRIPT . CALLBACK), newest first.")

(defvar zettel-workspace-test-wh--host 'host-xwidget
  "What the stubbed host lookup answers: the host, or nil.")

(defvar zettel-workspace-test-wh--reported nil
  "The workspaces a reload reported unloading, newest first.")

(defvar zettel-workspace-test-wh--page-states nil
  "Every page-state report sent, newest first, each (WS REPORT).")

(defvar zettel-workspace-test-wh--primary nil
  "What the stubbed `zettel-workspace-link-live' answers: the primary, or nil.")

(defvar zettel-workspace-test-wh--successor nil
  "What the stubbed `zettel-workspace-link-successor' answers: the successor, or
nil.")

(defvar zettel-workspace-test-wh--views nil
  "Every page view buffer the harness made, newest first, as (URL . BUFFER).")

(defvar zettel-workspace-test-wh--dead-deleted nil
  "Every dead-view deletion the harness saw, newest first, as (XW .
ATTACHES-BEFORE).")

(defvar zettel-workspace-test-wh--in-dead-window nil
  "The xwidgets whose only view the harness keeps in a deleted window.")

(defvar zettel-workspace-test-wh--attached nil
  "Every attach-hidden the harness saw, newest first, as (XW . WINDOW).")

(defvar zettel-workspace-test-wh--navigated nil
  "Every navigation of a page view, newest first, as (XW . URI).")

(defvar zettel-workspace-test-wh--pids nil
  "XW -> the pid the stubbed process read answers.")

(defvar zettel-workspace-test-wh--timers nil
  "Every timer a page view armed, newest first, as (SECONDS FUNCTION . ARGS).")

(defvar zettel-workspace-test-wh--cancelled nil
  "Every timer cancelled, newest first.")

(defun zettel-workspace-test-wh--fire (function)
  "Run the newest armed timer whose function is FUNCTION, as its expiry would."
  (let ((timer (seq-find (lambda (timer) (eq (nth 1 timer) function)) zettel-workspace-test-wh--timers)))
    (unless timer (error "no timer armed for %S" function))
    (apply (nth 1 timer) (nthcdr 2 timer))))

(defvar zettel-workspace-test-wh--xw-props nil
  "XW -> its stubbed xwidget property plist.")

(defvar zettel-workspace-test-wh--in-window nil
  "The xwidgets the stubbed view-window lookup finds in a window.")

(defvar zettel-workspace-test-wh--made nil
  "In a page view buffer the harness made, its stand-in xwidget.")

(defun zettel-workspace-test-wh--xw (buf)
  "The stand-in xwidget of page view buffer BUF.
One the harness made keeps its own under any name, as a real xwidget does: a
later buffer that takes the name has another."
  (or (buffer-local-value 'zettel-workspace-test-wh--made buf)
      (intern (format "xw-%s" (buffer-name buf)))))

(defun zettel-workspace-test-wh--view-xw (ws)
  "The stand-in xwidget of WS's page view, or nil."
  (let ((view (gethash (concat "id-" ws) zettel-workspace--webhost-views)))
    (and view (zettel-workspace-test-wh--xw (zettel-workspace-webhost-view-buffer view)))))

(defun zettel-workspace-test-wh--posts (ws)
  "The messages posted to WS's page view, oldest first, as parsed plists."
  (let ((xw (zettel-workspace-test-wh--view-xw ws)))
    (zettel-workspace-test-wh--posts-to xw)))

(defun zettel-workspace-test-wh--posts-to (xw)
  "The messages posted to page view XW, oldest first, as parsed plists."
  (let (out)
    (dolist (call (reverse zettel-workspace-test-wh--calls))
      (when (and (eq (nth 2 call) xw) (string-search "h.post(" (car call)))
        (let ((json (progn (string-match "h\\.post(\\(.*\\))\\:" (car call)) (match-string 1 (car call)))))
          (push (json-parse-string json :object-type 'plist :false-object nil :null-object nil) out))))
    (nreverse out)))

(defun zettel-workspace-test-wh--kinds (ws)
  "The kinds of the messages posted to WS's page view, oldest first."
  (mapcar (lambda (m) (plist-get m :kind)) (zettel-workspace-test-wh--posts ws)))

(defun zettel-workspace-test-wh--message (ws kind &rest fields)
  "Deliver to Emacs a message of KIND with FIELDS that WS's page view posted."
  (let ((xw (zettel-workspace-test-wh--view-xw ws)))
    (zettel-workspace-test-wh--message-from xw kind fields)))

(defun zettel-workspace-test-wh--message-from (xw kind fields)
  "Deliver to Emacs a message of KIND with FIELDS that view XW posted."
  (let ((last-input-event
         (list 'xwidget-event 'script-message xw
               (json-encode (append (list :channel "zettel-workspace-host" :kind kind) fields)))))
    (zettel-workspace--webhost-page-callback xw 'script-message)))

(defmacro zettel-workspace-test-wh--with-host (&rest body)
  "Run BODY with a host present, its scripts recorded, and refs for two workspaces.
Page views are stand-ins: each a temporary buffer whose xwidget is a symbol."
  (declare (indent 0))
  `(zettel-workspace-test--with-clean-state
     (let ((zettel-workspace-test-wh--views nil)
           (zettel-workspace-test-wh--attached nil)
           (zettel-workspace-test-wh--navigated nil)
           (zettel-workspace-test-wh--pids nil)
           (zettel-workspace-test-wh--xw-props nil)
           (zettel-workspace-test-wh--in-window nil)
           (zettel-workspace-test-wh--in-dead-window nil)
           (zettel-workspace-test-wh--dead-deleted nil)
           (zettel-workspace-test-wh--timers nil)
           (zettel-workspace-test-wh--cancelled nil)
           (zettel-workspace-test-wh--calls nil)
           (zettel-workspace-test-wh--reported nil)
           (zettel-workspace-test-wh--page-states nil)
           (zettel-workspace-test-wh--host 'host-xwidget)
           (zettel-workspace--webhost-url nil)
           ;; Each load the scenario makes is the host's next generation, from 0.
           (zettel-workspace--webhost-reload-generation 0)
           (zettel-workspace--webhost-daemon-origin nil)
           (zettel-workspace--webhost-reload-started-ms nil)
           (zettel-workspace-test-wh--primary (zettel-workspace-test-wh--conn "127.0.0.1:1"))
           (zettel-workspace-test-wh--successor nil))
       (cl-letf (((symbol-function 'zettel-workspace-webhost-xwidget)
                  (lambda () zettel-workspace-test-wh--host))
                 ;; EACH CALL IS RECORDED AS (SCRIPT CALLBACK XW): `car' and
                 ;; `cadr' are the script and its callback, as they always were.
                 ((symbol-function 'zettel-workspace--frontend-webview-execute-script-value)
                  (lambda (xw script callback) (push (list script callback xw) zettel-workspace-test-wh--calls)))
                 ((symbol-function 'zettel-workspace--frontend-make-webview-buffer)
                  (lambda (url)
                    (let ((buf (generate-new-buffer "page-view")))
                      (with-current-buffer buf
                        (setq-local zettel-workspace-test-wh--made
                                    (intern (format "xw-%d" (length zettel-workspace-test-wh--views)))))
                      (push (cons url buf) zettel-workspace-test-wh--views)
                      buf)))
                 ((symbol-function 'zettel-workspace--frontend-owned-widget)
                  (lambda (buf) (and (buffer-live-p buf) (zettel-workspace-test-wh--xw buf))))
                 ((symbol-function 'zettel-workspace-dividers-fix-fringes) #'ignore)
                 ;; A PAGE VIEW'S BOUNDS ARE RECORDED, never armed: a test fires
                 ;; one by hand (`zettel-workspace-test-wh--fire').
                 ((symbol-function 'run-at-time)
                  (lambda (seconds _repeat function &rest args)
                    (let ((timer (cl-list* seconds function args)))
                      (push timer zettel-workspace-test-wh--timers)
                      timer)))
                 ((symbol-function 'cancel-timer)
                  (lambda (timer) (push timer zettel-workspace-test-wh--cancelled)))
                 ((symbol-function 'zettel-workspace--frontend-resize-widget) #'ignore)
                 ((symbol-function 'zettel-workspace--frontend-attach-hidden)
                  (lambda (xw window) (push (cons xw window) zettel-workspace-test-wh--attached)))
                 ((symbol-function 'zettel-workspace--frontend-widget-view-window)
                  (lambda (xw) (and (memq xw zettel-workspace-test-wh--in-window) (selected-window))))
                 ((symbol-function 'zettel-workspace--frontend-delete-dead-views)
                  (lambda (xw)
                    ;; Recorded with how many attaches came before it.
                    (push (cons xw (length zettel-workspace-test-wh--attached)) zettel-workspace-test-wh--dead-deleted)
                    (if (memq xw zettel-workspace-test-wh--in-dead-window)
                        (progn (setq zettel-workspace-test-wh--in-dead-window
                                     (delq xw zettel-workspace-test-wh--in-dead-window))
                               1)
                      0)))
                 ((symbol-function 'zettel-workspace--frontend-webview-process-id)
                  (lambda (xw) (alist-get xw zettel-workspace-test-wh--pids)))
                 ((symbol-function 'zettel-workspace--frontend-webview-navigate-widget)
                  (lambda (xw uri) (push (cons xw uri) zettel-workspace-test-wh--navigated) uri))
                 ((symbol-function 'xwidget-get)
                  (lambda (xw prop) (plist-get (alist-get xw zettel-workspace-test-wh--xw-props) prop)))
                 ((symbol-function 'xwidget-put)
                  (lambda (xw prop value)
                    (setf (alist-get xw zettel-workspace-test-wh--xw-props)
                          (plist-put (alist-get xw zettel-workspace-test-wh--xw-props) prop value))))
                 ((symbol-function 'zettel-workspace-host-ref)
                  (lambda (ws) (list :id (concat "id-" ws) :dir (concat "/tmp/" ws))))
                 ((symbol-function 'zettel-workspace-host-conn) (lambda (_ws) 'conn))
                 ((symbol-function 'zettel-workspace--ws-by-ref-id)
                  (lambda (id) (and (string-prefix-p "id-" id) (substring id 3))))
                 ((symbol-function 'zettel-workspace-host-report-page-unloading)
                  (lambda (ws on-reported _on-not-reported)
                    (push ws zettel-workspace-test-wh--reported)
                    (funcall on-reported)))
                 ;; EVERY PAGE-STATE REPORT IS RECORDED AND ANSWERED AT ONCE, so
                 ;; a workspace's next report is never held behind the last.
                 ((symbol-function 'zettel-workspace-host--send-subject-verb)
                  (lambda (ws op _rpc on-success _on-not-sent &optional extra)
                    (should (equal op "page-state"))
                    (push (list ws (plist-get extra :report)) zettel-workspace-test-wh--page-states)
                    (funcall on-success)))
                 ((symbol-function 'zettel-workspace-webhost-ensure) (lambda () 'host-xwidget))
                 ((symbol-function 'zettel-workspace-link-live) (lambda () zettel-workspace-test-wh--primary))
                 ((symbol-function 'zettel-workspace-link-successor) (lambda () zettel-workspace-test-wh--successor))
                 ;; The host shows its own page unless a test says otherwise.
                 ((symbol-function 'xwidget-webkit-uri) (lambda (_xw) zettel-workspace--webhost-url))
                 ((symbol-function 'zettel-workspace-frontend-webview-url)
                  (lambda (ws) (concat "http://ws-" ws ".localhost:1/"))))
         (unwind-protect
             (progn ,@body)
           (let ((zettel-workspace--webhost-killing t))
             (dolist (view zettel-workspace-test-wh--views)
               (when (buffer-live-p (cdr view)) (kill-buffer (cdr view))))))))))

(defun zettel-workspace-test-wh--conn (address)
  "A REAL connection at ADDRESS: struct accessors are inlined at load time,
so stubbing the accessor would not reach the code under test."
  (zettel-workspace-connect-connection-create :address address))

(defun zettel-workspace-test-wh--sent (method)
  "The scripts sent that call the host's METHOD, oldest first."
  (seq-filter (lambda (script) (string-search (format "h.%s(" method) script))
              (reverse (mapcar #'car zettel-workspace-test-wh--calls))))

(defvar zettel-workspace-test-wh--logged nil
  "The INFO, WARN and ERROR records a capturing case logged, newest first.")

(defmacro zettel-workspace-test-wh--capturing (&rest body)
  "Run BODY recording every INFO, WARN and ERROR record as (LEVEL . TEXT)."
  (declare (indent 0))
  `(let ((zettel-workspace-test-wh--logged nil))
     (cl-letf (((symbol-function 'zettel-workspace--emit-info)
                (zettel-workspace-test--record-leveled-into zettel-workspace-test-wh--logged 'info))
               ((symbol-function 'zettel-workspace--emit-warn)
                (zettel-workspace-test--record-leveled-into zettel-workspace-test-wh--logged 'warn))
               ((symbol-function 'zettel-workspace--emit-error)
                (zettel-workspace-test--record-leveled-into zettel-workspace-test-wh--logged 'error)))
       ,@body)))

(defun zettel-workspace-test-wh--logged-p (level text)
  "Non-nil when a record at LEVEL containing TEXT was captured."
  (seq-find (lambda (record) (and (eq (car record) level) (string-search text (cdr record))))
            zettel-workspace-test-wh--logged))

(defun zettel-workspace-test-wh--view (ws)
  "WS's page view."
  (gethash (concat "id-" ws) zettel-workspace--webhost-views))

(defun zettel-workspace-test-wh--hello (ws)
  "WS's page says hello, as it does when it boots."
  (zettel-workspace-test-wh--message ws "hello"))

(defun zettel-workspace-test-wh--page-load (ws status &optional uri)
  "Deliver WS's page view's `load-changed' at STATUS, its view showing URI."
  (zettel-workspace-test-wh--load-of (zettel-workspace-test-wh--view-xw ws) status
                               (or uri (concat "http://ws-" ws ".localhost:1/"))))

(defun zettel-workspace-test-wh--load-of (xw status uri)
  "Deliver page view XW's `load-changed' at STATUS, the view showing URI."
  (let ((last-input-event (list 'xwidget-event 'load-changed xw status)))
    (cl-letf (((symbol-function 'zettel-workspace--frontend-webview-uri) (lambda (_xw) uri)))
      (zettel-workspace--webhost-page-callback xw 'load-changed))))

(defun zettel-workspace-test-wh--reload ()
  "Run a webapp reload as its turn of the command loop would."
  (cl-letf (((symbol-function 'zettel-workspace-sidebar-view-navigate) #'ignore))
    (zettel-workspace--webhost-reload-now)))

(provide 'test-helpers)

;;; test-helpers.el ends here
