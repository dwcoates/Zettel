;;; create-prompt-report.el --- the daemon learns a create prompt is open -*- lexical-binding: t; -*-

;;; Commentary:

;; AN UNNAMED CREATE WAITS FOR A MODEL TO NAME IT, and most of that wait is
;; the vendor process starting.  The user types the prompt for seconds before
;; the create is sent, so every create prompt whose create will supply no name
;; is opened through `zettel-workspace-create-prompt-report-with', which tells
;; the daemon (`ReportCreatePrompt', endpoint_report_create_prompt.proto) and
;; hands the prompt's id to the create that ends it.
;;
;; A HINT, NEVER A CONDITION.  Nothing here waits, and a report that fails, is
;; refused or signals is recorded and otherwise ignored: the user goes on
;; typing, no message is drawn over the prompt, and the create is named by a
;; process of its own.
;;
;; A CLOSING GOES TO THE DAEMON THAT TOOK THE OPENING, since that one holds the
;; process.  A handover or a lost link while the user types closes its
;; connection, and then nothing is sent: that daemon ends the process itself.
;;
;; A CLOSING IS SENT ONLY ONCE THE OPENING WAS ANSWERED.  The two travel as
;; separate requests, so a closing sent sooner could arrive first and leave
;; the daemon a process nobody ends.  A prompt that ended before its opening
;; was answered is therefore closed on the answer, a sent one too: its create
;; may have passed the opening on the way.

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'log-site)

(require 'cl-lib)

(declare-function zettel-workspace--next-log-request-id "core" ())
(declare-function zettel-workspace-connect-connection-alive-p "connect" (conn))
(declare-function zettel-workspace-link-live "daemon-link" ())
(declare-function zettel-workspace-rpc-report-create-prompt "rpc" (conn request &rest keys))

(defconst zettel-workspace-create-prompt-report--central
  '(:zettel-workspace-central "a create prompt is open before its workspace exists")
  "The log scope of every report record.")

(defun zettel-workspace-create-prompt-report-with (repository create)
  "Call CREATE with the id of a create prompt opened for REPOSITORY.
REPOSITORY is the `RepositoryRef\=' the create will be made in.  CREATE
reads the prompt and sends the create, naming the id (`:create-prompt\=' of
`zettel-workspace-verb-create\='), and answers non-nil when it sent one that
the daemon will name.  Any other end, a quit or an error included, reports
the prompt closed.  Answers what CREATE answered."
  (let* ((id (concat "create-prompt-" (zettel-workspace--next-log-request-id)))
         (ended (zettel-workspace-create-prompt-report--opened repository id))
         (sent nil))
    (unwind-protect
        (setq sent (funcall create id))
      (funcall ended sent))))

(defun zettel-workspace-create-prompt-report--opened (repository id)
  "Report the create prompt ID opened for REPOSITORY.
Answer the function to call when the prompt ends, with whether a create
the daemon will name was sent from it.  With no daemon link nothing is
reported, and the function does nothing."
  (let ((conn (zettel-workspace-link-live)))
    (if (null conn)
        (progn
          (zettel-workspace--info zettel-workspace-create-prompt-report--central
                            "elisp.create-prompt-report.no-link prompt={prompt}" :prompt id)
          #'ignore)
      (let* (answered
             ended
             (close (lambda ()
                      (zettel-workspace-create-prompt-report--send
                       conn id (list :arm :closed) #'ignore))))
        (zettel-workspace-create-prompt-report--send
         conn id (list :arm :opened :value repository)
         (lambda ()
           (setq answered t)
           (when ended (funcall close))))
        (lambda (sent)
          (setq ended t)
          (when (and answered (not sent)) (funcall close)))))))

(defun zettel-workspace-create-prompt-report--send (conn id event taken)
  "Report EVENT of the create prompt ID on CONN, calling TAKEN once it is taken.
Every other outcome is recorded and ends here, a signal from the call
included.  A CONN closed since the prompt opened is sent nothing."
  (let ((arm (plist-get event :arm)))
    (if (not (zettel-workspace-connect-connection-alive-p conn))
        (zettel-workspace--info zettel-workspace-create-prompt-report--central
                          "elisp.create-prompt-report.link-closed prompt={prompt} event={event}" :prompt id :event arm)
      (condition-case err
          (zettel-workspace-rpc-report-create-prompt
           conn (list :prompt id :event event)
           :on-response
           (lambda (response)
             (zettel-workspace-create-prompt-report--answered id arm response taken))
           :on-failure
           (lambda (detail)
             (zettel-workspace-create-prompt-report--failed id arm detail)))
        (error (zettel-workspace-create-prompt-report--failed id arm err))))))

(defun zettel-workspace-create-prompt-report--answered (id arm response taken)
  "Record the daemon\='s RESPONSE to the report ARM of the create prompt ID.
Call TAKEN when the daemon took it."
  (pcase (plist-get response :arm)
    (:success
     (zettel-workspace--info zettel-workspace-create-prompt-report--central
                       "elisp.create-prompt-report.taken prompt={prompt} event={event}" :prompt id :event arm)
     (funcall taken))
    (_
     (zettel-workspace--error zettel-workspace-create-prompt-report--central
                        "elisp.create-prompt-report.refused prompt={prompt} event={event} answer={answer}"
                        :prompt id :event arm :answer (prin1-to-string response)))))

(defun zettel-workspace-create-prompt-report--failed (id arm detail)
  "Record that the report ARM of the create prompt ID failed with DETAIL."
  (zettel-workspace--error zettel-workspace-create-prompt-report--central
                     "elisp.create-prompt-report.failed prompt={prompt} event={event} detail={detail}"
                     :prompt id :event arm :detail (prin1-to-string detail)))

(provide 'create-prompt-report)
;;; create-prompt-report.el ends here
