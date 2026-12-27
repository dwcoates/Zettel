;;; stall.el --- the editor measures how long its command loop stalls -*- lexical-binding: t; -*-

;;; Commentary:

;; A STALL IS THE COMMAND LOOP NOT RUNNING when it should.  Every keystroke,
;; every redisplay and every process filter waits on the one loop, so a
;; stalled loop is the editor freezing in front of the person using it.
;;
;; THE SAMPLER IS A STEADY TIMER (`:stall-sampler', every
;; `zettel-workspace-stall-interval' seconds).  The loop runs a due timer as soon
;; as it is free, so the time between two runs of it, less the interval, is
;; how long the loop could not run it: the stall.  A stall at least
;; `zettel-workspace-stall-floor' long (the vocabulary's detection_floor_ms of
;; `editor_stall', src/proto/vocab/latencies.json) is reported through
;; latency-report.el with the work that held the loop longest meanwhile
;; (stall-culprit.el), and recorded at INFO by that work's name, with the
;; processor time used and every unit that ran; anything
;; shorter is a healthy loop and sends nothing.
;; A stall that begins between two runs is measured from the earlier run's
;; due instant onward, so a measured stall is at most one interval short of
;; the real one, never longer.
;;
;; A HOST ASLEEP LOOKS THE SAME AS A STALL HERE.  The wall clock keeps running
;; while the host sleeps, the timer runs again only when it wakes, and Emacs
;; has no clock that stops with the host to tell the two apart.  The daemon
;; has one.  So every gap is reported with the instant it ended, whatever its
;; length, and the daemon records only the part the host was awake for and
;; answers how much it slept (latency-report.el records that, and
;; `bin/logs.sh --stalls' takes it out of its ranking).
;;
;; A RELOAD OF THIS FILE IS PART OF THE STALL IT CAUSES.  The editor runs
;; nothing else while it reloads Zettel's elisp, and loading this file arms
;; the sampler anew.  Replaced inside a reload it keeps the last run and the
;; window, so its next run measures the whole reload and names it; armed
;; anywhere else, or after a pause, it starts afresh.  Four reloads after the
;; lid-closed quiet state had paused it kept the run from before the pause, and
;; wrote 9,240 s of stalls that never were (2026-12-26).
;;
;; THE SAMPLER'S OWN STEPS ARE UNITS OF THEIR OWN: asking whether input is
;; pending reads every event queued for Emacs's windows, and writing a record
;; and queueing a report each touch more than the loop.  They run after the
;; window they belong to closed, so a slow one is named by the next run.
;;
;; INPUT CAN WAIT WITHOUT A STALL.  Process filters and timers run between
;; the sampler's runs, so a burst of them (a deploy's handover pushes the
;; whole roster over a hundred times) keeps the loop busy without ever
;; holding it a whole interval: the sampler runs on time, yet keystrokes sit
;; unread until the burst ends.  So each run also asks whether input is
;; pending, and input found pending across at least two runs is reported as
;; an input wait (`editor_input_wait'), from the first run that found it to
;; the first that found none.
;;
;; A LONG INPUT WAIT SAYS WHAT WAS PENDING.  Emacs asks "is input pending" of
;; every kind at once: a key, but a page's own event or a moved mouse as well.
;; Which it was shows only once it is read, so each run of the sampler notes
;; the kind of the event read last, and a wait of at least
;; `zettel-workspace-stall-input-recorded' seconds is recorded with them and
;; with how many events reached the command loop.  The kinds alone are written,
;; never which key.
;;
;; The timer is owned here and armed through the timer registry
;; (`zettel-workspace--register-timer'), so a hot reload of this file replaces it
;; rather than adding a second, and the heartbeat assertion re-arms it if it
;; ever finds it missing.
;;
;; BREAKING A STALL WITH SIGUSR2 MUST NOT LEAVE THE DEBUGGER ARMED.  SIGUSR2
;; is `debug-on-event', the documented way to break into a stalled editor,
;; and Emacs's signal handler answers it by setting `debug-on-quit' from C
;; and never clearing it.  Every later quit then enters the debugger: an
;; escape out of any minibuffer prompt (2026-10-26: escaping a one-shot's
;; prompt) lands in "Entering debugger...".  So `debug-on-quit' only ever
;; holds a value Lisp left it: a variable watcher records the value every
;; Lisp `set', `let' and unbinding leaves (a write from C fires no watcher),
;; and entering the debugger puts that value back when the live one
;; differs.  The signal's own debugger is the one entered, so the stall is
;; still broken; and nothing between the signal and that entry can bind
;; `debug-on-quit' and take the C value for its own, as a `keyboard-quit'
;; typed in the debugger would by a command's end.

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'log-site)
(require 'cl-lib)

(declare-function zettel-workspace--now "core" ())
(declare-function zettel-workspace--register-timer "core" (key timer))
(declare-function zettel-workspace--timer-armed-p "core" (key))
(defvar zettel-workspace--quiet-paused-timer-keys)
(declare-function zettel-workspace-latency-report-editor "latency-report" (kind seconds))
(declare-function zettel-workspace-latency-report-stall "latency-report" (seconds culprit ended-at-ms))
(declare-function zettel-workspace-stall-culprit-mark "stall-culprit" ())
(declare-function zettel-workspace-stall-culprit-reset "stall-culprit" ())
(declare-function zettel-workspace-stall-culprit-take "stall-culprit" (stall))
(declare-function zettel-workspace-stall-culprit-run "stall-culprit" (key fn &rest args))
(declare-function zettel-workspace-stall-culprit-reloading-p "stall-culprit" ())
(declare-function zettel-workspace-stall-culprit-units-text "stall-culprit" (units))
(declare-function zettel-workspace-stall-culprit-watch "stall-culprit" (variable watcher))

(defconst zettel-workspace-stall--central
  '(:zettel-workspace-central "the editor's command loop spans every workspace")
  "The log scope of every stall record.")

(defconst zettel-workspace-stall-interval 0.1
  "Seconds between two runs of the stall sampler.")

(defconst zettel-workspace-stall-floor 0.05
  "The shortest stall reported, in seconds: `editor_stall''s detection floor.")

(defconst zettel-workspace-stall-processes-named 12
  "How many live processes the record of a stall by process output names.")

(defvar zettel-workspace-stall--last nil
  "The `float-time' of the sampler's previous run, or nil before its first.")

(defvar zettel-workspace-stall--input nil
  "The input wait under way, `(SINCE . RUNS)', or nil when no input is pending.
SINCE is the `zettel-workspace--now' of the first run that found input pending,
RUNS how many runs in a row have found it.")

(defconst zettel-workspace-stall-input-recorded 0.25
  "The shortest input wait recorded with what was pending, in seconds.
Half of the waits of 2026-12-26 were longer.")

(defvar zettel-workspace-stall--input-pending nil
  "What the input wait under way has shown of its events, a plist.
`:count' is `num-nonmacro-input-events' as it began, `:last' the event read
last as of the sampler's latest run, `:kinds' the kinds read since it began,
newest first, and `:unread' those Lisp had already put back to be read.")

(defun zettel-workspace-stall--event-kind (event)
  "Return the kind of EVENT, a string that never says which key was typed.
An event of a mouse, a page or a frame is a list, and is named by its first
element.  Every other is a key."
  (if (and (consp event) (symbolp (car event)))
      (symbol-name (car event))
    "key"))

(defun zettel-workspace-stall--unread-kinds ()
  "Return the kinds of the events Lisp put back to be read, in order."
  (mapcar (lambda (event)
            ;; Emacs wraps one that is to be recorded, or not to be, this way.
            (zettel-workspace-stall--event-kind
             (if (memq (car-safe event) '(t no-record)) (cdr event) event)))
          unread-command-events))

(defun zettel-workspace-stall--note-input-begun ()
  "Note what is known of an input wait's events as it begins."
  (setq zettel-workspace-stall--input-pending
        (list :count num-nonmacro-input-events :last last-input-event :kinds nil
              :unread (zettel-workspace-stall--unread-kinds))))

(defun zettel-workspace-stall--note-input-read ()
  "Note the kind of the event read last, when it is another than before."
  (unless (eq last-input-event (plist-get zettel-workspace-stall--input-pending :last))
    (setq zettel-workspace-stall--input-pending
          (plist-put zettel-workspace-stall--input-pending :last last-input-event))
    (cl-pushnew (zettel-workspace-stall--event-kind last-input-event)
                (plist-get zettel-workspace-stall--input-pending :kinds) :test #'equal)))

(defun zettel-workspace-stall--record-input-wait (seconds runs)
  "Record at INFO an input wait of SECONDS that RUNS runs saw, with what it was.
`read' is `none' when no event was read by the end: what was pending never
reached Lisp."
  (let ((names (lambda (kinds) (if kinds (string-join kinds ",") "none"))))
    (zettel-workspace--info zettel-workspace-stall--central
                      "elisp.stall.input-wait seconds={seconds} runs={runs} read={read} unread={unread} counted={counted} command={command}"
                      :seconds (format "%.3f" seconds) :runs runs
                      :read (funcall names (reverse (plist-get zettel-workspace-stall--input-pending :kinds)))
                      :unread (funcall names (plist-get zettel-workspace-stall--input-pending :unread))
                      :counted (- num-nonmacro-input-events
                                  (plist-get zettel-workspace-stall--input-pending :count))
                      :command (format "%s" this-command))))

(defun zettel-workspace-stall--input-pending-p ()
  "Return non-nil when typed input is waiting to be read."
  (input-pending-p))

(defun zettel-workspace-stall--sample-input (now)
  "Track typed input waiting at NOW, reporting a wait once it is read.
A wait seen by one run alone is shorter than an interval and is no wait;
one seen by two runs or more is reported from its first run to NOW, and
recorded with what was pending when it was long."
  (let ((wait zettel-workspace-stall--input)
        (pending (zettel-workspace-stall-culprit-run
                  '(input-probe) #'zettel-workspace-stall--input-pending-p)))
    (cond (wait (zettel-workspace-stall--note-input-read))
          (pending (zettel-workspace-stall--note-input-begun)))
    (cond
     (pending
      (setq zettel-workspace-stall--input (cons (or (car wait) now) (1+ (or (cdr wait) 0)))))
     (wait
      (setq zettel-workspace-stall--input nil)
      (when (>= (cdr wait) 2)
        (let ((seconds (- now (car wait))))
          (zettel-workspace-latency-report-editor :input-wait seconds)
          (when (>= seconds zettel-workspace-stall-input-recorded)
            (zettel-workspace-stall--record-input-wait seconds (cdr wait)))))))))

(defun zettel-workspace-stall-sample ()
  "One run of the sampler: report a stall since the last run, then any input wait.
Every run closes the culprit window (stall-culprit.el) it measured over."
  (let* ((now (zettel-workspace-stall-culprit-mark))
         (last zettel-workspace-stall--last)
         (stall (and last (- now last zettel-workspace-stall-interval))))
    (setq zettel-workspace-stall--last now)
    (if (or (null stall) (< stall zettel-workspace-stall-floor))
        (zettel-workspace-stall-culprit-reset)
      (zettel-workspace-stall--report now stall))
    (zettel-workspace-stall--sample-input now)))

(defun zettel-workspace-stall--processes ()
  "Answer the live processes that are no daemon connection's, for a record.
Emacs does not say which process a handler ran for, so a stall by process
output names those still there when it is recorded; one that ended in the
stall may be gone."
  (let (names)
    (dolist (process (process-list))
      (let ((name (process-name process)))
        (unless (string-prefix-p "zettel-workspace-connect" name)
          (push name names))))
    (string-join (seq-take (nreverse names) zettel-workspace-stall-processes-named) ",")))

(defun zettel-workspace-stall--record (stall taken ended-at-ms)
  "Record at INFO a STALL seconds long that ended at ENDED-AT-MS.
TAKEN is what `zettel-workspace-stall-culprit-take' answered for it."
  (let ((culprit (plist-get taken :culprit))
        (seconds (lambda (key) (format "%.3f" (plist-get taken key)))))
    (zettel-workspace--info zettel-workspace-stall--central
                      "elisp.stall.culprit seconds={seconds} source={source} function={function} ran={ran} timed={timed} gc={gc} native={native} blocked={blocked} cpu={cpu} ended-at={ended_at} units={units} processes={processes}"
                      :seconds (format "%.3f" stall)
                      :source (symbol-name (plist-get culprit :source))
                      :function (format "%s" (or (plist-get culprit :function) (plist-get culprit :method) ""))
                      :ran (funcall seconds :ran)
                      :timed (funcall seconds :timed)
                      :gc (funcall seconds :gc)
                      :native (funcall seconds :native)
                      :blocked (funcall seconds :blocked)
                      :cpu (funcall seconds :cpu)
                      :ended_at ended-at-ms
                      :units (zettel-workspace-stall-culprit-units-text (plist-get taken :units))
                      :processes (if (eq (plist-get culprit :source) 'process-output)
                                     (zettel-workspace-stall--processes)
                                   ""))))

(defun zettel-workspace-stall--report (now stall)
  "Report a STALL seconds long ending at NOW, with the work that held the loop.
The record names the culprit by its own function or rpc method, whatever
its namespace; the daemon's metric folds a foreign function into `other'."
  (let* ((taken (zettel-workspace-stall-culprit-take stall))
         (ended-at-ms (truncate (* 1000 now))))
    (zettel-workspace-stall-culprit-run '(stall-record) #'zettel-workspace-stall--record
                                        stall taken ended-at-ms)
    (zettel-workspace-stall-culprit-run '(stall-report) #'zettel-workspace-latency-report-stall
                                        stall (plist-get taken :culprit) ended-at-ms)))

(defun zettel-workspace--arm-stall-sampler ()
  "Arm the stall sampler under `:stall-sampler', replacing any held timer.
The first run after arming measures nothing, since the gap before it is the
arming's and not the loop's, unless a reload of Zettel's elisp replaced a
sampler that was running: that gap is the reload's own stall.  One that was
not running starts from now, in a reload too: its last run is from before it
was paused, and the time since is no stall."
  (unless (and (zettel-workspace-stall-culprit-reloading-p)
               (zettel-workspace--timer-armed-p :stall-sampler))
    (setq zettel-workspace-stall--last nil
          zettel-workspace-stall--input nil)
    (zettel-workspace-stall-culprit-mark)
    (zettel-workspace-stall-culprit-reset))
  (zettel-workspace--register-timer
   :stall-sampler
   (run-at-time zettel-workspace-stall-interval zettel-workspace-stall-interval
                #'zettel-workspace-stall-sample)))

(defun zettel-workspace-stall--arm-on-load ()
  "Arm the sampler as this file loads, unless the quiet state has it paused.
Leaving the quiet state arms it (persistent-wifi.el).  A reload that armed it
sooner would measure an editor nobody sees until then."
  (unless (memq :stall-sampler zettel-workspace--quiet-paused-timer-keys)
    (zettel-workspace--arm-stall-sampler)))

(zettel-workspace-stall--arm-on-load)

;; `debug' is the debugger every quit and every signal enters (`debugger').
(declare-function debug "debug" (&rest args))

(defvar zettel-workspace-stall--debug-on-quit-lisp nil
  "The `debug-on-quit' Lisp last left, as its variable watcher saw it.
No configuration of this editor sets it, so it starts at Emacs's default,
nil: a value found at load is not trusted, since a SIGUSR2 before a hot
reload is exactly what leaves it wrong.")

(defun zettel-workspace-stall--note-debug-on-quit (_symbol value operation where)
  "Record VALUE as the `debug-on-quit' Lisp left by OPERATION.
The variable watcher of `debug-on-quit'.  A `set', a `let' and an `unlet'
each report the value they leave in place; WHERE is the buffer of a
buffer-local one, which leaves the global value as it was."
  (when (and (memq operation '(set let unlet)) (null where))
    (setq zettel-workspace-stall--debug-on-quit-lisp value)))

(defun zettel-workspace-stall--restore-debug-on-quit (&rest _)
  "Put back the `debug-on-quit' Lisp left when a write from C changed it.
Runs as the debugger is entered (before `debug'), and once at load."
  (unless (eq debug-on-quit zettel-workspace-stall--debug-on-quit-lisp)
    (zettel-workspace--info zettel-workspace-stall--central
                      "elisp.stall.debug-on-quit-restored from={from} to={to} reason=set-outside-lisp event={event}"
                      :from (prin1-to-string debug-on-quit) :to (prin1-to-string zettel-workspace-stall--debug-on-quit-lisp) :event (prin1-to-string debug-on-event))
    (setq debug-on-quit zettel-workspace-stall--debug-on-quit-lisp)))

(zettel-workspace-stall-culprit-watch 'debug-on-quit #'zettel-workspace-stall--note-debug-on-quit)
(advice-add 'debug :before #'zettel-workspace-stall--restore-debug-on-quit)
(zettel-workspace-stall--restore-debug-on-quit)

(provide 'stall)

;;; stall.el ends here
