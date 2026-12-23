;;; user-config.el --- the user's own configuration of Zettel Emacs -*- lexical-binding: t; -*-

;;; Commentary:

;; Zettel Emacs runs on the init directory Zettel ships, `emacs/'.  What the
;; user adds stands in `config/' under Zettel's home: config.el, custom.el and
;; packages.json, each of which init.el reads at its place.
;;
;; A BROKEN USER FILE NEVER COSTS THE USER ZETTEL.  An error once ended the
;; whole configuration (2026-12-23: a package missing from one personal module
;; left an editor with no Zettel in it), so an error in a user's file is kept,
;; the load goes on, and Zettel reports it once it is loaded.  In a batch run
;; the error ends the run.
;;
;; Loaded by emacs/init.el before any other Zettel source, so it needs home.el
;; alone, and log-site.el's macros only where it reports.

;;; Code:

(require 'home)
(require 'log-site)

(defvar zettel-user-config-errors nil
  "The user's files that failed to load, newest first, as (FILE . ERROR).")

(defun zettel-user-config-dir ()
  "Return the user's own directory, with no trailing slash."
  (zettel-home "config"))

(defun zettel-user-config-file (name)
  "Return the path of NAME in the user's own directory."
  (expand-file-name name (zettel-user-config-dir)))

(defun zettel-user-config-try (name read)
  "Call READ with the user's file NAME, when there is one.
Return non-nil if that ended without an error.  An error ends a batch run,
and is otherwise kept in `zettel-user-config-errors' for
`zettel-user-config-report'."
  (let ((file (zettel-user-config-file name)))
    (cond
     ((not (file-exists-p file)) nil)
     (noninteractive (funcall read file) t)
     (t (condition-case err
            (progn (funcall read file) t)
          (error
           (push (cons file err) zettel-user-config-errors)
           nil))))))

(defun zettel-user-config-load (name)
  "Load the user's file NAME, as `zettel-user-config-try' does."
  (zettel-user-config-try name (lambda (file) (load file nil 'nomessage 'nosuffix))))

(defun zettel-user-config-report ()
  "Report each of the user's files that failed to load, in the log and on screen.
On screen alone when Zettel itself failed so early that it has no log, whose
error this must not take the place of."
  (dolist (failure (reverse zettel-user-config-errors))
    (display-warning 'zettel (format "%s did not load, and the rest of it is skipped: %s"
                                     (abbreviate-file-name (car failure))
                                     (error-message-string (cdr failure)))
                     :error)
    (when (fboundp 'zettel-workspace--emit-log-record)
      (zettel-workspace--warn '(:zettel-workspace-central "the user's configuration is process-wide")
                        "user-config: {file} did not load: {error}"
                        :file (car failure) :error (prin1-to-string (cdr failure))))))

(provide 'user-config)

;;; user-config.el ends here
