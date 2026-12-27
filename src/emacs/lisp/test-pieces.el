;;; test-pieces.el --- ERT tests for Zettel pieces.el -*- lexical-binding: t; -*-

;;; Commentary:

;; Run through `zettel test run -ert src/emacs/lisp/test-pieces.el'.
;;
;; The timer boundary (`zettel-workspace-pieces-arm-function') is stubbed: a
;; test runs each turn itself, on a clock it steps.

;;; Code:

(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

(defvar zettel-workspace-test-pieces--ran nil "Every piece run, as (KEY WS), oldest first.")
(defvar zettel-workspace-test-pieces--armed 0 "How often a turn was armed.")
(defvar zettel-workspace-test-pieces--step 0.0 "How long each piece takes on the stubbed clock.")

(defmacro zettel-workspace-test-pieces--with (&rest body)
  "Run BODY with workspaces a, b and c registered under the ids id-a, id-b, id-c.
No turn runs but the ones BODY runs."
  (declare (indent 0))
  `(zettel-workspace-test--with-clean-state
     (let ((zettel-workspace-test-pieces--ran nil)
           (zettel-workspace-test-pieces--armed 0)
           (zettel-workspace-test-pieces--step 0.0)
           (zettel-workspace-pieces-arm-function
            (lambda () (cl-incf zettel-workspace-test-pieces--armed))))
       (dolist (ws '("a" "b" "c"))
         (zettel-workspace--ws-put ws :ref (list :id (concat "id-" ws))))
       (zettel-workspace-test--with-clock 100.0
         (cl-letf (((symbol-function 'zettel-workspace--ws-current-name) #'ignore)
                   ((symbol-function 'zettel-workspace-host-pending-selection-ref) #'ignore))
           ,@body)))))

(defun zettel-workspace-test-pieces--add (key ws)
  "Queue a piece KEY of workspace WS that records its run and takes the step."
  (zettel-workspace-pieces-add
   key (concat "id-" ws)
   (lambda (name)
     (setq zettel-workspace-test--clock
           (+ zettel-workspace-test--clock zettel-workspace-test-pieces--step))
     (setq zettel-workspace-test-pieces--ran
           (append zettel-workspace-test-pieces--ran (list (list key name)))))))

(ert-deftest zettel-workspace-test-pieces-adding-runs-nothing-and-arms-a-turn ()
  "A piece waits for its turn: adding it only arms one."
  (zettel-workspace-test-pieces--with
    ;; Act
    (zettel-workspace-test-pieces--add 'panels "a")
    ;; Assert
    (should (equal (list zettel-workspace-test-pieces--ran zettel-workspace-test-pieces--armed) '(nil 1)))))

(ert-deftest zettel-workspace-test-pieces-run-in-the-order-they-were-queued ()
  "Pieces of workspaces nobody is on run oldest first."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-test-pieces--add 'panels "b")
    (zettel-workspace-test-pieces--add 'page "b")
    (zettel-workspace-test-pieces--add 'panels "a")
    ;; Act
    (zettel-workspace-pieces--run-turn)
    ;; Assert
    (should (equal zettel-workspace-test-pieces--ran '((panels "b") (page "b") (panels "a"))))))

(ert-deftest zettel-workspace-test-pieces-a-job-already-waiting-is-not-queued-twice ()
  "The same job of the same workspace waits once."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-test-pieces--add 'page "a")
    (zettel-workspace-test-pieces--add 'page "a")
    ;; Act
    (zettel-workspace-pieces--run-turn)
    ;; Assert
    (should (equal zettel-workspace-test-pieces--ran '((page "a"))))))

(ert-deftest zettel-workspace-test-pieces-a-job-that-ran-may-be-queued-again ()
  "Only a WAITING job is a duplicate: one already run is owed anew."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-test-pieces--add 'page "a")
    (zettel-workspace-pieces--run-turn)
    ;; Act
    (zettel-workspace-test-pieces--add 'page "a")
    (zettel-workspace-pieces--run-turn)
    ;; Assert
    (should (equal zettel-workspace-test-pieces--ran '((page "a") (page "a"))))))

(ert-deftest zettel-workspace-test-pieces-the-shown-workspace-goes-first ()
  "The pieces of the workspace the frame shows run before older ones."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-test-pieces--add 'panels "a")
    (zettel-workspace-test-pieces--add 'panels "b")
    (cl-letf (((symbol-function 'zettel-workspace--ws-current-name) (lambda () "b")))
      ;; Act
      (zettel-workspace-pieces--run-turn))
    ;; Assert
    (should (equal zettel-workspace-test-pieces--ran '((panels "b") (panels "a"))))))

(ert-deftest zettel-workspace-test-pieces-the-requested-workspace-goes-before-the-shown-one ()
  "A selection asked for and not yet answered is what the user is waiting on."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-test-pieces--add 'panels "a")
    (zettel-workspace-test-pieces--add 'panels "b")
    (zettel-workspace-test-pieces--add 'panels "c")
    (cl-letf (((symbol-function 'zettel-workspace--ws-current-name) (lambda () "b"))
              ((symbol-function 'zettel-workspace-host-pending-selection-ref) (lambda () '(:id "id-c"))))
      ;; Act
      (zettel-workspace-pieces--run-turn))
    ;; Assert
    (should (equal (car zettel-workspace-test-pieces--ran) '(panels "c")))))

(ert-deftest zettel-workspace-test-pieces-a-turn-ends-once-its-time-is-used ()
  "A turn that used its time takes no other piece and arms the next turn."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-test-pieces--add 'panels "a")
    (zettel-workspace-test-pieces--add 'panels "b")
    (setq zettel-workspace-test-pieces--step 0.02
          zettel-workspace-test-pieces--armed 0)
    ;; Act
    (zettel-workspace-pieces--run-turn)
    ;; Assert
    (should (equal (list zettel-workspace-test-pieces--ran zettel-workspace-test-pieces--armed)
                   '(((panels "a")) 1)))))

(ert-deftest zettel-workspace-test-pieces-a-turn-that-emptied-the-queue-arms-nothing ()
  "No turn is armed when nothing waits."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-test-pieces--add 'panels "a")
    (setq zettel-workspace-test-pieces--armed 0)
    ;; Act
    (zettel-workspace-pieces--run-turn)
    ;; Assert
    (should (= zettel-workspace-test-pieces--armed 0))))

(ert-deftest zettel-workspace-test-pieces-a-failing-piece-is-recorded-and-the-rest-run ()
  "One workspace's failure is an ERROR record and costs the others nothing."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (let ((errors nil))
      (zettel-workspace-pieces-add 'page "id-a" (lambda (_ws) (error "no page")))
      (zettel-workspace-test-pieces--add 'page "b")
      (cl-letf (((symbol-function 'zettel-workspace--emit-error) (zettel-workspace-test--record-into errors)))
        ;; Act
        (zettel-workspace-pieces--run-turn))
      ;; Assert
      (should (equal (list errors zettel-workspace-test-pieces--ran)
                     '(("elisp.pieces.failed key=page ws=a id=id-a error=no page") ((page "b"))))))))

(ert-deftest zettel-workspace-test-pieces-a-turn-left-by-a-throw-arms-the-next ()
  "A piece that leaves by a throw strands no piece behind it."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-pieces-add 'page "id-a" (lambda (_ws) (throw 'out nil)))
    (zettel-workspace-test-pieces--add 'page "b")
    (setq zettel-workspace-test-pieces--armed 0)
    ;; Act
    (catch 'out (zettel-workspace-pieces--run-turn))
    ;; Assert
    (should (= zettel-workspace-test-pieces--armed 1))))

(ert-deftest zettel-workspace-test-pieces-a-renamed-workspaces-piece-gets-its-new-name ()
  "A piece finds its workspace by id, under the name it has by then."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-test-pieces--add 'page "a")
    (remhash "a" zettel-workspace--workspaces)
    (zettel-workspace--ws-put "renamed" :ref '(:id "id-a"))
    ;; Act
    (zettel-workspace-pieces--run-turn)
    ;; Assert
    (should (equal zettel-workspace-test-pieces--ran '((page "renamed"))))))

(ert-deftest zettel-workspace-test-pieces-a-gone-workspaces-piece-is-told-so ()
  "A piece whose workspace closed meanwhile runs with nil."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-test-pieces--add 'page "a")
    (remhash "a" zettel-workspace--workspaces)
    ;; Act
    (zettel-workspace-pieces--run-turn)
    ;; Assert
    (should (equal zettel-workspace-test-pieces--ran '((page nil))))))

(ert-deftest zettel-workspace-test-pieces-a-piece-for-no-workspace-is-refused ()
  "A piece with no ref id is a broken invariant: recorded, signalled, unqueued."
  (zettel-workspace-test-pieces--with
    (let ((errors nil))
      (cl-letf (((symbol-function 'zettel-workspace--emit-error) (zettel-workspace-test--record-into errors)))
        ;; Act
        (should-error (zettel-workspace-pieces-add 'page nil #'ignore)))
      ;; Assert
      (should (equal (list errors zettel-workspace-pieces--waiting)
                     '(("elisp.pieces.no-workspace key=page id=nil") nil))))))

(ert-deftest zettel-workspace-test-pieces-a-run-piece-records-what-it-cost ()
  "Each piece run is a DEBUG record naming its job, its workspace and its cost."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (let ((records nil))
      (setq zettel-workspace-test-pieces--step 0.02)
      (zettel-workspace-test-pieces--add 'page "a")
      (cl-letf (((symbol-function 'zettel-workspace--emit-log) (zettel-workspace-test--record-into records)))
        ;; Act
        (zettel-workspace-pieces--run-turn))
      ;; Assert
      (should (seq-some (lambda (text)
                          (string-match-p "\\`elisp\\.pieces\\.ran key=page ws=a id=id-a elapsed-ms=20\\.0 allocated-kb=[0-9]+ waiting=0\\'"
                                          text))
                        records)))))

(ert-deftest zettel-workspace-test-pieces-finishing-runs-only-that-workspaces-pieces ()
  "Finishing a workspace runs its pieces, oldest first, and leaves the others."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-test-pieces--add 'panels "a")
    (zettel-workspace-test-pieces--add 'panels "b")
    (zettel-workspace-test-pieces--add 'page "b")
    ;; Act
    (zettel-workspace-pieces-finish "b")
    ;; Assert
    (should (equal (list zettel-workspace-test-pieces--ran
                         (mapcar (lambda (piece) (plist-get piece :id)) zettel-workspace-pieces--waiting))
                   '(((panels "b") (page "b")) ("id-a"))))))

(ert-deftest zettel-workspace-test-pieces-a-finished-piece-does-not-run-again-in-its-turn ()
  "A piece the switch ran is off the queue, so the turn armed for it does nothing."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-test-pieces--add 'page "a")
    (zettel-workspace-pieces-finish "a")
    ;; Act
    (zettel-workspace-pieces--run-turn)
    ;; Assert
    (should (equal zettel-workspace-test-pieces--ran '((page "a"))))))

(ert-deftest zettel-workspace-test-pieces-finishing-a-workspace-with-no-ref-runs-nothing ()
  "A perspective the roster knows nothing of is owed nothing."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-test-pieces--add 'page "a")
    ;; Act
    (zettel-workspace-pieces-finish "main")
    ;; Assert
    (should-not zettel-workspace-test-pieces--ran)))

(ert-deftest zettel-workspace-test-pieces-a-switchs-piece-runs-with-quitting-inhibited ()
  "A switch runs its pieces inside a command, where a `C-g' must not cut one."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-pieces-add 'page "id-a"
                           (lambda (_ws) (push inhibit-quit zettel-workspace-test-pieces--ran)))
    ;; Act
    (let ((inhibit-quit nil))
      (zettel-workspace-pieces-finish "a"))
    ;; Assert
    (should (equal zettel-workspace-test-pieces--ran '(t)))))

(ert-deftest zettel-workspace-test-pieces-a-quit-in-a-piece-is-handed-on ()
  "A `C-g' that arrived while a piece ran is still pending once it ended."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-pieces-add 'page "id-a" (lambda (_ws) (setq quit-flag t)))
    ;; Act / Assert
    (should (zettel-workspace-test--quit-deferred-p (zettel-workspace-pieces-finish "a")))))

(ert-deftest zettel-workspace-test-pieces-a-reload-leaves-the-armed-turn-alone ()
  "Loading the file again keeps what waits, under the turn already armed."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-test-pieces--add 'page "a")
    ;; Act
    (load (symbol-file 'zettel-workspace-pieces-add 'defun) nil t t)
    ;; Assert
    (should (equal (list zettel-workspace-test-pieces--armed (length zettel-workspace-pieces--waiting))
                   '(1 1)))))

(ert-deftest zettel-workspace-test-pieces-a-turn-looks-at-the-sockets-first ()
  "No run of turns keeps Emacs from its sockets: each one looks, then runs."
  (zettel-workspace-test-pieces--with
    ;; Arrange
    (zettel-workspace-test-pieces--add 'panels "a")
    (let ((ran-before-look 'no-look))
      (cl-letf (((symbol-function 'accept-process-output)
                 (lambda (&rest _) (setq ran-before-look zettel-workspace-test-pieces--ran))))
        ;; Act
        (zettel-workspace-pieces--run-turn))
      ;; Assert
      (should (equal (list ran-before-look zettel-workspace-test-pieces--ran)
                     '(nil ((panels "a"))))))))

(ert-deftest zettel-workspace-test-pieces-the-turn-is-a-registered-zero-delay-timer ()
  "The turn comes at once after the editor's input, under one registry key."
  (zettel-workspace-test--with-clean-state
    ;; Arrange
    (let ((asked nil) (registered nil))
      (cl-letf (((symbol-function 'run-at-time) (lambda (&rest args) (setq asked args) 'a-timer))
                ((symbol-function 'zettel-workspace--register-timer)
                 (lambda (key timer) (setq registered (list key timer)))))
        ;; Act
        (zettel-workspace-pieces--arm-timer))
      ;; Assert
      (should (equal (list asked registered)
                     '((0 nil zettel-workspace-pieces--run-turn) (zettel-workspace-pieces a-timer)))))))

(provide 'test-pieces)
;;; test-pieces.el ends here
