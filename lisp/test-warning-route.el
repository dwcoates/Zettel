;;; test-warning-route.el --- ERT tests for warning-route.el -*- lexical-binding: t; -*-

;;; Code:

(require 'ert)
(require 'cl-lib)
(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

(defmacro zettel-test-warnings--with (records &rest body)
  "Run BODY with warnings intercepted and written to a throwaway log.
RECORDS is bound to a function answering what the log and its warnings file
hold, parsed, oldest first.  The state directory is scratch too, so a record
written without the logger lands there and is read as well.  The test fails
when a window or a *Warnings* buffer appears."
  (declare (indent 1))
  `(zettel-workspace-test--with-temp-dir dir "zettel-warnings"
     (let* ((log (concat dir "emacs.central.log"))
            (zettel-workspace-log-to-file t)
            (zettel-workspace-log-file-name log)
            (zettel-workspace-log-file-level 'debug)
            (process-environment (cons (concat "ZETTEL_STATE_DIR=" dir) process-environment))
            (zettel-warnings--holding nil)
            (zettel-warnings--held nil)
            (shown nil)
            (,records
             (lambda ()
               (let (lines)
                 (dolist (file (list log (zettel-workspace--log-warnings-path log)
                                     (concat dir "logs/emacs.central.log")
                                     (concat dir "logs/emacs.central.warn.log")))
                   (when (file-exists-p file)
                     (with-temp-buffer
                       (insert-file-contents file)
                       (setq lines (append lines (split-string (buffer-string) "\n" t))))))
                 (mapcar (lambda (line) (json-parse-string line :object-type 'alist)) lines)))))
       (when (get-buffer "*Warnings*") (kill-buffer "*Warnings*"))
       (unwind-protect
           (cl-letf (((symbol-function 'display-buffer) (lambda (&rest args) (push args shown) nil)))
             (zettel-warnings-install)
             ,@body
             (should-not shown)
             (should-not (get-buffer "*Warnings*")))
         (advice-remove 'display-warning #'zettel-warnings--intercept)))))

(defun zettel-test-warnings--field (record name)
  "Return RECORD's context field NAME."
  (alist-get name (alist-get 'context record)))

(ert-deftest zettel-test-warnings-each-level-makes-one-record-at-its-log-level ()
  "Each `display-warning' level is one record, at the log level it maps to."
  (pcase-dolist (`(,level ,logged)
                 '((nil "warn") (:warning "warn") (:error "error") (:emergency "error") (:debug "debug")))
    (ert-info ((format "level %S" level))
      (zettel-test-warnings--with records
        (display-warning 'zettel-test "something odd" level)
        (let ((all (funcall records)))
          (should (= (length all) 1))
          (should (equal (alist-get 'level (car all)) logged))
          (should (equal (zettel-test-warnings--field (car all) 'type) "zettel-test"))
          (should (equal (zettel-test-warnings--field (car all) 'warning) "something odd")))))))

(ert-deftest zettel-test-warnings-each-entry-point-makes-one-record ()
  "`warn', `lwarn', delayed and native-compile warnings each make one record."
  (pcase-dolist (`(,name ,raise ,text)
                 `(("warn" ,(lambda () (warn "bad %s" "thing")) "bad thing")
                   ("lwarn" ,(lambda () (lwarn 'zettel-test :error "bad %d" 7)) "bad 7")
                   ("delayed" ,(lambda ()
                                 (let ((delayed-warnings-list nil))
                                   (delay-warning 'zettel-test "later")
                                   (run-hooks 'delayed-warnings-hook)))
                    "later")
                   ("native-compile" ,(lambda () (display-warning 'native-compiler "x.el:1: Warning: unused"))
                    "x.el:1: Warning: unused")))
    (ert-info (name)
      (zettel-test-warnings--with records
        (funcall raise)
        (let ((all (funcall records)))
          (should (= (length all) 1))
          (should (equal (zettel-test-warnings--field (car all) 'warning) text)))))))

(ert-deftest zettel-test-warnings-a-workspace-in-scope-owns-the-record ()
  "A warning raised for a workspace is recorded as that workspace's."
  (zettel-workspace-test--with-clean-state
    (zettel-test-warnings--with records
      (let (scope)
        (cl-letf (((symbol-function 'zettel-workspace--emit-at)
                   (lambda (_level ws &rest _) (setq scope (zettel-workspace--resolve-log-workspace ws "t")))))
          (zettel-workspace--ws-put "warned-ws" :project-dir dir)
          (zettel-workspace--with-log-context "warned-ws" nil
                                              (lambda () (display-warning 'zettel-test "x"))))
        (should (equal (plist-get scope :workspace) "warned-ws"))))))

(ert-deftest zettel-test-warnings-two-types-are-two-sites ()
  "Two packages' warnings tally apart, under their own operations."
  (zettel-test-warnings--with records
    (display-warning 'alpha "same")
    (display-warning 'beta "same")
    (let ((all (funcall records)))
      (should-not (equal (alist-get 'site (nth 0 all)) (alist-get 'site (nth 1 all))))
      (should (equal (mapcar (lambda (r) (alist-get 'operation r)) all)
                     '("zettel.elisp-warning-alpha-type-s-level-s-s"
                       "zettel.elisp-warning-beta-type-s-level-s-s"))))))

(ert-deftest zettel-test-warnings-texts-of-one-type-are-one-site ()
  "A type's site does not depend on what its warning says."
  (zettel-test-warnings--with records
    (display-warning 'alpha "/a/path one")
    (display-warning 'alpha "/another/path two")
    (should (= (length (delete-dups (mapcar (lambda (r) (alist-get 'site r)) (funcall records)))) 1))))

(ert-deftest zettel-test-warnings-kind-never-holds-variable-text ()
  "A type's kind is its first two plain symbols; anything else is `other'."
  (pcase-dolist (`(,type ,kind)
                 `((alpha "alpha")
                   ((comp missing-cookie) "comp.missing-cookie")
                   ((alpha beta gamma) "alpha.beta")
                   ((alpha ,(intern "/tmp/some file")) "alpha.other")
                   (,(intern "workspace-d4841171") "other")
                   ("a string" "other")))
    (ert-info ((format "type %S" type))
      (should (equal (zettel-warnings--kind type) kind)))))

(ert-deftest zettel-test-warnings-held-ones-are-written-in-order-once ()
  "Early warnings are held, show nothing, and are written once on release."
  (zettel-test-warnings--with records
    (zettel-warnings-hold)
    (display-warning 'alpha "first")
    (display-warning 'beta "second")
    (should-not (funcall records))
    (zettel-warnings-release)
    (zettel-warnings-release)
    (should (equal (mapcar (lambda (r) (zettel-test-warnings--field r 'warning)) (funcall records))
                   '("first" "second")))))

(ert-deftest zettel-test-warnings-held-ones-without-a-logger-reach-the-central-warnings-file ()
  "Zettel never loading, the release writes to the central sink's own files."
  (zettel-test-warnings--with records
    (zettel-warnings-hold)
    (display-warning 'alpha "no logger" :error)
    (cl-letf (((symbol-function 'zettel-workspace--emit-log-record) nil))
      (zettel-warnings-release))
    (let ((record (car (funcall records))))
      (should (file-exists-p (concat dir "logs/emacs.central.warn.log")))
      (should (equal (alist-get 'level record) "error"))
      (should (equal (zettel-test-warnings--field record 'warning) "no logger")))))

(ert-deftest zettel-test-warnings-a-failing-logger-neither-recurses-nor-shows ()
  "The logger failing, the warning and the failure are written without it, once."
  (zettel-test-warnings--with records
    (let ((calls 0))
      (cl-letf (((symbol-function 'zettel-workspace--emit-at)
                 (lambda (&rest _)
                   (cl-incf calls)
                   (error "logger broke"))))
        (display-warning 'alpha "kept"))
      (let ((all (funcall records)))
        (should (= calls 1))
        (should (equal (mapcar (lambda (r) (alist-get 'level r)) all) '("warn" "error")))
        (should (equal (zettel-test-warnings--field (car all) 'warning) "kept"))
        (should (equal (zettel-test-warnings--field (car all) 'logger_failure) "logger broke"))))))

(ert-deftest zettel-test-warnings-a-warning-raised-while-logging-is-written-bare ()
  "A warning the logger itself raises never goes back into the logger."
  (zettel-test-warnings--with records
    (let ((calls 0))
      (cl-letf (((symbol-function 'zettel-workspace--emit-at)
                 (lambda (&rest _)
                   (cl-incf calls)
                   (display-warning 'beta "nested"))))
        (display-warning 'alpha "outer"))
      (should (= calls 1))
      (should (equal (mapcar (lambda (r) (zettel-test-warnings--field r 'warning)) (funcall records))
                     '("nested"))))))

(ert-deftest zettel-test-warnings-both-writers-failing-says-so-in-messages-alone ()
  "With no file to take it, the record goes to *Messages*, out of the echo area."
  (zettel-test-warnings--with records
    (let (said)
      (cl-letf (((symbol-function 'zettel-workspace--emit-at) (lambda (&rest _) (error "no logger")))
                ((symbol-function 'write-region) (lambda (&rest _) (error "disk full")))
                ((symbol-function 'message)
                 (lambda (format &rest args) (push (cons inhibit-message (apply #'format format args)) said))))
        (display-warning 'alpha "lost"))
      (should said)
      (should (cl-every #'car said))
      (should (cl-some (lambda (line) (string-search "lost" (cdr line))) said)))))

(ert-deftest zettel-test-warnings-installing-again-does-not-stack ()
  "A second install, as a hot reload makes, still writes one record."
  (zettel-test-warnings--with records
    (zettel-warnings-install)
    (display-warning 'alpha "once")
    (should (= (length (funcall records)) 1))))

(ert-deftest zettel-test-warnings-a-taken-server-name-is-one-record-naming-it ()
  "init.el's taken server name is one `warn' record that names the server."
  (zettel-test-warnings--with records
    (zettel-warnings-record-server-taken "a-name")
    (let ((all (funcall records)))
      (should (= (length all) 1))
      (should (equal (alist-get 'level (car all)) "warn"))
      (should (equal (zettel-test-warnings--field (car all) 'server) "a-name")))))

(provide 'test-warning-route)

;;; test-warning-route.el ends here
