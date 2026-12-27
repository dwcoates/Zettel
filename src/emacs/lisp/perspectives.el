;;; perspectives.el --- workspaces as persp-mode perspectives -*- lexical-binding: t; -*-

;;; Commentary:

;; One perspective of persp-mode per workspace: its buffers and its window
;; layout.  This file is what Zettel asks of persp-mode beyond persp-mode's
;; own functions: the perspectives' names, a switch that makes the perspective
;; it lacks, and a project's perspective.  `workspace.el' wraps each for the
;; rest of Zettel.
;;
;; `zettel-perspectives-set-up' turns persp-mode on the way Zettel needs it.
;; A configuration that sets persp-mode up itself says so in
;; `zettel-perspectives-external', and answers for the variables below that
;; name its own versions.

;;; Code:

(require 'cl-lib)
(require 'log-site)
(require 'project)

(defvar persp-mode)
(defvar persp-names-cache)
(defvar persp-nil-name)
(defvar *persp-hash*)
(defvar uniquify-buffer-name-style)
(defvar persp-autokill-buffer-on-remove)
(defvar persp-reset-windows-on-nil-window-conf)
(defvar persp-nil-hidden)
(defvar persp-set-last-persp-for-new-frames)
(defvar persp-switch-to-added-buffer)
(defvar persp-remove-buffers-from-nil-persp-behaviour)
(defvar persp-init-frame-behaviour)
(defvar persp-before-switch-functions)
(defvar persp-window-state-get-function)

(declare-function persp-mode "ext:persp-mode" (&optional arg))
(declare-function persp-add-new "ext:persp-mode" (name &optional phash))
(declare-function persp-add-buffer "ext:persp-mode" (&optional buffs persp switchorno called-interactively-p))
(declare-function persp-buffers "ext:persp-mode" (persp))
(declare-function persp-delete-other-windows "ext:persp-mode" ())
(declare-function persp-frame-switch "ext:persp-mode" (name &optional frame))
(declare-function persp-get-by-name "ext:persp-mode" (name &optional phash default))
(declare-function persp-parameter "ext:persp-mode" (param-name &optional persp))
(declare-function get-current-persp "ext:persp-mode" (&optional frame window))
(declare-function safe-persp-name "ext:persp-mode" (persp))
(declare-function set-persp-parameter "ext:persp-mode" (param-name &optional value persp))
(declare-function zettel-workspace--ws-name-for-dir "workspace" (dir))

;;;; ---- What a configuration can answer for -----------------------------

(defvar zettel-perspectives-external nil
  "Non-nil when the configuration sets persp-mode up itself.
Set before Zettel loads; Zettel then leaves persp-mode's set-up alone.")

(defvar zettel-perspectives-main-name "main"
  "The name of the perspective Emacs starts in, which is no workspace.")

(defvar zettel-perspectives-project-parameter 'zettel-project
  "The perspective parameter holding the project directory it was made for.")

(defvar zettel-perspectives-fallback-buffer-function #'zettel-perspectives-scratch-buffer
  "Called with no argument for the buffer a window shows when it has no other.")

(defvar zettel-perspectives-real-buffers-function #'zettel-perspectives-file-buffers
  "Called with no argument for the current perspective's buffers worth showing.")

(defvar zettel-perspectives-switch-project-function #'zettel-perspectives-switch-to-project
  "Called with a directory to stand on that project's perspective.")

(defvar zettel-perspectives-remember-project-function #'zettel-perspectives-remember-project
  "Called with a directory to add it to the projects the user can pick.")

(defvar zettel-perspectives-show-project-function #'ignore
  "Called with a project's directory once its perspective is current.")

(defface zettel-perspectives-tab '((t (:inherit default)))
  "A workspace's tab."
  :group 'zettel-workspace)

(defface zettel-perspectives-tab-selected '((t (:inherit highlight)))
  "The current workspace's tab."
  :group 'zettel-workspace)

(defvar zettel-perspectives-tab-face 'zettel-perspectives-tab
  "The face of a workspace's tab.")

(defvar zettel-perspectives-tab-selected-face 'zettel-perspectives-tab-selected
  "The face of the current workspace's tab.")

(defun zettel-perspectives-remember-project (dir)
  "Add the project at DIR, if there is one, to those Emacs remembers."
  (when-let* ((project (project-current nil dir)))
    (project-remember-project project)))

(defun zettel-perspectives-scratch-buffer ()
  "Return the scratch buffer, made when there is none."
  (get-scratch-buffer-create))

(defun zettel-perspectives-fallback-buffer ()
  "Return the buffer a window shows when it has no other."
  (funcall zettel-perspectives-fallback-buffer-function))

(defun zettel-perspectives-file-buffers ()
  "Return the current perspective's live buffers that visit a file or directory."
  (cl-remove-if-not (lambda (buffer)
                      (and (buffer-live-p buffer)
                           (or (buffer-file-name buffer)
                               (eq (buffer-local-value 'major-mode buffer) 'dired-mode))))
                    (let ((persp (get-current-persp)))
                      (if persp (persp-buffers persp) (buffer-list)))))

(defun zettel-perspectives-real-buffers ()
  "Return the current perspective's buffers worth showing."
  (funcall zettel-perspectives-real-buffers-function))

;;;; ---- Perspectives by name --------------------------------------------

(defun zettel-perspectives-current-name ()
  "Return the current perspective's name."
  (safe-persp-name (get-current-persp)))

(defun zettel-perspectives-names ()
  "Return every perspective's name in order, less persp-mode's nil one."
  (cl-remove persp-nil-name persp-names-cache :test #'equal :count 1))

(defun zettel-perspectives-exists-p (name)
  "Return non-nil when there is a perspective named NAME."
  (and (member name (zettel-perspectives-names)) t))

(defun zettel-perspectives-protected-p (name)
  "Return non-nil when NAME is persp-mode's nil perspective, never killed."
  (equal name persp-nil-name))

(defun zettel-perspectives-new (name)
  "Make a perspective named NAME, showing one fallback buffer, and return it.
Signals when NAME is taken or is persp-mode's nil perspective."
  (when (zettel-perspectives-protected-p name)
    (error "Can't create a new '%s' workspace" name))
  (when (zettel-perspectives-exists-p name)
    (error "A workspace named '%s' already exists" name))
  (let ((persp (persp-add-new name)))
    (save-window-excursion
      (let ((ignore-window-parameters t))
        (persp-delete-other-windows))
      (switch-to-buffer (zettel-perspectives-fallback-buffer))
      (zettel-perspectives--save-window-conf persp))
    persp))

(defconst zettel-perspectives--struct 'perspective
  "The type of persp-mode's perspectives.
Named here, not inline, because the compiler looks an inline type up.")

(defun zettel-perspectives--save-window-conf (persp)
  "Give PERSP the selected frame's window layout."
  (setf (cl-struct-slot-value zettel-perspectives--struct 'window-conf persp)
        (funcall persp-window-state-get-function (selected-frame))))

(defun zettel-perspectives-switch (name &optional create)
  "Stand on the perspective named NAME, made first when CREATE is non-nil.
Return non-nil when it is current.  Signals when there is none and CREATE
is nil."
  (unless (zettel-perspectives-exists-p name)
    (if create
        (zettel-perspectives-new name)
      (error "%s is not an available workspace" name)))
  (unless (equal (zettel-perspectives-current-name) name)
    (persp-frame-switch name))
  (equal (zettel-perspectives-current-name) name))

;;;; ---- A project's perspective -----------------------------------------

(defun zettel-perspectives--for-project-p (name dir)
  "Return non-nil when the perspective named NAME was made for DIR."
  (let ((project (persp-parameter zettel-perspectives-project-parameter
                                  (persp-get-by-name name))))
    (and project (file-equal-p project dir))))

(defun zettel-perspectives--project-name (dir)
  "Return the name of DIR's perspective: its workspace's, else its own name.
A name another project's perspective has takes DIR's parents, one at a
time, until it is free or is DIR's."
  (or (zettel-workspace--ws-name-for-dir dir)
      (let* ((parts (nreverse (split-string (directory-file-name dir) "/" t)))
             (name (pop parts)))
        (while (and parts
                    (zettel-perspectives-exists-p name)
                    (not (zettel-perspectives--for-project-p name dir)))
          (setq name (concat (pop parts) "/" name)))
        name)))

(defun zettel-perspectives-switch-to-project (dir)
  "Stand on the perspective of the project at DIR, making it when needed.
`zettel-perspectives-show-project-function' then decides what it shows."
  (let* ((root (file-name-as-directory (file-truename dir)))
         (name (zettel-perspectives--project-name root)))
    (zettel-perspectives-switch name t)
    (set-persp-parameter zettel-perspectives-project-parameter root
                         (persp-get-by-name name))
    (with-current-buffer (zettel-perspectives-fallback-buffer)
      (setq-local default-directory root))
    (funcall zettel-perspectives-show-project-function root)))

;;;; ---- Setting persp-mode up -------------------------------------------

(defun zettel-perspectives--leave-nil (&rest _)
  "Move every frame standing in persp-mode's nil perspective to a real one.
The nil perspective holds no buffers of its own, so nothing may stay in it."
  (when persp-mode
    (dolist (frame (frame-list))
      (when (equal (safe-persp-name (get-current-persp frame)) persp-nil-name)
        (persp-frame-switch (or (car (zettel-perspectives-names))
                                zettel-perspectives-main-name)
                            frame)))))

(defun zettel-perspectives--add-shown-buffer (frame)
  "Give FRAME's perspective the buffer its selected window now shows."
  (let ((buffer (window-buffer (frame-selected-window frame))))
    (when (and persp-mode (memq buffer (zettel-perspectives--addable (list buffer))))
      (persp-add-buffer buffer (get-current-persp frame) nil nil))))

(defun zettel-perspectives--addable (buffers)
  "Return the members of BUFFERS that visit a file or directory."
  (cl-remove-if-not (lambda (buffer)
                      (or (buffer-file-name (or (buffer-base-buffer buffer) buffer))
                          (eq (buffer-local-value 'major-mode buffer) 'dired-mode)))
                    buffers))

(defun zettel-perspectives-set-up ()
  "Turn persp-mode on as Zettel needs it, standing in the main perspective."
  (require 'persp-mode)
  (setq persp-autokill-buffer-on-remove 'kill-weak
        persp-reset-windows-on-nil-window-conf nil
        persp-nil-hidden t
        persp-set-last-persp-for-new-frames t
        persp-switch-to-added-buffer nil
        persp-remove-buffers-from-nil-persp-behaviour nil
        persp-init-frame-behaviour t
        ;; Perspectives hold buffers by name, which uniquify would change.
        uniquify-buffer-name-style nil)
  (add-hook 'persp-before-deactivate-functions #'deactivate-mark)
  (add-hook 'window-buffer-change-functions #'zettel-perspectives--add-shown-buffer)
  (persp-mode 1)
  (unless (zettel-perspectives-exists-p zettel-perspectives-main-name)
    (let (persp-before-switch-functions)
      (persp-add-new zettel-perspectives-main-name)))
  (zettel-perspectives--leave-nil)
  (add-hook 'after-make-frame-functions #'zettel-perspectives--leave-nil t)
  (zettel-workspace--info '(:zettel-workspace-central "persp-mode serves every workspace")
                          "elisp.perspectives.set-up: main={main}"
                          :main zettel-perspectives-main-name))

(provide 'perspectives)

;;; perspectives.el ends here
