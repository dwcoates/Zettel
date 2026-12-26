;;; test-user-config.el --- ERT tests for user-config.el -*- lexical-binding: t; -*-

;;; Code:

(require 'ert)
(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))
(load (expand-file-name "user-config.el" (file-name-directory (or load-file-name buffer-file-name))) nil t)

(defvar zettel-test-user-config-loaded nil "What the user's files of a test evaluated.")

(defmacro zettel-test-user-config--with-files (files &rest body)
  "Run BODY as an editor whose Zettel home holds FILES, (NAME . TEXT) each."
  (declare (indent 1))
  `(let* ((home (make-temp-file "zettel-user-config" t))
          (process-environment (cons (concat "ZETTEL_HOME=" home) process-environment))
          (noninteractive nil)
          (zettel-user-config-errors nil)
          (zettel-test-user-config-loaded nil))
     (unwind-protect
         (progn
           (pcase-dolist (`(,name . ,text) ,files)
             (let ((file (zettel-user-config-file name)))
               (make-directory (file-name-directory file) t)
               (write-region text nil file nil 'quiet)))
           ,@body)
       (delete-directory home t))))

(ert-deftest zettel-test-user-config-file-stands-in-the-home ()
  "The user's directory is `config' under Zettel's home."
  (zettel-test-user-config--with-files nil
    (should (equal (zettel-user-config-file "config.el") (concat home "/config/config.el")))))

(ert-deftest zettel-test-user-config-load-evaluates-the-users-file ()
  "A file that stands there is loaded, and answers so."
  (zettel-test-user-config--with-files '(("config.el" . "(setq zettel-test-user-config-loaded 'mine)"))
    (should (zettel-user-config-load "config.el"))
    (should (eq zettel-test-user-config-loaded 'mine))
    (should-not zettel-user-config-errors)))

(ert-deftest zettel-test-user-config-load-without-a-file-does-nothing ()
  "A user with no file of that name has nothing to load, which is no error."
  (zettel-test-user-config--with-files nil
    (should-not (zettel-user-config-load "config.el"))
    (should-not zettel-user-config-errors)))

(ert-deftest zettel-test-user-config-load-keeps-an-editors-error ()
  "An error in the user's file is kept, and the caller goes on."
  (zettel-test-user-config--with-files '(("config.el" . "(error \"no such package\")"))
    (should-not (zettel-user-config-load "config.el"))
    (should (equal zettel-user-config-errors
                   (list (list (zettel-user-config-file "config.el") 'error "no such package"))))))

(ert-deftest zettel-test-user-config-load-ends-a-command-line-run ()
  "An error in the user's file ends a batch run."
  (zettel-test-user-config--with-files '(("config.el" . "(error \"no such package\")"))
    (let ((noninteractive t))
      (should-error (zettel-user-config-load "config.el")))
    (should-not zettel-user-config-errors)))

(ert-deftest zettel-test-user-config-try-reads-a-file-its-own-way ()
  "READ is given the file's full name, and its error is kept like a load's."
  (zettel-test-user-config--with-files '(("packages.json" . "{}"))
    (let (seen)
      (should (zettel-user-config-try "packages.json" (lambda (file) (setq seen file) nil)))
      (should (equal seen (zettel-user-config-file "packages.json"))))
    (should-not (zettel-user-config-try "packages.json" (lambda (_) (error "not installed"))))
    (should (equal (cdar zettel-user-config-errors) '(error "not installed")))))

(ert-deftest zettel-test-user-config-report-logs-each-failure-and-shows-none ()
  "Every failed file is logged once with its error, oldest first, and not shown."
  (let ((zettel-user-config-errors '(("/h/config/custom.el" error "two") ("/h/config/config.el" error "one")))
        logged shown)
    (cl-letf (((symbol-function 'zettel-workspace--emit-warn)
               (lambda (_scope site &rest values) (push (zettel-workspace-log-site-render site values) logged)))
              ((symbol-function 'display-warning) (lambda (&rest args) (push args shown))))
      (zettel-user-config-report))
    (should (equal (nreverse logged)
                   '("user-config: /h/config/config.el did not load: (error \"one\")"
                     "user-config: /h/config/custom.el did not load: (error \"two\")")))
    (should-not shown)))

(ert-deftest zettel-test-user-config-report-without-a-logger-writes-the-central-warnings-file ()
  "Zettel's logger missing, the failure still reaches the central warnings file."
  (zettel-workspace-test--with-temp-dir dir "zettel-user-config"
    (let ((zettel-user-config-errors '(("/h/config/packages.json" error "one")))
          (process-environment (cons (concat "ZETTEL_STATE_DIR=" dir) process-environment)))
      (cl-letf (((symbol-function 'zettel-workspace--emit-log-record) nil))
        (zettel-user-config-report))
      (should (string-search "/h/config/packages.json did not load"
                             (with-temp-buffer
                               (insert-file-contents (expand-file-name "logs/emacs.central.warn.log" dir))
                               (buffer-string)))))))

(provide 'test-user-config)

;;; test-user-config.el ends here
