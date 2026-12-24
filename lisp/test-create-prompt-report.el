;;; test-create-prompt-report.el --- ERT tests for Zettel create-prompt-report.el -*- lexical-binding: t; -*-

;;; Commentary:

;; Run with:
;;   zettel test run -ert lisp/test-create-prompt-report.el

;;; Code:

(load (expand-file-name "test-helpers.el" (file-name-directory
                                            (or load-file-name buffer-file-name)))
      nil t)

(defvar zettel-workspace-test-create-prompt-report--sent nil
  "Every report sent, newest first, as (CONN REQUEST KEYS), never answered here.")
(defvar zettel-workspace-test-create-prompt-report--records nil
  "Every record, newest first, as (LEVEL TEXT).")
(defvar zettel-workspace-test-create-prompt-report--conn nil
  "The daemon link of the test, nil for none.
A real connection: the module reads it through its inlined accessor, which a
stub would never reach.")
(defvar zettel-workspace-test-create-prompt-report--signal nil
  "The error data the rpc signals instead of sending, nil to send.")

(defmacro zettel-workspace-test-create-prompt-report--with (link &rest body)
  "Run BODY with an rpc the test answers itself.
A non-nil LINK stands an open daemon link."
  (declare (indent 1))
  `(let ((zettel-workspace-test-create-prompt-report--sent nil)
         (zettel-workspace-test-create-prompt-report--records nil)
         (zettel-workspace-test-create-prompt-report--conn
          (and ,link (zettel-workspace-connect-connection-create :address "127.0.0.1:1")))
         (zettel-workspace-test-create-prompt-report--signal nil))
     (cl-letf (((symbol-function 'zettel-workspace-link-live)
                (lambda () zettel-workspace-test-create-prompt-report--conn))
               ((symbol-function 'zettel-workspace--emit-info)
                (lambda (_ws fmt &rest args)
                  (push (list 'info (zettel-workspace-log-site-render fmt args))
                        zettel-workspace-test-create-prompt-report--records)))
               ((symbol-function 'zettel-workspace--emit-error)
                (lambda (_ws fmt &rest args)
                  (push (list 'error (zettel-workspace-log-site-render fmt args))
                        zettel-workspace-test-create-prompt-report--records)))
               ((symbol-function 'message)
                (lambda (&rest _) (error "A report draws nothing over the prompt")))
               ((symbol-function 'zettel-workspace-rpc-report-create-prompt)
                (lambda (conn request &rest keys)
                  (when zettel-workspace-test-create-prompt-report--signal
                    (signal 'error zettel-workspace-test-create-prompt-report--signal))
                  (push (list conn request keys) zettel-workspace-test-create-prompt-report--sent))))
       ,@body)))

(defun zettel-workspace-test-create-prompt-report--arms ()
  "Return the event arm of every report sent, oldest first."
  (mapcar (lambda (sent) (plist-get (plist-get (nth 1 sent) :event) :arm))
          (reverse zettel-workspace-test-create-prompt-report--sent)))

(defun zettel-workspace-test-create-prompt-report--answer (key value)
  "Answer the newest report through its KEY callback with VALUE."
  (funcall (plist-get (nth 2 (car zettel-workspace-test-create-prompt-report--sent)) key) value))

(defun zettel-workspace-test-create-prompt-report--errors ()
  "Return the text of every ERROR record."
  (cl-loop for (level text) in zettel-workspace-test-create-prompt-report--records
           when (eq level 'error) collect text))

(ert-deftest zettel-workspace-create-prompt-report-opens-before-the-prompt-is-read ()
  "The opening is out, for the repository, before CREATE runs, and names its id."
  (zettel-workspace-test-create-prompt-report--with t
    (let (id arms)
      ;; Act.
      (zettel-workspace-create-prompt-report-with
       '(:id "r")
       (lambda (given)
         (setq id given arms (zettel-workspace-test-create-prompt-report--arms))
         t))
      ;; Assert.
      (should (equal arms '(:opened)))
      (should (equal (butlast (car zettel-workspace-test-create-prompt-report--sent))
                     (list zettel-workspace-test-create-prompt-report--conn
                           (list :prompt id :event '(:arm :opened :value (:id "r")))))))))

(ert-deftest zettel-workspace-create-prompt-report-gives-each-prompt-its-own-id ()
  "Two prompts never share an id."
  (zettel-workspace-test-create-prompt-report--with t
    (should-not (equal (zettel-workspace-create-prompt-report-with '(:id "r") #'identity)
                       (zettel-workspace-create-prompt-report-with '(:id "r") #'identity)))))

(ert-deftest zettel-workspace-create-prompt-report-a-sent-prompt-is-not-closed ()
  "A prompt whose create was sent after its opening was answered is not closed."
  (zettel-workspace-test-create-prompt-report--with t
    (zettel-workspace-create-prompt-report-with
     '(:id "r")
     (lambda (_id)
       (zettel-workspace-test-create-prompt-report--answer :on-response '(:arm :success))
       t))
    (should (equal (zettel-workspace-test-create-prompt-report--arms) '(:opened)))))

(ert-deftest zettel-workspace-create-prompt-report-an-abandoned-prompt-is-closed ()
  "A prompt whose create answers nil is closed, under the id it opened with."
  (zettel-workspace-test-create-prompt-report--with t
    (zettel-workspace-create-prompt-report-with
     '(:id "r")
     (lambda (_id)
       (zettel-workspace-test-create-prompt-report--answer :on-response '(:arm :success))
       nil))
    (should (equal (zettel-workspace-test-create-prompt-report--arms) '(:opened :closed)))
    (should (equal (plist-get (nth 1 (nth 0 zettel-workspace-test-create-prompt-report--sent)) :prompt)
                   (plist-get (nth 1 (nth 1 zettel-workspace-test-create-prompt-report--sent)) :prompt)))))

(ert-deftest zettel-workspace-create-prompt-report-an-error-closes-and-passes ()
  "An error out of CREATE closes the prompt and still reaches the caller."
  (zettel-workspace-test-create-prompt-report--with t
    (should-error
     (zettel-workspace-create-prompt-report-with
      '(:id "r")
      (lambda (_id)
        (zettel-workspace-test-create-prompt-report--answer :on-response '(:arm :success))
        (user-error "Refused")))
     :type 'user-error)
    (should (equal (zettel-workspace-test-create-prompt-report--arms) '(:opened :closed)))))

(ert-deftest zettel-workspace-create-prompt-report-a-closing-waits-for-the-opening ()
  "A prompt that ended first is closed when its opening is answered, sent or not."
  (dolist (sent '(t nil))
    (zettel-workspace-test-create-prompt-report--with t
      (zettel-workspace-create-prompt-report-with '(:id "r") (lambda (_id) sent))
      (should (equal (zettel-workspace-test-create-prompt-report--arms) '(:opened)))
      ;; Act.
      (zettel-workspace-test-create-prompt-report--answer :on-response '(:arm :success))
      ;; Assert.
      (should (equal (zettel-workspace-test-create-prompt-report--arms) '(:opened :closed))))))

(ert-deftest zettel-workspace-create-prompt-report-a-failed-opening-is-recorded-and-ends-there ()
  "A refused or unanswered opening is an ERROR, never a message or a closing."
  (dolist (answer '((:on-response . (:arm :error :value (:cause (:arm :unknown-repository))))
                    (:on-failure . (:code "unavailable"))))
    (zettel-workspace-test-create-prompt-report--with t
      ;; Act.
      (zettel-workspace-create-prompt-report-with
       '(:id "r")
       (lambda (_id)
         (zettel-workspace-test-create-prompt-report--answer (car answer) (cdr answer))
         nil))
      ;; Assert.
      (should (equal (zettel-workspace-test-create-prompt-report--arms) '(:opened)))
      (should (= 1 (length (zettel-workspace-test-create-prompt-report--errors)))))))

(ert-deftest zettel-workspace-create-prompt-report-a-link-closed-while-typing-is-sent-nothing ()
  "A prompt that ends after its connection closed ends as it would have.
A quit stays a quit and a blank send answers nil, with no report sent on the
closed connection and no ERROR recorded."
  (dolist (end (list (lambda () nil) (lambda () (signal 'quit nil))))
    (zettel-workspace-test-create-prompt-report--with t
      ;; Act.
      (let ((ended (condition-case nil
                       (zettel-workspace-create-prompt-report-with
                        '(:id "r")
                        (lambda (_id)
                          (zettel-workspace-test-create-prompt-report--answer :on-response '(:arm :success))
                          (setf (zettel-workspace-connect-connection-alive-p
                                 zettel-workspace-test-create-prompt-report--conn)
                                nil)
                          (funcall end)))
                     (quit 'quit))))
        ;; Assert.
        (should (eq ended (condition-case nil (funcall end) (quit 'quit)))))
      (should (equal (zettel-workspace-test-create-prompt-report--arms) '(:opened)))
      (should-not (zettel-workspace-test-create-prompt-report--errors))
      (should (cl-some (lambda (record) (string-match-p "link-closed" (nth 1 record)))
                       zettel-workspace-test-create-prompt-report--records)))))

(ert-deftest zettel-workspace-create-prompt-report-a-call-that-signals-never-stops-the-create ()
  "An rpc that signals is one ERROR, and CREATE still runs and is answered."
  (zettel-workspace-test-create-prompt-report--with t
    (setq zettel-workspace-test-create-prompt-report--signal '("refused by the encoder"))
    (should (eq 'created (zettel-workspace-create-prompt-report-with '(:id "r") (lambda (_id) 'created))))
    (should (= 1 (length (zettel-workspace-test-create-prompt-report--errors))))
    (should (string-match-p "refused by the encoder"
                            (car (zettel-workspace-test-create-prompt-report--errors))))))

(ert-deftest zettel-workspace-create-prompt-report-with-no-link-still-creates ()
  "With no daemon link nothing is reported, and CREATE runs and is answered."
  (zettel-workspace-test-create-prompt-report--with nil
    (should (eq 'created (zettel-workspace-create-prompt-report-with '(:id "r") (lambda (_id) 'created))))
    (should-not zettel-workspace-test-create-prompt-report--sent)
    (should-not (zettel-workspace-test-create-prompt-report--errors))))

(provide 'test-create-prompt-report)
;;; test-create-prompt-report.el ends here
