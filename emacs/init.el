;;; init.el --- Zettel Emacs -*- lexical-binding: t; -*-

;;; Commentary:

;; In order: the environment of the user's login shell, the packages, the
;; shipped defaults, the user's own config.el and custom.el from `config/'
;; under Zettel's home, and Zettel itself.  Zettel is last, so the user's
;; settings beat the defaults and Zettel's keys beat both.
;;
;; early-init.el has put Zettel's Lisp on the load path and pointed everything
;; Emacs writes at Zettel's home.

;;; Code:

(require 'user-config)

(defvar zettel-init-checkout)
(load (expand-file-name "emacs/zettel-env.el" zettel-init-checkout) nil 'nomessage 'nosuffix)
(load (expand-file-name "emacs/zettel-packages.el" zettel-init-checkout) nil 'nomessage 'nosuffix)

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
(defvar server-name)
(defvar zettel-keys-leader-key)
(defvar zettel-keys-leader-state-key)
(defvar zettel-workspace-env-file)
(declare-function company-abort "company" ())
(declare-function counsel-mode "counsel" (&optional arg))
(declare-function evil-collection-init "evil-collection" (&optional modes))
(declare-function evil-mode "evil-core" (&optional arg))
(declare-function evil-select-search-module "evil-search" (option module))
(declare-function global-company-mode "company" (&optional arg))
(declare-function ivy-mode "ivy" (&optional arg))
(declare-function server-running-p "server" (&optional name))
(declare-function zettel-env-load "zettel-env" (file))
(declare-function zettel-keys-leader "keys" (table))
(declare-function zettel-keys-leader-map "keys" ())
(declare-function zettel-packages-activate "zettel-packages" (manifest dir))

;;;; ---- The environment and the packages --------------------------------

;; Each new daemon reads the same file, whose default place this is (daemon.el).
(setq zettel-workspace-env-file (expand-file-name "env" (zettel-home-state-dir)))
(zettel-env-load zettel-workspace-env-file)

(let ((dir (zettel-home "emacs/packages")))
  (zettel-packages-activate (expand-file-name "emacs/packages.json" zettel-init-checkout) dir)
  (zettel-user-config-try "packages.json" (lambda (file) (zettel-packages-activate file dir))))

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
(recentf-mode 1)
(savehist-mode 1)
(save-place-mode 1)
(global-auto-revert-mode 1)

;;;; ---- How it looks and edits ------------------------------------------

(load-theme 'doom-tomorrow-night t)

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
(evil-mode 1)
(evil-select-search-module 'evil-search-module 'evil-search)
(evil-collection-init)

;;;; ---- Completion ------------------------------------------------------

(setq ivy-height 17
      ivy-wrap t
      ivy-fixed-height-minibuffer t
      ivy-use-selectable-prompt t
      ivy-re-builders-alist '((counsel-rg . ivy--regex-plus)
                              (swiper . ivy--regex-plus)
                              (t . ivy--regex-ignore-order)))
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
(require 'keys)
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

;;;; ---- The server ------------------------------------------------------

;; `emacsclient' reaches this Emacs by the name of its install.  Started before
;; the user's files and Zettel, so an Emacs one of them broke still answers.
(zettel-home-name-server)
(unless noninteractive
  (require 'server)
  (if (server-running-p)
      (display-warning 'zettel (format "Another Emacs already serves `%s', so `emacsclient' does not reach this one."
                                       server-name))
    (server-start)))

;;;; ---- The user's own, then Zettel -------------------------------------

(zettel-user-config-load "config.el")
(zettel-user-config-load "custom.el")

;; Reported even when Zettel's own load signals a module of its that failed.
(unwind-protect
    (require 'zettel)
  (zettel-user-config-report))

;;; init.el ends here
