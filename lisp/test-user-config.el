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

(ert-deftest zettel-test-user-config-report-logs-and-shows-each-failure ()
  "Every failed file is logged with its error and shown on screen, oldest first."
  (let ((zettel-user-config-errors '(("/h/config/custom.el" error "two") ("/h/config/config.el" error "one")))
        logged shown)
    (cl-letf (((symbol-function 'zettel-workspace--emit-log-record) #'ignore)
              ((symbol-function 'zettel-workspace--emit-warn)
               (lambda (_scope site &rest values) (push (zettel-workspace-log-site-render site values) logged)))
              ((symbol-function 'display-warning)
               (lambda (type message level) (push (list type message level) shown))))
      (zettel-user-config-report))
    (should (equal (nreverse logged)
                   '("user-config: /h/config/config.el did not load: (error \"one\")"
                     "user-config: /h/config/custom.el did not load: (error \"two\")")))
    (should (equal (nreverse shown)
                   '((zettel "/h/config/config.el did not load, and the rest of it is skipped: one" :error)
                     (zettel "/h/config/custom.el did not load, and the rest of it is skipped: two" :error))))))

(ert-deftest zettel-test-user-config-report-without-a-log-shows-the-failure ()
  "Zettel's log missing, the failure is shown and no other error is signalled."
  (let ((zettel-user-config-errors '(("/h/config/config.el" error "one"))) shown)
    (cl-letf (((symbol-function 'zettel-workspace--emit-log-record) nil)
              ((symbol-function 'zettel-workspace--emit-warn) (lambda (&rest _) (error "No log yet")))
              ((symbol-function 'display-warning) (lambda (_type message _level) (push message shown))))
      (zettel-user-config-report))
    (should (equal shown '("/h/config/config.el did not load, and the rest of it is skipped: one")))))

(provide 'test-user-config)

;;; test-user-config.el ends here
