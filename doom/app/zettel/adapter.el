;;; app/zettel/adapter.el --- what joins Zettel to Doom -*- lexical-binding: t; -*-

;;; Commentary:

;; THE ONE PLACE DOOM'S NAMES ARE ALLOWED.  Zettel's own Lisp knows nothing of
;; Doom: where Doom has its own version of something, Zettel has a variable or a
;; hook, and this file sets it.  It holds no feature of Zettel.

;;; Code:

(defconst +zettel-lisp-dir
  (expand-file-name "../../../lisp/" (file-name-directory (file-truename load-file-name)))
  "Zettel's Lisp, in the checkout this adapter belongs to.")

(defun +zettel-load ()
  "Load Zettel, joined to this Doom."
  (add-to-list 'load-path +zettel-lisp-dir)
  (load (expand-file-name "../doom/app/zettel/adapter-ui.el" +zettel-lisp-dir) nil 'nomessage 'nosuffix)
  (require 'zettel))

;;; adapter.el ends here
