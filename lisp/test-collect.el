;;; test-collect.el --- ERT tests for Zettel collect.el -*- lexical-binding: t; -*-

;;; Commentary:

;; Run with:
;;   zettel test run -ert lisp/test-collect.el

;;; Code:

(load (expand-file-name "test-helpers.el" (file-name-directory
                                            (or load-file-name buffer-file-name)))
      nil t)

(defvar gcmh-mode)
(defvar gcmh-idle-timer)
(defvar gcmh-mode-hook)

(defvar zettel-workspace-test-collect--records nil
  "Every record written, newest first, as (LEVEL . TEXT).")

(defvar zettel-workspace-test-collect--allocated 0
  "The bytes Emacs has allocated, as the stubbed counter tells it.")

(defvar zettel-workspace-test-collect--collections 0
  "How many collections were asked for.")

(defvar zettel-workspace-test-collect--timers nil
  "Every idle timer armed, newest first, as (SECONDS REPEAT FUNCTION).")

(defvar zettel-workspace-test-collect--registered nil
  "The key of every timer handed to the timer registry, newest first.")

(defvar zettel-workspace-test-collect--inhibited nil
  "Non-nil when Emacs runs no collection it is asked for.")

(defconst zettel-workspace-test-collect--small 800000
  "The limit Emacs starts with, and the one gcmh puts back.")

(defmacro zettel-workspace-test-collect--with (&rest body)
  "Run BODY with the limit, the counter, the collector and gcmh all stubbed.
The stubbed `gcmh-mode' does what the package does: turned off it puts the
small limit back and forgets its pending timer without cancelling it, and
either way it runs its hook."
  (declare (indent 0))
  `(let ((gc-cons-threshold zettel-workspace-test-collect--small)
         (gcmh-mode nil)
         (gcmh-idle-timer nil)
         (gcmh-mode-hook nil)
         (post-gc-hook nil)
         (emacs-startup-hook nil)
         (zettel-workspace-collect-manage t)
         (zettel-workspace-collect--allocated-at 0)
         (zettel-workspace-test-collect--records nil)
         (zettel-workspace-test-collect--allocated 0)
         (zettel-workspace-test-collect--collections 0)
         (zettel-workspace-test-collect--timers nil)
         (zettel-workspace-test-collect--registered nil)
         (zettel-workspace-test-collect--inhibited nil))
     (cl-letf (((symbol-function 'gcmh-mode)
                (lambda (&optional arg)
                  (setq gcmh-mode (not (and (numberp arg) (< arg 1))))
                  (setq gc-cons-threshold
                        (if gcmh-mode zettel-workspace-collect-limit-bytes
                          zettel-workspace-test-collect--small))
                  (unless gcmh-mode (setq gcmh-idle-timer nil))
                  (run-hooks 'gcmh-mode-hook)))
               ((symbol-function 'zettel-workspace-stall-culprit--allocated)
                (lambda () zettel-workspace-test-collect--allocated))
               ((symbol-function 'garbage-collect)
                (lambda ()
                  (cl-incf zettel-workspace-test-collect--collections)
                  (unless zettel-workspace-test-collect--inhibited
                    (run-hooks 'post-gc-hook)
                    '((conses 16 1 0)))))
               ((symbol-function 'run-with-idle-timer)
                (lambda (seconds repeat function &rest _args)
                  (push (list seconds repeat function) zettel-workspace-test-collect--timers)
                  (timer-create)))
               ((symbol-function 'zettel-workspace--register-timer)
                (lambda (key timer)
                  (push key zettel-workspace-test-collect--registered)
                  timer))
               ((symbol-function 'zettel-workspace--emit-log)
                (zettel-workspace-test--record-leveled-into zettel-workspace-test-collect--records 'log))
               ((symbol-function 'zettel-workspace--emit-info)
                (zettel-workspace-test--record-leveled-into zettel-workspace-test-collect--records 'info))
               ((symbol-function 'zettel-workspace--emit-warn)
                (zettel-workspace-test--record-leveled-into zettel-workspace-test-collect--records 'warn)))
       ,@body)))

(defun zettel-workspace-test-collect--logged-p (level text)
  "Non-nil when a record of LEVEL begins with TEXT."
  (cl-some (lambda (record) (and (eq (car record) level) (string-prefix-p text (cdr record))))
           zettel-workspace-test-collect--records))

;;; The limit

(ert-deftest zettel-workspace-test-collect-raises-a-small-limit ()
  "Emacs's own limit is raised, and the change recorded."
  (zettel-workspace-test-collect--with
    ;; Act
    (zettel-workspace-collect-install)
    ;; Assert
    (should (= gc-cons-threshold zettel-workspace-collect-limit-bytes))
    (should (zettel-workspace-test-collect--logged-p
             'info "elisp.collect.taken-over was=800000 limit=67108864 gcmh=off"))))

(ert-deftest zettel-workspace-test-collect-leaves-a-higher-limit-alone ()
  "A startup that holds collections off, or a user's higher limit, stands."
  (zettel-workspace-test-collect--with
    ;; Arrange
    (setq gc-cons-threshold most-positive-fixnum)
    ;; Act
    (zettel-workspace-collect-install)
    ;; Assert
    (should (= gc-cons-threshold most-positive-fixnum))
    (should-not zettel-workspace-test-collect--records)))

(ert-deftest zettel-workspace-test-collect-takes-over-at-the-end-of-startup ()
  "A limit the configuration sets while starting is raised once it is done."
  (zettel-workspace-test-collect--with
    ;; Arrange
    (setq gc-cons-threshold most-positive-fixnum)
    (zettel-workspace-collect-install)
    (setq gc-cons-threshold (* 16 1024 1024))
    ;; Act
    (run-hooks 'emacs-startup-hook)
    ;; Assert
    (should (= gc-cons-threshold zettel-workspace-collect-limit-bytes))))

;;; gcmh

(ert-deftest zettel-workspace-test-collect-turns-a-standing-gcmh-off ()
  "The mode is turned off with its pending timer, and the small limit it puts
back does not stand."
  (zettel-workspace-test-collect--with
    ;; Arrange
    (let ((cancelled nil)
          (pending (timer-create)))
      (setq gcmh-mode t
            gcmh-idle-timer pending
            gc-cons-threshold zettel-workspace-test-collect--small)
      (cl-letf (((symbol-function 'cancel-timer) (lambda (timer) (push timer cancelled))))
        ;; Act
        (zettel-workspace-collect-install))
      ;; Assert
      (should-not gcmh-mode)
      (should (equal cancelled (list pending)))
      (should (= gc-cons-threshold zettel-workspace-collect-limit-bytes))
      (should (= 1 (length zettel-workspace-test-collect--records)))
      (should (zettel-workspace-test-collect--logged-p
               'info "elisp.collect.taken-over was=800000 limit=67108864 gcmh=turned-off")))))

(ert-deftest zettel-workspace-test-collect-turns-gcmh-off-when-it-comes-on-later ()
  "A configuration that turns the mode on at its first buffer does not keep it."
  (zettel-workspace-test-collect--with
    ;; Arrange
    (zettel-workspace-collect-install)
    ;; Act
    (gcmh-mode 1)
    ;; Assert
    (should-not gcmh-mode)
    (should (= gc-cons-threshold zettel-workspace-collect-limit-bytes))))

(ert-deftest zettel-workspace-test-collect-raises-the-limit-after-gcmh-is-turned-off-by-hand ()
  "Turning the mode off puts the small limit in force, which does not stand."
  (zettel-workspace-test-collect--with
    ;; Arrange
    (zettel-workspace-collect-install)
    ;; Act
    (gcmh-mode -1)
    ;; Assert
    (should (= gc-cons-threshold zettel-workspace-collect-limit-bytes))))

;;; The user's choice

(ert-deftest zettel-workspace-test-collect-changes-nothing-when-told-not-to ()
  "With `zettel-workspace-collect-manage' nil the configuration's own stands."
  (zettel-workspace-test-collect--with
    ;; Arrange
    (setq zettel-workspace-collect-manage nil)
    (zettel-workspace-collect-install)
    ;; Act
    (gcmh-mode 1)
    (setq gc-cons-threshold zettel-workspace-test-collect--small
          zettel-workspace-test-collect--allocated (* 10 zettel-workspace-collect-pause-bytes))
    (zettel-workspace-collect-take-over)
    (zettel-workspace-collect--on-pause)
    ;; Assert
    (should gcmh-mode)
    (should (= gc-cons-threshold zettel-workspace-test-collect--small))
    (should (= 0 zettel-workspace-test-collect--collections))
    (should-not zettel-workspace-test-collect--records)))

;;; Pauses

(ert-deftest zettel-workspace-test-collect-a-pause-collects-only-what-is-worth-it ()
  "A pause collects at the bound and not a byte before it."
  (dolist (case (list (cons (1- zettel-workspace-collect-pause-bytes) 0)
                      (cons zettel-workspace-collect-pause-bytes 1)))
    (ert-info ((format "%S" case))
      (zettel-workspace-test-collect--with
        ;; Arrange
        (zettel-workspace-collect-install)
        (setq zettel-workspace-test-collect--allocated (car case))
        ;; Act
        (zettel-workspace-collect--on-pause)
        ;; Assert
        (should (= (cdr case) zettel-workspace-test-collect--collections))
        (should (eq (= 1 (cdr case))
                    (and (zettel-workspace-test-collect--logged-p
                          'log "elisp.collect.paused allocated-mb=32 ms=")
                         t)))))))

(ert-deftest zettel-workspace-test-collect-any-collection-starts-the-count-over ()
  "What was allocated before a collection, whoever asked for it, counts no more."
  (zettel-workspace-test-collect--with
    ;; Arrange
    (zettel-workspace-collect-install)
    (setq zettel-workspace-test-collect--allocated zettel-workspace-collect-pause-bytes)
    (run-hooks 'post-gc-hook)
    ;; Act
    (zettel-workspace-collect--on-pause)
    ;; Assert
    (should (= 0 zettel-workspace-test-collect--collections))))

(ert-deftest zettel-workspace-test-collect-a-pause-puts-a-lowered-limit-right ()
  "A limit lowered since, or raised only inside a `let', does not stand past the
next pause."
  (zettel-workspace-test-collect--with
    ;; Arrange: the take-over reaches only the inner binding.
    (let ((gc-cons-threshold 1000000))
      (zettel-workspace-collect-install)
      (should (= gc-cons-threshold zettel-workspace-collect-limit-bytes)))
    (should (= gc-cons-threshold zettel-workspace-test-collect--small))
    ;; Act
    (zettel-workspace-collect--on-pause)
    ;; Assert
    (should (= gc-cons-threshold zettel-workspace-collect-limit-bytes))
    (should (= 0 zettel-workspace-test-collect--collections))))

(ert-deftest zettel-workspace-test-collect-a-lost-hook-does-not-collect-at-every-pause ()
  "Emacs drops a hook function that signalled; the count still starts over."
  (zettel-workspace-test-collect--with
    ;; Arrange
    (zettel-workspace-collect-install)
    (setq post-gc-hook nil
          zettel-workspace-test-collect--allocated zettel-workspace-collect-pause-bytes)
    ;; Act
    (zettel-workspace-collect--on-pause)
    (zettel-workspace-collect--on-pause)
    ;; Assert
    (should (= 1 zettel-workspace-test-collect--collections))))

(ert-deftest zettel-workspace-test-collect-an-inhibited-collection-is-said ()
  "A collection that did not run is a warning, never recorded as one that did."
  (zettel-workspace-test-collect--with
    ;; Arrange
    (zettel-workspace-collect-install)
    (setq zettel-workspace-test-collect--inhibited t
          zettel-workspace-test-collect--allocated zettel-workspace-collect-pause-bytes)
    ;; Act
    (zettel-workspace-collect--on-pause)
    (zettel-workspace-collect--on-pause)
    ;; Assert: said once, for the count starts over.
    (should (= 1 zettel-workspace-test-collect--collections))
    (should (zettel-workspace-test-collect--logged-p 'warn "elisp.collect.inhibited allocated-mb=32"))
    (should-not (zettel-workspace-test-collect--logged-p 'log "elisp.collect.paused"))))

(ert-deftest zettel-workspace-test-collect-a-reload-installs-nothing-twice ()
  "A second install leaves one function on each hook and records nothing new."
  (zettel-workspace-test-collect--with
    ;; Arrange
    (zettel-workspace-collect-install)
    ;; Act
    (zettel-workspace-collect-install)
    ;; Assert
    (should (equal post-gc-hook '(zettel-workspace-collect--collected)))
    (should (equal gcmh-mode-hook '(zettel-workspace-collect-take-over)))
    (should (equal emacs-startup-hook '(zettel-workspace-collect-take-over)))
    (should (= 1 (length zettel-workspace-test-collect--records)))))

(ert-deftest zettel-workspace-test-collect-needs-no-gcmh ()
  "An Emacs that never loaded the package is taken over all the same."
  (zettel-workspace-test-collect--with
    ;; Arrange
    (makunbound 'gcmh-mode)
    (makunbound 'gcmh-idle-timer)
    ;; Act
    (zettel-workspace-collect-install)
    ;; Assert
    (should (= gc-cons-threshold zettel-workspace-collect-limit-bytes))))

(ert-deftest zettel-workspace-test-collect-watches-every-pause ()
  "One repeating idle timer looks at each pause, through the timer registry, so
a reload replaces it."
  (zettel-workspace-test-collect--with
    ;; Act
    (zettel-workspace-collect-install)
    ;; Assert
    (should (equal zettel-workspace-test-collect--registered '(:collect-on-pause)))
    (should (equal zettel-workspace-test-collect--timers
                   (list (list zettel-workspace-collect-pause-seconds t
                               #'zettel-workspace-collect--on-pause))))))

(ert-deftest zettel-workspace-test-collect-a-batch-emacs-is-left-alone ()
  "Loading the file in a batch Emacs, as here, takes nothing over."
  (should noninteractive)
  (should-not (memq #'zettel-workspace-collect--collected (default-value 'post-gc-hook))))

(provide 'test-collect)
;;; test-collect.el ends here
