;;; keys.el --- where Zettel's keys are bound -*- lexical-binding: t; -*-

;;; Commentary:

;; Two ways to bind a key, for every file that has one.
;;
;; `zettel-keys-leader' takes a table of keys under the LEADER, the one key
;; that opens Zettel's commands.  They are bound in the keymap the variable
;; `zettel-keys-leader-map-variable' names: Zettel's own by default, opened by
;; `zettel-keys-leader-key', or a leader map the configuration already has.
;; Each binding carries its description, `(DESCRIPTION . COMMAND)', which
;; Emacs and which-key both read.
;;
;; `zettel-keys-in-states' binds a key of one of Zettel's own keymaps in Evil's
;; states, once Evil is there.  Without Evil only the keymap's plain bindings
;; exist, so a key bound in both normal and insert state is bound plainly too.

;;; Code:

(require 'cl-lib)

(declare-function evil-define-key* "ext:evil-core" (state keymap key def &rest bindings))

(defvar zettel-leader-map (make-sparse-keymap)
  "Zettel's own leader keymap.")

(defvar zettel-keys-leader-map-variable 'zettel-leader-map
  "The variable holding the keymap Zettel's leader keys are bound in.
Set before Zettel loads, to add them to a leader the configuration has.")

(defvar zettel-keys-leader-key "C-c z"
  "The key that opens the leader keymap, as `kbd' reads it.")

(defvar zettel-keys-leader-state-key nil
  "The key that opens the leader keymap in Evil's command states, or nil.")

(defun zettel-keys-leader-map ()
  "Return the keymap Zettel's leader keys are bound in."
  (symbol-value zettel-keys-leader-map-variable))

(defun zettel-keys-leader-keys ()
  "Return the key to press for the leader, as `kbd' reads it."
  (or zettel-keys-leader-state-key zettel-keys-leader-key))

(defun zettel-keys--name-prefix (map keys name)
  "Make KEYS a prefix called NAME in MAP, keeping what it already opens."
  (let ((under (lookup-key map keys)))
    (define-key map keys (cons name (if (keymapp under) under (make-sparse-keymap))))))

(defun zettel-keys-leader (table)
  "Bind TABLE under the leader.
Each entry is (KEYS DESCRIPTION COMMAND), or (KEYS NAME) to name the prefix
KEYS, which comes before the keys under it.  KEYS is what `kbd' reads."
  (let ((map (zettel-keys-leader-map)))
    (dolist (entry table)
      (pcase entry
        (`(,keys ,name) (zettel-keys--name-prefix map (kbd keys) name))
        (`(,keys ,description ,command)
         (cl-assert (symbolp command) nil "zettel-keys-leader: %s names no command: %S" keys command)
         (define-key map (kbd keys) (cons description command)))
        (_ (error "zettel-keys-leader: not an entry: %S" entry))))))

(defun zettel-keys-in-states (map states keys command)
  "Bind KEYS to COMMAND in the keymap MAP, in each of Evil's STATES.
KEYS is what `kbd' reads.  Bound plainly too when STATES holds both normal
and insert, so the key works where Evil is absent or in its Emacs state."
  (when (and (memq 'normal states) (memq 'insert states))
    (define-key map (kbd keys) command))
  (with-eval-after-load 'evil
    (evil-define-key* states map (kbd keys) command)))

;;;; ---- Opening Zettel's own leader -------------------------------------

(defvar zettel-keys-leader-mode-map (make-sparse-keymap)
  "Keymap of `zettel-keys-leader-mode', which opens Zettel's leader keymap.")

(define-minor-mode zettel-keys-leader-mode
  "Open Zettel's leader keymap with its key, everywhere."
  :global t
  :lighter nil
  :group 'zettel-workspace
  :keymap zettel-keys-leader-mode-map)

(defun zettel-keys-open-leader ()
  "Make the leader's keys open it, when the leader is Zettel's own."
  (when (eq zettel-keys-leader-map-variable 'zettel-leader-map)
    (define-key zettel-keys-leader-mode-map (kbd zettel-keys-leader-key)
                (cons "Zettel" zettel-leader-map))
    (when zettel-keys-leader-state-key
      (with-eval-after-load 'evil
        (evil-define-key* '(normal visual motion) zettel-keys-leader-mode-map
          (kbd zettel-keys-leader-state-key) zettel-leader-map)))
    (zettel-keys-leader-mode 1)))

(provide 'keys)

;;; keys.el ends here
