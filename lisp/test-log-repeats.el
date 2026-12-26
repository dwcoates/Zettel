;;; test-log-repeats.el --- ERT tests for log-repeats.el -*- lexical-binding: t; -*-

;;; Commentary:

;; WHAT THIS GUARDS: that Emacs's log writer counts a repeated record as
;; logging-contract.md "Repeated records" says, held to the cases every writer
;; is held to (proto/vocab/log-repeats.json); that two records which differ in
;; anything are never taken for one; that what is held is bounded, with one
;; timer and only while a repeat waits; and that every count is written, or
;; said on the terminal when it cannot be.
;;
;; Records go through the real emitter into real files under a throwaway
;; directory.  The clock and the timer are the test's own: nothing waits.

;;; Code:

(load (expand-file-name "test-helpers.el" (file-name-directory
                                           (or load-file-name buffer-file-name)))
      nil t)

(require 'cl-lib)
(require 'log-repeats)

(defvar persp-nil-name)
(defvar zettel-perspectives-main-name)

;;;; ---- Harness ----

(defconst zettel-workspace-test-log-repeats--epoch 1766577600000000
  "The clock, in microseconds, as a test begins.")

(defvar zettel-workspace-test-log-repeats--now nil "The test's clock, in microseconds.")
(defvar zettel-workspace-test-log-repeats--timers nil "The timers armed: (DUE . FUNCTION).")
(defvar zettel-workspace-test-log-repeats--wrote nil
  "Every line written, newest first: (MS PATH RECORD).")
(defvar zettel-workspace-test-log-repeats--said nil "Every message shown, newest first.")
(defvar zettel-workspace-test-log-repeats--refuse nil
  "Function given each line's path; non-nil refuses the line.")

(defconst zettel-workspace-test-log-repeats--central '(:zettel-workspace-central "a test's own record")
  "The scope of a central record.")

(defun zettel-workspace-test-log-repeats--ms ()
  "Return the milliseconds since the test began."
  (/ (- zettel-workspace-test-log-repeats--now zettel-workspace-test-log-repeats--epoch) 1000))

(defun zettel-workspace-test-log-repeats--set-ms (ms)
  "Set the clock to MS after the test began, calling no timer."
  (setq zettel-workspace-test-log-repeats--now
        (+ zettel-workspace-test-log-repeats--epoch (* 1000 ms))))

(defun zettel-workspace-test-log-repeats--advance-to (ms)
  "Let the clock run to MS after the test began, calling each timer as it is due."
  (let ((end (+ zettel-workspace-test-log-repeats--epoch (* 1000 ms))) next)
    (while (and (setq next (car (sort (copy-sequence zettel-workspace-test-log-repeats--timers)
                                      :key #'car)))
                (<= (car next) end))
      (setq zettel-workspace-test-log-repeats--timers (delq next zettel-workspace-test-log-repeats--timers)
            zettel-workspace-test-log-repeats--now (max (car next) zettel-workspace-test-log-repeats--now))
      (funcall (cdr next)))
    (setq zettel-workspace-test-log-repeats--now end)))

(defmacro zettel-workspace-test-log-repeats--with-writer (&rest body)
  "Run BODY with counting open, the file on, and the clock and timers the test's.
DIR is bound to a directory of the test's own, which holds the central log."
  (declare (indent 0))
  `(zettel-workspace-test--with-clean-state
     (let* ((dir (file-name-as-directory (file-truename (make-temp-file "zettel-log-repeats-" t))))
            (append-line (symbol-function 'zettel-workspace--log-append-line))
            (zettel-workspace-log-repeats--files (make-hash-table :test #'equal))
            (zettel-workspace-log-repeats--timer nil)
            (zettel-workspace-log-repeats--due nil)
            (zettel-workspace-log-repeats--waiting 0)
            (zettel-workspace-log-repeats--closed nil)
            (zettel-workspace-test-log-repeats--now zettel-workspace-test-log-repeats--epoch)
            (zettel-workspace-test-log-repeats--timers nil)
            (zettel-workspace-test-log-repeats--wrote nil)
            (zettel-workspace-test-log-repeats--said nil)
            (zettel-workspace-test-log-repeats--refuse #'ignore)
            (zettel-workspace-log-repeats-clock (lambda () zettel-workspace-test-log-repeats--now))
            (zettel-workspace-log-repeats-start-timer
             (lambda (seconds function)
               (let ((timer (cons (+ zettel-workspace-test-log-repeats--now (round (* seconds 1000000)))
                                  function)))
                 (push timer zettel-workspace-test-log-repeats--timers)
                 timer)))
            (zettel-workspace-log-repeats-stop-timer
             (lambda (timer)
               (setq zettel-workspace-test-log-repeats--timers
                     (delq timer zettel-workspace-test-log-repeats--timers))))
            (zettel-workspace-log-to-file t)
            (zettel-workspace-log-file-level 'info)
            (zettel-workspace-log-file-name (expand-file-name "central.log" dir))
            (zettel-workspace--workspace-log-targets (make-hash-table :test #'equal))
            (zettel-workspace--departed-log-workspaces (make-hash-table :test #'equal))
            (zettel-workspace--unroutable-log-workspaces (make-hash-table :test #'equal))
            (zettel-workspace--pending-sink-opened nil))
       (unwind-protect
           (cl-letf (((symbol-function 'message)
                      (lambda (format &rest args)
                        (push (apply #'format format args) zettel-workspace-test-log-repeats--said)))
                     ((symbol-function 'zettel-workspace--note-sink-opened) #'ignore)
                     ((symbol-function 'zettel-workspace--log-append-line)
                      (lambda (path line)
                        (when (funcall zettel-workspace-test-log-repeats--refuse path)
                          (signal 'file-error (list "Writing" "no space" path)))
                        (push (list (zettel-workspace-test-log-repeats--ms) path
                                    (json-parse-string (decode-coding-string line 'utf-8)))
                              zettel-workspace-test-log-repeats--wrote)
                        (funcall append-line path line))))
             ,@body)
         (delete-directory dir t)))))

(defun zettel-workspace-test-log-repeats--records ()
  "Return every record written, oldest first."
  (mapcar (lambda (wrote) (nth 2 wrote)) (reverse zettel-workspace-test-log-repeats--wrote)))

(defun zettel-workspace-test-log-repeats--repeats (record)
  "Return how many repeats RECORD counts, or nil when it is no count."
  (gethash "repeats" (gethash "context" record)))

(defun zettel-workspace-test-log-repeats--shape ()
  "Return each record written, oldest first, as `full' or its count of repeats."
  (mapcar (lambda (record) (or (zettel-workspace-test-log-repeats--repeats record) 'full))
          (zettel-workspace-test-log-repeats--records)))

(defun zettel-workspace-test-log-repeats--info (scope path n)
  "Log one info record for SCOPE, of PATH and N."
  (zettel-workspace--info scope "elisp.test.read {path} in {n}" :path path :n n))

(defun zettel-workspace-test-log-repeats--central (path n)
  "Log one central info record of PATH and N."
  (zettel-workspace-test-log-repeats--info zettel-workspace-test-log-repeats--central path n))

(defun zettel-workspace-test-log-repeats--workspace (name dir)
  "Register workspace NAME with a directory of its own under DIR and return it."
  (let ((project (expand-file-name name dir)))
    (make-directory project)
    (let ((zettel-workspace-log-to-file nil))
      (zettel-workspace--ws-put name :project-dir project))
    name))

(defun zettel-workspace-test-log-repeats--holds ()
  "Return how many records are held open, over every file."
  (let ((open 0))
    (maphash (lambda (_sink file) (cl-incf open (zettel-workspace-log-repeats--file-open file)))
             zettel-workspace-log-repeats--files)
    open))

;;;; ---- The cases every writer is held to ----

(defun zettel-workspace-test-log-repeats--vocab ()
  "Return the shared contract, proto/vocab/log-repeats.json."
  (with-temp-buffer
    (insert-file-contents (expand-file-name "proto/vocab/log-repeats.json" zettel-workspace-test--module-root))
    (json-parse-buffer :object-type 'alist :array-type 'list)))

(defun zettel-workspace-test-log-repeats--case-site (context measuring)
  "Return the site of a contract case's call, naming CONTEXT and MEASURING."
  (let ((site (zettel-workspace-log-site-make "f" "read {path} in {elapsed_ms} ms"
                                              '("path" "elapsed_ms") nil measuring))
        (extra (cl-set-difference (mapcar (lambda (field) (symbol-name (car field))) context)
                                  '("path" "elapsed_ms") :test #'equal)))
    ;; A template that does not place a value it names is refused at expansion,
    ;; so the case that names a count's field is given it here.
    (when extra
      (setq site (copy-sequence site))
      (aset site 3 (vconcat (aref site 3) extra))
      (aset site 4 (make-vector (length (aref site 3)) nil)))
    site))

(defun zettel-workspace-test-log-repeats--case-values (context)
  "Return the values of a contract case's CONTEXT, in its site's order."
  (let ((site (zettel-workspace-test-log-repeats--case-site context nil)))
    (mapcar (lambda (name) (alist-get (intern name) context))
            (zettel-workspace-log-site-names site))))

(defun zettel-workspace-test-log-repeats--case-wrote (ms record)
  "Return what RECORD, written at MS, says in a contract case's own shape."
  (let* ((context (copy-hash-table (gethash "context" record)))
         (count (and (gethash "first_repeat" context)
                     (list (gethash "repeats" context) (gethash "first_repeat" context)
                           (gethash "last_repeat" context)))))
    (when count
      (dolist (field zettel-workspace-log-repeats-count-fields) (remhash field context)))
    (list ms (gethash "message" record)
          (sort (let (fields) (maphash (lambda (name value)
                                         (push (cons name (if (hash-table-p value)
                                                              (list (gethash "least" value) (gethash "greatest" value))
                                                            value))
                                               fields))
                                       context)
                     fields)
                :key #'car)
          count)))

(defun zettel-workspace-test-log-repeats--case-wants (written)
  "Return the contract's WRITTEN record in the shape of `--case-wrote'."
  (let-alist written
    (list .at_ms .message
          (sort (mapcar (lambda (field)
                          (cons (symbol-name (car field))
                                (if (consp (cdr field))
                                    (list (alist-get 'least (cdr field)) (alist-get 'greatest (cdr field)))
                                  (cdr field))))
                        .context)
                :key #'car)
          (and .count
               (cl-flet ((stamp (ms) (zettel-workspace--log-rfc3339-timestamp
                                      (cons (+ zettel-workspace-test-log-repeats--epoch (* 1000 ms)) 1000000))))
                 (list .count.repeats (stamp .count.first_repeat_ms) (stamp .count.last_repeat_ms)))))))

(ert-deftest zettel-workspace-test-log-repeats-passes-every-contract-case ()
  "Each case of the shared contract writes exactly the records it names."
  (dolist (case (alist-get 'cases (zettel-workspace-test-log-repeats--vocab)))
    (ert-info ((alist-get 'name case))
      (zettel-workspace-test-log-repeats--with-writer
        ;; Arrange
        (let-alist case
          (setq zettel-workspace-log-file-level 'debug)
          ;; Act
          (dolist (record .records)
            (let-alist record
              (zettel-workspace-test-log-repeats--advance-to .at_ms)
              (zettel-workspace--emit-log-record
               zettel-workspace-test-log-repeats--central .level "normal"
               (zettel-workspace-test-log-repeats--case-site .context (alist-get 'measuring case))
               (zettel-workspace-test-log-repeats--case-values .context))))
          (zettel-workspace-test-log-repeats--advance-to .ends_ms)
          ;; Assert
          (should (equal (mapcar (lambda (wrote) (zettel-workspace-test-log-repeats--case-wrote (nth 0 wrote) (nth 2 wrote)))
                                 (reverse zettel-workspace-test-log-repeats--wrote))
                         (mapcar #'zettel-workspace-test-log-repeats--case-wants .written))))))))

(ert-deftest zettel-workspace-test-log-repeats-window-is-the-contracts ()
  "The window, the count's fields and the levels never folded are the contract's."
  (let-alist (zettel-workspace-test-log-repeats--vocab)
    (should (= zettel-workspace-log-repeats-window (* 1000000 .window_seconds)))
    (should (equal (sort (copy-sequence zettel-workspace-log-repeats-count-fields))
                   (sort (mapcar #'cdr .count_fields))))
    (let ((site (zettel-workspace-test-log-repeats--case-site nil nil))
          (zettel-workspace-log-repeats--closed nil))
      (should (zettel-workspace-log-repeats-foldable-p "info" site))
      (dolist (level .never_folded_levels)
        (should-not (zettel-workspace-log-repeats-foldable-p level site))))))

(ert-deftest zettel-workspace-test-log-repeats-a-count-has-its-records-own-fields ()
  "A count carries every top-level field its repeated record carries."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let ((ws (zettel-workspace-test-log-repeats--workspace "alpha" dir)))
      (cl-letf (((symbol-function 'zettel-workspace--ws-daemon-log-id) (lambda (_ws) "0123456789abcdef"))
                ((symbol-function 'zettel-workspace--ws-observed-zettel-session-id) (lambda (_ws) "zs"))
                ((symbol-function 'zettel-workspace--ws-observed-claude-session-id) (lambda (_ws) "cs")))
        ;; Act
        (zettel-workspace--with-log-context
         ws "r-1" (lambda () (dotimes (_ 2) (zettel-workspace-test-log-repeats--info ws "a" 1))))
        (zettel-workspace-test-log-repeats--advance-to 60000)))
    ;; Assert
    (pcase-let ((`(,full ,count) (zettel-workspace-test-log-repeats--records)))
      (dolist (field (append (alist-get 'identity_fields (zettel-workspace-test-log-repeats--vocab)) nil))
        (ert-info (field)
          (should (gethash field full))
          (should (equal (gethash field full) (gethash field count)))))
      (should (equal (gethash "workspace_dir_hash" (gethash "context" full))
                     (gethash "workspace_dir_hash" (gethash "context" count)))))))

;;;; ---- What repeats, and what does not ----

(ert-deftest zettel-workspace-test-log-repeats-another-identity-is-another-record ()
  "Records of another session, request or workspace id are never folded together."
  (dolist (differs '(zettel-workspace--ws-daemon-log-id
                     zettel-workspace--ws-observed-zettel-session-id
                     zettel-workspace--ws-observed-claude-session-id))
    (ert-info ((symbol-name differs))
      (zettel-workspace-test-log-repeats--with-writer
        ;; Arrange
        (let ((ws (zettel-workspace-test-log-repeats--workspace "alpha" dir)) (id nil))
          (cl-letf (((symbol-function differs) (lambda (_ws) id)))
            ;; Act
            (dolist (next '("one" "two"))
              (setq id next)
              (zettel-workspace-test-log-repeats--info ws "a" 1))))
        ;; Assert
        (should (equal (zettel-workspace-test-log-repeats--shape) '(full full)))))))

(ert-deftest zettel-workspace-test-log-repeats-another-request-is-another-record ()
  "The same record said under two requests is written for each."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Act
    (dolist (request '("r-1" "r-2" nil))
      (zettel-workspace--with-log-context
       nil request (lambda () (zettel-workspace-test-log-repeats--central "a" 1))))
    ;; Assert
    (should (equal (mapcar (lambda (record) (gethash "request_id" record))
                           (zettel-workspace-test-log-repeats--records))
                   '("r-1" "r-2" nil)))))

(ert-deftest zettel-workspace-test-log-repeats-two-workspaces-never-fold-together ()
  "One record said for two workspaces is written to each one's log."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Act
    (dolist (name '("alpha" "beta"))
      (zettel-workspace-test-log-repeats--info
       (zettel-workspace-test-log-repeats--workspace name dir) "a" 1))
    ;; Assert
    (should (equal (zettel-workspace-test-log-repeats--shape) '(full full)))
    (should (= 2 (length (delete-dups (mapcar #'cadr zettel-workspace-test-log-repeats--wrote)))))))

(ert-deftest zettel-workspace-test-log-repeats-two-names-in-the-central-log-never-fold ()
  "Two workspaces with no log of their own, or two perspectives, stay apart."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (cl-letf (((symbol-function 'zettel-workspace--claim-central-log-fallback) #'ignore))
      ;; Act
      (zettel-workspace-test-log-repeats--info "gone-a" "a" 1)
      (zettel-workspace-test-log-repeats--info "gone-b" "a" 1)
      (zettel-workspace-test-log-repeats--info "gone-a" "a" 1)
      (zettel-workspace-test-log-repeats--advance-to 60000))
    ;; Assert
    (should (equal (mapcar (lambda (record) (gethash "unroutable_workspace" record))
                           (zettel-workspace-test-log-repeats--records))
                   '("gone-a" "gone-b" "gone-a")))
    (should (equal (zettel-workspace-test-log-repeats--shape) '(full full 1)))))

(ert-deftest zettel-workspace-test-log-repeats-two-pseudo-perspectives-never-fold ()
  "Records of two perspectives with no workspace stay apart, and a count names its own."
  (zettel-workspace-test-log-repeats--with-writer
    (let ((persp-nil-name "none") (zettel-perspectives-main-name "main"))
      ;; Act: the central log's own record is a third.
      (dolist (scope `("none" "main" ,zettel-workspace-test-log-repeats--central "none"))
        (zettel-workspace-test-log-repeats--info scope "a" 1))
      (zettel-workspace-test-log-repeats--advance-to 60000))
    ;; Assert
    (should (equal (mapcar (lambda (record) (gethash "pseudo_workspace" record))
                           (zettel-workspace-test-log-repeats--records))
                   '("none" "main" nil "none")))
    (should (equal (zettel-workspace-test-log-repeats--shape) '(full full full 1)))))

(ert-deftest zettel-workspace-test-log-repeats-two-sites-never-fold-together ()
  "Two calls that write the same text are two sites."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Act
    (zettel-workspace--info zettel-workspace-test-log-repeats--central "elisp.test.one {n}" :n 1)
    (zettel-workspace--info zettel-workspace-test-log-repeats--central "elisp.test.{n} 1" :n "one")
    ;; Assert
    (should (equal (zettel-workspace-test-log-repeats--shape) '(full full)))))

(ert-deftest zettel-workspace-test-log-repeats-a-verbose-record-is-another ()
  "An info record's verbosity is part of what it says, and its count keeps it."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let ((message (zettel-workspace--log-msg "elisp.test.verbosity {n}" :n 1)))
      ;; Act
      (dolist (verbosity '("normal" "verbose" "verbose"))
        (zettel-workspace--emit-log-record zettel-workspace-test-log-repeats--central "info" verbosity
                                           (car message) (cdr message))))
    (zettel-workspace-test-log-repeats--advance-to 60000)
    ;; Assert
    (should (equal (mapcar (lambda (record) (gethash "verbosity" record)) (zettel-workspace-test-log-repeats--records))
                   '("normal" "verbose" "verbose")))))

(ert-deftest zettel-workspace-test-log-repeats-values-a-record-tells-apart-never-fold ()
  "Two calls whose records would differ are both written, whatever differs."
  (pcase-dolist (`(,name ,one ,other)
                 `(("a number and its digits" (3 "x") ("3" "x"))
                   ("an integer and a float" (1 "x") (1.0 "x"))
                   ("where one text ends and the next begins" ("ab" "c") ("a" "bc"))
                   ("which value is the length of the other" (3 "abc") ("abc" 3))
                   ("one character deep in a long text"
                    (,(make-string 5000 ?a) "x")
                    (,(concat (make-string 2503 ?a) "b" (make-string 2496 ?a)) "x"))
                   ("two lists" ((a b) "x") ((a c) "x"))
                   ("zero and negative zero" (0.0 "x") (-0.0 "x"))))
    (ert-info (name)
      (zettel-workspace-test-log-repeats--with-writer
        ;; Act
        (apply #'zettel-workspace-test-log-repeats--central one)
        (apply #'zettel-workspace-test-log-repeats--central other)
        ;; Assert
        (should (equal (zettel-workspace-test-log-repeats--shape) '(full full)))))))

(ert-deftest zettel-workspace-test-log-repeats-values-a-record-shows-alike-fold ()
  "Two calls whose records would be equal are one, and the count shows the value."
  (pcase-dolist (`(,name ,one ,other ,shown)
                 `(("a symbol and its name" foo "foo" "foo")
                   ("nil and its name" nil "nil" "nil")
                   ("two equal lists" ,(list 'a "b") ,(list 'a "b") "(a b)")
                   ("a text with properties and one without" ,(propertize "x" 'face 'bold) "x" "x")
                   ("an unending float" 1.0e+INF 1.0e+INF "1.0e+INF")))
    (ert-info (name)
      (zettel-workspace-test-log-repeats--with-writer
        ;; Act
        (zettel-workspace-test-log-repeats--central one 1)
        (zettel-workspace-test-log-repeats--central other 1)
        (zettel-workspace-test-log-repeats--advance-to 60000)
        ;; Assert
        (should (equal (zettel-workspace-test-log-repeats--shape) '(full 1)))
        (dolist (record (zettel-workspace-test-log-repeats--records))
          (should (equal (gethash "path" (gethash "context" record)) shown))
          (should (equal (gethash "message" record) (format "elisp.test.read %s in 1" shown))))))))

(ert-deftest zettel-workspace-test-log-repeats-a-printed-value-counts-as-it-was-printed ()
  "A value `prin1' prints is told apart as printed, and its count shows it so."
  (pcase-dolist (`(,value ,other ,shown)
                 `(("a b" ,(intern "a b") "\"a b\"")
                   (nil "nil" "nil")
                   ((1 "x") "(1 \"x\")" "(1 \"x\")")
                   (,(propertize "p" 'k 1) "p" "#(\"p\" 0 1 (k 1))")
                   (7 "7" "7")))
    (ert-info ((format "%S" value))
      (zettel-workspace-test-log-repeats--with-writer
        ;; Act
        (dolist (said (list value other value))
          (zettel-workspace--info zettel-workspace-test-log-repeats--central
                                  "elisp.test.printed {v}" :v (prin1-to-string said)))
        (zettel-workspace-test-log-repeats--advance-to 60000)
        ;; Assert
        (should (equal (zettel-workspace-test-log-repeats--shape) '(full full 1)))
        (should (equal (gethash "v" (gethash "context" (nth 2 (zettel-workspace-test-log-repeats--records))))
                       shown))))))

(ert-deftest zettel-workspace-test-log-repeats-a-value-changed-by-its-caller-changes-nothing-held ()
  "A string or a list its caller changes afterwards is held as it was said."
  (pcase-dolist (`(,value ,change ,as-said)
                 (list (list (copy-sequence "abc") (lambda (value) (aset value 0 ?x)) "abc")
                       (list (list 'a 'b) (lambda (value) (setcar value 'x)) '(a b))))
    (ert-info ((format "%S" as-said))
      (zettel-workspace-test-log-repeats--with-writer
        ;; Act
        (zettel-workspace-test-log-repeats--central value 1)
        (funcall change value)
        (zettel-workspace-test-log-repeats--central value 1)
        (zettel-workspace-test-log-repeats--central as-said 1)
        (zettel-workspace-test-log-repeats--advance-to 60000)
        ;; Assert
        (should (equal (zettel-workspace-test-log-repeats--shape) '(full full 1)))
        (should (equal (gethash "message" (nth 2 (zettel-workspace-test-log-repeats--records)))
                       (format "elisp.test.read %s in 1" as-said)))))))

(ert-deftest zettel-workspace-test-log-repeats-a-value-in-the-operation-is-in-the-counts ()
  "A count's operation names the value its record's operation names."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Act
    (dotimes (_ 2)
      (zettel-workspace--info zettel-workspace-test-log-repeats--central "elisp.test.{op}-done n={n}" :op "finish" :n 1))
    (zettel-workspace-test-log-repeats--advance-to 60000)
    ;; Assert
    (should (equal (mapcar (lambda (record) (gethash "operation" record)) (zettel-workspace-test-log-repeats--records))
                   (make-list 2 "zettel.elisp-test-finish-done-n-s")))))

;;;; ---- What every call still does ----

(ert-deftest zettel-workspace-test-log-repeats-a-repeat-is-shown-each-time ()
  "A repeat's message is shown as its record's was, and answers non-nil."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Act
    (let ((answers (cl-loop repeat 3 collect (zettel-workspace-test-log-repeats--central "a" 1))))
      ;; Assert
      (should (= 1 (length zettel-workspace-test-log-repeats--wrote)))
      (should (cl-every #'identity answers))
      (should (= 3 (cl-count-if (lambda (said) (string-match-p "elisp\\.test\\.read a in 1" said))
                                zettel-workspace-test-log-repeats--said))))))

(ert-deftest zettel-workspace-test-log-repeats-a-repeat-reaches-a-live-log-buffer ()
  "A live log buffer that shows info records shows each repeat as well."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let ((ws (zettel-workspace-test-log-repeats--workspace "alpha" dir)) (shown 0)
          (zettel-workspace--workspace-log-buffer-enabled t)
          (zettel-workspace-log-buffer-level 'info))
      (cl-letf (((symbol-function 'zettel-workspace--append-workspace-log)
                 (lambda (_ws text) (when (json-parse-string text) (cl-incf shown)))))
        ;; Act
        (dotimes (_ 3) (zettel-workspace-test-log-repeats--info ws "a" 1)))
      ;; Assert
      (should (= shown 3))
      (should (= 1 (length zettel-workspace-test-log-repeats--wrote))))))

(ert-deftest zettel-workspace-test-log-repeats-a-repeat-builds-no-record ()
  "A repeat nobody sees as a record is never turned into one."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (zettel-workspace-test-log-repeats--central "a" 1)
    (cl-letf (((symbol-function 'zettel-workspace--log-record)
               (lambda (&rest _) (ert-fail "a repeat was built"))))
      ;; Act / Assert
      (zettel-workspace-test-log-repeats--central "a" 1))))

(ert-deftest zettel-workspace-test-log-repeats-a-repeats-identity-is-checked ()
  "A repeat whose identity is broken signals as its record would have."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let ((ws (zettel-workspace-test-log-repeats--workspace "alpha" dir)))
      (zettel-workspace-test-log-repeats--info ws "a" 1)
      (cl-letf (((symbol-function 'zettel-workspace--ws-observed-zettel-session-id) (lambda (_ws) 7)))
        ;; Act / Assert
        (should-error (zettel-workspace-test-log-repeats--info ws "a" 1))))))

(ert-deftest zettel-workspace-test-log-repeats-a-routing-error-is-recorded-each-time ()
  "A record nothing attributes is written with its error each time."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (cl-letf (((symbol-function 'zettel-workspace--resolve-log-workspace)
               (lambda (&rest _) (list :routing-error t :offender nil :reason "nothing names it")))
              ((symbol-function 'zettel-workspace--note-unroutable-log-workspace) #'ignore))
      ;; Act
      (dotimes (_ 2) (zettel-workspace-test-log-repeats--info nil "a" 1)))
    ;; Assert
    (should (equal (mapcar (lambda (record) (gethash "level" record)) (zettel-workspace-test-log-repeats--records))
                   '("error" "info" "error" "info")))))

(ert-deftest zettel-workspace-test-log-repeats-with-the-file-off-nothing-is-held ()
  "Records that reach no file are neither held nor counted."
  (zettel-workspace-test-log-repeats--with-writer
    (setq zettel-workspace-log-to-file nil)
    ;; Act
    (dotimes (_ 2) (zettel-workspace-test-log-repeats--central "a" 1))
    ;; Assert
    (should (= 0 (zettel-workspace-test-log-repeats--holds)))
    (should-not zettel-workspace-test-log-repeats--timers)))

(ert-deftest zettel-workspace-test-log-repeats-a-record-near-the-cap-is-written-each-time ()
  "Only a record whose count is sure to fit is held, and a cut one is an error's."
  (pcase-dolist (`(,chars ,levels) '((12000 ("error" "error")) (9000 ("info" "info")) (2000 ("info"))))
    (ert-info ((format "%d characters" chars))
      (zettel-workspace-test-log-repeats--with-writer
        ;; Arrange: the text stands in the message and in the context.
        (let ((zettel-workspace-log-record-max-bytes 20000))
          ;; Act
          (dotimes (_ 2) (zettel-workspace-test-log-repeats--central (make-string chars ?a) 1)))
        ;; Assert
        (should (equal (mapcar (lambda (record) (gethash "level" record)) (zettel-workspace-test-log-repeats--records))
                       levels))
        (should (= (if (cdr levels) 0 1) (zettel-workspace-test-log-repeats--holds)))))))

(ert-deftest zettel-workspace-test-log-repeats-the-count-of-the-longest-record-held-fits ()
  "The largest record that is held has a count written whole, at info."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange: the longest text whose record is no more than half the cap.
    (let* ((zettel-workspace-log-record-max-bytes 20000)
           (size (lambda (chars)
                   (zettel-workspace-test-log-repeats--central (make-string chars ?a) 1)
                   (string-bytes (json-serialize (nth 2 (car zettel-workspace-test-log-repeats--wrote))))))
           (chars (+ 1000 (/ (- 10000 (funcall size 1000)) 2)))
           (text (make-string chars ?a)))
      ;; Act
      (dotimes (_ 2) (zettel-workspace-test-log-repeats--central text 1))
      (zettel-workspace-test-log-repeats--advance-to 60000)
      ;; Assert
      (should (< 9900 (funcall size chars) 10001))
      (let ((count (nth 2 (zettel-workspace-test-log-repeats--records))))
        (should (= 1 (zettel-workspace-test-log-repeats--repeats count)))
        (should (equal (gethash "level" count) "info"))
        (should (equal (gethash "path" (gethash "context" count)) text))))))

(ert-deftest zettel-workspace-test-log-repeats-a-refused-record-is-never-counted-against ()
  "A record its file refused is not held, so the next like it is written."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (setq zettel-workspace-test-log-repeats--refuse #'identity)
    (should-error (zettel-workspace-test-log-repeats--central "a" 1))
    (setq zettel-workspace-test-log-repeats--refuse #'ignore)
    ;; Act
    (zettel-workspace-test-log-repeats--central "a" 1)
    ;; Assert
    (should (equal (zettel-workspace-test-log-repeats--shape) '(full)))))

;;;; ---- A field that only measures ----

(defun zettel-workspace-test-log-repeats--timed (ms)
  "Log one central record that took MS, a field that only measures."
  (zettel-workspace--info zettel-workspace-test-log-repeats--central
                          "elisp.test.timed took {ms} ms" :ms (zettel-workspace-log-measuring ms)))

(ert-deftest zettel-workspace-test-log-repeats-a-range-of-one-value-is-shown-once ()
  "Repeats that all measured alike are shown as that measure."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Act
    (dolist (ms '(9 4 4)) (zettel-workspace-test-log-repeats--timed ms))
    (zettel-workspace-test-log-repeats--advance-to 60000)
    ;; Assert
    (let ((count (cadr (zettel-workspace-test-log-repeats--records))))
      (should (equal (gethash "message" count) "elisp.test.timed took 4 ms"))
      (should (equal (list (gethash "least" (gethash "ms" (gethash "context" count)))
                           (gethash "greatest" (gethash "ms" (gethash "context" count))))
                     '(4 4))))))

(ert-deftest zettel-workspace-test-log-repeats-a-measure-that-is-no-number-is-refused ()
  "A field that only measures and holds no number is its call's defect."
  (zettel-workspace-test-log-repeats--with-writer
    (should-error (zettel-workspace-test-log-repeats--timed "9 ms"))
    (should-error (zettel-workspace-test-log-repeats--timed nil))
    (should-not zettel-workspace-test-log-repeats--wrote)))

;;;; ---- The one timer ----

(ert-deftest zettel-workspace-test-log-repeats-no-timer-until-a-record-repeats ()
  "A record that did not repeat arms nothing; its first repeat arms one timer."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Act / Assert
    (zettel-workspace-test-log-repeats--central "a" 1)
    (should-not zettel-workspace-test-log-repeats--timers)
    (zettel-workspace-test-log-repeats--set-ms 100)
    (dotimes (_ 3) (zettel-workspace-test-log-repeats--central "a" 1))
    (should (equal (mapcar #'car zettel-workspace-test-log-repeats--timers)
                   (list (+ zettel-workspace-test-log-repeats--epoch 60000000))))))

(ert-deftest zettel-workspace-test-log-repeats-the-timer-is-for-the-count-due-first ()
  "An older record that repeats after a newer one has the timer brought forward."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (zettel-workspace-test-log-repeats--central "old" 1)
    (zettel-workspace-test-log-repeats--set-ms 5000)
    (zettel-workspace-test-log-repeats--central "new" 1)
    ;; Act
    (zettel-workspace-test-log-repeats--central "new" 1)
    (zettel-workspace-test-log-repeats--central "old" 1)
    ;; Assert
    (should (equal (mapcar #'car zettel-workspace-test-log-repeats--timers)
                   (list (+ zettel-workspace-test-log-repeats--epoch 60000000))))
    (zettel-workspace-test-log-repeats--advance-to 65000)
    (should (equal (mapcar #'car (reverse zettel-workspace-test-log-repeats--wrote))
                   '(0 5000 60000 65000)))
    (should-not zettel-workspace-test-log-repeats--timers)
    (should-not zettel-workspace-log-repeats--timer)))

(ert-deftest zettel-workspace-test-log-repeats-the-timer-stops-with-the-last-count ()
  "Counts written early leave no timer behind."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (dotimes (_ 2) (zettel-workspace-test-log-repeats--central "a" 1))
    ;; Act
    (zettel-workspace-log-repeats-flush-path zettel-workspace-log-file-name)
    ;; Assert
    (should (equal (zettel-workspace-test-log-repeats--shape) '(full 1)))
    (should-not zettel-workspace-test-log-repeats--timers)))

(ert-deftest zettel-workspace-test-log-repeats-the-real-timer-is-a-one-shot ()
  "The production timer runs once, and is one `cancel-timer' stops."
  ;; Act
  (let ((timer (zettel-workspace-log-repeats--start-timer 60.0 #'ignore)))
    (unwind-protect
        ;; Assert
        (progn (should (memq timer timer-list))
               (should-not (timer--repeat-delay timer)))
      (cancel-timer timer))
    (should (eq zettel-workspace-log-repeats-stop-timer #'cancel-timer))))

(ert-deftest zettel-workspace-test-log-repeats-the-real-clock-counts-microseconds ()
  "The production clock is the time of day, in whole microseconds."
  (let ((now (zettel-workspace-log-repeats--now)))
    (should (integerp now))
    (should (< (abs (- (/ now 1e6) (float-time))) 3600))))

(ert-deftest zettel-workspace-test-log-repeats-a-clock-set-back-writes-what-is-held ()
  "A record of a time the clock was set back from is over, its count written."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (zettel-workspace-test-log-repeats--set-ms 3600000)
    (dotimes (_ 2) (zettel-workspace-test-log-repeats--central "a" 1))
    (zettel-workspace-test-log-repeats--set-ms 0)
    ;; Act
    (zettel-workspace-test-log-repeats--central "a" 1)
    ;; Assert
    (should (equal (zettel-workspace-test-log-repeats--shape) '(full 1 full)))))

(ert-deftest zettel-workspace-test-log-repeats-a-record-ahead-of-a-clock-set-back-is-over ()
  "One said again after the clock went back is over behind an older that is not."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (zettel-workspace-test-log-repeats--central "early" 1)
    (zettel-workspace-test-log-repeats--set-ms 59000)
    (zettel-workspace-test-log-repeats--central "late" 1)
    (zettel-workspace-test-log-repeats--set-ms -2000)
    ;; Act
    (zettel-workspace-test-log-repeats--central "late" 1)
    ;; Assert
    (should (equal (zettel-workspace-test-log-repeats--shape) '(full full full)))))

(ert-deftest zettel-workspace-test-log-repeats-a-clock-set-back-a-little-still-folds ()
  "A clock a moment behind the record written is still in its window."
  (zettel-workspace-test-log-repeats--with-writer
    (zettel-workspace-test-log-repeats--central "a" 1)
    (zettel-workspace-test-log-repeats--set-ms 20)
    (zettel-workspace-test-log-repeats--central "a" 1)
    (zettel-workspace-test-log-repeats--set-ms -10)
    ;; Act
    (zettel-workspace-test-log-repeats--central "a" 1)
    (zettel-workspace-test-log-repeats--advance-to 60000)
    ;; Assert: the first and last repeat are the earliest and the latest.
    (let ((context (gethash "context" (cadr (zettel-workspace-test-log-repeats--records)))))
      (should (= 2 (gethash "repeats" context)))
      (should (string< (gethash "first_repeat" context) (gethash "last_repeat" context))))))

;;;; ---- Bounds ----

(ert-deftest zettel-workspace-test-log-repeats-a-full-table-lets-go-of-its-oldest ()
  "One record too many ends the oldest, whose count comes before that record."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (dotimes (n zettel-workspace-log-repeats-max-records) (zettel-workspace-test-log-repeats--central "a" n))
    (zettel-workspace-test-log-repeats--central "a" 0)
    ;; Act
    (zettel-workspace-test-log-repeats--central "one more" 0)
    ;; Assert
    (should (= zettel-workspace-log-repeats-max-records (zettel-workspace-test-log-repeats--holds)))
    (should (equal (last (zettel-workspace-test-log-repeats--shape) 2) '(1 full)))
    ;; What no longer fits is written in full again, and the rest still fold.
    (let ((written (length zettel-workspace-test-log-repeats--wrote)))
      (zettel-workspace-test-log-repeats--central "a" 2)
      (should (= written (length zettel-workspace-test-log-repeats--wrote)))
      (zettel-workspace-test-log-repeats--central "a" 0)
      (should (= (1+ written) (length zettel-workspace-test-log-repeats--wrote))))))

(ert-deftest zettel-workspace-test-log-repeats-the-text-held-is-bounded ()
  "Records whose text does not fit together end the oldest of them."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let ((half (1+ (/ zettel-workspace-log-repeats-max-chars 2)))
          (zettel-workspace-log-record-max-bytes most-positive-fixnum))
      ;; Act
      (dolist (char '(?a ?b)) (zettel-workspace-test-log-repeats--central (make-string half char) 1))
      ;; Assert
      (should (= 1 (zettel-workspace-test-log-repeats--holds)))
      ;; One that alone is too much is not held at all.
      (dotimes (_ 2) (zettel-workspace-test-log-repeats--central (make-string (* 2 half) ?c) 1))
      (should (= 0 (zettel-workspace-test-log-repeats--holds)))
      (should (equal (zettel-workspace-test-log-repeats--shape) '(full full full full))))))

(ert-deftest zettel-workspace-test-log-repeats-the-files-held-are-bounded ()
  "One file too many ends the one written to longest ago, its count written."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (cl-flet ((in (n) (let ((zettel-workspace-log-file-name (expand-file-name (format "%d.log" n) dir)))
                        (zettel-workspace-test-log-repeats--central "a" 1))))
      (dotimes (n zettel-workspace-log-repeats-max-files) (in n) (zettel-workspace-test-log-repeats--set-ms n))
      (in 0)
      ;; Act
      (in zettel-workspace-log-repeats-max-files)
      ;; Assert
      (should (= zettel-workspace-log-repeats-max-files (hash-table-count zettel-workspace-log-repeats--files)))
      (pcase-let ((`(,_ ,path ,record) (car zettel-workspace-test-log-repeats--wrote)))
        (should (equal (file-name-nondirectory path) "0.log"))
        (should (= 1 (zettel-workspace-test-log-repeats--repeats record)))))))

(ert-deftest zettel-workspace-test-log-repeats-a-quiet-file-keeps-its-table ()
  "The first record after a quiet minute goes into the table its file had."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (zettel-workspace-test-log-repeats--central "a" 1)
    (let ((file (car (zettel-workspace-log-repeats--all-files))))
      (zettel-workspace-test-log-repeats--advance-to 60000)
      ;; Act
      (dotimes (_ 2) (zettel-workspace-test-log-repeats--central "a" 1))
      ;; Assert
      (should (equal (zettel-workspace-log-repeats--all-files) (list file)))
      (should (equal (zettel-workspace-test-log-repeats--shape) '(full full))))))

(ert-deftest zettel-workspace-test-log-repeats-the-timer-empties-a-quiet-file ()
  "What a quiet file holds is let go of as another file's count comes due."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (zettel-workspace-test-log-repeats--central "quiet" 1)
    (let ((zettel-workspace-log-file-name (expand-file-name "other.log" dir)))
      (dotimes (_ 2) (zettel-workspace-test-log-repeats--central "a" 1)))
    ;; Act
    (zettel-workspace-test-log-repeats--advance-to 60000)
    ;; Assert
    (should (= 0 (zettel-workspace-test-log-repeats--holds)))
    (should (= 2 (hash-table-count zettel-workspace-log-repeats--files)))))

(ert-deftest zettel-workspace-test-log-repeats-a-table-grows-as-its-file-needs ()
  "A table starts small, and every record held folds on as it grows."
  (zettel-workspace-test-log-repeats--with-writer
    (cl-flet ((room () (length (zettel-workspace-log-repeats--file-keys
                                (car (zettel-workspace-log-repeats--all-files))))))
      ;; Arrange: the oldest record is not the ring's first as it grows.
      (zettel-workspace-test-log-repeats--central "gone" 0)
      (zettel-workspace-test-log-repeats--set-ms 60000)
      (should (= zettel-workspace-log-repeats--first-room (room)))
      ;; Act
      (dotimes (n zettel-workspace-log-repeats-max-records)
        (zettel-workspace-test-log-repeats--central "a" n)
        (zettel-workspace-test-log-repeats--central "a" (/ n 2)))
      ;; Assert
      (should (= zettel-workspace-log-repeats-max-records (room)))
      (should (= zettel-workspace-log-repeats-max-records (zettel-workspace-test-log-repeats--holds)))
      (should (= (1+ zettel-workspace-log-repeats-max-records)
                 (length zettel-workspace-test-log-repeats--wrote)))
      (zettel-workspace-test-log-repeats--advance-to 120000)
      (let ((counts (nthcdr (1+ zettel-workspace-log-repeats-max-records)
                            (zettel-workspace-test-log-repeats--records))))
        ;; Record 0 is said again by 0 and 1, each other N by 2N and 2N+1.
        (should (equal (mapcar (lambda (count) (gethash "n" (gethash "context" count))) counts)
                       (number-sequence 0 (1- (/ zettel-workspace-log-repeats-max-records 2)))))
        (should (cl-every (lambda (count) (= 2 (zettel-workspace-test-log-repeats--repeats count))) counts))))))

(ert-deftest zettel-workspace-test-log-repeats-the-bounds-are-powers-of-two ()
  "A ring's length is a power of two, which its slots are found by."
  (dolist (room (list zettel-workspace-log-repeats--first-room zettel-workspace-log-repeats-max-records))
    (should (= 1 (logcount room)))))

(ert-deftest zettel-workspace-test-log-repeats-what-is-over-goes-as-its-file-is-written ()
  "A record that never repeated is dropped by the next one after its window."
  (zettel-workspace-test-log-repeats--with-writer
    (dotimes (n 3) (zettel-workspace-test-log-repeats--central "a" n))
    (zettel-workspace-test-log-repeats--advance-to 60000)
    ;; Act
    (zettel-workspace-test-log-repeats--central "b" 1)
    ;; Assert
    (should (= 1 (zettel-workspace-test-log-repeats--holds)))))

;;;; ---- Where a count is written ----

(ert-deftest zettel-workspace-test-log-repeats-a-roll-comes-after-the-counts ()
  "A file about to roll is given its counts first, beside their records."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (dotimes (_ 2) (zettel-workspace-test-log-repeats--central "a" 1))
    ;; Act: any further record rolls.
    (let ((zettel-workspace-log-size-cap-bytes 1))
      (zettel-workspace-test-log-repeats--central "b" 1))
    ;; Assert
    (cl-flet ((lines (path) (with-temp-buffer (insert-file-contents path) (count-lines (point-min) (point-max)))))
      (should (equal (zettel-workspace-test-log-repeats--shape) '(full 1 full)))
      (should (= 2 (lines (concat zettel-workspace-log-file-name ".1"))))
      (should (= 1 (lines zettel-workspace-log-file-name))))))

(ert-deftest zettel-workspace-test-log-repeats-a-count-never-rolls-its-file ()
  "A count goes beside its record even when the file is full."
  (zettel-workspace-test-log-repeats--with-writer
    (dotimes (_ 2) (zettel-workspace-test-log-repeats--central "a" 1))
    ;; Act
    (let ((zettel-workspace-log-size-cap-bytes 1)) (zettel-workspace-test-log-repeats--advance-to 60000))
    ;; Assert
    (should (equal (zettel-workspace-test-log-repeats--shape) '(full 1)))
    (should-not (file-exists-p (concat zettel-workspace-log-file-name ".1")))))

(ert-deftest zettel-workspace-test-log-repeats-a-departure-writes-the-workspaces-counts ()
  "Ordering a workspace's departure writes its counts, into its own log only."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let ((ws (zettel-workspace-test-log-repeats--workspace "alpha" dir)))
      (dotimes (_ 2)
        (zettel-workspace-test-log-repeats--info ws "a" 1)
        (zettel-workspace-test-log-repeats--central "a" 1))
      ;; Act
      (zettel-workspace--log-note-workspace-departing ws))
    ;; Assert
    (should (equal (zettel-workspace-test-log-repeats--shape) '(full full 1)))
    (should (equal (nth 1 (nth 0 zettel-workspace-test-log-repeats--wrote))
                   (nth 1 (nth 2 zettel-workspace-test-log-repeats--wrote))))))

(ert-deftest zettel-workspace-test-log-repeats-forgetting-a-target-writes-its-counts ()
  "A workspace that moves to another log leaves its counts in the old one."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let* ((ws (zettel-workspace-test-log-repeats--workspace "alpha" dir))
           (moved (expand-file-name "moved" dir)))
      (make-directory moved)
      (dotimes (_ 2) (zettel-workspace-test-log-repeats--info ws "a" 1))
      ;; Act
      (zettel-workspace--ws-put ws :project-dir moved))
    ;; Assert
    (should (equal (zettel-workspace-test-log-repeats--shape) '(full 1)))
    (should (= 1 (length (delete-dups (mapcar #'cadr zettel-workspace-test-log-repeats--wrote)))))))

(ert-deftest zettel-workspace-test-log-repeats-a-log-whose-file-moved-leaves-its-counts-behind ()
  "A record written to another file of the same log ends what the old one holds."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let ((one (expand-file-name "one.log" dir)) (two (expand-file-name "two.log" dir)))
      (write-region "" nil one nil 'silent)
      (let ((key (lambda (n) (zettel-workspace-log-repeats-key
                              (car (zettel-workspace--log-msg "elisp.test.moved {n}" :n 1)) (list n)
                              "normal" nil nil nil nil)))
            (now zettel-workspace-test-log-repeats--now))
        (zettel-workspace-log-repeats-hold "sink" one nil (funcall key 1) now)
        (should (zettel-workspace-log-repeats-repeat-p "sink" (funcall key 1) '(1) now))
        ;; Act
        (zettel-workspace-log-repeats-hold "sink" two nil (funcall key 2) now))
      ;; Assert
      (should (equal (mapcar #'cadr zettel-workspace-test-log-repeats--wrote) (list one)))
      (should (= 1 (zettel-workspace-test-log-repeats--holds))))))

(ert-deftest zettel-workspace-test-log-repeats-a-count-whose-file-is-gone-follows-its-workspace ()
  "A count whose file was deleted goes to the log its workspace has now."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let ((ws (zettel-workspace-test-log-repeats--workspace "alpha" dir)))
      (dotimes (_ 2) (zettel-workspace-test-log-repeats--info ws "a" 1))
      (delete-file (nth 1 (car zettel-workspace-test-log-repeats--wrote)))
      ;; Act
      (zettel-workspace-test-log-repeats--advance-to 60000)
      ;; Assert
      (pcase-let ((`(,_ ,path ,count) (car zettel-workspace-test-log-repeats--wrote)))
        (should (= 1 (zettel-workspace-test-log-repeats--repeats count)))
        (should (equal path (plist-get (zettel-workspace--workspace-log-target-entry ws) :target)))
        (should-not (gethash "unroutable_workspace" count))))))

(ert-deftest zettel-workspace-test-log-repeats-a-count-with-no-workspace-log-goes-central ()
  "A count whose workspace and file are both gone names it in the central log."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let ((ws (zettel-workspace-test-log-repeats--workspace "alpha" dir)))
      (dotimes (_ 2) (zettel-workspace-test-log-repeats--info ws "a" 1))
      (delete-file (nth 1 (car zettel-workspace-test-log-repeats--wrote)))
      (delete-directory (expand-file-name "alpha" dir) t)
      ;; Act
      (zettel-workspace-test-log-repeats--advance-to 60000)
      ;; Assert
      (pcase-let ((`(,_ ,path ,count) (car zettel-workspace-test-log-repeats--wrote)))
        (should (equal path zettel-workspace-log-file-name))
        (should (= 1 (zettel-workspace-test-log-repeats--repeats count)))
        (should (equal (gethash "unroutable_workspace" count) ws))
        (should (equal (gethash "workspace_dir" count)
                       (directory-file-name (expand-file-name "alpha" dir))))))))

(ert-deftest zettel-workspace-test-log-repeats-a-count-whose-tree-is-going-goes-central ()
  "A workspace's log that cannot be opened again, its tree going, is no failure."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let ((ws (zettel-workspace-test-log-repeats--workspace "alpha" dir)))
      (dotimes (_ 2) (zettel-workspace-test-log-repeats--info ws "a" 1))
      (delete-file (nth 1 (car zettel-workspace-test-log-repeats--wrote)))
      (cl-letf (((symbol-function 'zettel-workspace--workspace-emacs-log-target)
                 (lambda (_ws)
                   (signal 'file-missing (list "Opening" "none" (expand-file-name "alpha/.claude/emacs" dir))))))
        ;; Act
        (zettel-workspace-test-log-repeats--advance-to 60000))
      ;; Assert
      (should (equal (gethash "unroutable_workspace" (nth 2 (car zettel-workspace-test-log-repeats--wrote))) ws)))))

(ert-deftest zettel-workspace-test-log-repeats-a-count-with-the-file-off-is-not-written ()
  "The switch that stops every record stops a count that comes due."
  (zettel-workspace-test-log-repeats--with-writer
    (dotimes (_ 2) (zettel-workspace-test-log-repeats--central "a" 1))
    ;; Act
    (let ((zettel-workspace-log-to-file nil)) (zettel-workspace-test-log-repeats--advance-to 60000))
    ;; Assert
    (should (equal (zettel-workspace-test-log-repeats--shape) '(full)))))

;;;; ---- A count that cannot be written ----

(defun zettel-workspace-test-log-repeats--failures ()
  "Return the messages that say a log file failed, oldest first."
  (cl-remove-if-not (lambda (said) (string-prefix-p "[zettel] LOG SINK FAILURE" said))
                    (reverse zettel-workspace-test-log-repeats--said)))

(ert-deftest zettel-workspace-test-log-repeats-a-refused-count-is-said-and-signalled ()
  "Each count a timer cannot write is said whole, and the timer then signals."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (dolist (path '("a" "b" "a" "b")) (zettel-workspace-test-log-repeats--central path 1))
    (setq zettel-workspace-test-log-repeats--refuse #'identity)
    ;; Act
    (should-error (zettel-workspace-test-log-repeats--advance-to 60000)
                  :type 'zettel-workspace-log-repeats-unwritten)
    ;; Assert
    (let ((failures (zettel-workspace-test-log-repeats--failures)))
      (should (= 2 (length failures)))
      (should (string-match-p "no space" (car failures)))
      (should (string-match-p "\"repeats\":1" (car failures)))
      (should (string-match-p "elisp\\.test\\.read b in 1" (cadr failures))))
    (should (= 0 (zettel-workspace-test-log-repeats--holds)))
    (should-not zettel-workspace-test-log-repeats--timers)))

(ert-deftest zettel-workspace-test-log-repeats-one-files-failure-stops-no-other ()
  "A file that refuses its count leaves the others theirs, and the timer armed."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let* ((other (expand-file-name "other.log" dir)) (central zettel-workspace-log-file-name))
      (dotimes (_ 2)
        (zettel-workspace-test-log-repeats--central "a" 1)
        (let ((zettel-workspace-log-file-name other)) (zettel-workspace-test-log-repeats--central "a" 1)))
      (zettel-workspace-test-log-repeats--set-ms 1000)
      (dotimes (_ 2) (zettel-workspace-test-log-repeats--central "later" 1))
      (setq zettel-workspace-test-log-repeats--refuse (lambda (path) (equal path central)))
      ;; Act
      (should-error (zettel-workspace-test-log-repeats--advance-to 60000)
                    :type 'zettel-workspace-log-repeats-unwritten)
      ;; Assert
      (should (equal (nth 1 (car zettel-workspace-test-log-repeats--wrote)) other))
      (should (equal (mapcar #'car zettel-workspace-test-log-repeats--timers)
                     (list (+ zettel-workspace-test-log-repeats--epoch 61000000)))))))

(ert-deftest zettel-workspace-test-log-repeats-anothers-refused-count-is-not-this-records-failure ()
  "A record is written once and held, though the table it displaced has its count refused."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (cl-flet ((in (n) (let ((zettel-workspace-log-file-name (expand-file-name (format "%d.log" n) dir)))
                        (zettel-workspace-test-log-repeats--central "a" 1))))
      (dotimes (n zettel-workspace-log-repeats-max-files) (in n) (zettel-workspace-test-log-repeats--set-ms (1+ n)))
      (in 0)
      (setq zettel-workspace-test-log-repeats--refuse
            (lambda (path) (equal (file-name-nondirectory path) "0.log")))
      ;; Act
      (in zettel-workspace-log-repeats-max-files)
      (in zettel-workspace-log-repeats-max-files)
      ;; Assert
      (should (= 1 (length (zettel-workspace-test-log-repeats--failures))))
      (should (= (1+ zettel-workspace-log-repeats-max-files) (length zettel-workspace-test-log-repeats--wrote)))
      (let ((open (cl-find (nth 1 (car zettel-workspace-test-log-repeats--wrote))
                           (zettel-workspace-log-repeats--all-files)
                           :key #'zettel-workspace-log-repeats--file-path :test #'equal)))
        (should open)
        (should (= 1 (zettel-workspace-log-repeats--file-open open)))
        (should (= 1 zettel-workspace-log-repeats--waiting))))))

(ert-deftest zettel-workspace-test-log-repeats-a-moved-logs-refused-count-is-not-this-records-failure ()
  "A record in a log's new file is held, though the old file refuses its count."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let ((site (car (zettel-workspace--log-msg "elisp.test.moved {n}" :n 1)))
          (now zettel-workspace-test-log-repeats--now))
      (cl-flet ((key (n) (zettel-workspace-log-repeats-key site (list n) "normal" nil nil nil nil)))
        (zettel-workspace-log-repeats-hold "sink" "/old" nil (key 1) now)
        (zettel-workspace-log-repeats-repeat-p "sink" (key 1) '(1) now)
        (let ((zettel-workspace-log-repeats-write-function
               (lambda (count) (signal 'zettel-workspace-log-repeats-unwritten (list (plist-get count :path) nil)))))
          ;; Act
          (zettel-workspace-log-repeats-hold "sink" "/new" nil (key 2) now))
        ;; Assert
        (should (zettel-workspace-log-repeats-repeat-p "sink" (key 2) '(2) now))
        (should (equal (mapcar #'zettel-workspace-log-repeats--file-path (zettel-workspace-log-repeats--all-files))
                       '("/new")))))))

(ert-deftest zettel-workspace-test-log-repeats-a-defect-met-while-opening-is-not-hidden ()
  "Only a count that could not be written is another log's own affair."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (cl-flet ((in (n) (let ((zettel-workspace-log-file-name (expand-file-name (format "%d.log" n) dir)))
                        (zettel-workspace-test-log-repeats--central "a" 1))))
      (dotimes (n zettel-workspace-log-repeats-max-files) (in n) (zettel-workspace-test-log-repeats--set-ms (1+ n)))
      (in 0)
      (let ((zettel-workspace-log-repeats-write-function (lambda (_count) (signal 'wrong-type-argument nil))))
        ;; Act / Assert
        (should-error (in zettel-workspace-log-repeats-max-files) :type 'wrong-type-argument)))))

(ert-deftest zettel-workspace-test-log-repeats-a-count-that-cannot-be-built-says-its-site-and-tally ()
  "With no record to show, the terminal names the site and how much is lost."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (dolist (ms '(0 1000 2000))
      (zettel-workspace-test-log-repeats--set-ms ms)
      (zettel-workspace-test-log-repeats--central "a" 1))
    (cl-letf (((symbol-function 'zettel-workspace--log-record)
               (lambda (&rest _) (error "No record today"))))
      ;; Act
      (should-error (zettel-workspace-test-log-repeats--advance-to 60000)
                    :type 'zettel-workspace-log-repeats-unwritten))
    ;; Assert
    (let ((said (car (zettel-workspace-test-log-repeats--failures)))
          (full (car (zettel-workspace-test-log-repeats--records))))
      (should (string-match-p "No record today" said))
      (cl-flet ((stamp (ms) (zettel-workspace--log-rfc3339-timestamp
                             (cons (+ zettel-workspace-test-log-repeats--epoch (* 1000 ms)) 1000000))))
        (should (string-suffix-p
                 (format "site=%s template=\"elisp.test.read {path} in {n}\" repeats=2 first_repeat=%s last_repeat=%s"
                         (gethash "site" full) (stamp 1000) (stamp 2000))
                 said))))))

;;;; ---- A quit ----

(defun zettel-workspace-test-log-repeats--owe-in-three-files (dir)
  "Leave two counts owed to each of three files of DIR."
  (dolist (name '("one.log" "two.log" "three.log"))
    (let ((zettel-workspace-log-file-name (expand-file-name name dir)))
      (dolist (path '("a" "a" "b" "b")) (zettel-workspace-test-log-repeats--central path 1)))))

(defmacro zettel-workspace-test-log-repeats--quits-p (&rest body)
  "Whether BODY, or the first chance to quit after it, quits."
  `(condition-case nil
       (progn ,@body (dotimes (_ 1000) (ignore)) nil)
     (quit t)))

(ert-deftest zettel-workspace-test-log-repeats-a-quit-loses-no-count ()
  "A quit while counts are written waits for the last of them, wherever they are."
  (pcase-dolist (`(,name ,act)
                 (list (list "exit" #'zettel-workspace-log-repeats-close)
                       (list "a reload" #'zettel-workspace-log-repeats-flush-all)))
    ;; What C-g does while quitting is held off, and a quit signalled outright.
    (pcase-dolist (`(,kind ,quit) (list (list "C-g" (lambda () (setq quit-flag t)))
                                        (list "signal" (lambda () (signal 'quit nil)))))
      (ert-info ((format "%s, %s" name kind))
        (zettel-workspace-test-log-repeats--with-writer
          ;; Arrange
          (zettel-workspace-test-log-repeats--owe-in-three-files dir)
          (let* ((ended nil) (inhibit-quit nil)
                 (zettel-workspace-log-repeats-write-function
                  (lambda (count) (push (plist-get count :path) ended) (funcall quit))))
            ;; Act
            (should (zettel-workspace-test-log-repeats--quits-p (funcall act)))
            ;; Assert
            (should (= 6 (length ended))))
          (should (= 0 zettel-workspace-log-repeats--waiting))
          (should (= 0 (hash-table-count zettel-workspace-log-repeats--files)))
          (should-not zettel-workspace-test-log-repeats--timers))))))

(ert-deftest zettel-workspace-test-log-repeats-a-refusal-hides-neither-a-quit-nor-a-defect ()
  "What a caller may not pass over is signalled, whatever was refused beside it.
Two counts in one file go one way through the writer, two files' another."
  (pcase-dolist (`(,signals ,passed-on)
                 '(((zettel-workspace-log-repeats-unwritten quit) quit)
                   ((quit zettel-workspace-log-repeats-unwritten) quit)
                   ((zettel-workspace-log-repeats-unwritten wrong-type-argument) wrong-type-argument)
                   ((wrong-type-argument quit) quit)
                   ((zettel-workspace-log-repeats-unwritten zettel-workspace-log-repeats-unwritten) nil)))
    (dolist (names '(("one.log" "one.log") ("one.log" "two.log")))
      (ert-info ((format "%S in %S" signals names))
        (zettel-workspace-test-log-repeats--with-writer
          ;; Arrange
          (cl-loop for name in names for path in '("a" "b")
                   do (let ((zettel-workspace-log-file-name (expand-file-name name dir)))
                        (dotimes (_ 2) (zettel-workspace-test-log-repeats--central path 1))))
          (let* ((left signals)
                 (zettel-workspace-log-repeats-write-function (lambda (_count) (signal (pop left) nil))))
            ;; Act
            (let ((met (condition-case err
                           (progn (zettel-workspace-log-repeats-flush-all) nil)
                         ((error quit) (car err)))))
              ;; Assert
              (should (eq met passed-on))
              (should-not left))))))))

(ert-deftest zettel-workspace-test-log-repeats-a-quit-as-a-table-opens-loses-no-count ()
  "A quit while the table written to longest ago goes waits for its last count."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let* ((ended 0) (inhibit-quit nil)
           (zettel-workspace-log-repeats-write-function (lambda (_count) (cl-incf ended) (setq quit-flag t))))
      (cl-flet ((in (n) (let ((zettel-workspace-log-file-name (expand-file-name (format "%d.log" n) dir)))
                          (dolist (path '("a" "b")) (zettel-workspace-test-log-repeats--central path 1)))))
        (dotimes (n zettel-workspace-log-repeats-max-files) (in n) (zettel-workspace-test-log-repeats--set-ms (1+ n)))
        (in 0)
        ;; Act
        (should (zettel-workspace-test-log-repeats--quits-p (in zettel-workspace-log-repeats-max-files))))
      ;; Assert
      (should (= 2 ended))
      (should (= 0 zettel-workspace-log-repeats--waiting)))))

(ert-deftest zettel-workspace-test-log-repeats-what-leaves-a-writer-midway-leaves-its-table ()
  "Even an exit nothing can hold off leaves the rest owed, held and timed."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (zettel-workspace-test-log-repeats--owe-in-three-files dir)
    ;; Act
    (let ((zettel-workspace-log-repeats-write-function (lambda (_count) (throw 'away nil))))
      (catch 'away (zettel-workspace-log-repeats-flush-all)))
    ;; Assert
    (should (= 5 zettel-workspace-log-repeats--waiting))
    (should (= 3 (hash-table-count zettel-workspace-log-repeats--files)))
    (zettel-workspace-test-log-repeats--advance-to 60000)
    (should (= 5 (cl-count 1 (zettel-workspace-test-log-repeats--shape))))
    (should (= 0 zettel-workspace-log-repeats--waiting))))

(ert-deftest zettel-workspace-test-log-repeats-a-refused-count-stops-no-departure ()
  "A departing workspace's teardown goes on past a count its log refused."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let ((ws (zettel-workspace-test-log-repeats--workspace "alpha" dir)))
      (dotimes (_ 2) (zettel-workspace-test-log-repeats--info ws "a" 1))
      (setq zettel-workspace-test-log-repeats--refuse #'identity)
      ;; Act
      (zettel-workspace--log-note-workspace-departing ws)
      ;; Assert
      (should (= 1 (length (zettel-workspace-test-log-repeats--failures)))))))

(ert-deftest zettel-workspace-test-log-repeats-a-defect-in-the-writer-is-not-hidden ()
  "Only a count that could not be written lets a teardown go on."
  (zettel-workspace-test-log-repeats--with-writer
    (dotimes (_ 2) (zettel-workspace-test-log-repeats--central "a" 1))
    (let ((zettel-workspace-log-repeats-write-function (lambda (_count) (signal 'wrong-type-argument nil))))
      (should-error (zettel-workspace-log-repeats-flush-all) :type 'wrong-type-argument))))

;;;; ---- Exit and reload ----

(ert-deftest zettel-workspace-test-log-repeats-exit-writes-every-count ()
  "Closing writes every file's counts, and a later record is written in full."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let ((ws (zettel-workspace-test-log-repeats--workspace "alpha" dir)))
      (dotimes (_ 2)
        (zettel-workspace-test-log-repeats--central "a" 1)
        (zettel-workspace-test-log-repeats--info ws "a" 1)))
    ;; Act
    (zettel-workspace-log-repeats-close)
    (dotimes (_ 2) (zettel-workspace-test-log-repeats--central "a" 1))
    ;; Assert
    (should (equal (zettel-workspace-test-log-repeats--shape) '(full full 1 1 full full)))
    (should-not zettel-workspace-test-log-repeats--timers)))

(ert-deftest zettel-workspace-test-log-repeats-a-refused-count-stops-no-exit ()
  "An exit goes on past a count its log refused, which is said."
  (zettel-workspace-test-log-repeats--with-writer
    (dotimes (_ 2) (zettel-workspace-test-log-repeats--central "a" 1))
    (setq zettel-workspace-test-log-repeats--refuse #'identity)
    ;; Act
    (zettel-workspace-log-repeats-close)
    ;; Assert
    (should (= 1 (length (zettel-workspace-test-log-repeats--failures))))))

(ert-deftest zettel-workspace-test-log-repeats-a-load-writes-what-is-held-and-registers-the-exit ()
  "Loading the module anew writes what the last load held.
In an interactive Emacs it registers the exit, after every other hook."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (dotimes (_ 2) (zettel-workspace-test-log-repeats--central "a" 1))
    (let ((kill-emacs-hook (list #'ignore)))
      ;; Act
      (let ((noninteractive nil))
        (load (expand-file-name "log-repeats.el" zettel-workspace-test--module-dir) nil t t))
      ;; Assert
      (should (equal (zettel-workspace-test-log-repeats--shape) '(full 1)))
      (should (equal kill-emacs-hook (list #'ignore #'zettel-workspace-log-repeats-close))))))

(ert-deftest zettel-workspace-test-log-repeats-a-batch-run-registers-no-exit ()
  "A batch Emacs, this one, has no exit hook of the module's."
  (should-not (memq #'zettel-workspace-log-repeats-close kill-emacs-hook)))

;;;; ---- The records a report pairs ----

;; bin/profile-report.go pairs a switch with what it led to, by records Emacs
;; writes in full.  Each function here is the production one that writes them,
;; with what it does to the frame and to the web views stubbed.

(defun zettel-workspace-test-log-repeats--switch (ws round)
  "Make the user's switch to WS, the ROUND-th, as far as its records go."
  (setq zettel-workspace--webhost-shown nil
        zettel-workspace--switch-activation-generation (* 2 round))
  (zettel-workspace-host--count-editor-switch ws 'cycle)
  (zettel-workspace-webhost-show ws)
  (zettel-workspace--run-switch-activation ws (1- (* 2 round)))
  (zettel-workspace--run-switch-activation ws (* 2 round)))

(defun zettel-workspace-test-log-repeats--tour ()
  "Run a whole switch tour of one key each way."
  (let ((steps nil) (unread-command-events nil))
    (cl-letf (((symbol-function 'run-at-time)
               (lambda (_seconds _repeat function &rest args) (push (cons function args) steps) nil)))
      (zettel-workspace-profiling-switch-tour 1 1 "same")
      (while steps
        (let ((step (pop steps))) (apply (car step) (cdr step)))))))

(defun zettel-workspace-test-log-repeats--open-and-submit (ws dir round)
  "Open WS's tab in DIR and send it a prompt, for the ROUND-th time."
  (zettel-workspace-roster--birth-tab
   (list :name ws :id "w1" :ref (list :id "w1" :dir dir)) (list :section :open :revision round))
  (zettel-workspace--input-submit ws '(:content (:blocks nil)) nil "again"))

(defun zettel-workspace-test-log-repeats--act (ws dir round)
  "Do for WS in DIR, for the ROUND-th time, everything whose records are paired."
  (cl-letf (((symbol-function 'zettel-workspace--now-unix-ms) #'zettel-workspace-test-log-repeats--ms)
            ((symbol-function 'run-with-idle-timer)
             (lambda (_seconds _repeat function &rest args) (apply function args)))
            ;; The web view.
            ((symbol-function 'zettel-workspace--webhost-id) (lambda (_ws) "w1"))
            ((symbol-function 'zettel-workspace--webhost-point-slot) #'ignore)
            ((symbol-function 'zettel-workspace-page-unload-note-shown) #'ignore)
            ((symbol-function 'zettel-workspace--webhost-hand-over-deferred) #'ignore)
            ((symbol-function 'zettel-workspace-webhost-xwidget) #'ignore)
            ((symbol-function 'zettel-workspace-sidebar-view-mark-shown) #'ignore)
            ;; The frame.
            ((symbol-function 'zettel-workspace--on-workspace-switch)
             #'zettel-workspace--ensure-own-panels-on-persp-switch)
            ((symbol-function 'zettel-workspace--stale-panel-windows) #'ignore)
            ((symbol-function 'zettel-workspace--panels-visible-p) #'always)
            ((symbol-function 'zettel-workspace--panels-note-restore-outcome) #'ignore)
            ((symbol-function 'zettel-workspace-window--panel-buffer) (lambda (&rest _) (current-buffer)))
            ((symbol-function 'zettel-workspace-frontend--view-presence)
             (lambda (&rest _) (list :windows 1 :width 1 :height 1 :xwidgets 1 :view 'same)))
            ;; The tab's birth, and the send.
            ((symbol-function 'zettel-workspace--ws-create) #'ignore)
            ((symbol-function 'zettel-workspace-host-take-ref) #'ignore)
            ((symbol-function 'zettel-workspace-roster--subscribe-host) #'ignore)
            ((symbol-function 'zettel-workspace--panels-open-on-arrival) #'ignore)
            ((symbol-function 'zettel-workspace-host-ref) (lambda (_ws) '(:id "w1")))
            ((symbol-function 'zettel-workspace-host-conn-or-primary) (lambda (_ws) 'conn))
            ((symbol-function 'zettel-workspace-host-selection) #'ignore)
            ((symbol-function 'zettel-workspace--input-dismiss-overlays) #'ignore)
            ((symbol-function 'zettel-workspace-rpc-submit-prompt) #'ignore))
    (zettel-workspace-test-log-repeats--switch ws round)
    (zettel-workspace-test-log-repeats--tour)
    (zettel-workspace-test-log-repeats--open-and-submit ws dir round)))

(ert-deftest zettel-workspace-test-log-repeats-every-record-a-report-pairs-is-in-full-each-time ()
  "Two switches, two tours, two opens and two prompts of one workspace, a moment
apart, leave every record the profile report pairs in full, each naming its own
event by the field the contract gives it."
  (zettel-workspace-test-log-repeats--with-writer
    ;; Arrange
    (let ((ws (zettel-workspace-test-log-repeats--workspace "alpha" dir))
          (project (expand-file-name "alpha" dir))
          (zettel-workspace--webhost-switch-started nil)
          (zettel-workspace--webhost-last-switch nil)
          (zettel-workspace--webhost-shown nil)
          (zettel-workspace--webhost-views (make-hash-table :test #'equal))
          (zettel-workspace-host--editor-switches 0)
          (zettel-workspace--switch-activation-generation 0)
          (zettel-workspace--switch-activation-timer nil)
          (zettel-workspace--switch-activation-scheduled-at nil)
          (zettel-workspace--switch-trigger nil)
          (zettel-workspace-profiling--tour nil)
          (rounds nil))
      ;; Act
      (dolist (round '(1 2))
        (zettel-workspace-test-log-repeats--set-ms (* 1000 round))
        (let ((before (length zettel-workspace-test-log-repeats--wrote)))
          (zettel-workspace-test-log-repeats--act ws project round)
          (push (nthcdr before (zettel-workspace-test-log-repeats--records)) rounds)))
      (zettel-workspace-test-log-repeats--advance-to 120000)
      ;; Assert: counting was open all along, and folded what both rounds said.
      (should (cl-some #'zettel-workspace-test-log-repeats--repeats (zettel-workspace-test-log-repeats--records)))
      (pcase-dolist (`(,first . ,field)
                     (alist-get 'paired_emacs_records (zettel-workspace-test-log-repeats--vocab)))
        (ert-info ((symbol-name first))
          (cl-flet ((its (records)
                      (cl-remove-if-not
                       (lambda (record)
                         (string-match-p (format "\\`%s:? " (regexp-quote (symbol-name first)))
                                         (gethash "message" record)))
                       records)))
            (pcase-let ((`(,second-round ,first-round) (mapcar #'its rounds)))
              (should first-round)
              (should (= (length first-round) (length second-round)))
              ;; Not one of them was counted.
              (should-not (cl-some #'zettel-workspace-test-log-repeats--repeats
                                   (its (zettel-workspace-test-log-repeats--records))))
              (cl-flet ((named (records)
                          (delete-dups
                           (mapcar (lambda (record)
                                     (let ((message (gethash "message" record)))
                                       (and (string-match (format " %s=\\([^ ]+\\)" (regexp-quote field)) message)
                                            (match-string 1 message))))
                                   records))))
                (should (named first-round))
                (should-not (member nil (named first-round)))
                (should-not (cl-intersection (named first-round) (named second-round) :test #'equal))))))))))

(provide 'test-log-repeats)

;;; test-log-repeats.el ends here
