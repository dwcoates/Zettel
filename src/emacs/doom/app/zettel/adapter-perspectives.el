;;; app/zettel/adapter-perspectives.el --- Zettel's workspaces in Doom's -*- lexical-binding: t; -*-

;;; Commentary:

;; Doom's `:ui workspaces' module sets persp-mode up and has commands of its
;; own over it.  This file tells Zettel to leave that set-up alone, gives it
;; Doom's versions of what it asks of a configuration, and keeps Doom's own
;; commands from drawing or renaming Zettel's workspaces.

;;; Code:

(require 'cl-lib)

(defvar +workspace--last)
(defvar +workspaces-main)
(defvar +workspaces-on-switch-project-behavior)
(defvar +workspaces-switch-project-function)
(defvar +popup--inhibit-transient)
(defvar zettel-perspectives-external)
(defvar zettel-perspectives-fallback-buffer-function)
(defvar zettel-perspectives-main-name)
(defvar zettel-perspectives-project-parameter)
(defvar zettel-perspectives-real-buffers-function)
(defvar zettel-perspectives-remember-project-function)
(defvar zettel-perspectives-show-project-function)
(defvar zettel-perspectives-switch-project-function)
(defvar zettel-perspectives-tab-face)
(defvar zettel-perspectives-tab-selected-face)
(defvar zettel-workspace-switch-remapped-commands)

(declare-function doom-fallback-buffer "ext:doom-lib-buffers" ())
(declare-function doom-real-buffer-list "ext:doom-lib-buffers" (&optional buffer-list))
(declare-function projectile-add-known-project "ext:projectile" (project-root))
(declare-function projectile-switch-project-by-name "ext:projectile" (project-to-switch &optional arg))
(declare-function doom-project-root "ext:doom-lib-projects" (&optional dir))
(declare-function zettel-perspectives-current-name "perspectives" ())
(declare-function zettel-perspectives-protected-p "perspectives" (name))
(declare-function zettel-workspace--tabline "status" (&optional names))
(declare-function zettel-workspace--ws-name-for-dir "worktree" (dir))

(defconst +zettel-numbered-switches 9
  "How many of Doom's `+workspace/switch-to-N' commands there are.")

(defun +zettel-set-perspectives ()
  "Point Zettel's perspectives at Doom's.  Run before Zettel loads."
  (setq zettel-perspectives-external t
        zettel-perspectives-main-name +workspaces-main
        zettel-perspectives-project-parameter '+workspace-project
        zettel-perspectives-fallback-buffer-function #'doom-fallback-buffer
        zettel-perspectives-real-buffers-function #'doom-real-buffer-list
        zettel-perspectives-remember-project-function #'projectile-add-known-project
        zettel-perspectives-switch-project-function #'projectile-switch-project-by-name
        zettel-perspectives-tab-face '+workspace-tab-face
        zettel-perspectives-tab-selected-face '+workspace-tab-selected-face
        ;; Doom's numbered switches count from 0, the tabs from 1.
        zettel-workspace-switch-remapped-commands
        (append
         '((+workspace/switch-left . zettel-workspace-switch-left)
           (+workspace/switch-right . zettel-workspace-switch-right)
           (+workspace/switch-to-final . zettel-workspace-switch-to-last-workspace)
           (+workspace/other . zettel-workspace-switch-to-previous-workspace))
         (cl-loop for i below +zettel-numbered-switches
                  collect (cons (intern (format "+workspace/switch-to-%d" i))
                                (intern (format "zettel-workspace-switch-to-workspace-%d" (1+ i))))))))

(defun +zettel-show-project (dir)
  "Show the project at DIR as Zettel does, after Doom switched to it."
  (funcall zettel-perspectives-show-project-function dir))

(defun +zettel-project-name (orig &optional dir)
  "Answer a Zettel workspace's name as its project's name.
Around advice on `doom-project-name' (ORIG, called with DIR otherwise).

A PERSPECTIVE IS NAMED FOR ITS WORKSPACE.  Doom names the perspective a
project switch makes after `doom-project-name', and that defaults to the
directory's basename -- which was a workspace's name only by coincidence.
A repository's main checkout is named \"main (<repository>)\", so switching
to it made a perspective named for the bare directory, and every verb on the
current workspace missed it.  Any other directory keeps the name it had."
  (let ((root (doom-project-root dir)))
    (or (and root (zettel-workspace--ws-name-for-dir root))
        (funcall orig dir))))

(defun +zettel-message-body (message &optional type)
  "Return MESSAGE faced for TYPE, without the workspaces Doom puts before it.
Doom's `+workspace--message-body' builds `<tabs> | <message>', so each of its
workspace messages flashed every tab in the echo area, under the tab bar that
already shows them."
  (propertize (format "%s" message)
              'face (pcase type
                      ('error 'error)
                      ('warn 'warning)
                      ('success 'success)
                      ('info 'font-lock-comment-face))))

(defun +zettel-note-departure (orig name &rest args)
  "Record the workspace being left as Doom's last one, then switch to NAME.
Around advice on `zettel-perspectives-switch' (ORIG, called with NAME and
ARGS), so Doom's own commands still know where the user was."
  (let ((old (zettel-perspectives-current-name)))
    (prog1 (apply orig name args)
      (unless (equal old name)
        (setq +workspace--last
              (if (zettel-perspectives-protected-p old) +workspaces-main old))))))

(defun +zettel-keep-popups (orig &rest args)
  "Call ORIG with ARGS while Doom's transient popups stay open."
  (let ((+popup--inhibit-transient t))
    (apply orig args)))

(defun +zettel-set-doom-workspaces ()
  "Make Doom's own workspace commands treat Zettel's workspaces as Zettel does.
Run once Zettel has loaded."
  (setq +workspaces-switch-project-function #'+zettel-show-project
        ;; A PROJECT SWITCH ALWAYS MAKES ITS OWN WORKSPACE, AND NEVER RECYCLES
        ;; THE ONE IT LEAVES.  A workspace showing its agent has no
        ;; `doom-real-buffer-list' member, so under Doom's default,
        ;; `non-empty', it reads as empty and is RENAMED to the project being
        ;; entered: its tab vanishes while the daemon keeps listing it.
        +workspaces-on-switch-project-behavior t)
  (advice-add 'doom-project-name :around #'+zettel-project-name)
  (advice-add '+workspace--tabline :override #'zettel-workspace--tabline)
  ;; Doom shows the tabs in the echo area after every switch; they are
  ;; already on the tab bar.
  (advice-add '+workspace/display :override #'ignore)
  (advice-add '+workspace--message-body :override #'+zettel-message-body)
  (advice-add 'zettel-perspectives-switch :around #'+zettel-note-departure)
  (advice-add 'zettel-perspectives-new :around #'+zettel-keep-popups))

(provide 'adapter-perspectives)

;;; adapter-perspectives.el ends here
