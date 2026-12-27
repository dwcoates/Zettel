;;; test-stall.el --- ERT tests for Zettel stall.el -*- lexical-binding: t; -*-

;;; Commentary:

;; Run with:
;;   tools/test/background.sh emacs -batch -Q -l ert -l src/emacs/lisp/test-stall.el \
;;     -f ert-run-tests-batch-and-exit

;;; Code:

(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

(defvar zettel-workspace--quiet-paused-timer-keys)

(defvar zettel-workspace-test-stall--reported nil
  "Every measurement reported, newest first, as (KIND SECONDS), a stall as (:stall
SECONDS CULPRIT ENDED-AT-MS).")
(defvar zettel-workspace-test-stall--records nil "Every info record, newest first.")
(defvar zettel-workspace-test-stall--pending nil "What the stubbed input check answers.")

(defmacro zettel-workspace-test-stall--with (&rest body)
  "Run BODY with a settable clock, a recording report and no prior run."
  (declare (indent 0))
  `(let ((zettel-workspace-stall--last nil)
         (zettel-workspace-stall--input nil)
         (zettel-workspace-stall--input-pending nil)
         (zettel-workspace-stall-culprit--current nil)
         (zettel-workspace-stall-culprit--since 0.0)
         (zettel-workspace-stall-culprit--window nil)
         (zettel-workspace-stall-culprit--gc-at 0.0)
         (zettel-workspace-stall-culprit--gc-charged 0.0)
         (zettel-workspace-stall-culprit--cpu-charged 0.0)
         (zettel-workspace-stall-culprit--cpu nil)
         (zettel-workspace-stall-culprit--cpu-untimed 0.0)
         (zettel-workspace-stall-culprit--allocations nil)
         (zettel-workspace-test-stall--pending nil)
         (zettel-workspace-test-stall--reported nil)
         (zettel-workspace-test-stall--records nil))
     (zettel-workspace-test--with-clock 100.0
       (cl-letf (((symbol-function 'zettel-workspace-stall-culprit--gc-seconds) (lambda () 0.0))
                 ((symbol-function 'zettel-workspace-stall-culprit--cpu-seconds) (lambda () 0.0))
                 ((symbol-function 'zettel-workspace-stall--input-pending-p)
                  (lambda () zettel-workspace-test-stall--pending))
                 ((symbol-function 'zettel-workspace-latency-report-editor)
                  (lambda (kind seconds) (push (list kind seconds) zettel-workspace-test-stall--reported)))
                 ((symbol-function 'zettel-workspace-latency-report-stall)
                  (lambda (seconds culprit ended-at-ms)
                    (push (list :stall seconds culprit ended-at-ms) zettel-workspace-test-stall--reported)))
                 ((symbol-function 'zettel-workspace--emit-info)
                  (zettel-workspace-test--record-into zettel-workspace-test-stall--records)))
         ,@body))))

(defun zettel-workspace-test-stall--run-after (seconds)
  "Advance the clock by SECONDS and run the sampler."
  (setq zettel-workspace-test--clock (+ zettel-workspace-test--clock seconds))
  (zettel-workspace-stall-sample))

(ert-deftest zettel-workspace-test-stall-the-first-run-measures-nothing ()
  "The first run has no previous run to measure from."
  (zettel-workspace-test-stall--with
    ;; Act
    (zettel-workspace-stall-sample)
    ;; Assert
    (should-not zettel-workspace-test-stall--reported)
    (should (= zettel-workspace-stall--last 100.0))))

(ert-deftest zettel-workspace-test-stall-an-on-time-run-reports-nothing ()
  "A run one interval after the last is a healthy loop."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    ;; Act
    (zettel-workspace-test-stall--run-after zettel-workspace-stall-interval)
    ;; Assert
    (should-not zettel-workspace-test-stall--reported)))

(ert-deftest zettel-workspace-test-stall-a-delay-under-the-floor-reports-nothing ()
  "A run late by less than the floor is a healthy loop."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    ;; Act
    (zettel-workspace-test-stall--run-after (+ zettel-workspace-stall-interval (/ zettel-workspace-stall-floor 2)))
    ;; Assert
    (should-not zettel-workspace-test-stall--reported)))

(ert-deftest zettel-workspace-test-stall-a-delay-at-the-floor-is-a-stall ()
  "A run late by the floor exactly is reported."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    ;; Act
    (zettel-workspace-test-stall--run-after (+ zettel-workspace-stall-interval zettel-workspace-stall-floor))
    ;; Assert
    (should (= (length zettel-workspace-test-stall--reported) 1))
    (should (eq (car (car zettel-workspace-test-stall--reported)) :stall))))

(ert-deftest zettel-workspace-test-stall-a-stall-is-the-gap-less-the-interval ()
  "A run 1.1s after the last reports a 1s stall."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    ;; Act
    (zettel-workspace-test-stall--run-after (+ zettel-workspace-stall-interval 1.0))
    ;; Assert
    (should (< (abs (- (cadr (car zettel-workspace-test-stall--reported)) 1.0)) 1e-9))))

(ert-deftest zettel-workspace-test-stall-each-run-measures-from-the-one-before ()
  "Two stalls in a row are reported separately, each from its own previous run."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    ;; Act
    (zettel-workspace-test-stall--run-after (+ zettel-workspace-stall-interval 0.5))
    (zettel-workspace-test-stall--run-after (+ zettel-workspace-stall-interval 0.2))
    ;; Assert
    (should (equal (mapcar (lambda (r) (/ (round (* 1000 (cadr r))) 1000.0)) zettel-workspace-test-stall--reported)
                   '(0.2 0.5)))))

(defun zettel-workspace-test-stall--held-by (key seconds)
  "Run a unit KEY that holds the loop for SECONDS of the test clock."
  (zettel-workspace-stall-culprit-run
   key (lambda () (setq zettel-workspace-test--clock (+ zettel-workspace-test--clock seconds)))))

(ert-deftest zettel-workspace-test-stall-a-stall-is-reported-with-the-work-that-held-the-loop ()
  "The unit that ran through the stall is reported as its culprit."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    (zettel-workspace-test-stall--held-by '(timer . zettel-workspace-roster--reconcile) 0.5)
    ;; Act
    (zettel-workspace-test-stall--run-after zettel-workspace-stall-interval)
    ;; Assert
    (should (equal (nth 2 (car zettel-workspace-test-stall--reported))
                   '(:source timer :function zettel-workspace-roster--reconcile)))))

(ert-deftest zettel-workspace-test-stall-a-stall-records-its-culprit-at-info ()
  "Each stall writes one INFO record naming its culprit and what it ran."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    (zettel-workspace-test-stall--held-by '(process-filter . "WatchHostWorkspace") 0.5)
    ;; Act
    (zettel-workspace-test-stall--run-after zettel-workspace-stall-interval)
    ;; Assert
    (should (string-match-p
             "elisp.stall.culprit seconds=0.500 source=process-filter function=WatchHostWorkspace ran=0.500 timed=0.500 gc=0.000 native=0.000 blocked=0.000 cpu=0.000 ended-at=100600 units=process-filter:WatchHostWorkspace=0.500/0.000[^ ]* processes=\\'"
             (car zettel-workspace-test-stall--records)))))

(ert-deftest zettel-workspace-test-stall-a-healthy-run-opens-a-new-culprit-window ()
  "Work before an on-time run is never charged to a later stall."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    (zettel-workspace-test-stall--held-by '(timer . zettel-workspace-early) 0.01)
    ;; Act
    (zettel-workspace-test-stall--run-after zettel-workspace-stall-interval)
    ;; Assert: only the run's own input check, made after the window opened.
    (should (equal zettel-workspace-stall-culprit--window '(((input-probe) . 0.0))))))

(ert-deftest zettel-workspace-test-stall-a-gap-of-any-length-is-reported-with-its-end ()
  "An hour's gap is reported with the instant it ended, for the daemon to judge."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    ;; Act
    (zettel-workspace-test-stall--run-after 3600.0)
    ;; Assert
    (pcase-let ((`(,kind ,seconds ,culprit ,ended-at-ms) (car zettel-workspace-test-stall--reported)))
      (should (eq kind :stall))
      (should (< (abs (- seconds (- 3600.0 zettel-workspace-stall-interval))) 1e-9))
      (should (equal culprit '(:source blocked)))
      (should (= ended-at-ms 3700000)))))

(ert-deftest zettel-workspace-test-stall-each-step-of-the-sampler-is-a-unit ()
  "The input check, the record and the report are each timed apart, for the next
run to name."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    (let ((slow (lambda (seconds)
                  (lambda (&rest _) (setq zettel-workspace-test--clock (+ zettel-workspace-test--clock seconds)) nil))))
      (cl-letf (((symbol-function 'zettel-workspace-stall--input-pending-p) (funcall slow 0.5))
                ((symbol-function 'zettel-workspace-stall--record) (funcall slow 0.25))
                ((symbol-function 'zettel-workspace-latency-report-stall) (funcall slow 0.125)))
        ;; Act
        (zettel-workspace-test-stall--run-after 1.0)))
    ;; Assert
    (should (equal (mapcar (lambda (key) (cdr (assoc key zettel-workspace-stall-culprit--window)))
                           '((input-probe) (stall-record) (stall-report)))
                   '(0.5 0.25 0.125)))))

(ert-deftest zettel-workspace-test-stall-a-slow-input-check-is-the-next-stalls-culprit ()
  "A check that held the loop is named by the run after it."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    (cl-letf (((symbol-function 'zettel-workspace-stall--input-pending-p)
               (lambda () (setq zettel-workspace-test--clock (+ zettel-workspace-test--clock 0.5)) nil)))
      (zettel-workspace-test-stall--run-after zettel-workspace-stall-interval))
    ;; Act
    (zettel-workspace-stall-sample)
    ;; Assert
    (should (equal (nth 2 (car zettel-workspace-test-stall--reported)) '(:source input-probe)))))

(ert-deftest zettel-workspace-test-stall-a-stall-by-process-output-records-the-processes ()
  "The record of a stall by a foreign process names those alive, no connection's."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    (zettel-workspace-test-stall--held-by '(process-output) 0.5)
    (cl-letf (((symbol-function 'process-list) (lambda () '(shell stream unary lsp)))
              ((symbol-function 'process-name)
               (lambda (process)
                 (pcase process
                   ('shell "shell") ('lsp "gopls")
                   ('stream "zettel-workspace-connect-stream-WatchHost")
                   ('unary "zettel-workspace-connect-ReportLatencies")))))
      ;; Act
      (zettel-workspace-test-stall--run-after zettel-workspace-stall-interval))
    ;; Assert
    (should (string-match-p " source=process-output .* processes=shell,gopls\\'"
                            (car zettel-workspace-test-stall--records)))))

(ert-deftest zettel-workspace-test-stall-the-processes-named-are-bounded ()
  "A record names at most `zettel-workspace-stall-processes-named' processes."
  (cl-letf (((symbol-function 'process-list)
             (lambda () (make-list (1+ zettel-workspace-stall-processes-named) 'p)))
            ((symbol-function 'process-name) (lambda (_) "p")))
    (should (= (length (split-string (zettel-workspace-stall--processes) ","))
               zettel-workspace-stall-processes-named))))

(ert-deftest zettel-workspace-test-stall-a-reload-that-arms-the-sampler-is-measured ()
  "Armed inside an elisp reload, the sampler's next run names the whole reload."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    (cl-letf (((symbol-function 'zettel-workspace--register-timer) (lambda (_key timer) timer))
              ((symbol-function 'zettel-workspace--timer-armed-p) (lambda (key) (eq key :stall-sampler)))
              ((symbol-function 'run-at-time) #'ignore))
      ;; Act
      (zettel-workspace-stall-culprit-run
       '(elisp-reload)
       (lambda ()
         (setq zettel-workspace-test--clock (+ zettel-workspace-test--clock 0.5))
         (zettel-workspace--arm-stall-sampler)
         (setq zettel-workspace-test--clock (+ zettel-workspace-test--clock 0.25)))))
    (zettel-workspace-stall-sample)
    ;; Assert
    (pcase-let ((`(,_ ,seconds ,culprit ,_) (car zettel-workspace-test-stall--reported)))
      (should (< (abs (- seconds 0.65)) 1e-9))
      (should (equal culprit '(:source elisp-reload))))))

;; A reload after the lid-closed quiet state paused the sampler measured from the
;; run before the pause, and reported hours as one stall (2026-12-26).
(ert-deftest zettel-workspace-test-stall-a-reload-that-arms-a-paused-sampler-starts-from-now ()
  "Armed by a reload while it was not running, the sampler reports no pause."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    (setq zettel-workspace-test--clock (+ zettel-workspace-test--clock 6547.0))
    (cl-letf (((symbol-function 'zettel-workspace--register-timer) (lambda (_key timer) timer))
              ((symbol-function 'zettel-workspace--timer-armed-p) #'ignore)
              ((symbol-function 'run-at-time) #'ignore))
      ;; Act
      (zettel-workspace-stall-culprit-run '(elisp-reload) #'zettel-workspace--arm-stall-sampler))
    (zettel-workspace-test-stall--run-after zettel-workspace-stall-interval)
    (zettel-workspace-test-stall--run-after zettel-workspace-stall-interval)
    ;; Assert
    (should-not zettel-workspace-test-stall--reported)))

(ert-deftest zettel-workspace-test-stall-loading-arms-the-sampler-unless-it-is-paused ()
  "A load arms the sampler, and leaves one the quiet state paused as it is."
  (pcase-dolist (`(,paused ,armed) '((nil 1) ((:stall-sampler) 0)))
    ;; Arrange
    (let ((zettel-workspace--quiet-paused-timer-keys paused) (arms 0))
      (cl-letf (((symbol-function 'zettel-workspace--arm-stall-sampler) (lambda () (cl-incf arms))))
        ;; Act
        (zettel-workspace-stall--arm-on-load))
      ;; Assert
      (should (= arms armed)))))

(ert-deftest zettel-workspace-test-stall-arming-registers-the-sampler-key-and-forgets-the-last-run ()
  "Arming goes through the timer registry under `:stall-sampler' and starts
measuring afresh."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (setq zettel-workspace-stall--last 5.0)
    (let (registered)
      (cl-letf (((symbol-function 'zettel-workspace--register-timer)
                 (lambda (key timer) (setq registered (list key timer)) timer))
                ((symbol-function 'run-at-time)
                 (lambda (secs repeat fn) (list 'timer secs repeat fn))))
        ;; Act
        (zettel-workspace--arm-stall-sampler))
      ;; Assert
      (should (equal registered
                     (list :stall-sampler
                           (list 'timer zettel-workspace-stall-interval zettel-workspace-stall-interval
                                 #'zettel-workspace-stall-sample))))
      (should-not zettel-workspace-stall--last))))

(ert-deftest zettel-workspace-test-stall-arming-forgets-an-input-wait ()
  "Arming starts the input measurement afresh too."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (setq zettel-workspace-stall--input '(5.0 . 3))
    (cl-letf (((symbol-function 'zettel-workspace--register-timer) (lambda (_key timer) timer))
              ((symbol-function 'run-at-time) #'ignore))
      ;; Act
      (zettel-workspace--arm-stall-sampler))
    ;; Assert
    (should-not zettel-workspace-stall--input)))

;;;; ---- Input left waiting ----

(defun zettel-workspace-test-stall--runs-with-input (pending)
  "Run the sampler once per element of PENDING, one interval apart.
Each element is what the input check answers on that run."
  (dolist (answer pending)
    (setq zettel-workspace-test-stall--pending answer)
    (zettel-workspace-test-stall--run-after zettel-workspace-stall-interval)))

(ert-deftest zettel-workspace-test-stall-input-pending-across-runs-is-an-input-wait ()
  "Input found by three runs is reported from the first of them to the run that
found none."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    ;; Act
    (zettel-workspace-test-stall--runs-with-input '(t t t nil))
    ;; Assert
    (should (equal (mapcar (lambda (r) (list (car r) (/ (round (* 1000 (cadr r))) 1000.0)))
                           zettel-workspace-test-stall--reported)
                   '((:input-wait 0.3))))))

(ert-deftest zettel-workspace-test-stall-input-seen-by-one-run-is-no-wait ()
  "Input one run found and the next found read waited less than an interval."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    ;; Act
    (zettel-workspace-test-stall--runs-with-input '(t nil))
    ;; Assert
    (should-not zettel-workspace-test-stall--reported)))

(ert-deftest zettel-workspace-test-stall-input-still-pending-reports-nothing-yet ()
  "A wait is reported only once its input is read."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    ;; Act
    (zettel-workspace-test-stall--runs-with-input '(t t t))
    ;; Assert
    (should-not zettel-workspace-test-stall--reported)
    (should (equal (cdr zettel-workspace-stall--input) 3))))

(ert-deftest zettel-workspace-test-stall-each-input-wait-is-measured-on-its-own ()
  "Two waits with a read between them are reported separately."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    ;; Act
    (zettel-workspace-test-stall--runs-with-input '(t t nil t t t nil))
    ;; Assert
    (should (equal (mapcar (lambda (r) (/ (round (* 1000 (cadr r))) 1000.0))
                           zettel-workspace-test-stall--reported)
                   '(0.3 0.2)))))

(ert-deftest zettel-workspace-test-stall-an-input-wait-across-a-long-gap-is-reported ()
  "Input pending across a gap of any length is a wait, for the daemon to judge."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    (zettel-workspace-test-stall--runs-with-input '(t t))
    ;; Act
    (setq zettel-workspace-test-stall--pending nil)
    (zettel-workspace-test-stall--run-after 3600.0)
    ;; Assert
    (should (assq :input-wait zettel-workspace-test-stall--reported))))

;;;; ---- What a long input wait was ----

(defun zettel-workspace-test-stall--wait-reading (events)
  "Run an input wait during which each of EVENTS is read, one a run.
The run that begins it finds a key read long before."
  (let ((last-input-event ?x) (num-nonmacro-input-events 7) (this-command 'ignore))
    (zettel-workspace-stall-sample)
    (zettel-workspace-test-stall--runs-with-input '(t))
    (while events
      (setq last-input-event (pop events)
            num-nonmacro-input-events (1+ num-nonmacro-input-events))
      (zettel-workspace-test-stall--runs-with-input (list (and events t))))))

(defun zettel-workspace-test-stall--input-records ()
  "Return the records of input waits, newest first."
  (seq-filter (lambda (record) (string-prefix-p "elisp.stall.input-wait" record))
              zettel-workspace-test-stall--records))

(ert-deftest zettel-workspace-test-stall-a-long-input-wait-records-what-was-pending ()
  "The record names the kinds read during the wait, and how many events were."
  (zettel-workspace-test-stall--with
    ;; Act
    (zettel-workspace-test-stall--wait-reading '((xwidget-event) (mouse-movement) ?a))
    ;; Assert
    (should (equal (zettel-workspace-test-stall--input-records)
                   '("elisp.stall.input-wait seconds=0.300 runs=3 read=xwidget-event,mouse-movement,key unread=none counted=3 command=ignore")))))

(ert-deftest zettel-workspace-test-stall-a-wait-in-which-nothing-was-read-says-so ()
  "Input that was pending and never read is told apart from typing."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    ;; Act
    (zettel-workspace-test-stall--runs-with-input '(t t t nil))
    ;; Assert
    (should (string-search " read=none unread=none counted=0 " (car (zettel-workspace-test-stall--input-records))))))

(ert-deftest zettel-workspace-test-stall-an-input-wait-names-what-lisp-put-back ()
  "Events Lisp left to be read are named by kind, unwrapped."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    (let ((unread-command-events (list ?s '(t . ?q) '(no-record . (help-echo nil)))))
      ;; Act
      (zettel-workspace-test-stall--runs-with-input '(t t t nil)))
    ;; Assert
    (should (string-search " unread=key,key,help-echo " (car (zettel-workspace-test-stall--input-records))))))

(ert-deftest zettel-workspace-test-stall-an-event-kind-never-says-which-key ()
  "A key of any form is only `key'."
  (dolist (event (list ?a 'return (aref (kbd "C-c") 0) (aref (kbd "M-x") 0) nil))
    (should (equal (zettel-workspace-stall--event-kind event) "key"))))

(ert-deftest zettel-workspace-test-stall-a-short-input-wait-is-reported-and-not-recorded ()
  "A wait under the recorded length still counts, and writes no record."
  (zettel-workspace-test-stall--with
    ;; Arrange
    (zettel-workspace-stall-sample)
    ;; Act
    (zettel-workspace-test-stall--runs-with-input '(t t nil))
    ;; Assert
    (should (eq (caar zettel-workspace-test-stall--reported) :input-wait))
    (should-not (zettel-workspace-test-stall--input-records))))

(ert-deftest zettel-workspace-test-stall-the-sampler-is-a-required-timer ()
  "The heartbeat assertion re-arms the sampler, through this file's arm function."
  (should (eq (cdr (assq :stall-sampler zettel-workspace--required-timer-keys))
              #'zettel-workspace--arm-stall-sampler)))

(defmacro zettel-workspace-test-stall--with-debug-on-quit (&rest body)
  "Run BODY with `debug-on-quit' nil as Lisp left it, and a recording log."
  (declare (indent 0))
  `(let ((debug-on-quit nil))
     (let ((zettel-workspace-stall--debug-on-quit-lisp nil)
           (zettel-workspace-test-stall--records nil))
       (cl-letf (((symbol-function 'zettel-workspace--emit-info)
                  (zettel-workspace-test--record-into zettel-workspace-test-stall--records)))
         ,@body))))

(defun zettel-workspace-test-stall--write-from-c (value)
  "Set `debug-on-quit' to VALUE without its watcher, as Emacs's SIGUSR2 handler
does."
  (remove-variable-watcher 'debug-on-quit #'zettel-workspace-stall--note-debug-on-quit)
  (unwind-protect (setq debug-on-quit value)
    (add-variable-watcher 'debug-on-quit #'zettel-workspace-stall--note-debug-on-quit)))

(ert-deftest zettel-workspace-test-stall-a-lisp-set-of-debug-on-quit-is-recorded ()
  "A Lisp `setq' of `debug-on-quit' is the value Lisp left."
  (zettel-workspace-test-stall--with-debug-on-quit
    ;; Act
    (setq debug-on-quit t)
    ;; Assert
    (should (eq zettel-workspace-stall--debug-on-quit-lisp t))))

(ert-deftest zettel-workspace-test-stall-a-let-of-debug-on-quit-is-recorded-while-it-holds ()
  "Inside a let, the let's value is the one Lisp left."
  (zettel-workspace-test-stall--with-debug-on-quit
    ;; Act
    (let ((debug-on-quit t))
      ;; Assert
      (should (eq zettel-workspace-stall--debug-on-quit-lisp t)))))

(ert-deftest zettel-workspace-test-stall-unbinding-debug-on-quit-records-the-outer-value ()
  "The end of a let leaves the outer value, and that is what is recorded."
  (zettel-workspace-test-stall--with-debug-on-quit
    ;; Arrange
    (setq debug-on-quit t)
    ;; Act
    (let ((debug-on-quit nil))
      (setq debug-on-quit nil))
    ;; Assert
    (should (eq zettel-workspace-stall--debug-on-quit-lisp t))))

(ert-deftest zettel-workspace-test-stall-a-buffer-local-debug-on-quit-is-not-recorded ()
  "A buffer-local set leaves the global value as it was."
  (zettel-workspace-test-stall--with-debug-on-quit
    ;; Act: the watcher is called directly, since making `debug-on-quit'
    ;; buffer-local for real changes how Emacs reports every later let.
    (zettel-workspace-stall--note-debug-on-quit 'debug-on-quit t 'set (current-buffer))
    ;; Assert
    (should-not zettel-workspace-stall--debug-on-quit-lisp)))

(ert-deftest zettel-workspace-test-stall-a-write-from-c-is-put-back-and-logged ()
  "SIGUSR2's write of `debug-on-quit' is undone as the debugger is entered."
  (zettel-workspace-test-stall--with-debug-on-quit
    ;; Arrange
    (zettel-workspace-test-stall--write-from-c t)
    ;; Act
    (zettel-workspace-stall--restore-debug-on-quit 'error '(quit))
    ;; Assert
    (should-not debug-on-quit)
    (should-not zettel-workspace-stall--debug-on-quit-lisp)
    (should (equal zettel-workspace-test-stall--records
                   (list (format "elisp.stall.debug-on-quit-restored from=t to=nil reason=set-outside-lisp event=%S"
                                 debug-on-event))))))

(ert-deftest zettel-workspace-test-stall-a-debug-on-quit-left-by-lisp-is-kept ()
  "A `debug-on-quit' turned on from Lisp survives entering the debugger, unlogged."
  (zettel-workspace-test-stall--with-debug-on-quit
    ;; Arrange
    (setq debug-on-quit t)
    ;; Act
    (zettel-workspace-stall--restore-debug-on-quit 'error '(quit))
    ;; Assert
    (should (eq debug-on-quit t))
    (should-not zettel-workspace-test-stall--records)))

(ert-deftest zettel-workspace-test-stall-the-debug-on-quit-guard-is-installed ()
  "Loading stall.el watches `debug-on-quit' and checks it as `debug' is entered."
  (should (memq #'zettel-workspace-stall--note-debug-on-quit (get-variable-watchers 'debug-on-quit)))
  (should (advice-member-p #'zettel-workspace-stall--restore-debug-on-quit 'debug)))

(provide 'test-stall)

;;; test-stall.el ends here
