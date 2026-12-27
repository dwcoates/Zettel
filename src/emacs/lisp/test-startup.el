;;; test-startup.el --- ERT tests for Zettel startup.el -*- lexical-binding: t; -*-

;;; Commentary:

;; Run with:
;;   tools/test/background.sh emacs -batch -Q -l ert -l src/emacs/lisp/test-startup.el \
;;     -f ert-run-tests-batch-and-exit
;;
;; The startup's milestones, and the hook run idle after the editor's first
;; open.  The open itself is test-open-tabs.el's.

;;; Code:

(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

;;;; ---- The editor's startup milestones ----

(defvar zettel-workspace-test-startup--queued nil "Every batch handed to the report, newest first, as (PROCESS . MILESTONES).")
(defvar zettel-workspace-test-startup--records nil "Every record, newest first, as (LEVEL TEXT).")
(defvar zettel-workspace-test-startup--spawned nil "Whether the stubbed daemon was spawned by this Emacs.")
(defvar zettel-workspace-test-startup--folds nil "Every connection the backlog was folded on, newest first.")
(defvar zettel-workspace-test-startup--due nil "The report's armed timers, newest first, as (SECS FUNCTION).")
(defvar zettel-workspace-test-startup--kernel nil "The kernel's start of this process, or nil when it does not say.")
(defvar zettel-workspace-test-startup--asked 0 "How many times the kernel was asked.")

(defun zettel-workspace-test-startup--at (seconds)
  "The instant SECONDS after the process start, to the millisecond."
  (cons (+ 1700000000000 (round (* 1000 seconds))) 1000))

(defmacro zettel-workspace-test-startup--with-milestones (&rest body)
  "Run BODY with fresh milestone state, a stepping clock and a recording report.
The kernel started the process at second 0; the clock answers 1, 2, 3, ...
seconds since then, one per read.  Emacs started at 0.5, Zettel's load ran from
0.6 to 0.8 and the init files were loaded at 0.9.  This Emacs spawned its
daemon unless BODY rebinds `zettel-workspace-test-startup--spawned'."
  (declare (indent 0))
  `(let ((zettel-workspace-startup--reached nil)
         (zettel-workspace-startup--reported nil)
         (zettel-workspace-startup--process-start nil)
         (zettel-workspace-startup--daemon nil)
         (zettel-workspace-test-startup--queued nil)
         (zettel-workspace-test-startup--records nil)
         (zettel-workspace-test-startup--spawned t)
         (zettel-workspace-test-startup--folds nil)
         (zettel-workspace-test-startup--due nil)
         (zettel-workspace-test-startup--asked 0)
         (zettel-workspace-test-startup--kernel (zettel-workspace-test-startup--at 0))
         (before-init-time (zettel-workspace-test-startup--at 0.5))
         (zettel-workspace--load-began (zettel-workspace-test-startup--at 0.6))
         (zettel-workspace--load-ended (zettel-workspace-test-startup--at 0.8))
         (after-init-time (zettel-workspace-test-startup--at 0.9))
         (clock 0))
     (cl-letf (((symbol-function 'current-time)
                (lambda () (zettel-workspace-test-startup--at (setq clock (1+ clock)))))
               ((symbol-function 'zettel-workspace-startup--kernel-start)
                (lambda ()
                  (setq zettel-workspace-test-startup--asked (1+ zettel-workspace-test-startup--asked))
                  zettel-workspace-test-startup--kernel))
               ((symbol-function 'run-at-time)
                (lambda (secs _repeat fn &rest _) (push (list secs fn) zettel-workspace-test-startup--due)))
               ((symbol-function 'emacs-pid) (lambda () 4242))
               ((symbol-function 'zettel-workspace-daemon-started-for-this-emacs-p)
                (lambda () zettel-workspace-test-startup--spawned))
               ((symbol-function 'zettel-workspace--emit-info)
                (lambda (_ws fmt &rest args) (push (list 'info (zettel-workspace-log-site-render fmt args)) zettel-workspace-test-startup--records)))
               ((symbol-function 'zettel-workspace--emit-error)
                (lambda (_ws fmt &rest args) (push (list 'error (zettel-workspace-log-site-render fmt args)) zettel-workspace-test-startup--records)))
               ((symbol-function 'zettel-workspace-latency-report-startup)
                (lambda (process milestones) (push (cons process milestones) zettel-workspace-test-startup--queued)))
               ((symbol-function 'zettel-workspace-verbs-fold-backlog)
                (lambda (conn) (push conn zettel-workspace-test-startup--folds))))
       ,@body)))

(defun zettel-workspace-test-startup--run-to-its-report ()
  "Link up, end the startup and let its report come due."
  (zettel-workspace-startup-on-link-up 'conn)
  (zettel-workspace-startup-ended)
  (funcall (cadr (pop zettel-workspace-test-startup--due))))

(defun zettel-workspace-test-startup--queued-milestones (&optional n)
  "The milestones of the Nth newest batch handed over (0 the newest), as (MILESTONE
DAEMON SECONDS), the seconds to the millisecond."
  (mapcar (lambda (m) (list (plist-get m :milestone) (plist-get m :daemon)
                            (/ (fround (* 1000 (plist-get m :seconds))) 1000)))
          (cdr (nth (or n 0) zettel-workspace-test-startup--queued))))

(defun zettel-workspace-test-startup--seconds-reached ()
  "Every milestone this file was told of, as (MILESTONE . SECONDS)."
  (mapcar (lambda (cell)
            (cons (car cell) (float-time (time-subtract (cdr cell) (zettel-workspace-test-startup--at 0)))))
          zettel-workspace-startup--reached))

(ert-deftest zettel-workspace-test-startup-a-milestone-is-reached-once ()
  "A milestone reached twice keeps its first instant."
  (zettel-workspace-test-startup--with-milestones
    ;; Act
    (zettel-workspace-startup-reach :first-tab)
    (zettel-workspace-startup-reach :first-tab)
    ;; Assert
    (should (equal (zettel-workspace-test-startup--seconds-reached) '((:first-tab . 1.0))))))

(ert-deftest zettel-workspace-test-startup-a-milestone-is-recorded-with-its-instant ()
  "Reaching a milestone writes one record naming it and the instant it was reached,
which may be earlier than now."
  (zettel-workspace-test-startup--with-milestones
    ;; Act
    (zettel-workspace-startup-reach :first-page (zettel-workspace-test-startup--at 0.25))
    ;; Assert
    (should (equal zettel-workspace-test-startup--records
                   (list (list 'info (format "elisp.startup.milestone milestone=:first-page at=%s"
                                             (format-time-string "%F %T.%3N" (zettel-workspace-test-startup--at 0.25)))))))))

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
      (should (equal (zettel-workspace-test-startup--seconds-reached) '((:daemon-linked . 1.0)))))))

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

(ert-deftest zettel-workspace-test-startup-nothing-is-asked-or-reported-before-the-report-is-due ()
  "The startup itself neither asks the kernel nor reports: its end only arms the
report."
  (zettel-workspace-test-startup--with-milestones
    ;; Act
    (zettel-workspace-startup-on-link-up 'conn)
    (zettel-workspace-startup-reach :first-tab)
    (should-not zettel-workspace-test-startup--due)
    (zettel-workspace-startup-ended)
    ;; Assert
    (should (equal zettel-workspace-test-startup--due
                   (list (list zettel-workspace-startup--report-delay #'zettel-workspace-startup--report))))
    (should-not zettel-workspace-test-startup--queued)
    (should (= zettel-workspace-test-startup--asked 0))))

(ert-deftest zettel-workspace-test-startup-the-report-hands-over-every-milestone-from-the-kernels-start ()
  "The report hands over every milestone in the order of their instants, those
Emacs and the loader stamped too, timed from the kernel's start of this process."
  (zettel-workspace-test-startup--with-milestones
    ;; Arrange
    (setq zettel-workspace-test-startup--spawned nil)
    (zettel-workspace-startup-on-link-up 'conn)
    (zettel-workspace-startup-reach :first-tab)
    ;; Painted before the last tab opened, heard of before it too.
    (zettel-workspace-startup-reach :first-page (zettel-workspace-test-startup--at 2.25))
    (zettel-workspace-startup-ended)
    ;; Act
    (funcall (cadr (car zettel-workspace-test-startup--due)))
    ;; Assert
    (should (= (length zettel-workspace-test-startup--queued) 1))
    (should (equal (car (car zettel-workspace-test-startup--queued)) '(:pid 4242 :started-at-ms 1700000000000)))
    (should (equal (zettel-workspace-test-startup--queued-milestones)
                   '((:emacs-started :running 0.5) (:configured :running 0.6) (:zettel-loaded :running 0.8)
                     (:init :running 0.9) (:daemon-linked :running 1.0) (:first-tab :running 2.0)
                     (:first-page :running 2.25) (:all-tabs :running 3.0))))
    (should (member '(info "elisp.startup.report queued milestones=:emacs-started=0.500 :configured=0.600 :zettel-loaded=0.800 :init=0.900 :daemon-linked=1.000 :first-tab=2.000 :first-page=2.250 :all-tabs=3.000 daemon=:running")
                    zettel-workspace-test-startup--records))))

(ert-deftest zettel-workspace-test-startup-a-load-that-failed-reports-no-loaded-milestone ()
  "A milestone whose instant was never stamped is left out."
  (zettel-workspace-test-startup--with-milestones
    ;; Arrange
    (setq zettel-workspace--load-ended nil)
    ;; Act
    (zettel-workspace-test-startup--run-to-its-report)
    ;; Assert
    (should (equal (mapcar #'car (zettel-workspace-test-startup--queued-milestones))
                   '(:emacs-started :configured :init :daemon-linked :all-tabs)))))

(ert-deftest zettel-workspace-test-startup-a-milestone-after-the-report-is-handed-over-at-once ()
  "A milestone first reached after the report goes to it on its own, timed from the
same start, which the kernel is not asked for again."
  (zettel-workspace-test-startup--with-milestones
    ;; Arrange
    (zettel-workspace-test-startup--run-to-its-report)
    ;; Act
    (zettel-workspace-startup-reach :first-page (zettel-workspace-test-startup--at 4.5))
    ;; Assert
    (should (= (length zettel-workspace-test-startup--queued) 2))
    (should (equal (zettel-workspace-test-startup--queued-milestones) '((:first-page :spawned 4.5))))
    (should (= zettel-workspace-test-startup--asked 1))))

(ert-deftest zettel-workspace-test-startup-a-load-that-ends-after-the-report-is-no-milestone ()
  "The instant a later reload stamps is not the startup's: a milestone after the
report brings nothing with it."
  (zettel-workspace-test-startup--with-milestones
    ;; Arrange
    (setq zettel-workspace--load-ended nil)
    (zettel-workspace-test-startup--run-to-its-report)
    (setq zettel-workspace--load-ended (zettel-workspace-test-startup--at 4000))
    ;; Act
    (zettel-workspace-startup-reach :first-page (zettel-workspace-test-startup--at 4.5))
    ;; Assert
    (should (equal (zettel-workspace-test-startup--queued-milestones) '((:first-page :spawned 4.5))))))

(ert-deftest zettel-workspace-test-startup-a-link-up-hands-nothing-over ()
  "A link-up only reaches daemon-linked: sending what waits is the report's own
job."
  (zettel-workspace-test-startup--with-milestones
    ;; Arrange
    (zettel-workspace-test-startup--run-to-its-report)
    ;; Act
    (zettel-workspace-startup-on-link-up 'conn)
    ;; Assert
    (should (= (length zettel-workspace-test-startup--queued) 1))))

(ert-deftest zettel-workspace-test-startup-no-start-from-the-kernel-reports-nothing ()
  "When the kernel does not say when the process started, nothing is reported from
any other instant, and the record says so at ERROR."
  (zettel-workspace-test-startup--with-milestones
    ;; Arrange
    (setq zettel-workspace-test-startup--kernel nil)
    ;; Act
    (zettel-workspace-test-startup--run-to-its-report)
    ;; Assert
    (should-not zettel-workspace-test-startup--queued)
    (should (equal (cl-remove 'info zettel-workspace-test-startup--records :key #'car)
                   '((error "elisp.startup.report no-process-start pid=4242 milestones=(:emacs-started :configured :zettel-loaded :init :daemon-linked :all-tabs): the kernel did not say when this process started; the startup is not reported"))))))

(ert-deftest zettel-workspace-test-startup-a-clock-set-during-the-startup-reports-nothing ()
  "A milestone from before the process started says the clock was set since:
nothing is reported, and the record says why."
  (zettel-workspace-test-startup--with-milestones
    ;; Arrange
    (setq zettel-workspace-test-startup--kernel (zettel-workspace-test-startup--at 0.7))
    ;; Act
    (zettel-workspace-test-startup--run-to-its-report)
    ;; Assert
    (should-not zettel-workspace-test-startup--queued)
    (should (cl-some (lambda (r) (string-prefix-p "elisp.startup.report clock-set milestones=:emacs-started=-0.200 " (cadr r)))
                     zettel-workspace-test-startup--records))))

(ert-deftest zettel-workspace-test-startup-an-end-before-any-link-up-is-fatal ()
  "A startup that ended naming no daemon is an invariant violation, raised loudly."
  (zettel-workspace-test-startup--with-milestones
    (let (fatals)
      (cl-letf (((symbol-function 'zettel-workspace--emit-fatal)
                 (zettel-workspace-test--fatal-into fatals)))
        ;; Act / Assert
        (should-error (zettel-workspace-startup-ended))
        (should-not zettel-workspace-test-startup--due)))))

(ert-deftest zettel-workspace-test-startup-the-kernel-says-when-this-process-started ()
  "The kernel's start of this very process comes before Emacs's own first instant."
  (let ((start (zettel-workspace-startup--kernel-start)))
    (should start)
    (should (time-less-p start before-init-time))))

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
         (zettel-workspace-startup--idle-owed nil)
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

(ert-deftest zettel-workspace-test-startup-idle-run-gives-each-function-a-turn ()
  "The hook's functions run in order, one a turn, and a turn past the last runs none."
  (zettel-workspace-test-startup--with-idle-hook 30
      '(zettel-workspace-test-startup--one zettel-workspace-test-startup--two)
    (let ((after-each nil))
      ;; Act
      (dotimes (_ 3)
        (zettel-workspace-startup--idle-run)
        (push zettel-workspace-test-startup--runs after-each))
      ;; Assert
      (should (equal (nreverse after-each) '((one) (one two) (one two)))))))

(ert-deftest zettel-workspace-test-startup-idle-run-arms-the-next-turn-at-once-while-idle ()
  "While Emacs still sits idle, the next function's turn is due almost at once.
Not at once: a timer always due would keep the daemon's messages unread."
  (zettel-workspace-test-startup--with-idle-hook 30
      '(zettel-workspace-test-startup--one zettel-workspace-test-startup--two)
    ;; Act
    (zettel-workspace-startup--idle-run)
    ;; Assert
    (should (equal zettel-workspace-test-startup--armed
                   (list (list 'clock zettel-workspace-startup--idle-between
                               #'zettel-workspace-startup--idle-arm-or-run))))
    (should (< 0 zettel-workspace-startup--idle-between 0.05))))

(ert-deftest zettel-workspace-test-startup-idle-run-waits-for-idle-after-a-key ()
  "Once a key broke the idle stretch, the next function waits for a new one."
  (zettel-workspace-test-startup--with-idle-hook nil
      '(zettel-workspace-test-startup--one zettel-workspace-test-startup--two)
    ;; Act
    (zettel-workspace-startup--idle-run)
    ;; Assert
    (should (equal zettel-workspace-test-startup--armed
                   (list (list 'idle zettel-workspace-startup--idle-delay
                               #'zettel-workspace-startup--idle-run))))))

(ert-deftest zettel-workspace-test-startup-idle-run-arms-nothing-after-the-last ()
  "The last function's turn arms no further one."
  (zettel-workspace-test-startup--with-idle-hook 30 '(zettel-workspace-test-startup--one)
    ;; Act
    (zettel-workspace-startup--idle-run)
    ;; Assert
    (should (null zettel-workspace-test-startup--armed))))

(defun zettel-workspace-test-startup--in-two ()
  "Record a run and ask for a second turn."
  (zettel-workspace-test-startup--one)
  (zettel-workspace-startup-idle-next #'zettel-workspace-test-startup--again))

(defun zettel-workspace-test-startup--again () "Record a run."
  (setq zettel-workspace-test-startup--runs (append zettel-workspace-test-startup--runs '(again))))

(ert-deftest zettel-workspace-test-startup-idle-next-goes-before-the-owed ()
  "A function's further job has the next turn, before the functions after it."
  (zettel-workspace-test-startup--with-idle-hook 30
      '(zettel-workspace-test-startup--in-two zettel-workspace-test-startup--two)
    ;; Act
    (dotimes (_ 3) (zettel-workspace-startup--idle-run))
    ;; Assert
    (should (equal zettel-workspace-test-startup--runs '(one again two)))))

(ert-deftest zettel-workspace-test-startup-idle-next-outside-a-turn-signals ()
  "Asked for outside a turn, a next turn is refused, recorded, and nothing is owed."
  (zettel-workspace-test-startup--with-idle-hook 30 nil
    (let ((errors nil))
      (cl-letf (((symbol-function 'zettel-workspace--emit-error)
                 (zettel-workspace-test--record-into errors)))
        ;; Act
        (should-error (zettel-workspace-startup-idle-next #'ignore)))
      ;; Assert
      (should (string-match-p "idle-next function=ignore failed" (car errors)))
      (should (null zettel-workspace-startup--idle-owed)))))

(defun zettel-workspace-test-startup--boom () "Signal." (error "Boom"))

(ert-deftest zettel-workspace-test-startup-idle-run-goes-on-past-a-failure ()
  "A function that signals does not stop the one after it, whose turn is armed."
  (zettel-workspace-test-startup--with-idle-hook 30
      '(zettel-workspace-test-startup--boom zettel-workspace-test-startup--two)
    (cl-letf (((symbol-function 'zettel-workspace--emit-error) #'ignore))
      ;; Act
      (ignore-errors (zettel-workspace-startup--idle-run))
      (should (= (length zettel-workspace-test-startup--armed) 1))
      (zettel-workspace-startup--idle-run))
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
  "A turn records one INFO line: its function, the milliseconds and what is owed."
  (zettel-workspace-test-startup--with-idle-hook nil '(zettel-workspace-test-startup--one)
    (let ((infos nil))
      (cl-letf (((symbol-function 'zettel-workspace--emit-info)
                 (zettel-workspace-test--record-into infos)))
        ;; Act
        (zettel-workspace-startup--idle-run))
      ;; Assert
      (should (= (length infos) 1))
      (should (string-match-p
               "\\`elisp.startup.idle-hook ran=zettel-workspace-test-startup--one ms=[0-9]+ owed=0\\'"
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

(ert-deftest zettel-workspace-test-startup-idle-arm-or-run-waits-between-turns ()
  "A key between two turns leaves the rest armed for the next idle stretch."
  (zettel-workspace-test-startup--with-idle-hook 0.1 nil
    ;; Arrange
    (setq zettel-workspace-startup--idle-ran t
          zettel-workspace-startup--idle-owed '(zettel-workspace-test-startup--two))
    ;; Act
    (zettel-workspace-startup--idle-arm-or-run)
    ;; Assert
    (should (null zettel-workspace-test-startup--runs))
    (should (equal zettel-workspace-test-startup--armed
                   (list (list 'idle zettel-workspace-startup--idle-delay
                               #'zettel-workspace-startup--idle-run))))))

(ert-deftest zettel-workspace-test-startup-idle-run-goes-on-past-a-quit ()
  "A function left by a quit, which is no error, still has the next turn armed."
  (zettel-workspace-test-startup--with-idle-hook 30
      (list (lambda () (signal 'quit nil)) #'zettel-workspace-test-startup--two)
    ;; Act
    (should (eq (condition-case nil (zettel-workspace-startup--idle-run) (quit 'quit)) 'quit))
    ;; Assert
    (should (= (length zettel-workspace-test-startup--armed) 1))
    (should (equal zettel-workspace-startup--idle-owed '(zettel-workspace-test-startup--two)))))

(provide 'test-startup)
;;; test-startup.el ends here
