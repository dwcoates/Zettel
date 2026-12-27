;;; stall-culprit.el --- which work held the editor's command loop -*- lexical-binding: t; -*-

;;; Commentary:

;; A STALL IS NAMED BY THE WORK THAT HELD THE LOOP.  stall.el's sampler only
;; sees that it ran late; it cannot see what ran instead.  So every unit of
;; work the command loop runs on Zettel's behalf or the editor's is TIMED
;; here, and each sampler run asks which unit ran longest since the run
;; before it (`zettel-workspace-stall-culprit-take').
;;
;; THE UNITS:
;;
;;   timer            every timer, through `timer-event-handler' (the C
;;                    loop calls it by name for each due timer, idle ones
;;                    too), named by the timer's function
;;   command          every command, through `command-execute' (the
;;                    command loop's, and each special event's), named by
;;                    the command
;;   command-hooks    `pre-command-hook' and `post-command-hook' around a
;;                    command, from a first and a last function on them,
;;                    named by the command
;;   process-filter   a daemon connection's filter and sentinel, wrapped
;;   process-sentinel by connect.el (`zettel-workspace-stall-culprit-wrap'),
;;                    named by the rpc method the connection carries
;;   process-output   every other process's filter and sentinel
;;   redisplay        Emacs drawing its frames, the Lisp it runs to draw
;;                    them included
;;   elisp-reload     a reload of Zettel's elisp
;;                    (`zettel-workspace-stall-reload-functions')
;;   input-probe      the sampler's own steps, each apart (stall.el): asking
;;   stall-record     whether input is waiting, writing a stall's record,
;;   stall-report     queueing its report.  Each runs after the window it
;;                    was measured in closed, so it is named in the next one
;;
;; REDISPLAY AND PROCESS OUTPUT START AND END IN C, which runs no hook at
;; either edge.  It binds a Lisp variable for exactly that long, though, and
;; a variable watcher sees the binding made and undone (Emacs 30.2):
;; `redisplay_internal' binds `inhibit-free-realized-faces' to nil, and the
;; call of any filter or sentinel binds `inhibit-quit' to t and then
;; `last-nonmenu-event' to t.  A watcher runs inside a redisplay, where a
;; signal would break the drawing, so each only charges the clock and moves
;; the current unit.
;;
;; EACH UNIT IS CHARGED ONLY THE TIME IT RAN ITSELF.  A unit run inside
;; another (a timer `accept-process-output' let a filter run under, a
;; command that ran a timer) pauses its parent's clock: one current unit is
;; charged at a time, so nothing is counted twice and the sum of the charges
;; never exceeds the wall time.  A minibuffer wait inside a command is
;; charged to no unit (`:idle'), since the command is waiting for a person,
;; not holding the loop.  GARBAGE COLLECTION IS TAKEN OUT of the unit it ran
;; in and competes on its own, read as the growth of `gc-elapsed': before
;; that, 1,803 of 4,568 stalls named a unit whose time was mostly the
;; collector's (2026-12-15 to 2026-12-23).
;;
;; WHAT NO UNIT COVERS IS SPLIT BY THE PROCESSOR.  Every charge also reads
;; the process's CPU time (`current-cpu-time', all threads), so the part of
;; the stall outside every unit is NATIVE as far as the process used the
;; processor meanwhile (C code between units, a page's widget, another
;; thread) and BLOCKED beyond that: it waited in the kernel, the host ran
;; something else, or the host slept, which the daemon takes out
;; (stall.el).  The largest of the units, the collector, native and blocked
;; is the culprit, so a stall always has one.
;;
;; WHAT THIS CANNOT NAME is the Lisp function inside a unit.  A CPU sampler
;; would, but Emacs's own aborts the live editor (profiling.el).  Nor does it
;; see a hook function local to a buffer that runs before the global
;; `pre-command-hook' or after the global `post-command-hook': its time is
;; native or blocked.
;;
;; WHAT THE TIMING COSTS.  A unit costs two reads of `zettel-workspace--now',
;; of the CPU time and of the collector's, one `assoc' over the window's few
;; keys and two conses, all on the loop it measures.  In an isolated batch
;; Emacs (load average 30 to 70, two interleaved runs each way, 2026-12-23)
;; a unit cost 1.6 and 2.2 us, against 0.6 us before the processor's and the
;; collector's clocks were read; a redisplay's edges cost 1.7 and 2.1 us and
;; process output's 1.8 and 2.5 us, both new.  At a thousand of each a
;; second that is under 1% of the loop.
;;
;; EACH UNIT IS ALSO CHARGED WHAT IT ALLOCATED.  Garbage collection held the
;; loop for most of the stalls attributed so far, and a collection comes
;; after a fixed amount of allocation, whoever allocated it.  So every charge
;; also reads Emacs's allocation counters (`cons-cells-consed' and its
;; siblings, exact and read without allocating) and adds the bytes allocated
;; since the last charge to the current unit; allocation while no unit runs
;; (the command loop itself) is charged to `untimed'.  Once a minute the top allocators, the
;; untimed remainder, and the collections the minute paid for are recorded
;; at INFO (`elisp.alloc.minute'), so the allocation that drives the
;; collections is named from the shared log alone.

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'log-site)

(declare-function zettel-workspace--now "core" ())
(declare-function zettel-workspace--register-timer "core" (key timer))
(declare-function zettel-workspace-latency-report-memory "latency-report" (collections seconds bytes))
(declare-function timer--function "timer" (timer))

(defconst zettel-workspace-stall-culprit--central
  '(:zettel-workspace-central "the editor's allocation spans every workspace")
  "The log scope of every allocation record.")

(defconst zettel-workspace-stall-culprit-report-interval 60
  "Seconds between two records of the minute's allocation.")

(defconst zettel-workspace-stall-culprit-report-top 8
  "How many of the minute's allocators, or of a stall's units, a record names.")

(defvar zettel-workspace-stall-culprit--current nil
  "The key of the unit the loop is running now, `:idle', or nil for none.
A key is (SOURCE . NAME): SOURCE a unit of this file's commentary; NAME a
function symbol or `:anonymous' for `timer', `command' and `command-hooks',
an rpc method's name for `process-filter' and `process-sentinel', and nil
for the rest.")

(defvar zettel-workspace-stall-culprit--within nil
  "The key of the command whose own loop runs the commands now, or nil.
Bound around every command, since one may run others (a keyboard macro).")

(defvar zettel-workspace-stall-culprit--since 0.0
  "The `zettel-workspace--now' from which the current unit is next charged.")

(defvar zettel-workspace-stall-culprit--window nil
  "Each unit's time in the current window, an alist of (KEY . SECONDS).")

(defun zettel-workspace-stall-culprit--gc-seconds ()
  "Answer the seconds garbage collection has taken since Emacs started.
The one seam the timing reads the collector through."
  gc-elapsed)

(defun zettel-workspace-stall-culprit--cpu-seconds ()
  "Answer the processor seconds this Emacs has used, all its threads together.
The one seam the timing reads the processor through."
  (let ((cpu (current-cpu-time)))
    (/ (float (car cpu)) (cdr cpu))))

(defvar zettel-workspace-stall-culprit--gc-charged (zettel-workspace-stall-culprit--gc-seconds)
  "`zettel-workspace-stall-culprit--gc-seconds' at the last charge.")

(defvar zettel-workspace-stall-culprit--cpu-charged (zettel-workspace-stall-culprit--cpu-seconds)
  "`zettel-workspace-stall-culprit--cpu-seconds' at the last charge.")

(defvar zettel-workspace-stall-culprit--cpu nil
  "Each unit's processor time in the current window, an alist (KEY . SECONDS).")

(defvar zettel-workspace-stall-culprit--cpu-untimed 0.0
  "The processor seconds used in the current window while no unit ran.")

(defvar zettel-workspace-stall-culprit--gc-at gc-elapsed
  "`gc-elapsed' at the current window's start.")

(defvar zettel-workspace-stall-culprit--suspended nil
  "The units a minibuffer wait suspended, innermost first.")

(defvar zettel-workspace-stall-culprit--redisplays nil
  "The units the redisplays under way paused, innermost first.
One entry per binding of `inhibit-free-realized-faces' in force.")

(defvar zettel-workspace-stall-culprit--outputs nil
  "The units the process handlers under way paused, innermost first.
One entry per binding of `last-nonmenu-event' in force.")

(defvar zettel-workspace-stall-culprit--allocations nil
  "Each unit's allocation since the last minute's record, an alist (KEY . BYTES).
Allocation while no unit runs is under the key `(untimed)'.")

(defvar zettel-workspace-stall-culprit--report-from nil
  "`(GCS-DONE . GC-ELAPSED)' when the current minute's record began.")

(defun zettel-workspace-stall-culprit--allocated ()
  "Answer the bytes Emacs has allocated since it started, by its counters.
Each counter is weighed by the size of what it counts on a 64-bit build:
a cons or a float 16 bytes, a vector cell 8, a symbol 48, a string header
32, an interval 56, a string character 1."
  (+ (* 16 cons-cells-consed) (* 16 floats-consed) (* 8 vector-cells-consed)
     (* 48 symbols-consed) (* 32 strings-consed) (* 56 intervals-consed)
     string-chars-consed))

(defvar zettel-workspace-stall-culprit--allocated-at (zettel-workspace-stall-culprit--allocated)
  "`zettel-workspace-stall-culprit--allocated' at the last charge.")

(defun zettel-workspace-stall-culprit--add (key amount alist)
  "Answer ALIST with AMOUNT added to KEY's entry, which is made when absent."
  (let ((cell (assoc key alist)))
    (if cell
        (progn (setcdr cell (+ (cdr cell) amount)) alist)
      (cons (cons key amount) alist))))

(defun zettel-workspace-stall-culprit--charge (&optional _now)
  "Charge the current unit what it ran, used and allocated; answer the instant.
Its time and its processor time are each less what the collector took
since the last charge; processor time while no unit runs is the untimed.
Restarts its clock at the instant answered.

THE CLOCKS ARE READ AS ONE.  A collection can run between any two calls, and
one between the read of the time and that of the collector's would be taken
off this charge and then charged as run time to the next.  So all are read
again until no collection fell between them.  The argument is ignored: the
instant a caller read is already older than the collector's."
  (let* ((key zettel-workspace-stall-culprit--current)
         (allocated (zettel-workspace-stall-culprit--allocated))
         gc now cpu
         (_ (while (progn (setq gc (zettel-workspace-stall-culprit--gc-seconds)
                                now (zettel-workspace--now)
                                cpu (zettel-workspace-stall-culprit--cpu-seconds))
                          (/= gc (zettel-workspace-stall-culprit--gc-seconds)))))
         (collected (- gc zettel-workspace-stall-culprit--gc-charged))
         (used (max 0.0 (- cpu zettel-workspace-stall-culprit--cpu-charged collected))))
    (if (consp key)
        (setq zettel-workspace-stall-culprit--window
              (zettel-workspace-stall-culprit--add
               key (max 0.0 (- now zettel-workspace-stall-culprit--since collected))
               zettel-workspace-stall-culprit--window)
              zettel-workspace-stall-culprit--cpu
              (zettel-workspace-stall-culprit--add key used zettel-workspace-stall-culprit--cpu))
      (setq zettel-workspace-stall-culprit--cpu-untimed
            (+ zettel-workspace-stall-culprit--cpu-untimed used)))
    (setq zettel-workspace-stall-culprit--allocations
          (zettel-workspace-stall-culprit--add
           (if (consp key) key '(untimed))
           (- allocated zettel-workspace-stall-culprit--allocated-at)
           zettel-workspace-stall-culprit--allocations)
          zettel-workspace-stall-culprit--since now
          zettel-workspace-stall-culprit--gc-charged gc
          zettel-workspace-stall-culprit--cpu-charged cpu
          zettel-workspace-stall-culprit--allocated-at allocated)
    now))

(defun zettel-workspace-stall-culprit--switch (key)
  "Charge the current unit up to now and make KEY current; answer the one paused."
  (zettel-workspace-stall-culprit--charge)
  (prog1 zettel-workspace-stall-culprit--current
    (setq zettel-workspace-stall-culprit--current key)))

(defun zettel-workspace-stall-culprit--key-name (key)
  "Answer unit KEY as it reads in a record: SOURCE:NAME, or `untimed'."
  (if (cdr key)
      (format "%s:%s" (car key) (cdr key))
    (symbol-name (car key))))

(defun zettel-workspace-stall-culprit-report-allocations ()
  "Record at INFO the allocation since the last record, by unit, and start afresh.
Names the `zettel-workspace-stall-culprit-report-top' largest allocators in
megabytes, the untimed remainder, the total, and the collections and their
seconds since the last record.  The same collections, seconds and total
are reported to the daemon as one memory window
\(`zettel-workspace-latency-report-memory'), which feeds its editor memory
counters."
  (zettel-workspace-stall-culprit--charge)
  (let* ((from (or zettel-workspace-stall-culprit--report-from (cons gcs-done gc-elapsed)))
         (allocations (sort (copy-sequence zettel-workspace-stall-culprit--allocations)
                            (lambda (a b) (> (cdr a) (cdr b)))))
         (total (apply #'+ 0 (mapcar #'cdr allocations)))
         (collections (- gcs-done (car from)))
         (seconds (- gc-elapsed (cdr from)))
         (mb (lambda (bytes) (format "%.1f" (/ bytes 1048576.0)))))
    (zettel-workspace--info zettel-workspace-stall-culprit--central
                      "elisp.alloc.minute allocated-mb={allocated} untimed-mb={untimed} gcs={gcs} gc-seconds={gc} threshold={threshold} top={top}"
                      :allocated (funcall mb total)
                      :untimed (funcall mb (or (cdr (assoc '(untimed) allocations)) 0))
                      :gcs collections
                      :gc (format "%.3f" seconds)
                      :threshold gc-cons-threshold
                      :top (mapconcat (lambda (cell)
                                        (format "%s=%s" (zettel-workspace-stall-culprit--key-name (car cell))
                                                (funcall mb (cdr cell))))
                                      (seq-take allocations zettel-workspace-stall-culprit-report-top)
                                      ","))
    (zettel-workspace-latency-report-memory collections seconds total)
    (setq zettel-workspace-stall-culprit--allocations nil
          zettel-workspace-stall-culprit--report-from (cons gcs-done gc-elapsed))))

(defun zettel-workspace-stall-culprit-run (key fn &rest args)
  "Run FN on ARGS as the unit KEY, timing it; answer what FN answers.
The unit running before it is paused for its length and resumed after,
however FN exits."
  (let ((outer (zettel-workspace-stall-culprit--switch key)))
    (unwind-protect (apply fn args)
      (zettel-workspace-stall-culprit--switch outer))))

(defun zettel-workspace-stall-culprit-cost (fn &rest args)
  "Run FN on ARGS; answer (VALUE . COST), VALUE what FN answers.
COST is the plist (:elapsed-ms MS :allocated-kb KB): the call's wall-clock
milliseconds to a tenth and the whole kilobytes it allocated, read from the
same counters a unit is charged by, so a collection inside the call takes
nothing off it."
  (let* ((start (zettel-workspace--now))
         (from (zettel-workspace-stall-culprit--allocated))
         (value (apply fn args)))
    (cons value
          (list :elapsed-ms (/ (round (* 10000 (- (zettel-workspace--now) start))) 10.0)
                :allocated-kb (/ (- (zettel-workspace-stall-culprit--allocated) from) 1024)))))

(defun zettel-workspace-stall-culprit-wrap (source method fn)
  "Answer FN timed as a unit of SOURCE named by rpc METHOD.
SOURCE is `process-filter' or `process-sentinel': connect.el wraps each
daemon connection's filter and sentinel with it."
  (let ((key (cons source method)))
    (lambda (&rest args) (apply #'zettel-workspace-stall-culprit-run key fn args))))

(defun zettel-workspace-stall-culprit--function-name (fn)
  "Answer FN's name for a unit key: its symbol, or `:anonymous'."
  (if (and fn (symbolp fn)) fn :anonymous))

(defun zettel-workspace-stall-culprit--around-timer (handler timer)
  "Run HANDLER on TIMER as a unit named by the timer's function."
  (zettel-workspace-stall-culprit-run
   (cons 'timer (zettel-workspace-stall-culprit--function-name (timer--function timer)))
   handler timer))

(defun zettel-workspace-stall-culprit--around-command (execute cmd &rest args)
  "Run EXECUTE on CMD and ARGS as a unit named by the command."
  (let* ((key (cons 'command (zettel-workspace-stall-culprit--function-name cmd)))
         (zettel-workspace-stall-culprit--within key))
    (apply #'zettel-workspace-stall-culprit-run key execute cmd args)))

(defun zettel-workspace-stall-culprit--hooks-begin ()
  "Time what `pre-command-hook' runs, and the command's hooks after it.
The first function of the global `pre-command-hook'.  The command itself
is a unit inside this one (`zettel-workspace-stall-culprit--around-command')."
  (zettel-workspace-stall-culprit--switch
   (cons 'command-hooks (zettel-workspace-stall-culprit--function-name this-command))))

(defun zettel-workspace-stall-culprit--hooks-over ()
  "End the unit of a command's hooks, when it is the current one.
The last function of the global `post-command-hook'.  The loop is then
between commands: waiting for a person when a minibuffer is up, and else
back in the command whose loop it is, if any (a keyboard macro's).  The
unit paused at the hooks' start is not resumed: a command that leaves its
loop (a minibuffer's exit) never runs this, so what it paused may be long
over."
  (when (eq (car-safe zettel-workspace-stall-culprit--current) 'command-hooks)
    (zettel-workspace-stall-culprit--switch
     (if zettel-workspace-stall-culprit--suspended :idle zettel-workspace-stall-culprit--within))))

(defun zettel-workspace-stall-culprit--around-recursive-edit (edit)
  "Run EDIT, a recursive edit, and give the unit that asked for it back.
The command that ends one leaves by a throw, which skips its last hook."
  (zettel-workspace-stall-culprit-run zettel-workspace-stall-culprit--current edit))

(defun zettel-workspace-stall-culprit--watch-redisplay (_symbol value operation _where)
  "Time a redisplay from the binding it holds for its whole length.
The variable watcher of `inhibit-free-realized-faces': VALUE nil bound by
OPERATION `let' is a redisplay's start and `unlet' its end.  Any other
binding of it is part of the unit it is made in."
  (let ((inhibit-quit t))
    (pcase operation
      ('let (push (if value
                      zettel-workspace-stall-culprit--current
                    (zettel-workspace-stall-culprit--switch '(redisplay)))
                  zettel-workspace-stall-culprit--redisplays))
      ;; One bound before this file was loaded has nothing to resume.
      ('unlet (when zettel-workspace-stall-culprit--redisplays
                (zettel-workspace-stall-culprit--switch
                 (pop zettel-workspace-stall-culprit--redisplays)))))))

(defun zettel-workspace-stall-culprit--watch-output (_symbol value operation _where)
  "Time a process's filter or sentinel from the binding Emacs calls it under.
The variable watcher of `last-nonmenu-event': VALUE t bound by OPERATION
`let' while quitting is inhibited is the call's start, and `unlet' its end.
A daemon connection's handler is a unit of its own inside this one."
  (let* ((quits (not inhibit-quit))
         (inhibit-quit t))
    (pcase operation
      ('let (push (if (or quits (not (eq value t)))
                      zettel-workspace-stall-culprit--current
                    (zettel-workspace-stall-culprit--switch '(process-output)))
                  zettel-workspace-stall-culprit--outputs))
      ('unlet (when zettel-workspace-stall-culprit--outputs
                (zettel-workspace-stall-culprit--switch
                 (pop zettel-workspace-stall-culprit--outputs)))))))

(defconst zettel-workspace-stall-reload-functions
  '(zettel-workspace--elisp-reload-run zettel-workspace-elisp-hot-load)
  "The functions a reload of Zettel's elisp runs in, each one held stretch.
elisp-build.el owns them; each is advised here, so the time is the
reload's whoever asked for it.")

(defun zettel-workspace-stall-culprit--around-reload (reload &rest args)
  "Run RELOAD on ARGS as the elisp reload's unit."
  (apply #'zettel-workspace-stall-culprit-run '(elisp-reload) reload args))

(defun zettel-workspace-stall-culprit-reloading-p ()
  "Return non-nil while a reload of Zettel's elisp is the unit running."
  (equal zettel-workspace-stall-culprit--current '(elisp-reload)))

(defun zettel-workspace-stall-culprit--minibuffer-entered ()
  "Suspend the current unit while a minibuffer waits for a person."
  (push (zettel-workspace-stall-culprit--switch :idle) zettel-workspace-stall-culprit--suspended))

(defun zettel-workspace-stall-culprit--minibuffer-exited ()
  "Resume the unit the minibuffer suspended."
  (zettel-workspace-stall-culprit--switch (pop zettel-workspace-stall-culprit--suspended)))

(defun zettel-workspace-stall-culprit-mark ()
  "End the window here; answer the instant, a `zettel-workspace--now'.
The caller measures by that instant and then calls either
`zettel-workspace-stall-culprit-take' or `zettel-workspace-stall-culprit-reset',
which open the next window at it."
  (zettel-workspace-stall-culprit--charge))

(defun zettel-workspace-stall-culprit-reset ()
  "Open a new window at the last mark, forgetting the one before it."
  (setq zettel-workspace-stall-culprit--window nil
        zettel-workspace-stall-culprit--cpu nil
        zettel-workspace-stall-culprit--cpu-untimed 0.0
        zettel-workspace-stall-culprit--gc-at zettel-workspace-stall-culprit--gc-charged))

(defun zettel-workspace-stall-culprit--culprit (key)
  "Answer the culprit plist of candidate KEY."
  (pcase (car key)
    ((or 'timer 'command 'command-hooks) (list :source (car key) :function (cdr key)))
    ((or 'process-filter 'process-sentinel) (list :source (car key) :method (cdr key)))
    (source (list :source source))))

(defun zettel-workspace-stall-culprit--longest (candidates)
  "Answer the entry of CANDIDATES, a list of (KEY . SECONDS), that ran longest.
The first of those that ran equally long."
  (let ((best (car candidates)))
    (dolist (candidate (cdr candidates) best)
      (when (> (cdr candidate) (cdr best))
        (setq best candidate)))))

(defun zettel-workspace-stall-culprit-take (stall)
  "Answer the culprit of a STALL seconds long; open a new window.
It ended at the last mark, where the new window begins.
The answer is a plist: `:culprit', the culprit for
`zettel-workspace-wire-encode-editor-stall-culprit'; `:ran', the seconds it ran;
`:timed', the seconds every unit ran together; `:gc', the seconds garbage
collection ran; `:native' and `:blocked', the seconds no unit covers, by
whether the processor was used; `:cpu', the processor seconds of the units
and of the time between them, the collector's apart; `:units', every unit
as (KEY SECONDS CPU), the longest first."
  (let* ((window (sort (copy-sequence zettel-workspace-stall-culprit--window)
                       (lambda (a b) (> (cdr a) (cdr b)))))
         (used zettel-workspace-stall-culprit--cpu)
         (untimed zettel-workspace-stall-culprit--cpu-untimed)
         (timed (apply #'+ 0.0 (mapcar #'cdr window)))
         (gc (- zettel-workspace-stall-culprit--gc-charged zettel-workspace-stall-culprit--gc-at))
         (rest (max 0.0 (- stall timed gc)))
         (native (min rest untimed))
         (blocked (- rest native))
         (best (zettel-workspace-stall-culprit--longest
                (append window (list (cons '(garbage-collection) gc)
                                     (cons '(native) native)
                                     (cons '(blocked) blocked))))))
    (zettel-workspace-stall-culprit-reset)
    (list :culprit (zettel-workspace-stall-culprit--culprit (car best))
          :ran (cdr best) :timed timed :gc gc :native native :blocked blocked
          :cpu (apply #'+ untimed (mapcar #'cdr used))
          :units (mapcar (lambda (unit)
                           (list (car unit) (cdr unit) (cdr (assoc (car unit) used))))
                         window))))

(defun zettel-workspace-stall-culprit-units-text (units)
  "Answer UNITS for a record, the longest first, each as NAME=SECONDS/CPU.
UNITS are as `zettel-workspace-stall-culprit-take' answers them; at most
`zettel-workspace-stall-culprit-report-top' are named."
  (mapconcat (lambda (unit)
               (format "%s=%.3f/%.3f" (zettel-workspace-stall-culprit--key-name (nth 0 unit))
                       (nth 1 unit) (nth 2 unit)))
             (seq-take units zettel-workspace-stall-culprit-report-top)
             ","))

;;;; ---- Watched variables ----

(defun zettel-workspace-stall-culprit-watch (variable watcher)
  "Have WATCHER called for each change of VARIABLE, unless it is already.
`add-variable-watcher' reads every symbol of the editor on each call, also
for a watcher that is there: the three a reload added again were 10 to 17 ms
of the piece that holds the editor (180,000 symbols, 2026-12-26).
Returns non-nil when it added WATCHER."
  (unless (memq watcher (get-variable-watchers variable))
    (add-variable-watcher variable watcher)
    t))

(zettel-workspace--register-timer
 :allocation-report
 (run-at-time zettel-workspace-stall-culprit-report-interval zettel-workspace-stall-culprit-report-interval
              #'zettel-workspace-stall-culprit-report-allocations))

(advice-add 'timer-event-handler :around #'zettel-workspace-stall-culprit--around-timer)
(advice-add 'command-execute :around #'zettel-workspace-stall-culprit--around-command)
(advice-add 'recursive-edit :around #'zettel-workspace-stall-culprit--around-recursive-edit)
(dolist (reload zettel-workspace-stall-reload-functions)
  (advice-add reload :around #'zettel-workspace-stall-culprit--around-reload))
(add-hook 'pre-command-hook #'zettel-workspace-stall-culprit--hooks-begin -100)
(add-hook 'post-command-hook #'zettel-workspace-stall-culprit--hooks-over 100)
(zettel-workspace-stall-culprit-watch 'inhibit-free-realized-faces #'zettel-workspace-stall-culprit--watch-redisplay)
(zettel-workspace-stall-culprit-watch 'last-nonmenu-event #'zettel-workspace-stall-culprit--watch-output)
(add-hook 'minibuffer-setup-hook #'zettel-workspace-stall-culprit--minibuffer-entered)
(add-hook 'minibuffer-exit-hook #'zettel-workspace-stall-culprit--minibuffer-exited)

(provide 'stall-culprit)

;;; stall-culprit.el ends here
