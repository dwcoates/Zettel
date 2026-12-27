;;; warning-route.el --- every Emacs warning goes to the log, never the screen -*- lexical-binding: t; -*-

;;; Commentary:

;; THE ONE OWNER OF EVERY WARNING IN EMACS (owner ruling: no Emacs warning is
;; shown to a user).  `display-warning' is where `warn', `lwarn', the delayed
;; warnings, the byte and native compilers and every package end, and it is
;; overridden here: one record through the canonical logger, and no window,
;; *Warnings* buffer, echo area line or mode line sign
;; (docs/developer/logging-contract.md "Emacs warnings").
;;
;; A WARNING'S TYPE IS PART OF ITS SITE.  One call records them all, so each
;; type is keyed as a site of its own, and the tally keeps two packages'
;; warnings apart.
;;
;; IT RUNS BEFORE THE LOGGER EXISTS.  src/emacs/init/early-init.el loads this file
;; first and HOLDS what is raised; `zettel-warnings-release' writes what was
;; held, through the logger when it loaded and into the central sink's own
;; files when it did not.  So this file requires nothing but `home' and
;; `log-site', which log nothing.
;;
;; Zettel's own warnings are recorded with `zettel-warnings-record' where the
;; logger may not be up, and with the logging rungs everywhere else.  No file
;; calls `display-warning', `lwarn' or `warn' (test-rules-logging.el).

;;; Code:

(require 'home)
(require 'log-site)
(require 'seq)

(declare-function zettel-workspace--emit-log-record "core"
                  (ws level verbosity site values &rest keys))
(defvar warning-level-aliases)

(defvar zettel-warnings--holding nil
  "Non-nil while warnings are held because the logger is not up yet.")

(defvar zettel-warnings--held nil
  "The held warnings, newest first, each (LEVEL SCOPE MESSAGE).")

(defvar zettel-warnings--writing nil
  "How the record now being written is written: nil, `logger' or `bare'.
A warning raised while one is being written takes the next writer down, so
recording a warning never recurses into itself.")

(defconst zettel-warnings--scope
  '(:zettel-workspace-context "an Emacs warning belongs to whatever workspace raised it")
  "The log scope of a warning: the workspace in scope, else the central sink.")

;;;; ---- What a warning is ----

(defun zettel-warnings--level (level)
  "Return the log level of a warning of LEVEL, as `display-warning' takes it."
  (pcase (or (with-suppressed-warnings ((obsolete warning-level-aliases))
               (cdr (assq level (bound-and-true-p warning-level-aliases))))
             level)
    ((or 'nil :warning) 'warn)
    ((or :error :emergency) 'error)
    (:debug 'debug)
    (_ (error "zettel: unknown warning level %S" level))))

(defun zettel-warnings--kind-segment (part)
  "Return PART of a warning type as its kind spells it.
Anything that could be variable text (a string, a name, a path) is `other',
so warnings can never make unlimited sites."
  (let ((name (and (symbolp part) (symbol-name part)))
        (case-fold-search nil))
    (if (and name
             (string-match-p "\\`[A-Za-z][A-Za-z0-9-]*\\'" name)
             (not (string-match-p "[0-9]\\{3\\}" name)))
        name
      "other")))

(defun zettel-warnings--kind (type)
  "Return the identity of warning TYPE: its group and first subcategory."
  (mapconcat #'zettel-warnings--kind-segment
             (seq-take (if (consp type) type (list type)) 2)
             "."))

(defun zettel-warnings--message (type level text)
  "Return the log message of a warning of TYPE, LEVEL and TEXT.
Its site is keyed by the type's kind as well as by this function."
  (let* ((kind (zettel-warnings--kind type))
         (message (zettel-workspace--log-msg
                   "elisp.warning.{kind}: type={type} level={level} {warning}"
                   :kind kind :type (format "%s" type) :level (format "%s" level)
                   :warning (substring-no-properties (format "%s" text)))))
    (cons (zettel-workspace-log-site-variant (car message) kind) (cdr message))))

;;;; ---- Writing ----

(defun zettel-warnings--bare-line (level message &optional failure)
  "Return MESSAGE at LEVEL as one JSONL record, built without the logger.
FAILURE, when non-nil, says why the logger did not write it."
  (let* ((site (car message))
         (values (zettel-workspace-log-site-render-values site (cdr message)))
         (context (zettel-workspace-log-site-context site values))
         (record (make-hash-table :test #'equal)))
    (when failure
      (puthash "logger_failure" failure context))
    (pcase-dolist (`(,field . ,value)
                   `(("timestamp" . ,(zettel-workspace--log-rfc3339-timestamp))
                     ("runtime" . "emacs")
                     ("pid" . ,(emacs-pid))
                     ("level" . ,(symbol-name level))
                     ("verbosity" . "normal")
                     ("operation" . ,(zettel-workspace-log-site-record-operation site values))
                     ("message" . ,(zettel-workspace-log-site-render site values))
                     ("site" . ,(zettel-workspace-log-site-key-of site))
                     ("template" . ,(zettel-workspace-log-site-template site))
                     ("context" . ,context)))
      (puthash field value record))
    (json-serialize record)))

(defun zettel-warnings--bare-path (level)
  "Return the central sink's file for a record at LEVEL, without the logger."
  (expand-file-name (if (memq level '(warn error)) "emacs.central.warn.log" "emacs.central.log")
                    (expand-file-name "logs" (zettel-home-state-dir))))

(defun zettel-warnings--emergency (level message cause)
  "Say MESSAGE at LEVEL in *Messages* alone, no log file having taken it (CAUSE).
The one place left once both writers failed; `inhibit-message' keeps it out
of the echo area."
  (let ((inhibit-message t))
    (message "[zettel] LOG SINK FAILURE cause=%s unwritten level=%s: %s" cause level
             (zettel-workspace-log-site-render (car message) (cdr message)))))

(defun zettel-warnings--write-bare (level message &optional failure)
  "Append MESSAGE at LEVEL to the central sink without the logger.
FAILURE is as in `zettel-warnings--bare-line'."
  (condition-case err
      (let* ((zettel-warnings--writing 'bare)
             (path (zettel-warnings--bare-path level))
             (create-lockfiles nil)
             (coding-system-for-write 'utf-8-unix))
        (make-directory (file-name-directory path) t)
        (with-file-modes #o600
          (write-region (concat (zettel-warnings--bare-line level message failure) "\n")
                        nil path t 'silent)))
    (error (zettel-warnings--emergency level message (error-message-string err)))))

(defun zettel-warnings--write (level scope message)
  "Write MESSAGE at LEVEL for SCOPE: through the logger, or bare without it."
  (cond
   ((eq zettel-warnings--writing 'bare)
    (zettel-warnings--emergency level message "raised while a record was being written"))
   ((or zettel-warnings--writing (not (fboundp 'zettel-workspace--emit-log-record)))
    (zettel-warnings--write-bare level message))
   (t
    (condition-case err
        ;; A failing sink says so with `message'; it stays out of the echo area.
        (let ((zettel-warnings--writing 'logger)
              (inhibit-message t))
          (apply #'zettel-workspace--emit-at level scope message))
      (error
       (let ((failure (error-message-string err)))
         (zettel-warnings--write-bare level message failure)
         (zettel-warnings--write-bare
          'error (zettel-workspace--log-msg
                  "elisp.warning.logger-failed: the logger failed recording a warning: {cause}"
                  :cause failure))))))))

(defun zettel-warnings-record (level message &optional scope)
  "Record MESSAGE at LEVEL, a warning, whether or not the logger is up.
LEVEL is `debug', `info', `warn' or `error'; MESSAGE is made by
`zettel-workspace--log-msg' at the caller, which is its site; SCOPE is a log
scope, the workspace in scope when nil."
  (let ((scope (or scope zettel-warnings--scope)))
    (if zettel-warnings--holding
        (push (list level scope message) zettel-warnings--held)
      (zettel-warnings--write level scope message))))

(defun zettel-warnings-record-unsupported ()
  "Record that this Emacs cannot load Zettel, so zettel.el loads nothing."
  (zettel-warnings-record
   'warn (zettel-workspace--log-msg
          "this Emacs is not Zettel's build, so Zettel is not loaded; run Zettel Emacs, or zettel-emacs in a shell")
   '(:zettel-workspace-central "the editor itself")))

(defun zettel-warnings-record-server-taken (name)
  "Record that another Emacs already serves the server NAME, for init.el."
  (zettel-warnings-record
   'warn (zettel-workspace--log-msg
          "another Emacs already serves {server}, so emacsclient does not reach this one"
          :server name)
   '(:zettel-workspace-central "the server is process-wide")))

;;;; ---- Holding, releasing, installing ----

(defun zettel-warnings-hold ()
  "Hold every warning from now until `zettel-warnings-release'."
  (setq zettel-warnings--holding t))

(defun zettel-warnings-release ()
  "Write every held warning, oldest first, and stop holding.
Safe to call again: a warning is written once."
  (setq zettel-warnings--holding nil)
  (let ((held (nreverse zettel-warnings--held)))
    (setq zettel-warnings--held nil)
    (dolist (warning held)
      (apply #'zettel-warnings--write warning))))

(defun zettel-warnings--intercept (type message &optional level _buffer-name)
  "Record the warning `display-warning' was asked to show, and show nothing.
TYPE, MESSAGE and LEVEL are as that function takes them."
  (zettel-warnings-record (zettel-warnings--level level)
                          (zettel-warnings--message type (or level :warning) message))
  nil)

(defun zettel-warnings-install ()
  "Route every warning of this Emacs to the log.  Installing again adds nothing."
  (advice-add 'display-warning :override #'zettel-warnings--intercept))

;; Loading this file installs it, so a hot reload into a running editor does.
;; Only Zettel's own build: in any other Emacs Zettel says it is not loaded and
;; takes nothing over.  A batch run has no window to protect, and prints its
;; warnings for whoever ran it (the byte compiler among them).
(when (and (not noninteractive) (featurep 'xwidget-zettel-pages))
  (zettel-warnings-install))

(provide 'warning-route)

;;; warning-route.el ends here
