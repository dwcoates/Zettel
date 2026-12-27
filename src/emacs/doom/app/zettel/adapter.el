;;; app/zettel/adapter.el --- what joins Zettel to Doom -*- lexical-binding: t; -*-

;;; Commentary:

;; THE ONE PLACE DOOM'S NAMES ARE ALLOWED.  Zettel's own Lisp knows nothing of
;; Doom: where Doom has its own version of something, Zettel has a variable or a
;; hook, and this file sets it.  It holds no feature of Zettel.

;;; Code:

(defconst +zettel-lisp-dir
  (expand-file-name "../../../lisp/" (file-name-directory (file-truename load-file-name)))
  "Zettel's Lisp, in the checkout this adapter belongs to.")

;; Set by zettel.el: nil in an Emacs that is not Zettel's build, where Zettel
;; says so and loads nothing.
(defvar zettel-supported-p)

(defconst +zettel-adapter-dir (file-name-directory (file-truename load-file-name))
  "This directory.")

(dolist (part '("adapter-keys" "adapter-perspectives"))
  (load (expand-file-name part +zettel-adapter-dir) nil 'nomessage))

(declare-function +zettel-set-keys "adapter-keys" ())
(declare-function +zettel-set-composer-keys "adapter-keys" ())
(declare-function +zettel-set-perspectives "adapter-perspectives" ())
(declare-function +zettel-set-doom-workspaces "adapter-perspectives" ())

(defun +zettel-load ()
  "Load Zettel, joined to this Doom."
  ;; Last, so `magit.el' and the others named as a package is never answer for it.
  (add-to-list 'load-path +zettel-lisp-dir t)
  (+zettel-set-keys)
  (+zettel-set-perspectives)
  (load (expand-file-name "adapter-ui" +zettel-adapter-dir) nil 'nomessage)
  (require 'zettel)
  (when zettel-supported-p
    (+zettel-set-composer-keys)
    (+zettel-set-doom-workspaces)))

;;; adapter.el ends here
