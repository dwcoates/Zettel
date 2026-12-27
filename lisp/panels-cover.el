;;; panels-cover.el --- Bring the panels back when what covered them is quit -*- lexical-binding: t; -*-

;;; Commentary:

;; Opening dired, magit, a file or any other buffer over a workspace's
;; panels takes the panels off the frame.  Quitting it brings them all back:
;; the view, the composer and the sidebar.
;;
;; A COVER is the record that this is owed.  It is a workspace's
;; `:panels-cover', a plist of:
;;
;;   :frame    the frame the panels stood on
;;   :buffers  every buffer shown on that frame since, less those quit
;;
;; It begins only where the panels were up as something else took their place
;; (`zettel-workspace--panels-cover-begin', called by close-panels-on-open.el
;; and magit.el), so quitting a buffer opened with the panels closed brings
;; nothing back.  It ends when the panels are mounted again, whoever mounts
;; them, and when the user closes them.
;;
;; WHAT EMACS SHOWS IN A QUIT BUFFER'S PLACE IS NOT READ AS A CHOICE.  Emacs
;; picks it from the window's history: the layout under the panels, or some
;; older buffer.  So the panels come back unless the frame still shows a
;; buffer of the cover, one the user opened after leaving the panels and has
;; not quit.  Quitting a magit log opened from magit status lands on the
;; status, and quitting the status brings the panels back.
;;
;; THE CHECK RUNS ONCE THE COMMAND IS OVER, never inside the quit: magit
;; restores a saved window configuration after its `quit-window', and a commit
;; message is killed before the windows it covered are put back.  It runs on
;; `post-command-hook', ahead of the redisplay, so the layout under the panels
;; is never drawn; a timer covers a buffer killed outside any command.

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'log-site)
(require 'seq)

;; Cross-file forward declarations.  These sources load in the dependency
;; order loader.el establishes and resolve each other's calls at call time,
;; so the declarations below exist for the byte-compiler alone.
(declare-function zettel-perspectives-fallback-buffer "perspectives")
(declare-function zettel-workspace--agent-panel-buffer-p "core")
(declare-function zettel-workspace--frontend-dispatch-show "frontends")
(declare-function zettel-workspace--note-panels-shown "panels")
(declare-function zettel-workspace--panels-visible-p "panels")
(declare-function zettel-workspace--ws-current-name "workspace")
(declare-function zettel-workspace--ws-get "workspace")
(declare-function zettel-workspace--ws-put "workspace")

(defvar zettel-workspace--panels-cover-quitting nil
  "Non-nil while a quit, bury or kill runs.
What Emacs then puts in the window is its own pick, so it joins no cover.")

(defvar zettel-workspace--panels-cover-due nil
  "The workspace whose cover a quit left to be settled, or nil.")

(defvar zettel-workspace--panels-cover-timer nil
  "The timer that settles a cover when no command does, or nil.")

(defun zettel-workspace--panels-cover-begin (ws)
  "Record that something is about to take the place of WS's standing panels."
  (zettel-workspace--ws-put ws :panels-cover (list :frame (selected-frame) :buffers nil))
  (zettel-workspace--info ws "elisp.panels.cover-begun ws={ws} command={command}"
                    :ws ws :command (prin1-to-string this-command)))

(defun zettel-workspace--panels-cover-end (ws)
  "Forget WS's cover: its panels are mounted, or the user closed them."
  (when (zettel-workspace--ws-get ws :panels-cover)
    (zettel-workspace--ws-put ws :panels-cover nil)
    (zettel-workspace--log ws "panels-cover: ended ws={ws}" :ws ws)))

(defun zettel-workspace--panels-cover-window-p (window cover)
  "Return non-nil when WINDOW is a main-area window of COVER's frame."
  (and (window-live-p window)
       (eq (window-frame window) (plist-get cover :frame))
       (not (window-minibuffer-p window))
       (not (window-parameter window 'window-side))))

(defun zettel-workspace--panels-cover-note-shown (window buffer-or-name &rest _)
  "Add BUFFER-OR-NAME, about to be shown in WINDOW, to the current cover.
A `:before' advice on `set-window-buffer', which every display path ends in.
A panel is no cover, and neither is the buffer a window falls back to."
  (unless zettel-workspace--panels-cover-quitting
    (when-let* ((ws (zettel-workspace--ws-current-name))
                (cover (zettel-workspace--ws-get ws :panels-cover))
                (buffer (get-buffer buffer-or-name)))
      (when (and (not (memq buffer (plist-get cover :buffers)))
                 (zettel-workspace--panels-cover-window-p (or window (selected-window)) cover)
                 (not (zettel-workspace--agent-panel-buffer-p buffer))
                 (not (eq buffer (zettel-perspectives-fallback-buffer))))
        (zettel-workspace--ws-put
         ws :panels-cover
         (list :frame (plist-get cover :frame)
               :buffers (cons buffer (plist-get cover :buffers))))))))

(defun zettel-workspace--panels-cover-note-quit (buffer window)
  "Take BUFFER, being quit, out of the current cover.
WINDOW is the window it leaves, or nil when it is on no window.  A cover
that loses a main-area window's buffer is due to be settled."
  (when-let* ((ws (zettel-workspace--ws-current-name))
              (cover (zettel-workspace--ws-get ws :panels-cover)))
    (zettel-workspace--ws-put
     ws :panels-cover
     (list :frame (plist-get cover :frame)
           :buffers (remq buffer (plist-get cover :buffers))))
    (when (zettel-workspace--panels-cover-window-p window cover)
      (setq zettel-workspace--panels-cover-due ws)
      (add-hook 'post-command-hook #'zettel-workspace--panels-cover-settle)
      (unless zettel-workspace--panels-cover-timer
        (setq zettel-workspace--panels-cover-timer
              (run-at-time 0 nil #'zettel-workspace--panels-cover-settle))))))

(defun zettel-workspace--panels-cover-standing (cover)
  "Return a buffer of COVER still on its frame's main area, or nil."
  (seq-some (lambda (window)
              (and (zettel-workspace--panels-cover-window-p window cover)
                   (car (memq (window-buffer window) (plist-get cover :buffers)))))
            (window-list (plist-get cover :frame) 'nomini)))

(defun zettel-workspace--panels-cover-settle ()
  "Bring back the panels of the workspace whose cover was quit.
Waits for an open minibuffer to close.  A workspace the user has left since
gets its panels on the switch back to it."
  (when (timerp zettel-workspace--panels-cover-timer)
    (cancel-timer zettel-workspace--panels-cover-timer))
  (setq zettel-workspace--panels-cover-timer nil)
  (unless (active-minibuffer-window)
    (remove-hook 'post-command-hook #'zettel-workspace--panels-cover-settle)
    (let* ((ws zettel-workspace--panels-cover-due)
           (cover (and ws (zettel-workspace--ws-get ws :panels-cover)))
           (current (and cover
                         (equal ws (zettel-workspace--ws-current-name))
                         (eq (selected-frame) (plist-get cover :frame))))
           (standing (and current (zettel-workspace--panels-cover-standing cover))))
      (setq zettel-workspace--panels-cover-due nil)
      (when cover
        (zettel-workspace--info ws "elisp.panels.cover-quit ws={ws} outcome={outcome} standing={standing}"
                          :ws ws
                          :outcome (cond ((not current) "on-return")
                                         (standing "still-covered")
                                         (t "panels-restored"))
                          :standing (and standing (buffer-name standing)))
        (cond
         ((not current)
          (zettel-workspace--panels-cover-end ws)
          (zettel-workspace--note-panels-shown ws))
         (standing nil)
         (t
          (zettel-workspace--panels-cover-end ws)
          (unless (zettel-workspace--panels-visible-p)
            (zettel-workspace--frontend-dispatch-show ws))))))))

;;;; ---- The ways a buffer is quit ----------------------------------------

(defun zettel-workspace--panels-cover-around-quit (fn &optional window &rest args)
  "Call FN, `quit-restore-window', with WINDOW and ARGS, noting the quit."
  (let ((quit (or window (selected-window))))
    (when (window-live-p quit)
      (zettel-workspace--panels-cover-note-quit (window-buffer quit) quit)))
  (let ((zettel-workspace--panels-cover-quitting t))
    (apply fn window args)))

(defun zettel-workspace--panels-cover-around-bury (fn &optional buffer-or-name)
  "Call FN, `bury-buffer', with BUFFER-OR-NAME, noting the quit.
Only a bury that names no buffer takes the current one off its window."
  (when (and (null buffer-or-name) (eq (current-buffer) (window-buffer)))
    (zettel-workspace--panels-cover-note-quit (current-buffer) (selected-window)))
  (let ((zettel-workspace--panels-cover-quitting t))
    (funcall fn buffer-or-name)))

(defun zettel-workspace--panels-cover-around-kill (fn &optional buffer-or-name)
  "Call FN, `replace-buffer-in-windows', with BUFFER-OR-NAME, noting the quit.
Every `kill-buffer' ends in it."
  (when-let* ((buffer (get-buffer (or buffer-or-name (current-buffer)))))
    (zettel-workspace--panels-cover-note-quit buffer (get-buffer-window buffer)))
  (let ((zettel-workspace--panels-cover-quitting t))
    (funcall fn buffer-or-name)))

(advice-add 'set-window-buffer :before #'zettel-workspace--panels-cover-note-shown)
(advice-add 'quit-restore-window :around #'zettel-workspace--panels-cover-around-quit)
(advice-add 'bury-buffer :around #'zettel-workspace--panels-cover-around-bury)
(advice-add 'replace-buffer-in-windows :around #'zettel-workspace--panels-cover-around-kill)

(provide 'panels-cover)

;;; panels-cover.el ends here
