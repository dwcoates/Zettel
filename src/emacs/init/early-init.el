;;; early-init.el --- Zettel Emacs, before its first frame -*- lexical-binding: t; -*-

;;; Commentary:

;; `bin/zettel-emacs' starts Emacs with this directory as its init directory.
;; The directory is the checkout's, so everything Emacs writes goes to `src/emacs/init/'
;; under Zettel's home instead, and nothing of another Emacs on the machine is
;; read or written.

;;; Code:

;; The one relative path of this start: the resolver, which every other path is
;; asked of.  This file and it move in one commit, read only as Emacs starts.
(load (expand-file-name "../lisp/checkout-layout.el" (file-name-directory (file-truename load-file-name)))
      nil 'nomessage 'nosuffix)

(defvar zettel-init-checkout
  (zettel-checkout-find (file-name-directory (file-truename load-file-name)))
  "The checkout of Zettel this Emacs runs, as a directory name.")

(declare-function zettel-checkout-find "checkout-layout" (from))
(declare-function zettel-checkout-source "checkout-layout" (name &optional root))
(declare-function zettel-home "home" (&optional path))
(declare-function zettel-warnings-hold "warning-route" ())
(declare-function zettel-warnings-install "warning-route" ())
(declare-function zettel-warnings-release "warning-route" ())

;; NO WARNING IS EVER SHOWN.  From here on each is held until the logger is up,
;; and written to the central sink's files when it never is (warning-route.el).
;; Loaded by path, so nothing raised before the load path is set is missed.
(dolist (file '("home.el" "log-site.el" "warning-route.el"))
  (load (expand-file-name file (zettel-checkout-source "elisp" zettel-init-checkout)) nil 'nomessage 'nosuffix))
(unless noninteractive
  (zettel-warnings-install)
  (zettel-warnings-hold)
  ;; The last chances, for a start that ends before Zettel releases them.
  (add-hook 'emacs-startup-hook #'zettel-warnings-release -90)
  (add-hook 'kill-emacs-hook #'zettel-warnings-release -90))

;; LAST ON THE LOAD PATH.  Zettel names its sources plainly (`magit.el',
;; `emoji.el'), so ahead of the packages it would answer their `require'.
(add-to-list 'load-path (zettel-checkout-source "elisp" zettel-init-checkout) t)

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
