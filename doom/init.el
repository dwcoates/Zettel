;;; init.el --- the Doom modules Zettel's Emacs runs with -*- lexical-binding: t; -*-

;;; Commentary:

;; Zettel's own Doom directory: `bin/requirements.sh' installs the pinned Doom
;; with this directory as its DOOMDIR.  The user's own init.el, in `config/'
;; under Zettel's home, follows it, so the modules it enables are added to
;; these and a module it names again takes its flags.

;;; Code:

(let ((load-path (cons (expand-file-name "../lisp" (file-name-directory load-file-name)) load-path)))
  (require 'user-config))

;; What the user customizes is written in their directory, never in this one,
;; which is the checkout's.  Set here, before Doom reads it, so Doom leaves
;; its load to config.el.
(setq custom-file (zettel-user-config-file "custom.el"))

(zettel-user-config-add-modules)

(doom! :completion
       company
       ivy

       :ui
       doom
       doom-dashboard
       hl-todo
       modeline
       (popup +defaults)
       treemacs
       workspaces

       :editor
       (evil +everywhere)
       fold
       snippets

       :emacs
       dired
       electric
       undo
       vc

       :term
       vterm

       :checkers
       syntax

       :tools
       (eval +overlay)
       lookup
       magit

       :os
       (:if (featurep :system 'macos) macos)

       :lang
       emacs-lisp
       javascript
       json
       markdown
       python
       sh
       yaml

       :config
       (default +bindings +smartparens))

(zettel-user-config-load "init.el")

;;; init.el ends here
