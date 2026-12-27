;;; collect.el --- when the editor collects its garbage -*- lexical-binding: t; -*-

;;; Commentary:

;; WHY IT EXISTS.  A garbage collection holds the editor while it marks the
;; whole heap, about 65ms at 95MB, and what it costs hardly depends on how much
;; garbage there is: 23ms with 5MB of it and 28ms with 64MB, over the same
;; 104MB heap (batch Emacs, 2026-12-24).  So what a person feels is how MANY
;; there are.  On 2026-12-21 between 10:00 and 20:00 there were 3,434, one for
;; each 6MB allocated, and the editor stood still for 222 seconds.
;;
;; They were that many for two reasons.  Emacs's own limit is 800KB, or a tenth
;; of the heap.  And `gcmh-mode', which many configurations turn on, collects
;; about a second after EVERY command, whatever there is to collect, and then
;; puts that small limit back until the next command, while Zettel's roster and
;; workspace pushes go on arriving.
;;
;; THE RULE.  The limit is `zettel-workspace-collect-limit-bytes' at all times,
;; and a pause in the person's typing takes the collection early when
;; `zettel-workspace-collect-pause-bytes' have been allocated since the last
;; one, so fewer are left for the middle of a command.  A pause is looked at
;; once, when it begins: what pushes allocate in the rest of it waits for the
;; limit or the next pause.  Two policies cannot both set one limit, so
;; `gcmh-mode' is turned off whenever it comes on.  A limit already higher than
;; Zettel's is left alone.
;;
;; EVERY PAUSE LOOKS AT THE LIMIT AGAIN.  Another package may set it, and
;; Zettel's own setting may have reached only a `let' binding around the load
;; or the hook that ran it.
;;
;; `zettel-workspace-collect-manage' nil leaves all of it to the user's own
;; configuration.

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'log-site)

(defvar gcmh-mode)
(defvar gcmh-idle-timer)
(declare-function gcmh-mode "gcmh" (&optional arg))
(declare-function zettel-workspace--register-timer "core" (key timer))
(declare-function zettel-workspace-stall-culprit--allocated "stall-culprit" ())

(defcustom zettel-workspace-collect-manage t
  "Non-nil when Zettel decides when Emacs collects its garbage.
Nil, set while Emacs starts, leaves `gc-cons-threshold' and `gcmh-mode' as
the configuration sets them.  Set to nil later it stops Zettel from changing
them again, and what Zettel changed already stands until Emacs restarts."
  :type 'boolean
  :group 'zettel-workspace)

(defconst zettel-workspace-collect--central
  '(:zettel-workspace-central "the editor's garbage spans every workspace")
  "The log scope of every record of this file.")

(defconst zettel-workspace-collect-limit-bytes (* 64 1024 1024)
  "Bytes allocated since the last collection at which Emacs collects at once.")

(defconst zettel-workspace-collect-pause-bytes (* 32 1024 1024)
  "Bytes allocated since the last collection that a pause collects.")

(defconst zettel-workspace-collect-pause-seconds 2
  "Seconds without input that make a pause.")

(defvar zettel-workspace-collect--allocated-at 0
  "The bytes Emacs had allocated at the last collection.")

(defvar zettel-workspace-collect--taking-over nil
  "Non-nil while Zettel turns `gcmh-mode' off, whose hook would come back here.")

(defun zettel-workspace-collect--collected ()
  "Note that a collection has just ended."
  (setq zettel-workspace-collect--allocated-at (zettel-workspace-stall-culprit--allocated)))

(defun zettel-workspace-collect--turn-gcmh-off ()
  "Turn `gcmh-mode' off when it is on; answer whether it was.
The mode forgets its pending timer without cancelling it, and that timer
would put the small limit back."
  (when (bound-and-true-p gcmh-mode)
    (when (timerp (bound-and-true-p gcmh-idle-timer))
      (cancel-timer gcmh-idle-timer))
    (let ((zettel-workspace-collect--taking-over t))
      (gcmh-mode -1))
    t))

(defun zettel-workspace-collect-take-over ()
  "Put Zettel's limit in force, unless the user's configuration keeps its own.
Run when this file loads, at the end of startup, by when a configuration has
set its own limit, whenever `gcmh-mode' is turned on or off, and at each
pause."
  (when (and zettel-workspace-collect-manage
             (not zettel-workspace-collect--taking-over))
    (let* ((was gc-cons-threshold)
           (gcmh (zettel-workspace-collect--turn-gcmh-off)))
      ;; Read again: turning the mode off puts the small limit in force.
      (when (< gc-cons-threshold zettel-workspace-collect-limit-bytes)
        (setq gc-cons-threshold zettel-workspace-collect-limit-bytes))
      (when (or gcmh (/= was gc-cons-threshold))
        (zettel-workspace--info zettel-workspace-collect--central
                          "elisp.collect.taken-over was={was} limit={limit} gcmh={gcmh}"
                          :was was :limit gc-cons-threshold :gcmh (if gcmh "turned-off" "off"))))))

(defun zettel-workspace-collect--on-pause ()
  "Hold the limit in force, and collect when enough was allocated since the last."
  (when zettel-workspace-collect-manage
    (zettel-workspace-collect-take-over)
    (let ((allocated (- (zettel-workspace-stall-culprit--allocated)
                        zettel-workspace-collect--allocated-at)))
      (when (>= allocated zettel-workspace-collect-pause-bytes)
        (let* ((started (float-time))
               (collected (garbage-collect)))
          ;; HERE TOO, not by the hook alone: Emacs drops a hook function that
          ;; ever signalled, and runs none for a collection that is inhibited.
          ;; Every later pause would then collect, or warn.
          (zettel-workspace-collect--collected)
          (if collected
              (zettel-workspace--log zettel-workspace-collect--central
                               "elisp.collect.paused allocated-mb={allocated_mb} ms={ms}"
                               :allocated_mb (/ allocated 1048576)
                               :ms (round (* 1000 (- (float-time) started))))
            (zettel-workspace--warn zettel-workspace-collect--central
                              "elisp.collect.inhibited allocated-mb={allocated_mb}: the pause's collection did not run"
                              :allocated_mb (/ allocated 1048576))))))))

(defun zettel-workspace-collect-install ()
  "Take the collections over and watch for pauses.
A reload installs it again, so every step replaces what an earlier one left."
  (add-hook 'post-gc-hook #'zettel-workspace-collect--collected)
  (add-hook 'gcmh-mode-hook #'zettel-workspace-collect-take-over)
  (add-hook 'emacs-startup-hook #'zettel-workspace-collect-take-over 90)
  (zettel-workspace-collect--collected)
  (zettel-workspace--register-timer
   :collect-on-pause
   (run-with-idle-timer zettel-workspace-collect-pause-seconds t
                        #'zettel-workspace-collect--on-pause))
  (zettel-workspace-collect-take-over))

(unless noninteractive
  (zettel-workspace-collect-install))

(provide 'collect)
;;; collect.el ends here
