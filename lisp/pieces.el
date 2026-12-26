;;; pieces.el --- a workspace's owed work, done in short turns -*- lexical-binding: t; -*-

;;; Commentary:

;; A ROSTER PUSH IS READ ON THE COMMAND LOOP, so whatever its filter does is
;; time the editor does not answer keys.  A tab's birth used to do all of its
;; work there: its registry entry, its perspective, its host stream, and then
;; its panels, its slot and its page.  Three workspaces arriving in one push
;; paid for all three in one freeze (2026-12-23: 0.36 s in one piece; of the
;; roster filter's 249 stalls in eight days half were such a walk).
;;
;; ONLY WHAT THE FRAME MUST SHOW IS DONE IN THE FILTER.  The rest is queued
;; here as PIECES, each one short job for one workspace, and run from
;; zero-delay timers: keys, redisplay and a look at the sockets
;; (`zettel-workspace--after-socket-look') come between two turns.  Their order
;; is the order they were queued in, but for the workspace the user is on or
;; has asked for, whose pieces go first.
;;
;; A SWITCH NEVER WAITS FOR A TURN: `zettel-workspace--ws-switch', the one way a
;; workspace is shown, first finishes the pieces it is owed
;; (`zettel-workspace-pieces-finish'), so the frame lands on a workspace with its
;; panels and page made, as it did when the filter made them.
;;
;; A PIECE NAMES ITS WORKSPACE BY REF ID, never by name: a workspace renamed
;; while its piece waited is found under its new name, and one closed meanwhile
;; is found under none, which the piece is told.  So no teardown has pieces to
;; take back, and no piece can act on a workspace that is gone.
;;
;; A RELOAD KEEPS THE QUEUE AND ITS TURN: no module's load cancels a timer it
;; does not arm itself, so the turn armed before the reload comes after it.

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'log-site)
(require 'deferred-quit)

(require 'cl-lib)

(declare-function zettel-workspace--now "core" ())
(declare-function zettel-workspace--after-socket-look "core" (fn))
(declare-function zettel-workspace--deferred-quit-arrived "core" (context))
(declare-function zettel-workspace--deferred-quit-arm-audit "core" (context))
(declare-function zettel-workspace--deferred-quit-hand-off "core" (context))
(declare-function zettel-workspace--register-timer "core" (key timer))
(declare-function zettel-workspace--ws-by-ref-id "workspace" (id))
(declare-function zettel-workspace--ws-current-name "workspace" ())
(declare-function zettel-workspace--ws-get "workspace" (ws key))
(declare-function zettel-workspace-host-pending-selection-ref "host" ())
(declare-function zettel-workspace-stall-culprit-cost "stall-culprit" (fn &rest args))

(defconst zettel-workspace-pieces--central
  '(:zettel-workspace-central "the pieces waiting span every workspace")
  "The log scope of a piece whose workspace is gone.")

(defconst zettel-workspace-pieces-turn-seconds 0.01
  "How long one turn goes on taking pieces before it lets the editor in.
A turn always runs one piece, however long, and takes another only while it
is younger than this: a tenth of the 0.1 s a user notices, so a run of tiny
pieces does not pay a timer and a redisplay each.")

(defvar zettel-workspace-pieces--waiting nil
  "The pieces not run yet, oldest first.
Each is a plist `(:key KEY :id ID :fn FN)' (`zettel-workspace-pieces-add').")

(defvar zettel-workspace-pieces-arm-function #'zettel-workspace-pieces--arm-timer
  "The function called, with no arguments, when pieces wait for a turn.
The timer boundary: a test runs the turn itself.")

(defun zettel-workspace-pieces--arm-timer ()
  "Arm the next turn, for as soon as the editor is idle in its command loop.
One timer stands at a time, however many pieces wait."
  (zettel-workspace--register-timer
   'zettel-workspace-pieces
   (run-at-time 0 nil #'zettel-workspace-pieces--run-turn)))

(defun zettel-workspace-pieces--same-p (piece key id)
  "Return non-nil when PIECE is the job KEY of workspace ID."
  (and (eq (plist-get piece :key) key)
       (equal (plist-get piece :id) id)))

(defun zettel-workspace-pieces-add (key id fn)
  "Queue FN, the job KEY of the workspace whose ref id is ID.
KEY is a symbol naming the job, and a job that already waits for that
workspace is not queued again.  FN is called once, in a later turn or in the
switch that shows the workspace, with the workspace's name as it is by then,
or nil when no workspace has the id any more.  A FN that signals is recorded
and the other pieces go on.

ID must be a ref id: a piece for no workspace is a caller's broken invariant,
recorded and signalled."
  (unless (and (stringp id) (not (string-empty-p id)))
    (zettel-workspace--error zettel-workspace-pieces--central
                       "elisp.pieces.no-workspace key={key} id={id}" :key key :id (prin1-to-string id))
    (error "zettel: the piece %s names no workspace (id %S)" key id))
  (unless (cl-find-if (lambda (piece) (zettel-workspace-pieces--same-p piece key id))
                      zettel-workspace-pieces--waiting)
    (setq zettel-workspace-pieces--waiting
          (append zettel-workspace-pieces--waiting (list (list :key key :id id :fn fn))))
    (funcall zettel-workspace-pieces-arm-function)))

(defun zettel-workspace-pieces--first-id ()
  "Return the ref id of the workspace whose pieces go first, or nil.
The workspace the user has asked for, else the one the frame shows."
  (plist-get (or (zettel-workspace-host-pending-selection-ref)
                 (let ((ws (zettel-workspace--ws-current-name)))
                   (and ws (zettel-workspace--ws-get ws :ref))))
             :id))

(defun zettel-workspace-pieces--oldest-of (id)
  "Return the oldest piece waiting for the workspace whose ref id is ID, or nil."
  (and id (cl-find-if (lambda (piece) (equal (plist-get piece :id) id))
                      zettel-workspace-pieces--waiting)))

(defun zettel-workspace-pieces--next ()
  "Return the piece whose turn is next, or nil when none waits.
The oldest one of the workspace that goes first, else the oldest of all."
  (or (zettel-workspace-pieces--oldest-of (zettel-workspace-pieces--first-id))
      (car zettel-workspace-pieces--waiting)))

(defun zettel-workspace-pieces--run (piece)
  "Run PIECE, already off the queue, and record what it cost.
A signal is contained and recorded at ERROR: the other pieces belong to
other workspaces and are still owed."
  (let* ((key (plist-get piece :key))
         (id (plist-get piece :id))
         (ws (zettel-workspace--ws-by-ref-id id))
         (scope (or ws zettel-workspace-pieces--central)))
    (condition-case err
        (let ((cost (cdr (zettel-workspace-stall-culprit-cost (plist-get piece :fn) ws))))
          (zettel-workspace--log scope
                           "elisp.pieces.ran key={key} ws={ws} id={id} elapsed-ms={elapsed_ms} allocated-kb={allocated_kb} waiting={waiting}"
                           :key key :ws (or ws "gone") :id id
                           :elapsed_ms (plist-get cost :elapsed-ms)
                           :allocated_kb (plist-get cost :allocated-kb)
                           :waiting (length zettel-workspace-pieces--waiting)))
      (error
       (zettel-workspace--error scope "elisp.pieces.failed key={key} ws={ws} id={id} error={error}"
                          :key key :ws (or ws "gone") :id id
                          :error (error-message-string err))))))

(defun zettel-workspace-pieces--take-and-run (find)
  "Run the piece FIND answers, off the queue; non-nil unless it answered none.
A `C-g' WAITS FOR THE PIECE TO END.  A switch runs pieces inside a command
\(`zettel-workspace-pieces-finish'), where a quit between the queue and the
piece\='s end would lose it: off the queue, nothing runs it again."
  (zettel-workspace--with-deferred-quit "a workspace's piece"
    (when-let ((piece (funcall find)))
      (setq zettel-workspace-pieces--waiting (delq piece zettel-workspace-pieces--waiting))
      (zettel-workspace-pieces--run piece)
      t)))

(defun zettel-workspace-pieces--run-turn ()
  "Look at the sockets, then take one turn (`zettel-workspace-pieces--take-turn').
A chain of turns would otherwise keep Emacs from its sockets to its end."
  (zettel-workspace--after-socket-look #'zettel-workspace-pieces--take-turn))

(defun zettel-workspace-pieces--take-turn ()
  "Run waiting pieces for one turn, then arm the next when any still wait.
The next turn is armed on every way out, so no exit strands the queue."
  (let ((until (+ (zettel-workspace--now) zettel-workspace-pieces-turn-seconds)))
    (unwind-protect
        (while (and (zettel-workspace-pieces--take-and-run #'zettel-workspace-pieces--next)
                    (< (zettel-workspace--now) until)))
      (when zettel-workspace-pieces--waiting
        (funcall zettel-workspace-pieces-arm-function)))))

(defun zettel-workspace-pieces-finish (ws)
  "Run every piece workspace WS is still owed, now, oldest first.
Called by the switch that shows WS, before it is shown.  A WS owed
nothing, or no workspace of the roster's, costs one look at the queue."
  (when zettel-workspace-pieces--waiting
    (let ((id (plist-get (zettel-workspace--ws-get ws :ref) :id)))
      (while (zettel-workspace-pieces--take-and-run
              (lambda () (zettel-workspace-pieces--oldest-of id)))))))

(provide 'pieces)
;;; pieces.el ends here
