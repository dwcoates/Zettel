;;; test-stall-culprit.el --- ERT tests for Zettel stall-culprit.el -*- lexical-binding: t; -*-

;;; Commentary:

;; Run through `zettel test run -ert src/emacs/lisp/test-stall-culprit.el'.

;;; Code:

(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

(defvar zettel-workspace-test-stall-culprit--bytes 0
  "What the stubbed allocation counter answers.")

(defvar zettel-workspace-test-stall-culprit--gc 0.0
  "What the stubbed collector clock answers.")

(defvar zettel-workspace-test-stall-culprit--cpu 0.0
  "What the stubbed processor clock answers.")

(defvar zettel-workspace-test-stall-culprit--reported nil
  "Each memory window the minute's record reported, newest first.")

(defmacro zettel-workspace-test-stall-culprit--with (&rest body)
  "Run BODY with a settable clock and a fresh culprit window at 100.0.
Each memory window reported to the daemon is pushed onto
`zettel-workspace-test-stall-culprit--reported' instead of being queued."
  (declare (indent 0))
  `(let ((zettel-workspace-stall-culprit--current nil)
         (zettel-workspace-stall-culprit--since 100.0)
         (zettel-workspace-stall-culprit--window nil)
         (zettel-workspace-stall-culprit--gc-at 0.0)
         (zettel-workspace-stall-culprit--gc-charged 0.0)
         (zettel-workspace-stall-culprit--cpu-charged 0.0)
         (zettel-workspace-stall-culprit--cpu nil)
         (zettel-workspace-stall-culprit--cpu-untimed 0.0)
         (zettel-workspace-stall-culprit--redisplays nil)
         (zettel-workspace-stall-culprit--outputs nil)
         (zettel-workspace-test-stall-culprit--gc 0.0)
         (zettel-workspace-test-stall-culprit--cpu 0.0)
         (zettel-workspace-stall-culprit--suspended nil)
         (zettel-workspace-stall-culprit--within nil)
         (zettel-workspace-test-stall-culprit--bytes 0)
         (zettel-workspace-stall-culprit--allocated-at 0)
         (zettel-workspace-stall-culprit--allocations nil)
         (zettel-workspace-stall-culprit--report-from nil)
         (zettel-workspace-test-stall-culprit--reported nil))
     (zettel-workspace-test--with-clock 100.0
       (cl-letf (((symbol-function 'zettel-workspace-stall-culprit--allocated)
                  (lambda () zettel-workspace-test-stall-culprit--bytes))
                 ((symbol-function 'zettel-workspace-stall-culprit--gc-seconds)
                  (lambda () zettel-workspace-test-stall-culprit--gc))
                 ((symbol-function 'zettel-workspace-stall-culprit--cpu-seconds)
                  (lambda () zettel-workspace-test-stall-culprit--cpu))
                 ((symbol-function 'zettel-workspace-latency-report-memory)
                  (lambda (&rest window)
                    (push window zettel-workspace-test-stall-culprit--reported))))
         ,@body))))

(defun zettel-workspace-test-stall-culprit--allocate (bytes)
  "Step the stubbed allocation counter by BYTES."
  (setq zettel-workspace-test-stall-culprit--bytes (+ zettel-workspace-test-stall-culprit--bytes bytes)))

(defun zettel-workspace-test-stall-culprit--advance (seconds)
  "Step the test clock by SECONDS."
  (setq zettel-workspace-test--clock (+ zettel-workspace-test--clock seconds)))

(defun zettel-workspace-test-stall-culprit--compute (seconds)
  "Step the test clock and the processor's by SECONDS."
  (zettel-workspace-test-stall-culprit--advance seconds)
  (setq zettel-workspace-test-stall-culprit--cpu (+ zettel-workspace-test-stall-culprit--cpu seconds)))

(defun zettel-workspace-test-stall-culprit--collect (seconds)
  "Step every clock by a garbage collection of SECONDS."
  (zettel-workspace-test-stall-culprit--compute seconds)
  (setq zettel-workspace-test-stall-culprit--gc (+ zettel-workspace-test-stall-culprit--gc seconds)))

(defun zettel-workspace-test-stall-culprit--take (stall)
  "Mark the window's end as the sampler does and take a STALL of it."
  (zettel-workspace-stall-culprit-mark)
  (zettel-workspace-stall-culprit-take stall))

(defun zettel-workspace-test-stall-culprit--unit (key seconds &optional inner)
  "Run unit KEY for SECONDS, then INNER (a thunk) inside it."
  (zettel-workspace-stall-culprit-run
   key (lambda ()
         (zettel-workspace-test-stall-culprit--advance seconds)
         (when inner (funcall inner)))))

(ert-deftest zettel-workspace-test-stall-culprit-a-unit-is-charged-its-time ()
  "A unit's time lands in the window under its key."
  (zettel-workspace-test-stall-culprit--with
    ;; Act
    (zettel-workspace-test-stall-culprit--unit '(timer . zettel-workspace-a) 0.25)
    ;; Assert
    (should (equal zettel-workspace-stall-culprit--window '(((timer . zettel-workspace-a) . 0.25))))))

(ert-deftest zettel-workspace-test-stall-culprit-a-unit-answers-its-function-value ()
  "Timing a unit never changes what its function answers."
  (zettel-workspace-test-stall-culprit--with
    ;; Act / Assert
    (should (equal (zettel-workspace-stall-culprit-run '(timer . zettel-workspace-a) #'list 1 2) '(1 2)))))

(ert-deftest zettel-workspace-test-stall-culprit-repeated-runs-of-a-unit-add-up ()
  "Two runs of one unit in a window are one entry with their sum."
  (zettel-workspace-test-stall-culprit--with
    ;; Act
    (zettel-workspace-test-stall-culprit--unit '(timer . zettel-workspace-a) 0.25)
    (zettel-workspace-test-stall-culprit--unit '(timer . zettel-workspace-a) 0.5)
    ;; Assert
    (should (equal zettel-workspace-stall-culprit--window '(((timer . zettel-workspace-a) . 0.75))))))

(ert-deftest zettel-workspace-test-stall-culprit-a-nested-unit-pauses-its-parent ()
  "A unit run inside another is charged its own time; the parent only the rest."
  (zettel-workspace-test-stall-culprit--with
    ;; Act
    (zettel-workspace-test-stall-culprit--unit
     '(timer . zettel-workspace-outer) 0.25
     (lambda () (zettel-workspace-test-stall-culprit--unit '(process-filter . "WatchHostWorkspace") 0.5)))
    ;; Assert
    (should (equal (sort (copy-sequence zettel-workspace-stall-culprit--window)
                         (lambda (a b) (< (cdr a) (cdr b))))
                   '(((timer . zettel-workspace-outer) . 0.25)
                     ((process-filter . "WatchHostWorkspace") . 0.5))))))

(ert-deftest zettel-workspace-test-stall-culprit-a-unit-that-signals-restores-its-parent ()
  "A unit that exits non-locally is still charged, and its parent resumes."
  (zettel-workspace-test-stall-culprit--with
    ;; Act
    (zettel-workspace-stall-culprit-run
     '(command . zettel-workspace-outer)
     (lambda ()
       (ignore-errors
         (zettel-workspace-stall-culprit-run
          '(timer . zettel-workspace-fails)
          (lambda () (zettel-workspace-test-stall-culprit--advance 0.5) (error "Boom"))))
       ;; Assert
       (should (equal zettel-workspace-stall-culprit--current '(command . zettel-workspace-outer)))))
    ;; Assert
    (should (equal (cdr (assoc '(timer . zettel-workspace-fails) zettel-workspace-stall-culprit--window)) 0.5))
    (should-not zettel-workspace-stall-culprit--current)))

(ert-deftest zettel-workspace-test-stall-culprit-the-longest-unit-is-the-culprit ()
  "Of the timed units, the one that ran longest is named, with its time."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (zettel-workspace-test-stall-culprit--unit '(timer . zettel-workspace-short) 0.125)
    (zettel-workspace-test-stall-culprit--unit '(command . zettel-workspace-long) 0.375)
    ;; Act
    (let ((taken (zettel-workspace-test-stall-culprit--take 0.5)))
      ;; Assert
      (should (equal (plist-get taken :culprit) '(:source command :function zettel-workspace-long)))
      (should (= (plist-get taken :ran) 0.375))
      (should (= (plist-get taken :timed) 0.5)))))

(ert-deftest zettel-workspace-test-stall-culprit-a-process-culprit-is-named-by-its-method ()
  "A filter or a sentinel culprit carries its rpc method, not a function."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (zettel-workspace-test-stall-culprit--unit '(process-sentinel . "WatchHostWorkspace") 0.5)
    ;; Act / Assert
    (should (equal (plist-get (zettel-workspace-test-stall-culprit--take 0.5) :culprit)
                   '(:source process-sentinel :method "WatchHostWorkspace")))))

(ert-deftest zettel-workspace-test-stall-culprit-an-untimed-stall-without-the-processor-is-blocked ()
  "The part of a stall no unit covers and no processor time fills is `blocked'."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (zettel-workspace-test-stall-culprit--unit '(timer . zettel-workspace-a) 0.125)
    (zettel-workspace-test-stall-culprit--advance 0.875)
    ;; Act
    (let ((taken (zettel-workspace-test-stall-culprit--take 1.0)))
      ;; Assert
      (should (equal (plist-get taken :culprit) '(:source blocked)))
      (should (= (plist-get taken :ran) 0.875))
      (should (= (plist-get taken :blocked) 0.875))
      (should (= (plist-get taken :native) 0.0)))))

(ert-deftest zettel-workspace-test-stall-culprit-an-untimed-stall-on-the-processor-is-native ()
  "The part of a stall no unit covers in which the processor ran is `native'."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (zettel-workspace-test-stall-culprit--compute 0.75)
    (zettel-workspace-test-stall-culprit--advance 0.25)
    ;; Act
    (let ((taken (zettel-workspace-test-stall-culprit--take 1.0)))
      ;; Assert
      (should (equal (plist-get taken :culprit) '(:source native)))
      (should (= (plist-get taken :native) 0.75))
      (should (= (plist-get taken :blocked) 0.25)))))

(ert-deftest zettel-workspace-test-stall-culprit-other-threads-never-make-native-longer-than-the-remainder ()
  "Processor time of several threads at once counts at most the uncovered time."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (zettel-workspace-test-stall-culprit--advance 0.5)
    (setq zettel-workspace-test-stall-culprit--cpu 3.0)
    ;; Act
    (let ((taken (zettel-workspace-test-stall-culprit--take 0.5)))
      ;; Assert
      (should (= (plist-get taken :native) 0.5))
      (should (= (plist-get taken :blocked) 0.0)))))

(ert-deftest zettel-workspace-test-stall-culprit-a-units-processor-time-is-not-native ()
  "What a unit used is that unit's, so a wait after it is still `blocked'."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (zettel-workspace-stall-culprit-run
     '(timer . zettel-workspace-a) (lambda () (zettel-workspace-test-stall-culprit--compute 0.25)))
    (zettel-workspace-test-stall-culprit--advance 0.5)
    ;; Act
    (let ((taken (zettel-workspace-test-stall-culprit--take 0.75)))
      ;; Assert
      (should (equal (plist-get taken :culprit) '(:source blocked)))
      (should (= (plist-get taken :native) 0.0))
      (should (= (plist-get taken :cpu) 0.25))
      (should (equal (plist-get taken :units) '(((timer . zettel-workspace-a) 0.25 0.25)))))))

(ert-deftest zettel-workspace-test-stall-culprit-every-unit-is-answered-longest-first ()
  "The units of the stall come with their time and processor time, longest first."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (zettel-workspace-test-stall-culprit--unit '(timer . zettel-workspace-a) 0.125)
    (zettel-workspace-stall-culprit-run
     '(redisplay) (lambda () (zettel-workspace-test-stall-culprit--compute 0.5)))
    ;; Act
    (let ((units (plist-get (zettel-workspace-test-stall-culprit--take 0.625) :units)))
      ;; Assert
      (should (equal units '(((redisplay) 0.5 0.5) ((timer . zettel-workspace-a) 0.125 0.0))))
      (should (equal (zettel-workspace-stall-culprit-units-text units)
                     "redisplay=0.500/0.500,timer:zettel-workspace-a=0.125/0.000")))))

(ert-deftest zettel-workspace-test-stall-culprit-the-units-text-names-only-the-top ()
  "A record names at most `zettel-workspace-stall-culprit-report-top' units."
  (should (equal (length (split-string
                          (zettel-workspace-stall-culprit-units-text
                           (make-list (1+ zettel-workspace-stall-culprit-report-top) '((redisplay) 0.1 0.1)))
                          ","))
                 zettel-workspace-stall-culprit-report-top)))

(ert-deftest zettel-workspace-test-stall-culprit-equally-long-candidates-name-the-unit ()
  "A unit that ran exactly as long as the rest of the stall is the one named."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (zettel-workspace-test-stall-culprit--unit '(timer . zettel-workspace-a) 0.25)
    ;; Act / Assert
    (should (equal (plist-get (zettel-workspace-test-stall-culprit--take 0.5) :culprit)
                   '(:source timer :function zettel-workspace-a)))))

(ert-deftest zettel-workspace-test-stall-culprit-garbage-collection-longer-than-any-unit-is-the-culprit ()
  "The collector's time in the window beats a unit that ran less without it."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (zettel-workspace-stall-culprit-run
     '(timer . zettel-workspace-a)
     (lambda ()
       (zettel-workspace-test-stall-culprit--compute 0.125)
       (zettel-workspace-test-stall-culprit--collect 0.25)))
    ;; Act
    (let ((taken (zettel-workspace-test-stall-culprit--take 0.375)))
      ;; Assert
      (should (equal (plist-get taken :culprit) '(:source garbage-collection)))
      (should (= (plist-get taken :gc) 0.25))
      (should (= (plist-get taken :timed) 0.125))
      (should (= (plist-get taken :cpu) 0.125)))))

(ert-deftest zettel-workspace-test-stall-culprit-a-collection-between-units-is-not-native ()
  "A collection no unit ran in is the collector's, and none of it is native."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (zettel-workspace-test-stall-culprit--collect 0.25)
    ;; Act
    (let ((taken (zettel-workspace-test-stall-culprit--take 0.25)))
      ;; Assert
      (should (equal (plist-get taken :culprit) '(:source garbage-collection)))
      (should (= (plist-get taken :native) 0.0)))))

(ert-deftest zettel-workspace-test-stall-culprit-a-collection-while-the-clocks-are-read-is-charged-once ()
  "A collection between two of a charge's reads is the collector's alone."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange: the first read of the time is followed by a collection.
    (let ((collections (list 0.25)))
      (cl-letf (((symbol-function 'zettel-workspace-stall-culprit--cpu-seconds)
                 (lambda ()
                   (when collections
                     (zettel-workspace-test-stall-culprit--collect (pop collections)))
                   zettel-workspace-test-stall-culprit--cpu)))
        (setq zettel-workspace-stall-culprit--current '(timer . zettel-workspace-a))
        ;; Act
        (let* ((end (zettel-workspace-stall-culprit-mark))
               (taken (zettel-workspace-stall-culprit-take 0.25)))
          ;; Assert
          (should (= end zettel-workspace-test--clock))
          (should (= (plist-get taken :gc) 0.25))
          (should (equal (plist-get taken :units) '(((timer . zettel-workspace-a) 0.0 0.0)))))))))

(ert-deftest zettel-workspace-test-stall-culprit-a-collection-after-the-mark-is-the-next-windows ()
  "A collection while a stall is taken apart is the next window's, as one."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (setq zettel-workspace-stall-culprit--current '(timer . zettel-workspace-stall-sample))
    (zettel-workspace-stall-culprit-mark)
    (zettel-workspace-test-stall-culprit--collect 0.25)
    ;; Act
    (let ((first (zettel-workspace-stall-culprit-take 0.5))
          (second (zettel-workspace-test-stall-culprit--take 0.25)))
      ;; Assert
      (should (= (plist-get first :gc) 0.0))
      (should (equal (plist-get second :culprit) '(:source garbage-collection)))
      (should (= (plist-get second :gc) 0.25)))))

(ert-deftest zettel-workspace-test-stall-culprit-the-clocks-read-emacs-itself ()
  "The collector's and the processor's clocks answer Emacs's own figures."
  (should (= (zettel-workspace-stall-culprit--gc-seconds) gc-elapsed))
  (cl-letf (((symbol-function 'current-cpu-time) (lambda () '(2500000 . 1000000))))
    (should (= (zettel-workspace-stall-culprit--cpu-seconds) 2.5))))

(ert-deftest zettel-workspace-test-stall-culprit-take-opens-a-new-window ()
  "Taking a culprit forgets the window, so the next stall starts empty."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (zettel-workspace-test-stall-culprit--unit '(timer . zettel-workspace-a) 0.25)
    ;; Act
    (zettel-workspace-test-stall-culprit--take 0.25)
    ;; Assert
    (should-not zettel-workspace-stall-culprit--window)
    (should (= zettel-workspace-stall-culprit--since zettel-workspace-test--clock))))

(ert-deftest zettel-workspace-test-stall-culprit-a-running-unit-is-charged-up-to-the-take ()
  "The unit running when the culprit is taken is charged up to that instant and no
more."
  (zettel-workspace-test-stall-culprit--with
    ;; Act
    (zettel-workspace-stall-culprit-run
     '(timer . zettel-workspace-outer)
     (lambda ()
       (zettel-workspace-test-stall-culprit--advance 0.5)
       ;; Assert
       (should (equal (plist-get (zettel-workspace-test-stall-culprit--take 0.5) :culprit)
                      '(:source timer :function zettel-workspace-outer)))
       (zettel-workspace-test-stall-culprit--advance 0.125)))
    ;; Assert
    (should (equal zettel-workspace-stall-culprit--window '(((timer . zettel-workspace-outer) . 0.125))))))

(ert-deftest zettel-workspace-test-stall-culprit-reset-forgets-the-window ()
  "A reset drops every charge and restarts the collector baseline."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (zettel-workspace-test-stall-culprit--unit '(timer . zettel-workspace-a) 0.25)
    (zettel-workspace-test-stall-culprit--collect 0.5)
    ;; Act
    (zettel-workspace-stall-culprit-mark)
    (zettel-workspace-stall-culprit-reset)
    ;; Assert
    (should-not zettel-workspace-stall-culprit--window)
    (should-not zettel-workspace-stall-culprit--cpu)
    (should (= zettel-workspace-stall-culprit--cpu-untimed 0.0))
    (should (= zettel-workspace-stall-culprit--gc-at 0.5))))

(ert-deftest zettel-workspace-test-stall-culprit-a-minibuffer-wait-is-charged-to-no-unit ()
  "A command waiting in the minibuffer is not charged for the person's time."
  (zettel-workspace-test-stall-culprit--with
    ;; Act
    (zettel-workspace-stall-culprit-run
     '(command . execute-extended-command)
     (lambda ()
       (zettel-workspace-test-stall-culprit--advance 0.125)
       (zettel-workspace-stall-culprit--minibuffer-entered)
       (zettel-workspace-test-stall-culprit--advance 30.0)
       (zettel-workspace-stall-culprit--minibuffer-exited)
       (zettel-workspace-test-stall-culprit--advance 0.125)))
    ;; Assert
    (should (equal zettel-workspace-stall-culprit--window '(((command . execute-extended-command) . 0.25))))))

(ert-deftest zettel-workspace-test-stall-culprit-a-minibuffer-exit-resumes-the-suspended-unit ()
  "Leaving the minibuffer makes the unit it suspended current again."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (setq zettel-workspace-stall-culprit--current '(command . zettel-workspace-a))
    (zettel-workspace-stall-culprit--minibuffer-entered)
    ;; Act
    (zettel-workspace-stall-culprit--minibuffer-exited)
    ;; Assert
    (should (equal zettel-workspace-stall-culprit--current '(command . zettel-workspace-a)))
    (should-not zettel-workspace-stall-culprit--suspended)))

(ert-deftest zettel-workspace-test-stall-culprit-a-timer-is-named-by-its-function ()
  "The timer advice times a timer under its function's symbol."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (let ((timer (timer-create)))
      (timer-set-function timer #'zettel-workspace-test-stall-culprit--advance '(0.25))
      ;; Act
      (zettel-workspace-stall-culprit--around-timer (lambda (tm) (apply (timer--function tm) (timer--args tm))) timer))
    ;; Assert
    (should (equal zettel-workspace-stall-culprit--window
                   '(((timer . zettel-workspace-test-stall-culprit--advance) . 0.25))))))

(ert-deftest zettel-workspace-test-stall-culprit-a-closure-timer-is-anonymous ()
  "A timer whose function is a closure is timed as `:anonymous'."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (let ((timer (timer-create)))
      (timer-set-function timer (lambda () (zettel-workspace-test-stall-culprit--advance 0.25)))
      ;; Act
      (zettel-workspace-stall-culprit--around-timer (lambda (tm) (funcall (timer--function tm))) timer))
    ;; Assert
    (should (equal zettel-workspace-stall-culprit--window '(((timer . :anonymous) . 0.25))))))

(ert-deftest zettel-workspace-test-stall-culprit-a-command-is-named-by-itself ()
  "The command advice times a command under its symbol."
  (zettel-workspace-test-stall-culprit--with
    ;; Act
    (zettel-workspace-stall-culprit--around-command
     (lambda (_cmd &rest _) (zettel-workspace-test-stall-culprit--advance 0.25)) 'zettel-workspace-switch)
    ;; Assert
    (should (equal zettel-workspace-stall-culprit--window '(((command . zettel-workspace-switch) . 0.25))))))

(ert-deftest zettel-workspace-test-stall-culprit-a-wrapped-handler-is-timed-under-its-method ()
  "A wrapped connection handler is timed under (SOURCE . METHOD) and passes its
arguments on."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (let ((handler (zettel-workspace-stall-culprit-wrap
                    'process-filter "WatchHostWorkspace"
                    (lambda (proc chunk) (zettel-workspace-test-stall-culprit--advance 0.25) (list proc chunk)))))
      ;; Act / Assert
      (should (equal (funcall handler 'p "bytes") '(p "bytes"))))
    ;; Assert
    (should (equal zettel-workspace-stall-culprit--window
                   '(((process-filter . "WatchHostWorkspace") . 0.25))))))

(ert-deftest zettel-workspace-test-stall-culprit-a-unit-is-charged-what-it-allocated ()
  "The bytes allocated while a unit runs are charged to it, a nested unit's to the
nested one."
  (zettel-workspace-test-stall-culprit--with
    ;; Act
    (zettel-workspace-stall-culprit-run
     '(process-filter . "WatchWorkspaceRoster")
     (lambda ()
       (zettel-workspace-test-stall-culprit--allocate 1000)
       (zettel-workspace-stall-culprit-run '(timer . zettel-workspace-a)
                                     (lambda () (zettel-workspace-test-stall-culprit--allocate 300)))
       (zettel-workspace-test-stall-culprit--allocate 24)))
    ;; Assert
    (should (equal (cdr (assoc '(process-filter . "WatchWorkspaceRoster") zettel-workspace-stall-culprit--allocations)) 1024))
    (should (equal (cdr (assoc '(timer . zettel-workspace-a) zettel-workspace-stall-culprit--allocations)) 300))))

;;;; ---- A command's hooks

(defun zettel-workspace-test-stall-culprit--command (command before ran after)
  "Run COMMAND as the loop does: hooks for BEFORE, itself for RAN, hooks for AFTER."
  (let ((this-command command))
    (zettel-workspace-stall-culprit--hooks-begin)
    (zettel-workspace-test-stall-culprit--advance before)
    (zettel-workspace-stall-culprit--around-command
     (lambda (_cmd) (zettel-workspace-test-stall-culprit--advance ran)) command)
    (zettel-workspace-test-stall-culprit--advance after)
    (zettel-workspace-stall-culprit--hooks-over)))

(ert-deftest zettel-workspace-test-stall-culprit-a-commands-hooks-are-timed-apart-from-it ()
  "What runs before and after a command is its hooks' unit, the command its own."
  (zettel-workspace-test-stall-culprit--with
    ;; Act
    (zettel-workspace-test-stall-culprit--command 'zettel-workspace-switch 0.125 0.25 0.5)
    ;; Assert
    (should (equal (cdr (assoc '(command . zettel-workspace-switch) zettel-workspace-stall-culprit--window)) 0.25))
    (should (equal (cdr (assoc '(command-hooks . zettel-workspace-switch) zettel-workspace-stall-culprit--window)) 0.625))
    (should-not zettel-workspace-stall-culprit--current)))

(ert-deftest zettel-workspace-test-stall-culprit-a-hooks-culprit-names-the-command ()
  "A stall by a command's hooks carries the command."
  (should (equal (zettel-workspace-stall-culprit--culprit '(command-hooks . zettel-workspace-switch))
                 '(:source command-hooks :function zettel-workspace-switch))))

(ert-deftest zettel-workspace-test-stall-culprit-hooks-inside-a-minibuffer-end-in-the-persons-wait ()
  "After a command typed in a minibuffer the loop waits for the person again."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (setq zettel-workspace-stall-culprit--current '(command . execute-extended-command))
    (zettel-workspace-stall-culprit--minibuffer-entered)
    ;; Act
    (zettel-workspace-test-stall-culprit--command 'self-insert-command 0.0 0.125 0.0)
    ;; Assert
    (should (eq zettel-workspace-stall-culprit--current :idle))))

(ert-deftest zettel-workspace-test-stall-culprit-a-command-that-leaves-its-loop-is-not-resumed ()
  "A minibuffer's exit skips its own last hook, and nothing it paused comes back."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange: a command reads from a minibuffer, whose exit command throws.
    (let ((this-command 'zettel-workspace-ask))
      (zettel-workspace-stall-culprit--hooks-begin)
      (zettel-workspace-stall-culprit--around-command
       (lambda (_cmd)
         (zettel-workspace-stall-culprit--minibuffer-entered)
         (catch 'exit
           (let ((this-command 'exit-minibuffer))
             (zettel-workspace-stall-culprit--hooks-begin)
             (zettel-workspace-stall-culprit--around-command (lambda (_cmd) (throw 'exit nil)) 'exit-minibuffer)))
         (zettel-workspace-stall-culprit--minibuffer-exited)
         ;; Assert: the asking command runs on.
         (should (equal zettel-workspace-stall-culprit--current '(command . zettel-workspace-ask))))
       'zettel-workspace-ask))
    ;; Act
    (zettel-workspace-stall-culprit--hooks-over)
    ;; Assert
    (should-not zettel-workspace-stall-culprit--current)
    (should-not zettel-workspace-stall-culprit--suspended)))

(ert-deftest zettel-workspace-test-stall-culprit-a-timer-inside-a-hook-gives-the-hooks-back ()
  "A hook function that waits lets timers run, and the rest of it is still hooks."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (let ((this-command 'zettel-workspace-switch)
          (timer (timer-create)))
      (timer-set-function timer #'ignore)
      (zettel-workspace-stall-culprit--hooks-begin)
      ;; Act
      (zettel-workspace-stall-culprit--around-timer #'ignore timer))
    ;; Assert
    (should (equal zettel-workspace-stall-culprit--current '(command-hooks . zettel-workspace-switch)))))

(ert-deftest zettel-workspace-test-stall-culprit-a-macros-commands-end-in-the-macro ()
  "Between the commands a command runs, the time is the outer command's."
  (zettel-workspace-test-stall-culprit--with
    ;; Act
    (zettel-workspace-stall-culprit--around-command
     (lambda (_cmd)
       (zettel-workspace-test-stall-culprit--command 'zettel-workspace-inner 0.0 0.125 0.0)
       (zettel-workspace-test-stall-culprit--advance 0.5))
     'zettel-workspace-macro)
    ;; Assert
    (should (equal (cdr (assoc '(command . zettel-workspace-macro) zettel-workspace-stall-culprit--window)) 0.5))
    (should-not zettel-workspace-stall-culprit--within)))

(ert-deftest zettel-workspace-test-stall-culprit-a-recursive-edits-end-gives-its-command-back ()
  "The command that ends a recursive edit throws past its last hook."
  (zettel-workspace-test-stall-culprit--with
    (zettel-workspace-stall-culprit-run
     '(command . zettel-workspace-debug)
     (lambda ()
       ;; Act
       (catch 'exit
         (zettel-workspace-stall-culprit--around-recursive-edit
          (lambda ()
            (let ((this-command 'exit-recursive-edit))
              (zettel-workspace-stall-culprit--hooks-begin)
              (throw 'exit nil)))))
       ;; Assert
       (should (equal zettel-workspace-stall-culprit--current '(command . zettel-workspace-debug)))))))

(ert-deftest zettel-workspace-test-stall-culprit-ending-hooks-leaves-another-unit-alone ()
  "The hooks' end changes nothing while another unit is the current one."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (setq zettel-workspace-stall-culprit--current '(command . zettel-workspace-a))
    ;; Act
    (zettel-workspace-stall-culprit--hooks-over)
    ;; Assert
    (should (equal zettel-workspace-stall-culprit--current '(command . zettel-workspace-a)))))

;;;; ---- Redisplay and process output, by the bindings Emacs makes

(ert-deftest zettel-workspace-test-stall-culprit-a-redisplay-is-timed-by-its-binding ()
  "The binding a redisplay holds is its unit, inside the one it interrupted."
  (zettel-workspace-test-stall-culprit--with
    ;; Act
    (zettel-workspace-stall-culprit-run
     '(command . zettel-workspace-a)
     (lambda ()
       (zettel-workspace-test-stall-culprit--advance 0.125)
       (let ((inhibit-free-realized-faces nil))
         (zettel-workspace-test-stall-culprit--advance 0.5))
       (zettel-workspace-test-stall-culprit--advance 0.125)))
    ;; Assert
    (should (equal (cdr (assoc '(redisplay) zettel-workspace-stall-culprit--window)) 0.5))
    (should (equal (cdr (assoc '(command . zettel-workspace-a) zettel-workspace-stall-culprit--window)) 0.25))
    (should-not zettel-workspace-stall-culprit--redisplays)))

(ert-deftest zettel-workspace-test-stall-culprit-a-redisplay-that-signals-ends ()
  "A redisplay left by a signal gives its parent back."
  (zettel-workspace-test-stall-culprit--with
    ;; Act
    (ignore-errors (let ((inhibit-free-realized-faces nil)) (error "Boom")))
    ;; Assert
    (should-not zettel-workspace-stall-culprit--current)
    (should-not zettel-workspace-stall-culprit--redisplays)))

(ert-deftest zettel-workspace-test-stall-culprit-holding-the-faces-is-no-redisplay ()
  "Binding `inhibit-free-realized-faces' to non-nil is part of the unit it is in."
  (zettel-workspace-test-stall-culprit--with
    ;; Act
    (zettel-workspace-stall-culprit-run
     '(redisplay)
     (lambda () (let ((inhibit-free-realized-faces t)) (zettel-workspace-test-stall-culprit--advance 0.5))))
    ;; Assert
    (should (equal zettel-workspace-stall-culprit--window '(((redisplay) . 0.5))))))

(defun zettel-workspace-test-stall-culprit--handle-output (fn)
  "Call FN under the bindings Emacs calls every process handler under."
  (let ((inhibit-quit t))
    (let ((last-nonmenu-event t)) (funcall fn))))

(ert-deftest zettel-workspace-test-stall-culprit-a-foreign-process-is-process-output ()
  "A handler nobody wrapped is timed as `process-output'."
  (zettel-workspace-test-stall-culprit--with
    ;; Act
    (zettel-workspace-test-stall-culprit--handle-output
     (lambda () (zettel-workspace-test-stall-culprit--advance 0.5)))
    ;; Assert
    (should (equal zettel-workspace-stall-culprit--window '(((process-output) . 0.5))))
    (should-not zettel-workspace-stall-culprit--outputs)))

(ert-deftest zettel-workspace-test-stall-culprit-a-daemon-connection-keeps-its-own-name ()
  "A wrapped handler's time is its method's, not process output's."
  (zettel-workspace-test-stall-culprit--with
    ;; Act
    (zettel-workspace-test-stall-culprit--handle-output
     (zettel-workspace-stall-culprit-wrap
      'process-filter "WatchHost" (lambda () (zettel-workspace-test-stall-culprit--advance 0.5))))
    ;; Assert
    (should (equal (cdr (assoc '(process-filter . "WatchHost") zettel-workspace-stall-culprit--window)) 0.5))
    (should (equal (cdr (assoc '(process-output) zettel-workspace-stall-culprit--window)) 0.0))))

(ert-deftest zettel-workspace-test-stall-culprit-a-mouse-event-bound-is-no-process-output ()
  "Lisp binding `last-nonmenu-event' itself is part of the unit it is in."
  (zettel-workspace-test-stall-culprit--with
    (dolist (case '((nil t) (t nil)))
      (setq zettel-workspace-stall-culprit--window nil)
      ;; Act
      (zettel-workspace-stall-culprit-run
       '(command . zettel-workspace-a)
       (lambda ()
         (let ((inhibit-quit (car case)))
           (let ((last-nonmenu-event (cadr case))) (zettel-workspace-test-stall-culprit--advance 0.5)))))
      ;; Assert
      (should (equal zettel-workspace-stall-culprit--window '(((command . zettel-workspace-a) . 0.5)))))))

(ert-deftest zettel-workspace-test-stall-culprit-a-binding-older-than-its-watcher-is-ignored ()
  "The end of a binding made before this file loaded changes no unit."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (setq zettel-workspace-stall-culprit--current '(elisp-reload))
    ;; Act
    (zettel-workspace-stall-culprit--watch-output 'last-nonmenu-event nil 'unlet nil)
    (zettel-workspace-stall-culprit--watch-redisplay 'inhibit-free-realized-faces nil 'unlet nil)
    ;; Assert
    (should (equal zettel-workspace-stall-culprit--current '(elisp-reload)))))

(ert-deftest zettel-workspace-test-stall-culprit-emacs-binds-what-the-output-watcher-reads ()
  "Emacs itself calls a process's sentinel under the bindings watched here.
Holds the build of Emacs to the fact the unit rests on."
  (zettel-workspace-test-stall-culprit--with
    (let* ((seen nil)
           (process (make-pipe-process
                     :name "stall-culprit-pipe" :noquery t :filter #'ignore
                     :sentinel (lambda (&rest _) (setq seen zettel-workspace-stall-culprit--current)))))
      ;; Act
      (delete-process process)
      ;; Assert
      (should (equal seen '(process-output)))
      (should-not zettel-workspace-stall-culprit--current))))

;;;; ---- The elisp reload

(ert-deftest zettel-workspace-test-stall-culprit-a-reload-is-timed-as-the-reload ()
  "Everything a reload runs is its unit, and it is known to be running."
  (zettel-workspace-test-stall-culprit--with
    (let (reloading)
      ;; Act
      (should (equal (zettel-workspace-stall-culprit--around-reload
                      (lambda (&rest args)
                        (zettel-workspace-test-stall-culprit--advance 0.5)
                        (setq reloading (zettel-workspace-stall-culprit-reloading-p))
                        args)
                      "/root" "build")
                     '("/root" "build")))
      ;; Assert
      (should reloading)
      (should-not (zettel-workspace-stall-culprit-reloading-p))
      (should (equal zettel-workspace-stall-culprit--window '(((elisp-reload) . 0.5)))))))

(ert-deftest zettel-workspace-test-stall-culprit-every-reload-function-exists-and-is-timed ()
  "Each function named as a reload is defined by elisp-build.el and advised.
A renamed one would leave its reload named by the timer that ran it."
  (dolist (reload zettel-workspace-stall-reload-functions)
    (should (fboundp reload))
    (should (advice-member-p #'zettel-workspace-stall-culprit--around-reload reload))))

;;;; ---- The cost of one call

(ert-deftest zettel-workspace-test-stall-culprit-cost-answers-the-functions-value ()
  "The cost's car is what the function answered on its arguments."
  (zettel-workspace-test-stall-culprit--with
    ;; Act / Assert
    (should (equal (car (zettel-workspace-stall-culprit-cost #'+ 2 3)) 5))))

(ert-deftest zettel-workspace-test-stall-culprit-cost-counts-the-calls-milliseconds-and-kilobytes ()
  "The cost names the call's wall-clock milliseconds and the kilobytes it
allocated."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (zettel-workspace-test-stall-culprit--allocate 50000)
    ;; Act
    (let ((cost (cdr (zettel-workspace-stall-culprit-cost
                      (lambda ()
                        (zettel-workspace-test-stall-culprit--advance 0.0125)
                        (zettel-workspace-test-stall-culprit--allocate 3072))))))
      ;; Assert
      (should (equal cost '(:elapsed-ms 12.5 :allocated-kb 3))))))

(ert-deftest zettel-workspace-test-stall-culprit-cost-lets-a-signal-through ()
  "A function that signals signals through the cost, which answers nothing."
  (zettel-workspace-test-stall-culprit--with
    ;; Act / Assert
    (should (equal (should-error (zettel-workspace-stall-culprit-cost (lambda () (error "boom"))))
                   '(error "boom")))))

(ert-deftest zettel-workspace-test-stall-culprit-allocation-outside-any-unit-is-untimed ()
  "Bytes allocated while no unit runs are charged to `untimed'."
  (zettel-workspace-test-stall-culprit--with
    ;; Arrange
    (zettel-workspace-test-stall-culprit--allocate 4096)
    ;; Act
    (zettel-workspace-test-stall-culprit--unit '(timer . zettel-workspace-a) 0.25)
    ;; Assert
    (should (equal (cdr (assoc '(untimed) zettel-workspace-stall-culprit--allocations)) 4096))))

(ert-deftest zettel-workspace-test-stall-culprit-the-minute-record-names-the-top-allocators ()
  "The minute's record names the allocators largest first, the untimed remainder
and the collections."
  (zettel-workspace-test-stall-culprit--with
    (let (records)
      (cl-letf (((symbol-function 'zettel-workspace--emit-info)
                 (zettel-workspace-test--record-into records)))
        ;; Arrange
        (zettel-workspace-test-stall-culprit--allocate (* 1 1048576))
        (zettel-workspace-stall-culprit-run '(process-filter . "WatchWorkspaceRoster")
                                      (lambda () (zettel-workspace-test-stall-culprit--allocate (* 3 1048576))))
        (zettel-workspace-stall-culprit-run '(timer . zettel-workspace-a)
                                      (lambda () (zettel-workspace-test-stall-culprit--allocate (* 2 1048576))))
        (setq zettel-workspace-stall-culprit--report-from (cons (- gcs-done 7) (- gc-elapsed 0.5)))
        ;; Act
        (zettel-workspace-stall-culprit-report-allocations)
        ;; Assert
        (should (string-match-p
                 "elisp.alloc.minute allocated-mb=6.0 untimed-mb=1.0 gcs=7 gc-seconds=0.500 threshold=[0-9]+ top=process-filter:WatchWorkspaceRoster=3.0,timer:zettel-workspace-a=2.0,untimed=1.0"
                 (car records)))))))

(ert-deftest zettel-workspace-test-stall-culprit-the-minute-is-reported-as-a-memory-window ()
  "The minute's collections, their seconds and its whole allocation go to the
daemon as one window."
  (zettel-workspace-test-stall-culprit--with
    (cl-letf (((symbol-function 'zettel-workspace--emit-info) #'ignore))
      ;; Arrange
      (zettel-workspace-test-stall-culprit--allocate 1000)
      (zettel-workspace-stall-culprit-run '(timer . zettel-workspace-a)
                                    (lambda () (zettel-workspace-test-stall-culprit--allocate 24)))
      (setq zettel-workspace-stall-culprit--report-from (cons (- gcs-done 7) (- gc-elapsed 0.5)))
      ;; Act
      (zettel-workspace-stall-culprit-report-allocations)
      ;; Assert
      (should (equal (length zettel-workspace-test-stall-culprit--reported) 1))
      (pcase-let ((`(,collections ,seconds ,bytes) (car zettel-workspace-test-stall-culprit--reported)))
        (should (equal collections 7))
        (should (< (abs (- seconds 0.5)) 1e-9))
        (should (equal bytes 1024))))))

(ert-deftest zettel-workspace-test-stall-culprit-the-minute-record-starts-the-next-minute-afresh ()
  "After its record, a minute's allocations are forgotten and the collection
baseline moves."
  (zettel-workspace-test-stall-culprit--with
    (cl-letf (((symbol-function 'zettel-workspace--emit-info) #'ignore))
      ;; Arrange
      (zettel-workspace-test-stall-culprit--unit '(timer . zettel-workspace-a) 0.25)
      (zettel-workspace-test-stall-culprit--allocate 100)
      ;; Act
      (zettel-workspace-stall-culprit-report-allocations)
      ;; Assert
      (should-not zettel-workspace-stall-culprit--allocations)
      (should (equal zettel-workspace-stall-culprit--report-from (cons gcs-done gc-elapsed))))))

(ert-deftest zettel-workspace-test-stall-culprit-the-allocation-record-is-a-registered-timer ()
  "The minute's record is armed through the timer registry, so a reload replaces
it."
  (should (timerp (cdr (assq :allocation-report zettel-workspace--keyed-timers)))))

(defvar zettel-workspace-test-stall-culprit--watched nil
  "A variable the watcher case watches.")

(ert-deftest zettel-workspace-test-stall-culprit-a-watcher-is-added-only-once ()
  "A watcher that is there is not added again; another beside it is."
  (unwind-protect
      (should (equal (list (zettel-workspace-stall-culprit-watch 'zettel-workspace-test-stall-culprit--watched #'ignore)
                           (zettel-workspace-stall-culprit-watch 'zettel-workspace-test-stall-culprit--watched #'ignore)
                           (zettel-workspace-stall-culprit-watch 'zettel-workspace-test-stall-culprit--watched #'list)
                           (sort (get-variable-watchers 'zettel-workspace-test-stall-culprit--watched) #'string<))
                     '(t nil t (ignore list))))
    (remove-variable-watcher 'zettel-workspace-test-stall-culprit--watched #'ignore)
    (remove-variable-watcher 'zettel-workspace-test-stall-culprit--watched #'list)))

(ert-deftest zettel-workspace-test-stall-culprit-the-loop-entry-points-are-advised ()
  "Timers, commands and minibuffer waits all pass through the timing."
  ;; Assert
  (should (advice-member-p #'zettel-workspace-stall-culprit--around-timer 'timer-event-handler))
  (should (advice-member-p #'zettel-workspace-stall-culprit--around-command 'command-execute))
  (should (advice-member-p #'zettel-workspace-stall-culprit--around-recursive-edit 'recursive-edit))
  (should (eq (car (default-value 'pre-command-hook)) #'zettel-workspace-stall-culprit--hooks-begin))
  (should (eq (car (last (default-value 'post-command-hook))) #'zettel-workspace-stall-culprit--hooks-over))
  (should (memq #'zettel-workspace-stall-culprit--watch-redisplay
                (get-variable-watchers 'inhibit-free-realized-faces)))
  (should (memq #'zettel-workspace-stall-culprit--watch-output (get-variable-watchers 'last-nonmenu-event)))
  (should (memq #'zettel-workspace-stall-culprit--minibuffer-entered minibuffer-setup-hook))
  (should (memq #'zettel-workspace-stall-culprit--minibuffer-exited minibuffer-exit-hook)))

(provide 'test-stall-culprit)

;;; test-stall-culprit.el ends here
