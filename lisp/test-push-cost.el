;;; test-push-cost.el --- ERT tests for Zettel push-cost.el -*- lexical-binding: t; -*-

;;; Commentary:

;; Run through `zettel test run -ert lisp/test-push-cost.el'.
;;
;; The clock and the allocation counter are stubbed: a test says what the
;; reading and the applying of a push take.

;;; Code:

(load (expand-file-name "test-helpers.el" (file-name-directory
                                            (or load-file-name buffer-file-name)))
      nil t)

(defvar zettel-workspace-test-push-cost--now 100.0 "What the stubbed clock answers.")
(defvar zettel-workspace-test-push-cost--bytes 0 "What the stubbed allocation counter answers.")
(defvar zettel-workspace-test-push-cost--records nil "Every INFO record, newest first.")

(defmacro zettel-workspace-test-push-cost--with (&rest body)
  "Run BODY with an empty tally, a stepped clock and counter, INFO recorded."
  (declare (indent 0))
  `(zettel-workspace-test--with-clean-state
     (let ((zettel-workspace-test-push-cost--now 100.0)
           (zettel-workspace-test-push-cost--bytes 0)
           (zettel-workspace-test-push-cost--records nil))
       (cl-letf (((symbol-function 'zettel-workspace--now) (lambda () zettel-workspace-test-push-cost--now))
                 ((symbol-function 'zettel-workspace-stall-culprit--allocated)
                  (lambda () zettel-workspace-test-push-cost--bytes))
                 ((symbol-function 'zettel-workspace--emit-info)
                  (zettel-workspace-test--record-into zettel-workspace-test-push-cost--records)))
         ,@body))))

(defun zettel-workspace-test-push-cost--spend (ms kb)
  "Let MS milliseconds pass and allocate KB kilobytes."
  (setq zettel-workspace-test-push-cost--now (+ zettel-workspace-test-push-cost--now (/ ms 1000.0))
        zettel-workspace-test-push-cost--bytes (+ zettel-workspace-test-push-cost--bytes (* kb 1024))))

(defun zettel-workspace-test-push-cost--read (decoded &optional decode-ms apply-ms)
  "Measure a 2048-byte push DECODED: DECODE-MS to read, APPLY-MS to apply.
Reading allocates 3 KB and applying 5."
  (zettel-workspace-push-cost-measure
   "WatchThing" 2048
   (lambda ()
     (zettel-workspace-test-push-cost--spend (or decode-ms 2) 3)
     (zettel-workspace-push-cost-apply
      decoded (lambda (_push) (zettel-workspace-test-push-cost--spend (or apply-ms 4) 5))))))

(defun zettel-workspace-test-push-cost--roster (&rest value)
  "Return a decoded roster change push whose `RosterPush' plist holds VALUE."
  (list :arm :streams :value (append (list :basis '(:arm :change :value (:base-revision 1))) value)))

(ert-deftest zettel-workspace-test-push-cost-names-a-push-by-what-it-carries ()
  "A roster push is named by its content; any other push by its arm."
  (dolist (case (list (list "whole" '(:arm :streams :value (:basis (:arm :whole) :workspaces (t) :rows (t))))
                      (list "tree" (zettel-workspace-test-push-cost--roster :workspaces '(t) :rows '(t)))
                      (list "rows" (zettel-workspace-test-push-cost--roster :rows '(t)))
                      (list "merged" (zettel-workspace-test-push-cost--roster :recently-merged '(t)))
                      (list "empty" (zettel-workspace-test-push-cost--roster))
                      (list "ending" '(:arm :ending :value nil))
                      (list "host" '(:arm :host :value (:name "a")))))
    (should (equal (cons (car case) (zettel-workspace-push-cost--kind (cadr case)))
                   (cons (car case) (car case))))))

(ert-deftest zettel-workspace-test-push-cost-tells-reading-from-applying ()
  "A push's time and allocation are split at the call of its handler."
  (zettel-workspace-test-push-cost--with
    ;; Act
    (zettel-workspace-test-push-cost--read '(:arm :host :value nil))
    ;; Assert
    (should (equal zettel-workspace-push-cost--tally
                   '(("WatchThing/host" :count 1 :bytes 2048 :decode-ms 2.0 :decode-kb 3
                      :apply-ms 4.0 :apply-kb 5 :max-ms 6.0))))))

(ert-deftest zettel-workspace-test-push-cost-sums-pushes-of-one-kind ()
  "Two pushes of one kind sum, and the slowest is kept."
  (zettel-workspace-test-push-cost--with
    ;; Act
    (zettel-workspace-test-push-cost--read '(:arm :host :value nil) 2 4)
    (zettel-workspace-test-push-cost--read '(:arm :host :value nil) 1 1)
    ;; Assert
    (should (equal zettel-workspace-push-cost--tally
                   '(("WatchThing/host" :count 2 :bytes 4096 :decode-ms 3.0 :decode-kb 6
                      :apply-ms 5.0 :apply-kb 10 :max-ms 6.0))))))

(ert-deftest zettel-workspace-test-push-cost-names-an-undecoded-push ()
  "A push its codec refused never reached a handler, and is tallied so."
  (zettel-workspace-test-push-cost--with
    ;; Act
    (zettel-workspace-push-cost-measure "WatchThing" 10 #'ignore)
    ;; Assert
    (should (equal (caar zettel-workspace-push-cost--tally) "WatchThing/undecoded"))))

(ert-deftest zettel-workspace-test-push-cost-names-a-push-whose-handler-signalled ()
  "A handler's error passes through, and its push is tallied as failed."
  (zettel-workspace-test-push-cost--with
    (let ((seen nil))
      ;; Act
      (zettel-workspace-push-cost-measure
       "WatchThing" 10
       (lambda ()
         (condition-case err
             (zettel-workspace-push-cost-apply '(:arm :host :value nil) (lambda (_push) (error "bad reaction")))
           (error (setq seen (error-message-string err))))))
      ;; Assert
      (should (equal (list seen (caar zettel-workspace-push-cost--tally))
                     '("bad reaction" "WatchThing/failed"))))))

(ert-deftest zettel-workspace-test-push-cost-a-slow-push-is-recorded-by-itself ()
  "A push over the bound is one INFO record naming its kind and cost."
  (zettel-workspace-test-push-cost--with
    ;; Act
    (zettel-workspace-test-push-cost--read '(:arm :host :value nil) 10 60)
    ;; Assert
    (should (equal zettel-workspace-test-push-cost--records
                   '("elisp.push.slow method=WatchThing kind=host bytes=2048 elapsed-ms=70.0 apply-ms=60.0 allocated-kb=8")))))

(ert-deftest zettel-workspace-test-push-cost-a-push-at-the-bound-is-not-slow ()
  "Exactly the bound is allowed."
  (zettel-workspace-test-push-cost--with
    ;; Act
    (zettel-workspace-test-push-cost--read '(:arm :host :value nil) 10 40)
    ;; Assert
    (should-not zettel-workspace-test-push-cost--records)))

(ert-deftest zettel-workspace-test-push-cost-the-minute-names-the-costliest-kind-first ()
  "The minute's record sums every kind, the most time first."
  (zettel-workspace-test-push-cost--with
    ;; Arrange
    (zettel-workspace-test-push-cost--read '(:arm :ending :value nil) 1 1)
    (zettel-workspace-test-push-cost--read '(:arm :host :value nil) 2 4)
    ;; Act
    (zettel-workspace-push-cost-report)
    ;; Assert
    (should (equal zettel-workspace-test-push-cost--records
                   (list (concat "elisp.push.minute pushes=2 kinds="
                                 "WatchThing/host count=1 kb=2.0 decode-ms=2.0 decode-kb=3 apply-ms=4.0 apply-kb=5 max-ms=6.0; "
                                 "WatchThing/ending count=1 kb=2.0 decode-ms=1.0 decode-kb=3 apply-ms=1.0 apply-kb=5 max-ms=2.0"))))))

(ert-deftest zettel-workspace-test-push-cost-the-minutes-record-starts-the-next-afresh ()
  "What one minute recorded is not summed into the next."
  (zettel-workspace-test-push-cost--with
    ;; Arrange
    (zettel-workspace-test-push-cost--read '(:arm :host :value nil))
    ;; Act
    (zettel-workspace-push-cost-report)
    ;; Assert
    (should-not zettel-workspace-push-cost--tally)))

(ert-deftest zettel-workspace-test-push-cost-a-minute-with-no-push-records-nothing ()
  "A quiet minute writes no line."
  (zettel-workspace-test-push-cost--with
    ;; Act
    (zettel-workspace-push-cost-report)
    ;; Assert
    (should-not zettel-workspace-test-push-cost--records)))

(provide 'test-push-cost)
;;; test-push-cost.el ends here
