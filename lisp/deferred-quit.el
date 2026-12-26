;;; deferred-quit.el --- a section no quit can cut short -*- lexical-binding: t; -*-

;;; Commentary:

;; `zettel-workspace--with-deferred-quit', in a file of its own so that every
;; module that uses it REQUIRES it, as each does log-site.el.  A module is
;; compiled seeing only what it requires (elisp-cache.el), and a macro it does
;; not see compiles to a function call: BODY runs unguarded, as an argument,
;; and the call then signals `invalid-function'.
;;
;; The functions its expansion calls are core.el's.
;;
;; A process filter, a process sentinel and a timer callback all run at
;; whatever moment the event loop chooses, INCLUDING the moment the user is
;; holding `C-g'.  Emacs runs them with quitting ENABLED, so the quit lands
;; wherever the callback happens to be — halfway through draining a batch of
;; UDS frames, between registering a pending command and writing its frame,
;; between spawning a build and recording the request that owns it.  The
;; observed symptom is the `error in process filter: Quit' line in
;; *Messages*; the observed damage is the half-mutated bookkeeping the
;; callback was in the middle of writing.
;;
;; The fix is the standard one and it is STRUCTURAL rather than probabilistic:
;; the critical section runs under `inhibit-quit', so a `C-g' arriving inside
;; it cannot interrupt it at all.  Emacs records the request in `quit-flag'
;; and leaves it there; the flag survives the binding and the command loop
;; acts on it at its next quit checkpoint.  So the user's quit is DEFERRED to
;; a boundary where nothing is half-written, and never LOST.
;;
;; This is deliberately NOT a swallowed quit: `zettel-workspace--with-deferred-quit'
;; never clears `quit-flag', and it records the deferral through the module's
;; canonical log so a quit that looks ignored is explainable from the log
;; alone.
;;
;; WHAT THIS GUARD IS FOR, AND WHAT IT IS NOT FOR.  An earlier revision of this
;; commentary blamed the 2026-09-12 sweep's "a real `C-g' did not dismiss the
;; prompt" finding on this deferral, on the reasoning that `handle_interrupt'
;; throws into `read_char' when Emacs is idle and can only arm `quit-flag' when
;; it is busy, so a quit armed inside one of this module's callbacks is taken
;; INSIDE that callback and never reaches the standing minibuffer.  That
;; reasoning is wrong on this platform, and reading Emacs 30.2's own source is
;; what settles it:
;;
;;   - `handle_interrupt' (src/keyboard.c) guards its call to
;;     `quit_throw_to_read_char' with `#ifndef HAVE_NS'.  On the macOS build
;;     this module runs on it NEVER throws into the read.  Busy or idle, all a
;;     `C-g' ever does at first is arm `quit-flag'.
;;
;;   - The flag is then taken by `kbd_buffer_get_event''s own wait loop, which
;;     throws to `read_char', and `read_char' RETURNS the quit character as an
;;     event and records it.  So on this build a `C-g' that reaches Emacs while
;;     a prompt stands is dispatched as the `C-g' key and shows up in
;;     `(recent-keys)'.
;;
;;   - Emacs already binds `inhibit-quit' to t around process filters
;;     (`read_and_dispose_of_process_output'), process sentinels
;;     (`exec_sentinel') and timer callbacks (`timer_check_2') — the three
;;     contexts named above.  An armed flag is therefore not consumed inside
;;     them, and the `error in process filter: Quit' line this section opens
;;     with is not something a quit arriving during a filter can produce.
;;
;; The 2026-09-12 sweep was read as key DELIVERY -- a synthetic `C-g' that
;; never entered Emacs's input at all, on the evidence that the same runs lost
;; other posted keys (`(recent-keys)' came back missing a `<tab>' and several
;; `<escape>'s).  That reading did not survive 2026-09-13.  The harness fixed
;; its own probe interference and the failure persisted UNCHANGED, while
;; ordinary keys posted the identical way arrived 5 of 5; and the four prompts
;; that refused were all in runs carrying a pending pre-creation, i.e. runs
;; where the focus edge that precedes every keypress ran a GUARDED section.
;; What was eating the chord was this module's own delivery timer -- see THE
;; DELIVERY HALF IS GONE below, which carries the Emacs source that proves the
;; abort it attempted could not take.  e2e/realtest/minibuffer.go carries the
;; sweep evidence.
;;
;; So this guard earns its place on ATOMICITY, not on quit delivery: a section
;; that must not be left half-written runs whole, the quit is left armed for
;; the command loop, and the deferral is recorded so a quit that looks ignored
;; is explainable from the log alone.
;;
;; THE DELIVERY HALF IS GONE, and its removal is the 2026-09-13 fix.  An
;; earlier revision handed a still-armed flag to a zero-delay timer that
;; CLEARED `quit-flag' and then aborted the standing minibuffer itself.  Both
;; halves of that are wrong on this build, and Emacs's own source is what
;; settles it:
;;
;;   - `abort-minibuffers' (src/minibuf.c) reads `this_minibuffer_depth' of
;;     the CURRENT BUFFER and signals `error "Not in a minibuffer"' when the
;;     current buffer is not one.  A timer callback's current buffer is
;;     whatever `timer-event-handler' preserved with `save-current-buffer' --
;;     the workspace buffer the user was in, never the minibuffer -- so the
;;     abort could not take.
;;
;;   - `timer-event-handler' runs the callback inside
;;     `condition-case-unless-debug ... (error (message ...))', so that
;;     `error' became a *Messages* line nobody reads rather than a failure.
;;
;; The flag had already been taken down before either of those.  Net effect:
;; the user's `C-g' was DROPPED -- not honoured, not re-armed, and not even
;; recorded in `(recent-keys)', because our timer consumed the flag before
;; `kbd_buffer_get_event' could turn it into the `C-g' EVENT a standing
;; prompt is bound to abort on.  That is exactly the realtest 5-8 finding:
;; two posted quits in a row against "Initial prompt: ", "Add project
;; directory: ", "Priority: " and "Open workspace: ", prompt still up, chord
;; absent from `(recent-keys)', every time -- and it only happened in runs
;; where a freshly created workspace left a pre-creation PENDING, so the
;; focus edge that precedes every keypress ran the guarded drain tick.
;;
;; THE INVARIANT, stated once and enforced in one place: A QUIT THE USER
;; PRESSED DURING A DEFERRED-QUIT SECTION IS DEFERRED, NEVER DROPPED.  It is
;; the hand-off at the END of the section that has to honour it, and the
;; right hand-off depends on whether a prompt is standing.
;;
;; LEAVING THE FLAG ARMED IS NOT ENOUGH WHEN A MINIBUFFER IS UP, and the
;; 2026-09-13 sweep after the delivery half came out is what proves it.  Three
;; of the four prompts still lost the chord; the one that did NOT -- "Open
;; workspace: ", pressed right after a close, with no pre-creation pending and
;; therefore no guarded section on the focus edge -- arrived and was recorded.
;; The reason is that a guarded section on the focus-in path does not return
;; to `read_char'.  It returns into MORE LISP: the rest of the focus hook
;; runner, the timer that follows, whatever else the edge set off.  The first
;; QUIT check in any of that takes the armed flag and signals `quit' THERE.
;; Inside a standing minibuffer's recursive command loop that quit is caught
;; and printed as a plain `Quit' -- the prompt stays up, and no `C-g' EVENT is
;; ever recorded, because the flag never survived to `read_char''s idle wait.
;;
;; SO A QUIT OWED TO A STANDING PROMPT IS REQUEUED AS THE KEY IT WAS.  The
;; flag comes down and the terminal's quit character (read from
;; `current-input-mode', never hardcoded) goes onto `unread-command-events'.
;; The minibuffer's own binding then reads it as an ordinary key: it is
;; recorded in `(recent-keys)', `abort-minibuffers' runs from the minibuffer
;; itself where its `this_minibuffer_depth' check passes, and the prompt is
;; dismissed exactly as a natively read `C-g' dismisses it.  This is a
;; TRANSLATION of the quit, not a delivery of it: the same user intent, put
;; back into the input stream at the one place that can act on it.
;;
;; WITH NO MINIBUFFER STANDING the flag stays armed, unchanged.  There is no
;; recursive command loop to swallow it, the ordinary command loop is exactly
;; who should take it, and `unread-command-events' would only guess at which
;; keymap ought to see a `C-g' the user aimed at nothing in particular.
;;
;; A deferral also arms an AUDIT: a zero-delay timer that re-reads the flag.
;; It records which hand-off was taken, and if it finds a quit STILL owed with
;; a prompt standing -- a prompt that went up between the section ending and
;; the timer firing -- it requeues it on the same terms.  It never drops one.

;;; Code:

(defmacro zettel-workspace--with-deferred-quit (context &rest body)
  "Run BODY with quitting inhibited, deferring any `C-g' that arrives.
CONTEXT is a string naming the critical section, used only for the
canonical log records written when a quit was in fact deferred.

Returns BODY's value.  A quit requested while BODY ran is handed off as
BODY returns, by `zettel-workspace--deferred-quit-hand-off': REQUEUED as the
quit character on `unread-command-events' when a minibuffer is standing,
so the prompt's own binding dismisses it and records the key; left armed
in `quit-flag' for the command loop when none is.  Either way the quit is
honoured somewhere the user can see, and an audit is armed so the
deferral and its outcome are both on the record.  See the commentary
above for why the armed flag alone is not enough at a prompt.

Intended for process filters, process sentinels and timer callbacks,
whose run moments the user cannot see and therefore cannot avoid quitting
into.  It is NOT a general error guard: an error signalled by BODY
propagates exactly as it did before."
  (declare (indent 1) (debug (form body)))
  (let ((result (make-symbol "result")))
    `(let ((inhibit-quit t))
       (let ((,result (progn ,@body)))
         (when quit-flag
           (zettel-workspace--deferred-quit-arrived ,context)
           (zettel-workspace--deferred-quit-hand-off ,context)
           (zettel-workspace--deferred-quit-arm-audit ,context))
         ,result))))

(provide 'deferred-quit)

;;; deferred-quit.el ends here
