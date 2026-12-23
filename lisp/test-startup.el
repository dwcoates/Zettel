;;; test-startup.el --- ERT tests for Zettel startup.el -*- lexical-binding: t; -*-

;;; Commentary:

;; Run with:
;;   bin/background.sh emacs -batch -Q -l ert -l lisp/test-startup.el \
;;     -f ert-run-tests-batch-and-exit
;;
;; The startup's milestones, and the hook run idle after the editor's first
;; open.  The open itself is test-open-tabs.el's.

;;; Code:

(load (expand-file-name "test-helpers.el" (file-name-directory
                                            (or load-file-name buffer-file-name)))
      nil t)

;;;; ---- The editor's startup milestones ----

(defvar zettel-workspace-test-startup--queued nil "Every batch handed to the report, newest first.")
(defvar zettel-workspace-test-startup--records nil "Every info record, newest first, as (LEVEL TEXT).")
(defvar zettel-workspace-test-startup--spawned nil "Whether the stubbed daemon was spawned by this Emacs.")
(defvar zettel-workspace-test-startup--folds nil "Every connection the backlog was folded on, newest first.")

(defmacro zettel-workspace-test-startup--with-milestones (&rest body)
  "Run BODY with fresh milestone state, a stepping clock and a recording report.
The clock answers 1, 2, 3, ... seconds since the process start, one per read;
the init instant is 0.5 seconds.  This Emacs spawned its daemon unless BODY
rebinds `zettel-workspace-test-startup--spawned'."
  (declare (indent 0))
  `(let ((zettel-workspace-startup--milestones nil)
         (zettel-workspace-startup--daemon nil)
         (zettel-workspace-startup--ended nil)
         (zettel-workspace-test-startup--queued nil)
         (zettel-workspace-test-startup--records nil)
         (zettel-workspace-test-startup--spawned t)
         (zettel-workspace-test-startup--folds nil)
         (after-init-time nil)
         (clock 0))
     (cl-letf (((symbol-function 'zettel-workspace-startup--since-process-start)
                (lambda (&optional at) (if at 0.5 (setq clock (1+ clock)))))
               ((symbol-function 'zettel-workspace-daemon--spawned-here-p)
                (lambda () zettel-workspace-test-startup--spawned))
               ((symbol-function 'zettel-workspace--emit-info)
                (lambda (_ws fmt &rest args) (push (list 'info (zettel-workspace-log-site-render fmt args)) zettel-workspace-test-startup--records)))
               ((symbol-function 'zettel-workspace-latency-report-startup)
                (lambda (milestones) (push milestones zettel-workspace-test-startup--queued)))
               ((symbol-function 'zettel-workspace-verbs-fold-backlog)
                (lambda (conn) (push conn zettel-workspace-test-startup--folds))))
       ,@body)))

(defun zettel-workspace-test-startup--queued-milestones (&optional n)
  "The milestones of the Nth newest batch handed over (0 the newest), as (MILESTONE
DAEMON SECONDS)."
  (mapcar (lambda (m) (list (plist-get m :milestone) (plist-get m :daemon) (plist-get m :seconds)))
          (nth (or n 0) zettel-workspace-test-startup--queued)))

(ert-deftest zettel-workspace-test-startup-a-milestone-is-reached-once ()
  "A milestone reached twice keeps its first instant."
  (zettel-workspace-test-startup--with-milestones
    ;; Act
    (zettel-workspace-startup-reach :first-tab)
    (zettel-workspace-startup-reach :first-tab)
    ;; Assert
    (should (equal zettel-workspace-startup--milestones '((:first-tab . 1))))))

(ert-deftest zettel-workspace-test-startup-init-is-read-off-after-init-time-first ()
  "The init instant is recorded before the first other milestone, at its own time."
  (zettel-workspace-test-startup--with-milestones
    ;; Arrange
    (setq after-init-time (current-time))
    ;; Act
    (zettel-workspace-startup-reach :daemon-linked)
    ;; Assert
    (should (equal zettel-workspace-startup--milestones '((:init . 0.5) (:daemon-linked . 1))))))

(ert-deftest zettel-workspace-test-startup-the-first-link-up-decides-the-daemon ()
  "The first link-up reaches daemon-linked and names how the daemon came; later
ones change nothing."
  (dolist (case '((t . :spawned) (nil . :running)))
    (zettel-workspace-test-startup--with-milestones
      ;; Arrange
      (setq zettel-workspace-test-startup--spawned (car case))
      ;; Act
      (zettel-workspace-startup-on-link-up 'conn)
      (setq zettel-workspace-test-startup--spawned (not (car case)))
      (zettel-workspace-startup-on-link-up 'conn)
      ;; Assert
      (should (eq zettel-workspace-startup--daemon (cdr case)))
      (should (equal zettel-workspace-startup--milestones '((:daemon-linked . 1)))))))

(ert-deftest zettel-workspace-test-startup-the-first-link-up-folds-the-backlog ()
  "The first link-up folds the sidebar's backlog on its connection."
  (zettel-workspace-test-startup--with-milestones
    ;; Act
    (zettel-workspace-startup-on-link-up 'conn)
    ;; Assert
    (should (equal zettel-workspace-test-startup--folds '(conn)))))

(ert-deftest zettel-workspace-test-startup-a-later-link-up-leaves-the-backlog-fold-alone ()
  "A link-up after the first (a daemon handover) folds nothing, so the user's fold
stands."
  (zettel-workspace-test-startup--with-milestones
    ;; Arrange
    (zettel-workspace-startup-on-link-up 'conn)
    ;; Act
    (zettel-workspace-startup-on-link-up 'later-conn)
    ;; Assert
    (should (equal zettel-workspace-test-startup--folds '(conn)))))

(ert-deftest zettel-workspace-test-startup-nothing-is-reported-before-the-startup-ends ()
  "Milestones wait for the startup's end, so they travel as one batch."
  (zettel-workspace-test-startup--with-milestones
    ;; Act
    (zettel-workspace-startup-on-link-up 'conn)
    (zettel-workspace-startup-reach :first-tab)
    ;; Assert
    (should-not zettel-workspace-test-startup--queued)))

(ert-deftest zettel-workspace-test-startup-the-end-hands-every-milestone-to-the-report ()
  "The startup's end hands every milestone, with the daemon arm, to the report in
one batch."
  (zettel-workspace-test-startup--with-milestones
    ;; Arrange
    (setq zettel-workspace-test-startup--spawned nil)
    (zettel-workspace-startup-on-link-up 'conn)
    (zettel-workspace-startup-reach :first-tab)
    ;; Act
    (zettel-workspace-startup-ended)
    ;; Assert
    (should (= (length zettel-workspace-test-startup--queued) 1))
    (should (equal (zettel-workspace-test-startup--queued-milestones)
                   '((:daemon-linked :running 1) (:first-tab :running 2) (:all-tabs :running 3))))
    (should (assoc '(info "elisp.startup.report queued milestones=3 daemon=:running")
                   (mapcar #'list zettel-workspace-test-startup--records)))))

(ert-deftest zettel-workspace-test-startup-a-milestone-after-the-end-is-handed-over-at-once ()
  "A milestone first reached after the end goes to the report on its own."
  (zettel-workspace-test-startup--with-milestones
    ;; Arrange
    (zettel-workspace-startup-on-link-up 'conn)
    (zettel-workspace-startup-ended)
    ;; Act
    (zettel-workspace-startup-reach :first-tab)
    ;; Assert
    (should (= (length zettel-workspace-test-startup--queued) 2))
    (should (equal (zettel-workspace-test-startup--queued-milestones) '((:first-tab :spawned 3))))))

(ert-deftest zettel-workspace-test-startup-a-link-up-hands-nothing-over ()
  "A link-up only reaches daemon-linked: sending what waits is the report's own
job."
  (zettel-workspace-test-startup--with-milestones
    ;; Arrange
    (zettel-workspace-startup-on-link-up 'conn)
    (zettel-workspace-startup-ended)
    ;; Act
    (zettel-workspace-startup-on-link-up 'conn)
    ;; Assert
    (should (= (length zettel-workspace-test-startup--queued) 1))))

(ert-deftest zettel-workspace-test-startup-an-end-before-any-link-up-is-fatal ()
  "A startup that ended naming no daemon is an invariant violation, raised loudly."
  (zettel-workspace-test-startup--with-milestones
    (let (fatals)
      (cl-letf (((symbol-function 'zettel-workspace--emit-fatal)
                 (zettel-workspace-test--fatal-into fatals)))
        ;; Act / Assert
        (should-error (zettel-workspace-startup-ended))
        (should-not zettel-workspace-test-startup--queued)))))

;;;; ---- What runs once Emacs is idle after the startup ----

(defvar zettel-workspace-test-startup--runs nil "Every function the idle hook ran, oldest first.")
(defvar zettel-workspace-test-startup--armed nil "Every timer armed, as (KIND SECS FUNCTION).")

(defun zettel-workspace-test-startup--one () "Record a run."
  (setq zettel-workspace-test-startup--runs (append zettel-workspace-test-startup--runs '(one))))

(defun zettel-workspace-test-startup--two () "Record a run."
  (setq zettel-workspace-test-startup--runs (append zettel-workspace-test-startup--runs '(two))))

(defun zettel-workspace-test-startup--idle-timer-p (fn)
  "Return non-nil when FN is one of the idle run's own timer functions."
  (memq fn '(zettel-workspace-startup--idle-run zettel-workspace-startup--idle-arm-or-run)))

(defmacro zettel-workspace-test-startup--with-idle-hook (idle functions &rest body)
  "Run BODY with FUNCTIONS on the idle hook, and the timers armed recorded.
IDLE is what `current-idle-time' answers, in seconds, or nil for not idle.
Nothing is really scheduled, and only the idle run's own timers are recorded
\(Emacs arms others, such as undo's)."
  (declare (indent 2))
  `(let ((zettel-startup-idle-hook ,functions)
         (zettel-workspace-startup--idle-timer nil)
         (zettel-workspace-startup--idle-ran nil)
         (zettel-workspace-test-startup--runs nil)
         (zettel-workspace-test-startup--armed nil))
     (cl-letf (((symbol-function 'current-idle-time)
                (lambda () (and ,idle (seconds-to-time ,idle))))
               ((symbol-function 'run-at-time)
                (lambda (secs _repeat fn &rest _)
                  (when (zettel-workspace-test-startup--idle-timer-p fn)
                    (push (list 'clock secs fn) zettel-workspace-test-startup--armed)
                    'clock-timer)))
               ((symbol-function 'run-with-idle-timer)
                (lambda (secs _repeat fn &rest _)
                  (when (zettel-workspace-test-startup--idle-timer-p fn)
                    (push (list 'idle secs fn) zettel-workspace-test-startup--armed)
                    'idle-timer))))
       ,@body)))

(ert-deftest zettel-workspace-test-startup-idle-run-runs-each-function-once-in-order ()
  "The hook's functions run in order, and a second run runs none of them."
  (zettel-workspace-test-startup--with-idle-hook nil
      '(zettel-workspace-test-startup--one zettel-workspace-test-startup--two)
    ;; Act
    (zettel-workspace-startup--idle-run)
    (zettel-workspace-startup--idle-run)
    ;; Assert
    (should (equal zettel-workspace-test-startup--runs '(one two)))))

(defun zettel-workspace-test-startup--boom () "Signal." (error "Boom"))

(ert-deftest zettel-workspace-test-startup-idle-run-goes-on-past-a-failure ()
  "A function that signals does not stop the one after it."
  (zettel-workspace-test-startup--with-idle-hook nil
      '(zettel-workspace-test-startup--boom zettel-workspace-test-startup--two)
    (cl-letf (((symbol-function 'zettel-workspace--emit-error) #'ignore))
      ;; Act
      (ignore-errors (zettel-workspace-startup--idle-run)))
    ;; Assert
    (should (equal zettel-workspace-test-startup--runs '(two)))))

(ert-deftest zettel-workspace-test-startup-idle-run-resignals-a-failure ()
  "A function's failure is signalled again, never swallowed."
  (zettel-workspace-test-startup--with-idle-hook nil '(zettel-workspace-test-startup--boom)
    (cl-letf (((symbol-function 'zettel-workspace--emit-error) #'ignore))
      ;; Act / Assert
      (should (equal (should-error (zettel-workspace-startup--idle-run)) '(error "Boom"))))))

(ert-deftest zettel-workspace-test-startup-idle-run-never-repeats-a-failure ()
  "A function that signalled is not run again."
  (zettel-workspace-test-startup--with-idle-hook nil '(zettel-workspace-test-startup--boom)
    (cl-letf (((symbol-function 'zettel-workspace--emit-error) #'ignore))
      (ignore-errors (zettel-workspace-startup--idle-run))
      ;; Act / Assert: a second run would signal again.
      (zettel-workspace-startup--idle-run))))

(ert-deftest zettel-workspace-test-startup-idle-run-records-a-failure ()
  "A function's failure is recorded at the error level, naming the function."
  (zettel-workspace-test-startup--with-idle-hook nil '(zettel-workspace-test-startup--boom)
    (let ((errors nil))
      (cl-letf (((symbol-function 'zettel-workspace--emit-error)
                 (zettel-workspace-test--record-into errors)))
        ;; Act
        (ignore-errors (zettel-workspace-startup--idle-run)))
      ;; Assert
      (should (string-match-p "function=zettel-workspace-test-startup--boom failed"
                              (car errors))))))

(ert-deftest zettel-workspace-test-startup-idle-run-logs-one-info-record ()
  "A run records one INFO line naming the functions and the milliseconds."
  (zettel-workspace-test-startup--with-idle-hook nil '(zettel-workspace-test-startup--one)
    (let ((infos nil))
      (cl-letf (((symbol-function 'zettel-workspace--emit-info)
                 (zettel-workspace-test--record-into infos)))
        ;; Act
        (zettel-workspace-startup--idle-run))
      ;; Assert
      (should (= (length infos) 1))
      (should (string-match-p
               "\\`elisp.startup.idle-hook ran=(zettel-workspace-test-startup--one) ms=[0-9]+\\'"
               (car infos))))))

(ert-deftest zettel-workspace-test-startup-idle-arm-uses-an-idle-timer-when-busy ()
  "Armed while Emacs is not idle, the run waits on an idle timer for the delay."
  (zettel-workspace-test-startup--with-idle-hook nil '(ignore)
    ;; Act
    (zettel-workspace-startup-idle-arm)
    ;; Assert
    (should (equal zettel-workspace-test-startup--armed
                   (list (list 'idle zettel-workspace-startup--idle-delay
                               #'zettel-workspace-startup--idle-run))))))

(ert-deftest zettel-workspace-test-startup-idle-arm-uses-the-clock-deep-into-idle ()
  "Armed after Emacs sat idle past the delay, the run waits the delay on the clock.
An idle timer armed then would wait for the stretch after the next key."
  (zettel-workspace-test-startup--with-idle-hook 30 '(ignore)
    ;; Act
    (zettel-workspace-startup-idle-arm)
    ;; Assert
    (should (equal zettel-workspace-test-startup--armed
                   (list (list 'clock zettel-workspace-startup--idle-delay
                               #'zettel-workspace-startup--idle-arm-or-run))))))

(ert-deftest zettel-workspace-test-startup-idle-arm-arms-nothing-for-an-empty-hook ()
  "With nothing on the hook, nothing is armed."
  (zettel-workspace-test-startup--with-idle-hook nil nil
    ;; Act
    (zettel-workspace-startup-idle-arm)
    ;; Assert
    (should (null zettel-workspace-test-startup--armed))))

(ert-deftest zettel-workspace-test-startup-idle-arm-arms-nothing-after-the-run ()
  "Once the hook has run, nothing is armed again."
  (zettel-workspace-test-startup--with-idle-hook nil '(ignore)
    ;; Arrange
    (zettel-workspace-startup--idle-run)
    ;; Act
    (zettel-workspace-startup-idle-arm)
    ;; Assert
    (should (null zettel-workspace-test-startup--armed))))

(ert-deftest zettel-workspace-test-startup-idle-arm-arms-once ()
  "A second arm while one timer is armed arms nothing more."
  (zettel-workspace-test-startup--with-idle-hook nil '(ignore)
    ;; Arrange
    (zettel-workspace-startup-idle-arm)
    ;; Act
    (zettel-workspace-startup-idle-arm)
    ;; Assert
    (should (= (length zettel-workspace-test-startup--armed) 1))))

(ert-deftest zettel-workspace-test-startup-idle-arm-or-run-runs-when-idle-long-enough ()
  "The clock timer, firing while Emacs still sits idle past the delay, runs the
hook."
  (zettel-workspace-test-startup--with-idle-hook 30 '(zettel-workspace-test-startup--one)
    ;; Act
    (zettel-workspace-startup--idle-arm-or-run)
    ;; Assert
    (should (equal zettel-workspace-test-startup--runs '(one)))))

(ert-deftest zettel-workspace-test-startup-idle-arm-or-run-waits-after-input ()
  "The clock timer, firing after input broke the idle stretch, arms an idle timer."
  (zettel-workspace-test-startup--with-idle-hook 0.1 '(zettel-workspace-test-startup--one)
    ;; Act
    (zettel-workspace-startup--idle-arm-or-run)
    ;; Assert
    (should (null zettel-workspace-test-startup--runs))
    (should (equal (car (car zettel-workspace-test-startup--armed)) 'idle))))

(provide 'test-startup)
;;; test-startup.el ends here
