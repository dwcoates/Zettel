;;; config.el --- Zettel's Emacs, after Doom's modules -*- lexical-binding: t; -*-

;;; Commentary:

;; The shipped defaults, then the user's own config.el and custom.el from
;; `config/' under Zettel's home, then Zettel itself: last, so the user's
;; settings beat the defaults and Zettel's keys beat both.

;;; Code:

(setq doom-theme 'doom-tomorrow-night
      display-line-numbers-type t)

(zettel-user-config-load "config.el")
(zettel-user-config-load "custom.el")

;; Reported even when Zettel's own load signals a module of its that failed.
(unwind-protect
    (load (expand-file-name "../config.el" (file-name-directory load-file-name)) nil 'nomessage 'nosuffix)
  (zettel-user-config-report))

;;; config.el ends here
