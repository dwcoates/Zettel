;;; zettel.el --- run coding agents in workspaces -*- lexical-binding: t; -*-

;; Version: 0.1.0

;;; Commentary:

;; `(require 'zettel)' loads Zettel.  It needs Zettel's own build of Emacs,
;; whose web views its pages are drawn in; in any other Emacs it says so and
;; does nothing else, so one configuration can serve both.

;;; Code:

(require 'seq)

(defconst zettel-supported-p (featurep 'xwidget-zettel-pages)
  "Non-nil when this Emacs is Zettel's build, which Zettel needs.")

(defconst zettel--lisp-dir
  (directory-file-name (file-name-directory (or load-file-name buffer-file-name)))
  "The directory Zettel's Lisp stands in.")

;; LAST ON THE LOAD PATH, wherever the configuration put it.  Zettel names its
;; sources plainly (`magit.el', `emoji.el'), so ahead of the packages of those
;; names it would answer their `require'.
(setq load-path
      (append (seq-remove (lambda (dir)
                            (and dir (equal (directory-file-name (expand-file-name dir)) zettel--lisp-dir)))
                          load-path)
              (list zettel--lisp-dir)))

;; After the load path, which these are found on; before the form below, which
;; a macro of `log-site' is expanded in.
(require 'log-site)
(require 'warning-route)

(if (not zettel-supported-p)
    (zettel-warnings-record-unsupported)
  ;; NO WARNING IS EVER SHOWN, from where Zettel loads (warning-route.el).
  (unless noninteractive
    (zettel-warnings-install)
    (zettel-warnings-hold))
  (unwind-protect
      (load (expand-file-name "loader.el" zettel--lisp-dir) nil 'nomessage t)
    (zettel-warnings-release)))

(provide 'zettel)

;;; zettel.el ends here
