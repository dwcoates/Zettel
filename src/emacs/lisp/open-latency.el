;;; open-latency.el --- how long an opened workspace takes to appear -*- lexical-binding: t; -*-

;;; Commentary:

;; FROM THE OPEN THE USER ASKED FOR TO ITS PANELS ON SCREEN: the latency
;; `workspace_open_shown' (src/proto/vocab/latencies.json).  The daemon measures its
;; own part (`workspace_open', until the session is up) and cannot see the
;; rest: the roster push, the tab's birth and its panels are Emacs's.
;;
;; THE START IS KEPT FROM THE SEND, not from the answer: the tab arrives on
;; the roster push, which may come before the answer to the open does.  An
;; arrival is matched to it by the workspace's ref id, the one name both ends
;; know.
;;
;; THE WAIT IS THE USER'S, so an open asked for again while the first is under
;; way is measured from the first: measured from the last, impatience would
;; make a slow open look fast.  Each open is kept on its own all the same, so a
;; refusal ends the one it answers and no other.
;;
;; EVERY START ENDS: with its panels (reported once), with the open refused or
;; never sent (forgotten), or by its age.  AN OPEN NOBODY ANSWERED IN TIME HAS
;; NOT FAILED: the daemon may still be at it, and the slowest opens are the ones
;; this latency exists to show, so its start stands.  An open that succeeds need
;; bring no panels here either, because the roster may leave the workspace
;; hidden, or hold it again without opening its panels.  Neither start may be
;; read by an arrival hours later, so one older than
;; `zettel-workspace-open-latency-limit-seconds' measures nothing.
;;
;; AN ARRIVAL NOBODY ASKED FOR HERE HAS NO START and reports nothing.

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'log-site)

(require 'cl-lib)

(declare-function zettel-workspace--now "core" ())
(declare-function zettel-workspace--ws-by-ref-id "workspace" (id))
(declare-function zettel-workspace-latency-report-editor-since "latency-report" (kind started))

(defconst zettel-workspace-open-latency--central
  '(:zettel-workspace-central "a workspace being opened has no tab, so no sink, yet")
  "The log scope of an open whose workspace has no tab.")

(defconst zettel-workspace-open-latency-limit-seconds 30
  "The oldest start, in seconds, an arrival is still measured from.
Three times the 10 s an open waits for its answer
\(`zettel-workspace-connect-unary-timeout-seconds'), and the last bucket of
`workspace_open_shown': an arrival later than this did not come of the open.")

(defvar zettel-workspace-open-latency--started nil
  "The opens still waited for, oldest first, each (ID . STARTED).
ID is the workspace's ref id and STARTED when the open was sent.  One
workspace opened twice is here twice.  A `defvar', so a hot reload keeps the
opens under way.")

(defun zettel-workspace-open-latency-start (id)
  "Note that the open of the workspace whose ref id is ID is being sent now.
Returns the token `zettel-workspace-open-latency-forget' ends this very open
by, or nil when the open is not waited for: an ID a tab already holds is on
screen, so no arrival will come of it, and a nil ID names nothing an arrival
could be matched by."
  (zettel-workspace-open-latency--drop-overdue)
  (cond
   ((null id)
    (zettel-workspace--log zettel-workspace-open-latency--central
                     "elisp.open-latency.not-started reason=no-id")
    nil)
   ((zettel-workspace--ws-by-ref-id id)
    (zettel-workspace--log zettel-workspace-open-latency--central
                     "elisp.open-latency.not-started id={id} reason=already-a-tab" :id id)
    nil)
   (t
    (let ((token (cons id (zettel-workspace--now))))
      (setq zettel-workspace-open-latency--started
            (append zettel-workspace-open-latency--started (list token)))
      (zettel-workspace--log zettel-workspace-open-latency--central
                       "elisp.open-latency.started id={id}" :id id)
      token))))

(defun zettel-workspace-open-latency-forget (token outcome)
  "Forget the open TOKEN names, which ended in OUTCOME and will bring no tab.
TOKEN is what `zettel-workspace-open-latency-start' returned.  Another open of
the same workspace stands.  OUTCOME says how it ended, for the record."
  (when (memq token zettel-workspace-open-latency--started)
    (setq zettel-workspace-open-latency--started
          (remq token zettel-workspace-open-latency--started))
    (zettel-workspace--log zettel-workspace-open-latency--central
                     "elisp.open-latency.forgotten id={id} outcome={outcome}"
                     :id (car token) :outcome outcome)))

(defun zettel-workspace-open-latency-shown (ws id)
  "Report how long workspace WS, ref id ID, took from its open to its panels.
Called when they stand, and measured from the first of its opens still
waited for; one arrival ends them all.  A WS nobody opened from here has no
start, and reports nothing."
  (zettel-workspace-open-latency--drop-overdue)
  (when-let ((first (assoc id zettel-workspace-open-latency--started)))
    (setq zettel-workspace-open-latency--started
          (cl-remove id zettel-workspace-open-latency--started :key #'car :test #'equal))
    (when-let ((seconds (zettel-workspace-latency-report-editor-since :workspace-open-shown (cdr first))))
      (zettel-workspace--info ws "elisp.open-latency.shown ws={ws} id={id} elapsed-ms={elapsed_ms}"
                        :ws ws :id id :elapsed_ms (round (* 1000 seconds))))))

(defun zettel-workspace-open-latency--drop-overdue ()
  "Drop every start older than `zettel-workspace-open-latency-limit-seconds'.
Done whenever the opens are read, so no timer is held for them."
  (let ((now (zettel-workspace--now)))
    (setq zettel-workspace-open-latency--started
          (cl-remove-if
           (lambda (token)
             (let ((age (- now (cdr token))))
               (when (> age zettel-workspace-open-latency-limit-seconds)
                 (zettel-workspace--info zettel-workspace-open-latency--central
                                   "elisp.open-latency.overdue id={id} age-s={age_s}: the open brought no panels here"
                                   :id (car token) :age_s (round age))
                 t)))
           zettel-workspace-open-latency--started))))

(provide 'open-latency)
;;; open-latency.el ends here
