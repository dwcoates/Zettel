;;; zettel.el --- run coding agents in workspaces -*- lexical-binding: t; -*-

;; Version: 0.1.0

;;; Commentary:

;; `(require 'zettel)' loads Zettel.  It needs Zettel's own build of Emacs,
;; whose web views its pages are drawn in; in any other Emacs it says so and
;; does nothing else, so one configuration can serve both.

;;; Code:

(defconst zettel-supported-p (featurep 'xwidget-zettel-pages)
  "Non-nil when this Emacs is Zettel's build, which Zettel needs.")

(if zettel-supported-p
    (load (expand-file-name "loader.el" (file-name-directory (or load-file-name buffer-file-name)))
          nil 'nomessage t)
  (display-warning
   'zettel "This Emacs is not Zettel's build, so Zettel is not loaded.  Run Zettel Emacs, or `zettel-emacs' in a shell."))

(provide 'zettel)

;;; zettel.el ends here
