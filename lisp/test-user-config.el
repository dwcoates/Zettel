;;; test-user-config.el --- ERT tests for user-config.el -*- lexical-binding: t; -*-

;;; Code:

(require 'ert)
(load (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))) nil t)
(load (expand-file-name "user-config.el" (file-name-directory (or load-file-name buffer-file-name))) nil t)

(defvar doom-module-load-path)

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
    (should (equal (zettel-user-config-file "init.el") (concat home "/config/init.el")))))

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
  "An error in the user's file ends `doom sync' and every other batch run."
  (zettel-test-user-config--with-files '(("packages.el" . "(error \"no such package\")"))
    (let ((noninteractive t))
      (should-error (zettel-user-config-load "packages.el")))
    (should-not zettel-user-config-errors)))

(ert-deftest zettel-test-user-config-modules-come-first ()
  "The user's modules are found ahead of Doom's, when there are any."
  (zettel-test-user-config--with-files '(("modules/lang/mine/config.el" . ""))
    (let ((doom-module-load-path '("/doom/modules")))
      (zettel-user-config-add-modules)
      (should (equal doom-module-load-path (list (zettel-user-config-file "modules") "/doom/modules"))))))

(ert-deftest zettel-test-user-config-without-modules-leaves-dooms ()
  "A user with no modules leaves Doom's search path as it stands."
  (zettel-test-user-config--with-files nil
    (let ((doom-module-load-path '("/doom/modules")))
      (zettel-user-config-add-modules)
      (should (equal doom-module-load-path '("/doom/modules"))))))

(ert-deftest zettel-test-user-config-report-logs-and-shows-each-failure ()
  "Every failed file is logged with its error and shown on screen, oldest first."
  (let ((zettel-user-config-errors '(("/h/config/custom.el" error "two") ("/h/config/config.el" error "one")))
        logged shown)
    (cl-letf (((symbol-function 'zettel-workspace--emit-warn)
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

(provide 'test-user-config)

;;; test-user-config.el ends here
