;;; early-init.el --- Zettel Emacs, before its first frame -*- lexical-binding: t; -*-

;;; Commentary:

;; `bin/zettel-emacs' starts Emacs with this directory as its init directory.
;; The directory is the checkout's, so everything Emacs writes goes to `emacs/'
;; under Zettel's home instead, and nothing of another Emacs on the machine is
;; read or written.

;;; Code:

(defvar zettel-init-checkout
  (file-name-directory (directory-file-name (file-name-directory (file-truename load-file-name))))
  "The checkout of Zettel this Emacs runs, as a directory name.")

;; LAST ON THE LOAD PATH.  Zettel names its sources plainly (`magit.el',
;; `emoji.el'), so ahead of the packages it would answer their `require'.
(add-to-list 'load-path (expand-file-name "lisp" zettel-init-checkout) t)
(require 'home)

(setq user-emacs-directory (file-name-as-directory (zettel-home "emacs")))
(make-directory user-emacs-directory t)
(startup-redirect-eln-cache "eln-cache")

;; The packages are the ones `packages.json' pins; package.el loads none.
(setq package-enable-at-startup nil)

;; Drawn right the first time: no bars, and the theme's own ground until
;; init.el loads the theme.
(setq tool-bar-mode nil
      scroll-bar-mode nil
      frame-inhibit-implied-resize t
      inhibit-startup-screen t
      inhibit-startup-echo-area-message user-login-name)
(push '(tool-bar-lines . 0) default-frame-alist)
(push '(vertical-scroll-bars) default-frame-alist)
(push '(background-color . "#1d1f21") initial-frame-alist)
(push '(foreground-color . "#c5c8c6") initial-frame-alist)
(unless (eq system-type 'darwin)        ; macOS has its menu bar regardless
  (setq menu-bar-mode nil)
  (push '(menu-bar-lines . 0) default-frame-alist))

;;; early-init.el ends here
