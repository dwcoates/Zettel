;;; zettel-defaults.el --- the defaults Zettel Emacs ships -*- lexical-binding: t; -*-

;;; Commentary:

;; init.el loads this file once the packages are ready and before the user's own
;; files, so whatever is set here the user can set again.
;;
;; EACH `zettel-prepared-load-ahead' STANDS WHERE A PACKAGE WOULD LOAD, after
;; every variable the package reads as it loads.  It names the part of the start
;; whose libraries load there (zettel-prepared.el).

;;; Code:

;; What the packages and Zettel read, declared here for the byte compiler.
(defvar company-backends)
(defvar company-dabbrev-downcase)
(defvar company-dabbrev-ignore-case)
(defvar company-frontends)
(defvar company-global-modes)
(defvar company-idle-delay)
(defvar company-minimum-prefix-length)
(defvar company-require-match)
(defvar company-tooltip-align-annotations)
(defvar company-tooltip-limit)
(defvar evil-ex-search-vim-style-regexp)
(defvar evil-kbd-macro-suppress-motion-error)
(defvar evil-symbol-word-search)
(defvar evil-undo-system)
(defvar evil-visual-update-x-selection-p)
(defvar evil-want-C-u-delete)
(defvar evil-want-C-u-scroll)
(defvar evil-want-Y-yank-to-eol)
(defvar evil-want-abbrev-expand-on-insert-exit)
(defvar evil-want-keybinding)
(defvar evil-window-map)
(defvar ivy-fixed-height-minibuffer)
(defvar ivy-height)
(defvar ivy-re-builders-alist)
(defvar ivy-use-selectable-prompt)
(defvar ivy-wrap)
(defvar magit-define-global-key-bindings)
(defvar native-comp-async-report-warnings-errors)
(defvar zettel-keys-leader-key)
(defvar zettel-keys-leader-state-key)
(declare-function company-abort "company" ())
(declare-function counsel-mode "counsel" (&optional arg))
(declare-function evil-collection-init "evil-collection" (&optional modes))
(declare-function evil-mode "evil-core" (&optional arg))
(declare-function evil-select-search-module "evil-search" (option module))
(declare-function global-company-mode "company" (&optional arg))
(declare-function ivy-mode "ivy" (&optional arg))
(declare-function zettel-keys-leader "keys" (table))
(declare-function zettel-keys-leader-map "keys" ())
(declare-function zettel-prepared-install-compiled "zettel-prepared" ())
(declare-function zettel-prepared-load "zettel-prepared" (area name))
(declare-function zettel-prepared-load-ahead "zettel-prepared" (part))
(declare-function zettel-prepared-theme-path "zettel-prepared" ())
(declare-function zettel-user-config-file "user-config" (name))

;;;; ---- Files -----------------------------------------------------------

;; What the user customizes is written in their directory, never the checkout's.
(setq custom-file (zettel-user-config-file "custom.el")
      auto-save-list-file-prefix (locate-user-emacs-file "auto-save-list/.saves-")
      auto-save-file-name-transforms `((".*" ,(locate-user-emacs-file "auto-save/") t))
      make-backup-files nil
      create-lockfiles nil
      vc-follow-symlinks t
      native-comp-async-report-warnings-errors 'silent)
(make-directory (locate-user-emacs-file "auto-save") t)
(zettel-prepared-load-ahead 'files)
(recentf-mode 1)
(savehist-mode 1)
(save-place-mode 1)
(zettel-prepared-load-ahead 'auto-revert) ; its hook goes on `find-file-hook' as it loads
(global-auto-revert-mode 1)

;;;; ---- How it looks and edits ------------------------------------------

(zettel-prepared-load-ahead 'looks)
(let ((custom-theme-load-path (append (zettel-prepared-theme-path) custom-theme-load-path)))
  (load-theme 'doom-tomorrow-night t))

(setq-default indent-tabs-mode nil
              tab-width 4
              fill-column 80
              truncate-lines t
              display-line-numbers-width 3)
(setq ring-bell-function #'ignore
      use-short-answers t
      require-final-newline t
      sentence-end-double-space nil
      scroll-conservatively 101
      scroll-preserve-screen-position t
      enable-recursive-minibuffers t
      frame-resize-pixelwise t
      window-divider-default-places t
      window-divider-default-bottom-width 1
      window-divider-default-right-width 1)
(dolist (hook '(prog-mode-hook text-mode-hook conf-mode-hook))
  (add-hook hook #'display-line-numbers-mode))
(add-hook 'prog-mode-hook #'hl-line-mode)
(add-hook 'text-mode-hook #'visual-line-mode)
(column-number-mode 1)
(electric-pair-mode 1)
(show-paren-mode 1)
(window-divider-mode 1)
(minibuffer-depth-indicate-mode 1)
(which-key-mode 1)

(when (eq system-type 'darwin)
  ;; The right Option key types its characters; the left one is Meta.
  (setq ns-right-alternate-modifier 'none
        ns-pop-up-frames nil
        delete-by-moving-to-trash (not noninteractive)))

;;;; ---- Evil ------------------------------------------------------------

(setq evil-want-keybinding nil          ; evil-collection's instead
      evil-want-C-u-scroll t
      evil-want-C-u-delete t
      evil-want-Y-yank-to-eol t
      evil-want-abbrev-expand-on-insert-exit nil
      evil-symbol-word-search t
      evil-ex-search-vim-style-regexp t
      evil-kbd-macro-suppress-motion-error t
      evil-visual-update-x-selection-p nil
      evil-undo-system 'undo-redo)
(zettel-prepared-install-compiled)
(zettel-prepared-load-ahead 'evil)
(evil-mode 1)
(evil-select-search-module 'evil-search-module 'evil-search)
(zettel-prepared-load-ahead 'evil-collection)
(evil-collection-init)

;;;; ---- Completion ------------------------------------------------------

(setq ivy-height 17
      ivy-wrap t
      ivy-fixed-height-minibuffer t
      ivy-use-selectable-prompt t
      ivy-re-builders-alist '((counsel-rg . ivy--regex-plus)
                              (swiper . ivy--regex-plus)
                              (t . ivy--regex-ignore-order)))
(zettel-prepared-load-ahead 'ivy)
(ivy-mode 1)
(counsel-mode 1)

(setq company-minimum-prefix-length 2
      company-idle-delay (if (eq system-type 'darwin) 0.4 0.26)
      company-tooltip-limit 14
      company-tooltip-align-annotations t
      company-require-match 'never
      company-frontends '(company-pseudo-tooltip-frontend company-echo-metadata-frontend)
      company-backends '(company-capf)
      company-dabbrev-downcase nil
      company-dabbrev-ignore-case nil
      company-global-modes '(not message-mode help-mode gud-mode vterm-mode))
(zettel-prepared-load-ahead 'company)
(global-company-mode 1)

(defvar company-candidates)
(defun zettel-init-close-completions ()
  "Close company's completions, when it shows any."
  (when (bound-and-true-p company-candidates)
    (company-abort)))
(add-hook 'evil-normal-state-entry-hook #'zettel-init-close-completions)

;;;; ---- Keys ------------------------------------------------------------

(setq magit-define-global-key-bindings nil)

;; SPC opens the leader's keys in Evil's command states, and M-SPC everywhere.
(setq zettel-keys-leader-state-key "SPC"
      zettel-keys-leader-key "M-SPC")

;; Emacs's own commands beside Zettel's, which are bound later and win.
(unless (featurep 'keys)
  (zettel-prepared-load "elisp" "keys.el"))
(zettel-keys-leader
 '((":" "M-x" execute-extended-command)
   ("b" "buffer")
   ("b b" "Switch buffer" switch-to-buffer)
   ("b d" "Kill buffer" kill-current-buffer)
   ("b s" "Save buffer" save-buffer)
   ("f" "file")
   ("f f" "Find file" find-file)
   ("f r" "Recent files" counsel-recentf)
   ("f s" "Save file" save-buffer)
   ("g" "git")
   ("g g" "Magit status" magit-status)
   ("q" "quit")
   ("q q" "Quit Emacs" save-buffers-kill-terminal)
   ("s" "search")
   ("s b" "Search buffer" swiper)
   ("s p" "Search project" counsel-git-grep)))
(define-key (zettel-keys-leader-map) "h" (cons "help" help-map))
;; A map of the leader's own, so a key Zettel adds here is not one of C-w's.
(define-key (zettel-keys-leader-map) "w"
            (cons "window" (make-composed-keymap (make-sparse-keymap) evil-window-map)))

(provide 'zettel-defaults)

;;; zettel-defaults.el ends here
