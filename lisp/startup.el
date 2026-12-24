;;; startup.el --- the editor's startup: its milestones, and what waits for its end -*- lexical-binding: t; -*-

;;; Commentary:

;; The editor's startup, timed and reported: each milestone from the app's
;; opening to every tab open and the first page painted is recorded once per
;; process and reported to the daemon's metrics (`ReportLatencies', the
;; `editor_start' restart).
;;
;; The editor's first open (open-tabs.el) ends by arming
;; `zettel-startup-idle-hook' for the next idle stretch: what a configuration
;; wants done after the startup, and before the user's next key.

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'log-site)

(require 'cl-lib)

(declare-function zettel-workspace-daemon-started-for-this-emacs-p "daemon" ())
(declare-function zettel-workspace-latency-report-startup "latency-report" (process milestones))
(declare-function zettel-workspace-verbs-fold-backlog "verbs" (conn))

(defconst zettel-workspace-startup--central
  '(:zettel-workspace-central "the editor's startup spans every workspace")
  "The log scope of the startup's records.")

;;;; ---- The editor's startup milestones -----------------------------------

;; EACH MILESTONE IS REACHED ONCE PER EMACS PROCESS and timed from the
;; process's start as the kernel has it, so it is the time since the app was
;; opened that the user waited, not the length of a step.  The app's starter
;; program and the start script each become the next (exec), so the kernel's
;; start of this process is the opening of the app; Emacs's own first instant
;; (`before-init-time') comes later.
;;
;;   :emacs-started  Emacs's own clock started (`before-init-time')
;;   :configured     Zettel's load began: the configuration before it is done
;;   :zettel-loaded  every Zettel module loaded
;;   :init           Emacs's init files loaded (`after-init-time')
;;   :daemon-linked  the first WatchDaemon stream accepted
;;   :first-tab      the startup's first workspace tab opened
;;   :all-tabs       the startup's open finished: the editor is ready
;;   :first-page     the page the startup lands on painted its conversation
;;
;; The first four happen before this file can be told of them, so they are read
;; off the variables that hold their instants when the startup is reported.
;; The last is the page's own instant (webhost.el), and may come after the
;; startup's end, or never.
;;
;; THE REPORT WAITS FOR THE STARTUP TO END, because every milestone carries
;; how this Emacs came to a daemon (spawned it, or found it running), and a
;; moment longer (`zettel-workspace-startup--report-delay'), because asking the
;; kernel is no work for the startup it measures.  The milestones are then handed
;; to latency-report.el, which keeps each until a report of it is acknowledged,
;; so a daemon handover during the startup loses nothing.  A milestone reached
;; after that is handed over at once.  A hot reload of this file keeps all of
;; it: the variables are `defvar's, and a reload is no new startup.

(defvar zettel-workspace--load-began)
(defvar zettel-workspace--load-ended)

(defconst zettel-workspace-startup--report-delay 1
  "Seconds between the startup's end and its report.
Long enough that the last tab's opening and its redraws are over.")

(defvar zettel-workspace-startup--reached nil
  "The startup milestones this process was told of, oldest first.
Each is (KEYWORD . TIME), TIME the instant it was reached.")

(defvar zettel-workspace-startup--reported nil
  "The keyword of every milestone the report has been through.
Non-nil once the startup was reported.")

(defvar zettel-workspace-startup--process-start nil
  "When the kernel started this process, once it was asked.")

(defvar zettel-workspace-startup--daemon nil
  "How this Emacs came to a daemon: `:spawned' or `:running', or nil before.
Decided at the first link-up.")

(defun zettel-workspace-startup-reach (milestone &optional at)
  "Record that the editor's startup reached MILESTONE at AT, once per process.
AT is a time value, now when nil.  Once the startup was reported, MILESTONE
is reported at once."
  (unless (assq milestone zettel-workspace-startup--reached)
    (let ((at (or at (current-time))))
      (setq zettel-workspace-startup--reached
            (append zettel-workspace-startup--reached (list (cons milestone at))))
      (zettel-workspace--info zettel-workspace-startup--central
                        "elisp.startup.milestone milestone={milestone} at={at}"
                        :milestone milestone :at (format-time-string "%F %T.%3N" at))
      (when zettel-workspace-startup--reported
        (zettel-workspace-startup--report)))))

(defun zettel-workspace-startup-on-link-up (conn &rest _)
  "Reach `:daemon-linked' at the first link-up, on CONN.
The first link-up also decides how this Emacs came to a daemon: one started
with it, by this process or beside it, is `:spawned', any other `:running'.
It also folds the sidebar's backlog, which every startup opens
folded (owner request, 2026-10-27): once per process, so a later link-up
\(a daemon handover) leaves the fold as the user left it."
  (unless zettel-workspace-startup--daemon
    (setq zettel-workspace-startup--daemon
          (if (zettel-workspace-daemon-started-for-this-emacs-p) :spawned :running))
    (zettel-workspace-startup-reach :daemon-linked)
    (zettel-workspace-verbs-fold-backlog conn)))

(defun zettel-workspace-startup-ended ()
  "The startup's open finished: reach `:all-tabs' and have the startup reported.
A startup that ended before any link-up named no daemon, which the open's
order makes impossible: it is an invariant violation."
  (zettel-workspace-startup-reach :all-tabs)
  (unless zettel-workspace-startup--daemon
    (zettel-workspace--fatal zettel-workspace-startup--central
                       "elisp.startup.ended no-daemon milestones={milestones}"
                       :milestones (prin1-to-string zettel-workspace-startup--reached)))
  (run-at-time zettel-workspace-startup--report-delay nil #'zettel-workspace-startup--report))

(defun zettel-workspace-startup--milestones ()
  "Every milestone reached so far, (KEYWORD . TIME), in the order of their times.
Those from before this file could be told of them are read off the
variables that hold their instants, for the first report alone: one that
had not come by then is left out, for a later reload may stamp it."
  (sort (append (unless zettel-workspace-startup--reported
                  (cl-remove-if-not
                   #'cdr
                   (list (cons :emacs-started before-init-time)
                         (cons :configured (bound-and-true-p zettel-workspace--load-began))
                         (cons :zettel-loaded (bound-and-true-p zettel-workspace--load-ended))
                         (cons :init after-init-time))))
                (copy-sequence zettel-workspace-startup--reached))
        (lambda (a b) (time-less-p (cdr a) (cdr b)))))

(defun zettel-workspace-startup--kernel-start ()
  "When the kernel started this process, or nil when it does not say."
  (alist-get 'start (process-attributes (emacs-pid))))

(defun zettel-workspace-startup--report ()
  "Report every milestone not yet reported, timed from the kernel's start.
Each carries how this Emacs came to a daemon.  With no start from the kernel
nothing is reported, for there is no other instant the times could count
from.  Nor is a milestone from before the process started: the clock was set
in between, and none of the times holds."
  (let ((start (or zettel-workspace-startup--process-start
                   (setq zettel-workspace-startup--process-start (zettel-workspace-startup--kernel-start))))
        (milestones (cl-remove-if (lambda (cell) (memq (car cell) zettel-workspace-startup--reported))
                                  (zettel-workspace-startup--milestones))))
    (setq zettel-workspace-startup--reported
          (append zettel-workspace-startup--reported (mapcar #'car milestones)))
    (if (null start)
        (zettel-workspace--error zettel-workspace-startup--central
                           "elisp.startup.report no-process-start pid={pid} milestones={milestones}: the kernel did not say when this process started; the startup is not reported"
                           :pid (emacs-pid) :milestones (prin1-to-string (mapcar #'car milestones)))
      (let* ((timed (mapcar (lambda (cell)
                              (cons (car cell) (float-time (time-subtract (cdr cell) start))))
                            milestones))
             (said (mapconcat (lambda (cell) (format "%s=%.3f" (car cell) (cdr cell))) timed " ")))
        (if (cl-some (lambda (cell) (< (cdr cell) 0)) timed)
            (zettel-workspace--info zettel-workspace-startup--central
                              "elisp.startup.report clock-set milestones={milestones}: the clock was set during the startup; it is not reported"
                              :milestones said)
          (zettel-workspace--info zettel-workspace-startup--central
                            "elisp.startup.report queued milestones={milestones} daemon={daemon}"
                            :milestones said :daemon zettel-workspace-startup--daemon)
          (zettel-workspace-latency-report-startup
           (list :pid (emacs-pid) :started-at-ms (car (time-convert start 1000)))
           (mapcar (lambda (cell)
                     (list :milestone (car cell) :daemon zettel-workspace-startup--daemon :seconds (cdr cell)))
                   timed)))))))

(add-hook 'zettel-workspace-link-up-functions #'zettel-workspace-startup-on-link-up)

;;;; ---- What runs once Emacs is idle after the startup -----------------

;; ONE FUNCTION A TURN.  The run used to call every function of the hook in one
;; timer, and keys typed meanwhile waited for all of it: 0.6 to 1.8 s of a
;; configuration's one-time setup at each of eight starts (2026-12-22 and
;; 2026-12-23).  Keys, redisplay and the daemon's messages now come between two
;; functions, and once a key has come the rest waits until Emacs has been idle
;; again.  A function with several jobs of its
;; own does one and hands the rest back (`zettel-workspace-startup-idle-next').

(defvar zettel-startup-idle-hook nil
  "Functions run once, in order, when Emacs is first idle after the startup.
The startup has ended by then: every workspace's tab is open.  This is the
place for setup that would otherwise make the user's first tab switch or
file visit wait.  Each is called with no argument, in a turn of its own, so
the editor answers keys between two of them.

One function is NOT interruptible by input: a setup cut off in the middle
would leave a mode half enabled, with no point to resume from.  Keys typed
meanwhile wait for that function, and the functions after it wait for Emacs to
be idle again.  A function that signals does not stop those after it, and is
never run again; its failure is recorded and signalled.")

(defconst zettel-workspace-startup--idle-delay 0.5
  "Seconds Emacs must sit idle after the startup ends before the hook runs.
Long enough that the burst of roster pushes and redraws that follows the
last tab's opening is over; shorter than a person takes to read \"all N
workspaces ready.\" and reach for another tab.")

(defconst zettel-workspace-startup--idle-between 0.01
  "Seconds between two turns of the idle run while Emacs goes on sitting idle.
Not zero: Emacs reads its processes' output only once no timer is due, so
turns due at once would hold the daemon's messages until the last of them.")

(defvar zettel-workspace-startup--idle-timer nil
  "The timer that will run the next function of the idle run, while one is armed.")

(defvar zettel-workspace-startup--idle-ran nil
  "Non-nil once this process has begun its run of `zettel-startup-idle-hook'.")

(defvar zettel-workspace-startup--idle-owed nil
  "The functions of the idle run that have not had their turn yet, in order.")

(defvar zettel-workspace-startup--idle-running nil
  "Non-nil while a function of the idle run is having its turn.")

(defun zettel-workspace-startup-idle-arm ()
  "Arm the run of `zettel-startup-idle-hook' for the next idle stretch.
Nothing is armed once it has begun, or while it is empty.  The run comes once
Emacs has sat idle `zettel-workspace-startup--idle-delay' seconds."
  (when (and zettel-startup-idle-hook
             (null zettel-workspace-startup--idle-ran))
    (zettel-workspace-startup--idle-arm-turn zettel-workspace-startup--idle-delay)))

(defun zettel-workspace-startup--idle-arm-turn (wait)
  "Arm the idle run's next turn, unless one is armed.
An idle timer counts from the start of the CURRENT idle stretch, and one armed
for fewer seconds than Emacs has already sat idle waits for the NEXT stretch --
after the user's next key, which may be the very switch this run exists to
spare.  The startup ends from a stream event, often deep into an idle stretch,
and a turn always ends in one, so there the turn waits WAIT seconds on the
clock instead and then re-checks (`zettel-workspace-startup--idle-arm-or-run')."
  (unless zettel-workspace-startup--idle-timer
    (setq zettel-workspace-startup--idle-timer
          (if (zettel-workspace-startup--idle-long-enough-p)
              (run-at-time wait nil #'zettel-workspace-startup--idle-arm-or-run)
            (run-with-idle-timer zettel-workspace-startup--idle-delay nil
                                 #'zettel-workspace-startup--idle-run)))))

(defun zettel-workspace-startup--idle-long-enough-p ()
  "Return non-nil when Emacs has sat idle long enough for a turn."
  (let ((idle (current-idle-time)))
    (and idle (>= (float-time idle) zettel-workspace-startup--idle-delay))))

(defun zettel-workspace-startup--idle-arm-or-run ()
  "Run the idle run's next turn if Emacs has sat idle long enough, else arm it.
Input since arming started a fresh idle stretch: the turn waits for that
stretch to reach the delay."
  (setq zettel-workspace-startup--idle-timer nil)
  (if (zettel-workspace-startup--idle-long-enough-p)
      (zettel-workspace-startup--idle-run)
    (zettel-workspace-startup--idle-arm-turn zettel-workspace-startup--idle-delay)))

(defun zettel-workspace-startup-idle-next (function)
  "Give FUNCTION the idle run's next turn, ahead of the functions still owed.
Called by a function of `zettel-startup-idle-hook' that has done one of its
jobs and has more: FUNCTION, which may be itself, does the next one.  Called
at any other time it is a broken invariant, recorded and signalled: no turn
would follow."
  (unless zettel-workspace-startup--idle-running
    (zettel-workspace--error zettel-workspace-startup--central
                       "elisp.startup.idle-next function={function} failed: no turn of the idle run is under way"
                       :function (prin1-to-string function))
    (error "zettel: %S asked for the idle run's next turn outside of one" function))
  (push function zettel-workspace-startup--idle-owed))

(defun zettel-workspace-startup--idle-functions ()
  "Return the functions on `zettel-startup-idle-hook', in the order they run."
  (let ((functions nil))
    (run-hook-wrapped 'zettel-startup-idle-hook
                      (lambda (function)
                        (push function functions)
                        ;; Nil, so the walk goes on to the next function.
                        nil))
    (nreverse functions)))

(defun zettel-workspace-startup--idle-run ()
  "Give the next function of the idle run its turn, then arm the one after it.
The first turn takes the functions from `zettel-startup-idle-hook', once per
process.  A failure is recorded and signalled again, and the next turn is
armed on every way out, so no failure strands the functions still owed."
  (setq zettel-workspace-startup--idle-timer nil)
  (unless zettel-workspace-startup--idle-ran
    (setq zettel-workspace-startup--idle-ran t
          zettel-workspace-startup--idle-owed (zettel-workspace-startup--idle-functions)))
  (when-let ((function (pop zettel-workspace-startup--idle-owed)))
    (let ((start (float-time)))
      (unwind-protect
          (condition-case err
              (let ((zettel-workspace-startup--idle-running t))
                (funcall function)
                (zettel-workspace--info zettel-workspace-startup--central
                                  "elisp.startup.idle-hook ran={ran} ms={ms} owed={owed}"
                                  :ran (prin1-to-string function)
                                  :ms (round (* 1000 (- (float-time) start)))
                                  :owed (length zettel-workspace-startup--idle-owed)))
            (error
             (zettel-workspace--error zettel-workspace-startup--central
                                "elisp.startup.idle-hook function={function} failed: {failed}"
                                :function (prin1-to-string function) :failed (prin1-to-string err))
             (signal (car err) (cdr err))))
        (when zettel-workspace-startup--idle-owed
          (zettel-workspace-startup--idle-arm-turn zettel-workspace-startup--idle-between))))))

(provide 'zettel-workspace-startup)
;;; startup.el ends here
