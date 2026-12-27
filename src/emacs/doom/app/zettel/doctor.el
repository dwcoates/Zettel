;;; app/zettel/doctor.el --- Zettel's checks in `doom doctor' -*- lexical-binding: t; -*-

;;; Commentary:

;; The checks are Zettel's own (src/emacs/lisp/doctor.el); this file reports what they
;; find through Doom's `warn!' and `error!'.  `doom doctor' loads it without
;; the rest of Zettel, so it loads the sources the checks need first.

;;; Code:

(declare-function warn! "ext:doom-lib")
(declare-function error! "ext:doom-lib")
(declare-function zettel-workspace-doctor-issues "doctor" ())
(declare-function zettel-workspace--doctor-emit "doctor" (message))

(defconst +zettel-doctor-lisp-dir
  (expand-file-name "../../../lisp/" (file-name-directory (file-truename load-file-name)))
  "Zettel's Lisp, in the checkout this file belongs to.")

(eval-and-compile
  (add-to-list 'load-path
               (expand-file-name "../../../lisp/"
                                 (file-name-directory
                                  (file-truename (or load-file-name buffer-file-name))))))

;; doctor.el defines the macro every record below is written through.
(require 'zettel-workspace-doctor (expand-file-name "doctor.el" +zettel-doctor-lisp-dir))

(defconst +zettel-doctor-sources
  '("core.el" "stall-culprit.el" "wire-common.el" "wire-verbs.el" "connect.el" "rpc.el" "daemon.el")
  "What the checks call, in load order.")

(defun +zettel-doctor-load-source (file)
  "Load FILE of Zettel's Lisp, and record what came of it."
  (let ((path (expand-file-name file +zettel-doctor-lisp-dir)))
    (if (file-exists-p path)
        (condition-case err
            (progn
              (load path nil t)
              (zettel-workspace--doctor-log
               "doctor: source={source} path={path} outcome=loaded" :source file :path path))
          (error
           (zettel-workspace--doctor-log
            "doctor: source={source} path={path} outcome=failed error={error}"
            :source file :path path :error (prin1-to-string err))
           (signal (car err) (cdr err))))
      (zettel-workspace--doctor-log
       "doctor: source={source} path={path} outcome=skipped reason=missing" :source file :path path))))

(defun +zettel-doctor-load-sources ()
  "Load what the checks call, unless Zettel itself is already loaded."
  (zettel-workspace--doctor-log
   "doctor: start dir={dir} sources={sources} logger-available={logger_available}"
   :dir +zettel-doctor-lisp-dir :sources (prin1-to-string +zettel-doctor-sources)
   :logger_available (if (fboundp 'zettel-workspace--emit-log-record) "t" "nil"))
  (unless (featurep 'zettel-workspace)
    (mapc #'+zettel-doctor-load-source +zettel-doctor-sources)))

(defun +zettel-doctor-report (issue)
  "Report ISSUE, a (LEVEL . MESSAGE) pair, as `doom doctor' reports its own."
  (pcase-let ((`(,level . ,message) issue))
    (if (eq level 'error)
        (if (fboundp 'error!)
            (progn
              (zettel-workspace--doctor-log
               "doctor: issue-level=error dispatch=error! message={message}"
               :message (prin1-to-string message))
              (error! "%s" message))
          (zettel-workspace--doctor-log
           "doctor: issue-level=error dispatch=warn! message={message}"
           :message (prin1-to-string message))
          (warn! "FATAL: %s" message))
      (zettel-workspace--doctor-log
       "doctor: issue-level={level} dispatch=warn! message={message}"
       :level (prin1-to-string level) :message (prin1-to-string message))
      (warn! "%s" message))))

(+zettel-doctor-load-sources)
(mapc #'+zettel-doctor-report (zettel-workspace-doctor-issues))

;;; doctor.el ends here
