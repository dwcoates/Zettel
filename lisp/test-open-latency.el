;;; test-open-latency.el --- ERT tests for Zettel open-latency.el -*- lexical-binding: t; -*-

;;; Commentary:

;; Run through `zettel test run -ert lisp/test-open-latency.el'.

;;; Code:

(load (expand-file-name "test-helpers.el" (file-name-directory
                                            (or load-file-name buffer-file-name)))
      nil t)

(defvar zettel-workspace-test-open-latency--now 100.0 "What the stubbed clock answers.")
(defvar zettel-workspace-test-open-latency--reported nil "Every latency reported, as (KIND SECONDS), newest first.")
(defvar zettel-workspace-test-open-latency--records nil "Every record, as (LEVEL TEXT), newest first.")

(defmacro zettel-workspace-test-open-latency--with (&rest body)
  "Run BODY with a stepped clock and recorded reports."
  (declare (indent 0))
  `(zettel-workspace-test--with-clean-state
     (let ((zettel-workspace-test-open-latency--now 100.0)
           (zettel-workspace-test-open-latency--reported nil)
           (zettel-workspace-test-open-latency--records nil))
       (cl-letf (((symbol-function 'zettel-workspace--now)
                  (lambda () zettel-workspace-test-open-latency--now))
                 ((symbol-function 'zettel-workspace-latency-report-editor)
                  (lambda (kind seconds)
                    (push (list kind seconds) zettel-workspace-test-open-latency--reported)))
                 ((symbol-function 'zettel-workspace--emit-log)
                  (lambda (_ws fmt &rest args)
                    (push (list 'debug (zettel-workspace-log-site-render fmt args))
                          zettel-workspace-test-open-latency--records)))
                 ((symbol-function 'zettel-workspace--emit-info)
                  (lambda (_ws fmt &rest args)
                    (push (list 'info (zettel-workspace-log-site-render fmt args))
                          zettel-workspace-test-open-latency--records))))
         ,@body))))

(defun zettel-workspace-test-open-latency--pass (seconds)
  "Let SECONDS go by on the stubbed clock."
  (setq zettel-workspace-test-open-latency--now
        (+ zettel-workspace-test-open-latency--now seconds)))

(ert-deftest zettel-workspace-test-open-latency-reports-from-the-open-to-its-panels ()
  "The time between the open and its panels is reported to the daemon."
  (zettel-workspace-test-open-latency--with
    ;; Arrange
    (zettel-workspace-open-latency-start "id-1")
    (zettel-workspace-test-open-latency--pass 1.5)
    ;; Act
    (zettel-workspace-open-latency-shown "ws-one" "id-1")
    ;; Assert
    (should (equal zettel-workspace-test-open-latency--reported '((:workspace-open-shown 1.5))))))

(ert-deftest zettel-workspace-test-open-latency-records-what-it-measured ()
  "The measured open is recorded with its workspace and its milliseconds."
  (zettel-workspace-test-open-latency--with
    (zettel-workspace-open-latency-start "id-1")
    (zettel-workspace-test-open-latency--pass 1.5)
    ;; Act
    (zettel-workspace-open-latency-shown "ws-one" "id-1")
    ;; Assert
    (should (member '(info "elisp.open-latency.shown ws=ws-one id=id-1 elapsed-ms=1500")
                    zettel-workspace-test-open-latency--records))))

(ert-deftest zettel-workspace-test-open-latency-an-arrival-nobody-opened-reports-nothing ()
  "A workspace that arrives without an open from here is not measured."
  (zettel-workspace-test-open-latency--with
    (zettel-workspace-open-latency-start "id-1")
    ;; Act
    (zettel-workspace-open-latency-shown "ws-two" "id-2")
    ;; Assert
    (should-not zettel-workspace-test-open-latency--reported)))

(ert-deftest zettel-workspace-test-open-latency-an-open-is-reported-once ()
  "A second arrival of the same workspace has no start left to report."
  (zettel-workspace-test-open-latency--with
    (zettel-workspace-open-latency-start "id-1")
    (zettel-workspace-open-latency-shown "ws-one" "id-1")
    ;; Act
    (zettel-workspace-open-latency-shown "ws-one" "id-1")
    ;; Assert
    (should (= (length zettel-workspace-test-open-latency--reported) 1))))

(ert-deftest zettel-workspace-test-open-latency-a-forgotten-open-reports-nothing ()
  "An arrival after its open was refused is not measured from it."
  (zettel-workspace-test-open-latency--with
    (zettel-workspace-open-latency-forget (zettel-workspace-open-latency-start "id-1") "refused")
    ;; Act
    (zettel-workspace-open-latency-shown "ws-one" "id-1")
    ;; Assert
    (should-not zettel-workspace-test-open-latency--reported)))

(ert-deftest zettel-workspace-test-open-latency-forgetting-records-the-outcome ()
  "A forgotten open says why."
  (zettel-workspace-test-open-latency--with
    ;; Act
    (zettel-workspace-open-latency-forget (zettel-workspace-open-latency-start "id-1") "refused")
    ;; Assert
    (should (member '(debug "elisp.open-latency.forgotten id=id-1 outcome=refused")
                    zettel-workspace-test-open-latency--records))))

(ert-deftest zettel-workspace-test-open-latency-forgetting-an-open-not-waited-for-is-silent ()
  "An open that was never noted has no token, and leaves nothing to record."
  (zettel-workspace-test-open-latency--with
    ;; Act
    (zettel-workspace-open-latency-forget nil "refused")
    ;; Assert
    (should-not zettel-workspace-test-open-latency--records)))

(ert-deftest zettel-workspace-test-open-latency-a-second-open-keeps-the-first-start ()
  "The user has waited since the first open, however often they ask again."
  (zettel-workspace-test-open-latency--with
    (zettel-workspace-open-latency-start "id-1")
    (zettel-workspace-test-open-latency--pass 3)
    (zettel-workspace-open-latency-start "id-1")
    (zettel-workspace-test-open-latency--pass 1)
    ;; Act
    (zettel-workspace-open-latency-shown "ws-one" "id-1")
    ;; Assert
    (should (equal zettel-workspace-test-open-latency--reported '((:workspace-open-shown 4.0))))))

(ert-deftest zettel-workspace-test-open-latency-one-arrival-ends-every-open-of-it ()
  "The second open of a workspace leaves no start behind once it is shown."
  (zettel-workspace-test-open-latency--with
    (zettel-workspace-open-latency-start "id-1")
    (zettel-workspace-open-latency-start "id-1")
    ;; Act
    (zettel-workspace-open-latency-shown "ws-one" "id-1")
    ;; Assert
    (should-not zettel-workspace-open-latency--started)))

(ert-deftest zettel-workspace-test-open-latency-a-second-refusal-keeps-the-first-start ()
  "The second open's refusal says nothing of the first."
  (zettel-workspace-test-open-latency--with
    (zettel-workspace-open-latency-start "id-1")
    (zettel-workspace-test-open-latency--pass 3)
    (zettel-workspace-open-latency-forget (zettel-workspace-open-latency-start "id-1") "refused")
    (zettel-workspace-test-open-latency--pass 1)
    ;; Act
    (zettel-workspace-open-latency-shown "ws-one" "id-1")
    ;; Assert
    (should (equal zettel-workspace-test-open-latency--reported '((:workspace-open-shown 4.0))))))

(ert-deftest zettel-workspace-test-open-latency-a-first-refusal-keeps-the-second-start ()
  "Once the first open is refused, the wait is the second's."
  (zettel-workspace-test-open-latency--with
    (let ((first (zettel-workspace-open-latency-start "id-1")))
      (zettel-workspace-test-open-latency--pass 3)
      (zettel-workspace-open-latency-start "id-1")
      (zettel-workspace-open-latency-forget first "refused")
      (zettel-workspace-test-open-latency--pass 1)
      ;; Act
      (zettel-workspace-open-latency-shown "ws-one" "id-1")
      ;; Assert
      (should (equal zettel-workspace-test-open-latency--reported '((:workspace-open-shown 1.0)))))))

(ert-deftest zettel-workspace-test-open-latency-an-open-of-a-tab-is-not-started ()
  "A workspace that already has a tab brings no arrival, so none is waited for."
  (zettel-workspace-test-open-latency--with
    ;; Arrange
    (zettel-workspace--ws-put "ws-one" :ref '(:id "id-1"))
    ;; Act
    (zettel-workspace-open-latency-start "id-1")
    ;; Assert
    (should-not zettel-workspace-open-latency--started)))

(ert-deftest zettel-workspace-test-open-latency-an-open-with-no-id-is-not-started ()
  "An open whose ref names no id cannot be matched to an arrival."
  (zettel-workspace-test-open-latency--with
    ;; Act
    (zettel-workspace-open-latency-start nil)
    ;; Assert
    (should (equal zettel-workspace-test-open-latency--records
                   '((debug "elisp.open-latency.not-started reason=no-id"))))))

(ert-deftest zettel-workspace-test-open-latency-an-arrival-at-the-limit-is-measured ()
  "The oldest start still counts at exactly the limit."
  (zettel-workspace-test-open-latency--with
    (zettel-workspace-open-latency-start "id-1")
    (zettel-workspace-test-open-latency--pass zettel-workspace-open-latency-limit-seconds)
    ;; Act
    (zettel-workspace-open-latency-shown "ws-one" "id-1")
    ;; Assert
    (should zettel-workspace-test-open-latency--reported)))

(ert-deftest zettel-workspace-test-open-latency-an-arrival-past-the-limit-reports-nothing ()
  "An arrival long after its open did not come of it."
  (zettel-workspace-test-open-latency--with
    (zettel-workspace-open-latency-start "id-1")
    (zettel-workspace-test-open-latency--pass (1+ zettel-workspace-open-latency-limit-seconds))
    ;; Act
    (zettel-workspace-open-latency-shown "ws-one" "id-1")
    ;; Assert
    (should-not zettel-workspace-test-open-latency--reported)))

(ert-deftest zettel-workspace-test-open-latency-an-overdue-open-is-recorded ()
  "An open that brought no panels says so when it is dropped."
  (zettel-workspace-test-open-latency--with
    (zettel-workspace-open-latency-start "id-1")
    (zettel-workspace-test-open-latency--pass 31)
    ;; Act
    (zettel-workspace-open-latency-start "id-2")
    ;; Assert
    (should (member '(info "elisp.open-latency.overdue id=id-1 age-s=31: the open brought no panels here")
                    zettel-workspace-test-open-latency--records))))

(ert-deftest zettel-workspace-test-open-latency-a-clock-set-back-reports-nothing ()
  "An open whose length is unknown is neither reported nor recorded as shown."
  (zettel-workspace-test-open-latency--with
    (zettel-workspace-open-latency-start "id-1")
    (zettel-workspace-test-open-latency--pass -5)
    ;; Act
    (zettel-workspace-open-latency-shown "ws-one" "id-1")
    ;; Assert
    (should-not zettel-workspace-test-open-latency--reported)
    (should-not (cl-some (lambda (record) (string-match-p "open-latency.shown" (cadr record)))
                         zettel-workspace-test-open-latency--records))))

(provide 'test-open-latency)
;;; test-open-latency.el ends here
