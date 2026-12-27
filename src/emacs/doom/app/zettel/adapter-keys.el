;;; app/zettel/adapter-keys.el --- Zettel's keys under Doom's leader -*- lexical-binding: t; -*-

;;; Code:

(defvar doom-leader-key)
(defvar zettel-keys-leader-key)
(defvar zettel-keys-leader-map-variable)
(defvar zettel-workspace-input-mode-map)
(defvar zettel-workspace-magit-quit-function)

(declare-function +magit/quit-all "ext:magit" ())
(declare-function zettel-workspace-input-control-return "input" ())
(declare-function zettel-workspace-send-with-prefix "input" ())

(defun +zettel-set-keys ()
  "Put Zettel's leader keys under Doom's leader.  Run before Zettel loads."
  (setq zettel-keys-leader-map-variable 'doom-leader-map
        zettel-keys-leader-key doom-leader-key
        zettel-workspace-magit-quit-function #'+magit/quit-all))

(defun +zettel-set-composer-keys ()
  "Give Doom's own newline commands Zettel's meaning in the composer.
Run once Zettel has loaded."
  (define-key zettel-workspace-input-mode-map [remap +default/newline-below]
              #'zettel-workspace-input-control-return)
  (define-key zettel-workspace-input-mode-map [remap +default/newline-above]
              #'zettel-workspace-send-with-prefix))

(provide 'adapter-keys)

;;; adapter-keys.el ends here
