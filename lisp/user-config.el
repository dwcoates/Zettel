;;; user-config.el --- the user's own Doom configuration, beneath Zettel's -*- lexical-binding: t; -*-

;;; Commentary:

;; Zettel runs its own Doom, configured by the `doom/' directory it ships.
;; What the user adds stands in `config/' under Zettel's home, laid out as a
;; Doom directory (init.el, config.el, packages.el, custom.el, modules/), and
;; the shipped files load each of them at its place in Doom's order.
;;
;; A BROKEN USER FILE NEVER COSTS THE USER ZETTEL.  Doom stops its whole
;; configuration at the first error (2026-12-23: a package missing from one
;; personal module left an editor with no Zettel in it), so an error in a
;; user's file is kept, the load goes on, and Zettel reports it once it is
;; loaded.  In a command-line run (`doom sync') the error ends the run: what
;; it would build is not what the user asked for.
;;
;; Loaded by doom/init.el and doom/packages.el before any other Zettel
;; source, so it needs home.el alone, and log-site.el's macros only where it
;; reports.

;;; Code:

(require 'home)
(require 'log-site)

(defvar doom-module-load-path)

(defvar zettel-user-config-errors nil
  "The user's files that failed to load, newest first, as (FILE . ERROR).")

(defun zettel-user-config-dir ()
  "Return the user's own Doom directory, with no trailing slash."
  (zettel-home "config"))

(defun zettel-user-config-file (name)
  "Return the path of NAME in the user's own Doom directory."
  (expand-file-name name (zettel-user-config-dir)))

(defun zettel-user-config-load (name)
  "Load the user's file NAME, when there is one, and return non-nil if it loaded.
An error in it ends a command-line run, and is otherwise kept in
`zettel-user-config-errors' for `zettel-user-config-report'."
  (let ((file (zettel-user-config-file name)))
    (cond
     ((not (file-exists-p file)) nil)
     (noninteractive (load file nil 'nomessage 'nosuffix))
     (t (condition-case err
            (load file nil 'nomessage 'nosuffix)
          (error
           (push (cons file err) zettel-user-config-errors)
           nil))))))

(defun zettel-user-config-add-modules ()
  "Let Doom find the modules in the user's own directory, ahead of its own."
  (let ((modules (zettel-user-config-file "modules")))
    (when (file-directory-p modules)
      (add-to-list 'doom-module-load-path modules))))

(defun zettel-user-config-report ()
  "Report each of the user's files that failed to load, in the log and on screen."
  (dolist (failure (reverse zettel-user-config-errors))
    (display-warning 'zettel (format "%s did not load, and the rest of it is skipped: %s"
                                     (abbreviate-file-name (car failure))
                                     (error-message-string (cdr failure)))
                     :error)
    (zettel-workspace--warn '(:zettel-workspace-central "the user's configuration is process-wide")
                      "user-config: {file} did not load: {error}"
                      :file (car failure) :error (prin1-to-string (cdr failure)))))

(provide 'user-config)

;;; user-config.el ends here
