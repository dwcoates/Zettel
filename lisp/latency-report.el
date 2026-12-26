;;; latency-report.el --- the editor reports its measurements to the daemon -*- lexical-binding: t; -*-

;;; Commentary:

;; THE ONE PATH EMACS'S MEASUREMENTS TAKE TO THE DAEMON'S METRICS
;; (`ReportLatencies', endpoint_report_latencies.proto).  Two kinds travel
;; it, each queued here by its owner:
;;
;;   startup milestones  startup.el, once the editor's startup has ended
;;   editor latencies    stall.el's command-loop stalls with their
;;                       culprits (stall-culprit.el), elisp-build.el's
;;                       pushed elisp reloads
;;
;; A MEASUREMENT IS KEPT UNTIL A REPORT OF IT IS ACKNOWLEDGED.  It stays in
;; its queue while a report carrying it is out, and leaves only on the
;; daemon's answer, so a report that did not arrive (a daemon handover, no
;; link) loses nothing: the next link edge sends it again.  Every answer ends
;; the batch: a success recorded it, and a refusal, or a batch the daemon found
;; malformed, is a defect the same batch would only repeat, so it is recorded
;; at ERROR and dropped.
;;
;; ONE REPORT AT A TIME.  Startup milestones are sent at once; an editor
;; latency is sent a short while after it is recorded
;; (`zettel-workspace-latency-report-delay'), so a burst of stalls is one call.
;; Nothing is retried on a timer of its own: a daemon that is down costs no
;; calls until the next link-up or the next measurement.
;;
;; EACH EDITOR LATENCY AND STALL SAYS WHEN IT ENDED, because the editor's one
;; clock runs on while the host sleeps and the daemon can tell what part of
;; the measurement was sleep.  Its answer names each stall that was, recorded
;; here at INFO beside the stall's own record (stall.el).
;;
;; THE EDITOR-LATENCY QUEUE IS BOUNDED (`zettel-workspace-latency-report-max-held'),
;; because a daemon down for a long while would otherwise grow it without
;; end; the oldest are dropped, at WARN, and counted.  A hot reload of this
;; file keeps every queue: they are `defvar's.

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'log-site)

(require 'cl-lib)

(declare-function zettel-workspace--now "core" ())
(declare-function zettel-workspace--now-unix-ms "core" ())
(declare-function zettel-workspace-link-newest "daemon-link" ())
(declare-function zettel-workspace-rpc-report-latencies "rpc" (conn request &rest keys))

(defconst zettel-workspace-latency-report--central
  '(:zettel-workspace-central "the editor's measurements span every workspace")
  "The log scope of every report record.")

(defconst zettel-workspace-latency-report-delay 2.0
  "Seconds after an editor latency is recorded that the batch is sent.")

(defconst zettel-workspace-latency-report-max-held 512
  "The most editor latencies held unsent; the oldest beyond it are dropped.")

(defvar zettel-workspace-latency-report--milestones nil
  "Queued startup milestones, oldest first, all timed from `--startup-process'.
Each is a plist (:milestone KEYWORD :daemon KEYWORD :seconds NUMBER) for
`zettel-workspace-wire-encode-reported-editor-startup'.")

(defvar zettel-workspace-latency-report--startup-process nil
  "The process the startup milestones are timed from: (:pid N :started-at-ms MS).
This Emacs's own, so one stands for every milestone it queues.")

(defvar zettel-workspace-latency-report--editor nil
  "Queued editor latencies and stalls, oldest first.
Each is a plist (:kind KEYWORD :seconds NUMBER :ended-at-ms INTEGER) for
`zettel-workspace-wire-encode-reported-editor-latency', a stall (:kind
:attributed-stall :seconds NUMBER :culprit PLIST :ended-at-ms INTEGER) for
`zettel-workspace-wire-encode-reported-editor-stall', or a memory window (:kind
:memory ...) for `zettel-workspace-wire-encode-reported-editor-memory'.")

(defvar zettel-workspace-latency-report--in-flight nil
  "Non-nil while a report is unanswered.")

(defvar zettel-workspace-latency-report--timer nil
  "The scheduled send of the editor latencies, or nil.")

(defvar zettel-workspace-latency-report--dropped 0
  "Editor latencies dropped to the bound since the last acknowledged report.")

(defun zettel-workspace-latency-report-startup (process milestones)
  "Queue the startup MILESTONES, a list of plists, and send them now.
PROCESS is the process they are timed from: (:pid N :started-at-ms MS)."
  (setq zettel-workspace-latency-report--startup-process process
        zettel-workspace-latency-report--milestones
        (append zettel-workspace-latency-report--milestones milestones))
  (zettel-workspace-latency-report-flush))

(defun zettel-workspace-latency-report-editor (kind seconds)
  "Queue one editor latency of KIND that took SECONDS, and schedule its send.
It ended just now."
  (zettel-workspace-latency-report--queue-editor
   (list :kind kind :seconds seconds :ended-at-ms (zettel-workspace--now-unix-ms))))

;; THE CLOCK IS THE HOST'S WALL CLOCK, which can be set back while a
;; measurement runs.  Its length is then unknown, and a 0 in its place would be
;; the best sample there is, so no sample is reported.
(defun zettel-workspace-latency-report-editor-since (kind started)
  "Queue the editor latency of KIND that ran from STARTED to now.
STARTED is a `zettel-workspace--now'.  Returns its seconds, or nil, with
nothing queued, when the clock was set back past STARTED."
  (let ((seconds (- (zettel-workspace--now) started)))
    (cond
     ((< seconds 0)
      (zettel-workspace--info zettel-workspace-latency-report--central
                        "elisp.latency-report.clock-set-back kind={kind} seconds={seconds}: not reported"
                        :kind (prin1-to-string kind) :seconds (format "%.3f" seconds))
      nil)
     (t
      (zettel-workspace-latency-report-editor kind seconds)
      seconds))))

(defun zettel-workspace-latency-report-stall (seconds culprit ended-at-ms)
  "Queue one command-loop stall of SECONDS held by CULPRIT, and schedule its send.
CULPRIT is the plist `zettel-workspace-stall-culprit-take' answers under
`:culprit', and ENDED-AT-MS when the stall ended.  It is sent as a
ReportedEditorStall."
  (zettel-workspace-latency-report--queue-editor
   (list :kind :attributed-stall :seconds seconds :culprit culprit :ended-at-ms ended-at-ms)))

(defun zettel-workspace-latency-report-memory (collections seconds bytes)
  "Queue one window of the editor's memory work, and schedule its send.
COLLECTIONS garbage collections ran in the window and took SECONDS
together, and the editor allocated BYTES in it.  It is sent as a
ReportedEditorMemory."
  (zettel-workspace-latency-report--queue-editor
   (list :kind :memory :collections collections :collection-seconds seconds
         :allocated-bytes bytes)))

(defun zettel-workspace-latency-report--queue-editor (entry)
  "Queue the editor measurement ENTRY, bounded, and schedule its send."
  (setq zettel-workspace-latency-report--editor
        (append zettel-workspace-latency-report--editor (list entry)))
  (zettel-workspace-latency-report--trim)
  (unless zettel-workspace-latency-report--timer
    (setq zettel-workspace-latency-report--timer
          (run-at-time zettel-workspace-latency-report-delay nil
                       #'zettel-workspace-latency-report--scheduled))))

(defun zettel-workspace-latency-report--trim ()
  "Drop the oldest editor latencies past the bound, at WARN."
  (let ((excess (- (length zettel-workspace-latency-report--editor)
                   zettel-workspace-latency-report-max-held)))
    (when (> excess 0)
      (setq zettel-workspace-latency-report--editor
            (nthcdr excess zettel-workspace-latency-report--editor)
            zettel-workspace-latency-report--dropped
            (+ zettel-workspace-latency-report--dropped excess))
      (zettel-workspace--warn zettel-workspace-latency-report--central
                        "elisp.latency-report.overflow dropped={dropped} held={held}"
                        :dropped zettel-workspace-latency-report--dropped
                        :held (length zettel-workspace-latency-report--editor)))))

(defun zettel-workspace-latency-report--scheduled ()
  "The scheduled send came due."
  (setq zettel-workspace-latency-report--timer nil)
  (zettel-workspace-latency-report-flush))

(defun zettel-workspace-latency-report-flush (&rest _connections)
  "Send every queued measurement, when nothing is in flight and a daemon takes it.
The report is daemon-wide, so it goes to the daemon that serves next
\(`zettel-workspace-link-newest'): never to one a handover is leaving.  Also the
handler of every link edge that answers a new daemon (up, a successor's
acceptance, a promotion), so what waited is sent there."
  (let ((conn (and (not zettel-workspace-latency-report--in-flight)
                   (or zettel-workspace-latency-report--milestones
                       zettel-workspace-latency-report--editor)
                   (zettel-workspace-link-newest))))
    (when conn
      (let ((startup zettel-workspace-latency-report--milestones)
            (editor zettel-workspace-latency-report--editor))
        (setq zettel-workspace-latency-report--in-flight t)
        (zettel-workspace--log zettel-workspace-latency-report--central
                         "elisp.latency-report.send milestones={milestones} latencies={latencies}"
                         :milestones (length startup) :latencies (length editor))
        ;; A SEND THAT SIGNALS IS NOT IN FLIGHT: nothing would answer it, and
        ;; every later report would wait for that answer.
        (let ((sent nil))
          (unwind-protect
              (progn
                (zettel-workspace-rpc-report-latencies
                 conn
                 (append (and startup
                              (list :editor-startup-timeline
                                    (append zettel-workspace-latency-report--startup-process
                                            (list :milestones startup))))
                         (list :editor-latencies editor))
                 :on-response (lambda (response)
                                (zettel-workspace-latency-report--answered startup editor response))
                 :on-failure (lambda (detail)
                               (zettel-workspace-latency-report--failed startup editor detail)))
                (setq sent t))
            (unless sent
              (setq zettel-workspace-latency-report--in-flight nil))))))))

(defun zettel-workspace-latency-report--slept (stall)
  "Record that the host slept through part of a reported STALL.
STALL is (:ended-at-ms INTEGER :slept-seconds NUMBER), the daemon's answer;
its `ended-at' is that of the stall's own record."
  (zettel-workspace--info zettel-workspace-latency-report--central
                    "elisp.stall.slept ended-at={ended_at} slept={slept}"
                    :ended_at (plist-get stall :ended-at-ms)
                    :slept (format "%.3f" (plist-get stall :slept-seconds))))

(defun zettel-workspace-latency-report--forget (startup editor)
  "Take STARTUP and EDITOR, a report's batch, out of the queues."
  (setq zettel-workspace-latency-report--milestones
        (cl-set-difference zettel-workspace-latency-report--milestones startup :test #'eq)
        zettel-workspace-latency-report--editor
        (cl-set-difference zettel-workspace-latency-report--editor editor :test #'eq)))

(defun zettel-workspace-latency-report--answered (startup editor response)
  "The daemon answered the report of STARTUP and EDITOR with RESPONSE.
Every answer ends the batch; what was queued meanwhile is sent next."
  (setq zettel-workspace-latency-report--in-flight nil)
  (zettel-workspace-latency-report--forget startup editor)
  (pcase (plist-get response :arm)
    (:success
     (zettel-workspace--info zettel-workspace-latency-report--central
                       "elisp.latency-report.ok milestones={milestones} latencies={latencies} outcome={outcome} dropped={dropped}"
                       :milestones (length startup) :latencies (length editor)
                       :outcome (plist-get (plist-get response :value) :arm)
                       :dropped zettel-workspace-latency-report--dropped)
     (setq zettel-workspace-latency-report--dropped 0)
     (mapc #'zettel-workspace-latency-report--slept
           (plist-get (plist-get response :value) :slept-stalls)))
    (:error
     (zettel-workspace--error zettel-workspace-latency-report--central
                        "elisp.latency-report.refused milestones={milestones} latencies={latencies} cause={cause}"
                        :milestones (length startup) :latencies (length editor) :cause (prin1-to-string (plist-get response :value))))
    (arm
     (zettel-workspace--error zettel-workspace-latency-report--central
                        "elisp.latency-report.unknown-arm milestones={milestones} latencies={latencies} arm={arm}"
                        :milestones (length startup) :latencies (length editor) :arm (prin1-to-string arm))))
  (zettel-workspace-latency-report-flush))

(defun zettel-workspace-latency-report--failed (startup editor detail)
  "The report of STARTUP and EDITOR was not taken by the daemon (DETAIL).
One that did not arrive stays queued for the next link-up or measurement.
One the daemon found malformed would be found so again, and hold back every
report after it, so it is recorded at ERROR and dropped, and what was queued
meanwhile is sent."
  (setq zettel-workspace-latency-report--in-flight nil)
  (if (equal (plist-get detail :code) "invalid_argument")
      (progn
        (zettel-workspace--error zettel-workspace-latency-report--central
                           "elisp.latency-report.malformed milestones={milestones} latencies={latencies} detail={detail}"
                           :milestones (length startup) :latencies (length editor) :detail (prin1-to-string detail))
        (zettel-workspace-latency-report--forget startup editor)
        (zettel-workspace-latency-report-flush))
    (zettel-workspace--info zettel-workspace-latency-report--central
                      "elisp.latency-report.deferred milestones={milestones} latencies={latencies} detail={detail}"
                      :milestones (length startup) :latencies (length editor) :detail (prin1-to-string detail))))

(add-hook 'zettel-workspace-link-up-functions #'zettel-workspace-latency-report-flush)
(add-hook 'zettel-workspace-link-handover-functions #'zettel-workspace-latency-report-flush)
(add-hook 'zettel-workspace-link-promote-functions #'zettel-workspace-latency-report-flush)

(provide 'latency-report)

;;; latency-report.el ends here
