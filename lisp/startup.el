;;; startup.el --- the editor's startup: its milestones, and what waits for its end -*- lexical-binding: t; -*-

;;; Commentary:

;; The editor's startup, timed and reported: each milestone from the Emacs
;; process's start to every tab open is recorded once per process and
;; reported to the daemon's metrics (`ReportLatencies', the `editor_start'
;; restart).
;;
;; The editor's first open (open-tabs.el) ends by arming
;; `zettel-startup-idle-hook' for the next idle stretch: what a configuration
;; wants done after the startup, and before the user's next key.

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'log-site)

(require 'cl-lib)

(declare-function zettel-workspace-daemon--spawned-here-p "daemon" ())
(declare-function zettel-workspace-latency-report-startup "latency-report" (milestones))
(declare-function zettel-workspace-verbs-fold-backlog "verbs" (conn))

(defconst zettel-workspace-startup--central
  '(:zettel-workspace-central "the editor's startup spans every workspace")
  "The log scope of the startup's records.")

;;;; ---- The editor's startup milestones -----------------------------------

;; EACH MILESTONE IS REACHED ONCE PER EMACS PROCESS and timed from the
;; process's start (`before-init-time'), so it is the time since launch the
;; user waited, not the length of a step:
;;
;;   :init           Emacs's init files loaded (`after-init-time')
;;   :daemon-linked  the first WatchDaemon stream accepted
;;   :first-tab      the startup's first workspace tab opened
;;   :all-tabs       the startup's open finished: the editor is ready
;;
;; THE REPORT WAITS FOR THE STARTUP TO END, because every milestone carries
;; how this Emacs came to a daemon (spawned it, or found it running), and
;; the startup's milestones are one batch.  At the end they are handed to
;; latency-report.el, which keeps each until a report of it is acknowledged,
;; so a daemon handover during the startup loses nothing.  A milestone
;; reached after the end is handed over at once.  A hot reload of this file
;; keeps all of it: the variables are `defvar's, and a reload is no new
;; startup.

(defvar zettel-workspace-startup--milestones nil
  "The startup milestones this process reached, oldest first.
Each is (KEYWORD . SECONDS-SINCE-PROCESS-START).")

(defvar zettel-workspace-startup--daemon nil
  "How this Emacs came to a daemon: `:spawned' or `:running', or nil before.
Decided at the first link-up.")

(defvar zettel-workspace-startup--ended nil
  "Non-nil once the startup's open finished; the milestones are reported from then.")

(defun zettel-workspace-startup--since-process-start (&optional at)
  "Seconds from this Emacs process's start to AT, or to now when AT is nil."
  (float-time (time-subtract (or at (current-time)) before-init-time)))

(defun zettel-workspace-startup--record (milestone seconds)
  "Record MILESTONE as reached SECONDS after the process start.
After the startup's end it is handed to the report at once."
  (let ((cell (cons milestone seconds)))
    (setq zettel-workspace-startup--milestones (append zettel-workspace-startup--milestones (list cell)))
    (zettel-workspace--info zettel-workspace-startup--central
                      "elisp.startup.milestone milestone={milestone} seconds={seconds}" :milestone milestone :seconds (format "%.3f" seconds))
    (when zettel-workspace-startup--ended
      (zettel-workspace-startup--report (list cell)))))

(defun zettel-workspace-startup-reach (milestone)
  "Record that the editor's startup reached MILESTONE now, once per process.
The `:init' milestone is read off `after-init-time' the first time any
other is reached, so it is recorded at its own instant and in its order."
  (when (and after-init-time (not (assq :init zettel-workspace-startup--milestones)))
    (zettel-workspace-startup--record :init (zettel-workspace-startup--since-process-start after-init-time)))
  (unless (assq milestone zettel-workspace-startup--milestones)
    (zettel-workspace-startup--record milestone (zettel-workspace-startup--since-process-start))))

(defun zettel-workspace-startup-on-link-up (conn &rest _)
  "Reach `:daemon-linked' at the first link-up, on CONN.
The first link-up also decides how this Emacs came to a daemon: a daemon
this process spawned and still runs is `:spawned', any other `:running'.
It also folds the sidebar's backlog, which every startup opens
folded (owner request, 2026-10-27): once per process, so a later link-up
\(a daemon handover) leaves the fold as the user left it."
  (unless zettel-workspace-startup--daemon
    (setq zettel-workspace-startup--daemon
          (if (zettel-workspace-daemon--spawned-here-p) :spawned :running))
    (zettel-workspace-startup-reach :daemon-linked)
    (zettel-workspace-verbs-fold-backlog conn)))

(defun zettel-workspace-startup-ended ()
  "The startup's open finished: reach `:all-tabs' and report the startup."
  (zettel-workspace-startup-reach :all-tabs)
  (setq zettel-workspace-startup--ended t)
  (zettel-workspace-startup--report zettel-workspace-startup--milestones))

(defun zettel-workspace-startup--report (milestones)
  "Hand MILESTONES, a list of (KEYWORD . SECONDS), to the report.
Each carries how this Emacs came to a daemon.  A startup that ended
before any link-up named no daemon, which the open's order makes
impossible: it is an invariant violation."
  (unless zettel-workspace-startup--daemon
    (zettel-workspace--fatal zettel-workspace-startup--central
                       "elisp.startup.report no-daemon milestones={milestones}" :milestones (prin1-to-string milestones)))
  (zettel-workspace--info zettel-workspace-startup--central
                    "elisp.startup.report queued milestones={milestones} daemon={daemon}"
                    :milestones (length milestones) :daemon zettel-workspace-startup--daemon)
  (zettel-workspace-latency-report-startup
   (mapcar (lambda (cell)
             (list :milestone (car cell) :daemon zettel-workspace-startup--daemon :seconds (cdr cell)))
           milestones)))

(add-hook 'zettel-workspace-link-up-functions #'zettel-workspace-startup-on-link-up)

;;;; ---- What runs once Emacs is idle after the startup -----------------

(defvar zettel-startup-idle-hook nil
  "Functions run once, in order, when Emacs is first idle after the startup.
The startup has ended by then: every workspace's tab is open.  This is the
place for setup that would otherwise make the user's first tab switch or
file visit wait.  Each is called with no argument.

The run is NOT interruptible by input: a setup cut off in the middle would
leave a mode half enabled, with no point to resume from.  Keys typed
meanwhile wait for it, once.  A function that signals does not stop those
after it, and is never run again; its failure is recorded, and signalled
once all have run.")

(defconst zettel-workspace-startup--idle-delay 0.5
  "Seconds Emacs must sit idle after the startup ends before the hook runs.
Long enough that the burst of roster pushes and redraws that follows the
last tab's opening is over; shorter than a person takes to read \"all N
workspaces ready.\" and reach for another tab.")

(defvar zettel-workspace-startup--idle-timer nil
  "The timer that will run `zettel-startup-idle-hook', while one is armed.")

(defvar zettel-workspace-startup--idle-ran nil
  "Non-nil once this process has run `zettel-startup-idle-hook'.")

(defun zettel-workspace-startup-idle-arm ()
  "Arm the run of `zettel-startup-idle-hook' for the next idle stretch.
Nothing is armed once it has run, or while it is empty.  The run comes once
Emacs has sat idle `zettel-workspace-startup--idle-delay' seconds.  An idle
timer counts from the start of the CURRENT idle stretch, and one armed for
fewer seconds than Emacs has already sat idle waits for the NEXT stretch --
after the user's next key, which may be the very switch this run exists to
spare.  The startup ends from a stream event, often deep into an idle
stretch, so that case waits the delay on the clock instead and then
re-checks (`zettel-workspace-startup--idle-arm-or-run')."
  (when (and zettel-startup-idle-hook
             (null zettel-workspace-startup--idle-timer)
             (null zettel-workspace-startup--idle-ran))
    (let ((idle (current-idle-time))
          (delay zettel-workspace-startup--idle-delay))
      (setq zettel-workspace-startup--idle-timer
            (if (and idle (>= (float-time idle) delay))
                (run-at-time delay nil #'zettel-workspace-startup--idle-arm-or-run)
              (run-with-idle-timer delay nil #'zettel-workspace-startup--idle-run))))))

(defun zettel-workspace-startup--idle-arm-or-run ()
  "Run the idle hook if Emacs has sat idle long enough, else arm it.
Input since arming started a fresh idle stretch: the run waits for that
stretch to reach the delay."
  (setq zettel-workspace-startup--idle-timer nil)
  (let ((idle (current-idle-time)))
    (if (and idle (>= (float-time idle) zettel-workspace-startup--idle-delay))
        (zettel-workspace-startup--idle-run)
      (zettel-workspace-startup-idle-arm))))

(defun zettel-workspace-startup--idle-run ()
  "Run every function of `zettel-startup-idle-hook', once per process.
Each failure is recorded, and the first is signalled again after the last
function has run."
  (setq zettel-workspace-startup--idle-timer nil)
  (unless zettel-workspace-startup--idle-ran
    (setq zettel-workspace-startup--idle-ran t)
    (let ((start (float-time))
          (failure nil))
      (run-hook-wrapped
       'zettel-startup-idle-hook
       (lambda (function)
         (condition-case err
             (funcall function)
           (error
            (zettel-workspace--error zettel-workspace-startup--central
                               "elisp.startup.idle-hook function={function} failed: {failed}"
                               :function (prin1-to-string function) :failed (prin1-to-string err))
            (setq failure (or failure err))))
         ;; Nil, so the run goes on to the next function.
         nil))
      (zettel-workspace--info zettel-workspace-startup--central
                        "elisp.startup.idle-hook ran={ran} ms={ms}"
                        :ran (prin1-to-string zettel-startup-idle-hook)
                        :ms (round (* 1000 (- (float-time) start))))
      (when failure
        (signal (car failure) (cdr failure))))))

(provide 'zettel-workspace-startup)
;;; startup.el ends here
