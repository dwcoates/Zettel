;;; test-zettel-packages.el --- ERT tests for src/emacs/init/zettel-packages.el -*- lexical-binding: t; -*-

;;; Code:

(require 'ert)
(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))
(load (expand-file-name "../init/zettel-packages.el" (file-name-directory (or load-file-name buffer-file-name))) nil t)

(defmacro zettel-test-packages--with-files (files &rest body)
  "Run BODY with `dir' a directory holding FILES, (NAME . TEXT) each.
What BODY loads leaves the load path as it stood."
  (declare (indent 1))
  `(let ((dir (make-temp-file "zettel-packages" t))
         (load-path load-path))
     (unwind-protect
         (progn
           (pcase-dolist (`(,name . ,text) ,files)
             (let ((file (expand-file-name name dir)))
               (make-directory (file-name-directory file) t)
               (write-region text nil file nil 'quiet)))
           ,@body)
       (delete-directory dir t))))

(ert-deftest zettel-test-packages-activate-puts-each-package-on-the-load-path ()
  "Every package's Lisp is on the load path before any autoloads file loads."
  (zettel-test-packages--with-files
      '(("m.json" . "{\"packages\": [{\"name\": \"zt-one\"}, {\"name\": \"zt-two\", \"lisp\": \"lisp\"}]}")
        ("zt-one/zt-one-autoloads.el" . ";;; -*- lexical-binding: t -*-\n(require 'zt-two)")
        ("zt-two/lisp/zt-two-autoloads.el" . ";;; -*- lexical-binding: t -*-\n(autoload 'zt-two-command \"zt-two\" nil t)")
        ("zt-two/lisp/zt-two.el" . ";;; -*- lexical-binding: t -*-\n(provide 'zt-two)"))
    (zettel-packages-activate (expand-file-name "m.json" dir) dir)
    (should (member (expand-file-name "zt-one" dir) load-path))
    (should (member (expand-file-name "zt-two/lisp" dir) load-path))
    (should (autoloadp (symbol-function 'zt-two-command)))))

(ert-deftest zettel-test-packages-activate-loads-one-file-for-them-all ()
  "Given one file with every package's autoloads, it loads in place of theirs."
  (zettel-test-packages--with-files
      '(("m.json" . "{\"packages\": [{\"name\": \"zt-one\"}, {\"name\": \"zt-two\"}]}")
        ("zt-one/zt-one-autoloads.el" . "(error \"Its own file loaded\")")
        ("zt-two/zt-two-autoloads.el" . "(error \"Its own file loaded\")")
        ("all.el" . ";;; -*- lexical-binding: t -*-\n(autoload 'zt-both-command \"zt-one\" nil t)"))
    (unwind-protect
        (progn
          (zettel-packages-activate (expand-file-name "m.json" dir) dir (expand-file-name "all.el" dir))
          (should (member (expand-file-name "zt-one" dir) load-path))
          (should (member (expand-file-name "zt-two" dir) load-path))
          (should (autoloadp (symbol-function 'zt-both-command))))
      (fmakunbound 'zt-both-command))))

(ert-deftest zettel-test-packages-installed-pairs-each-package-with-its-autoloads ()
  "Every package is its Lisp's directory and its autoloads file, in order."
  (zettel-test-packages--with-files
      '(("m.json" . "{\"packages\": [{\"name\": \"zt-one\"}, {\"name\": \"zt-two\", \"lisp\": \"lisp\"}]}")
        ("zt-one/zt-one-autoloads.el" . "")
        ("zt-two/lisp/zt-two-autoloads.el" . ""))
    (should (equal (zettel-packages-installed (expand-file-name "m.json" dir) dir)
                   (mapcar (lambda (pair) (cons (expand-file-name (car pair) dir) (expand-file-name (cdr pair) dir)))
                           '(("zt-one" . "zt-one/zt-one-autoloads.el")
                             ("zt-two/lisp" . "zt-two/lisp/zt-two-autoloads.el")))))))

(ert-deftest zettel-test-packages-state-files-name-a-package-installed-or-not ()
  "Each package has its build's stamp and its autoloads named, though it has none."
  (zettel-test-packages--with-files
      '(("m.json" . "{\"packages\": [{\"name\": \"zt-one\"}, {\"name\": \"zt-two\", \"lisp\": \"lisp\"}]}"))
    (should (equal (zettel-packages-state-files (expand-file-name "m.json" dir) dir)
                   (mapcar (lambda (name) (expand-file-name name dir))
                           '("zt-one/.git/zettel-built" "zt-one/zt-one-autoloads.el"
                             "zt-two/.git/zettel-built" "zt-two/lisp/zt-two-autoloads.el"))))))

(ert-deftest zettel-test-packages-activate-names-a-package-not-installed ()
  "A package that is not installed is an error naming it, its manifest and the fix."
  (zettel-test-packages--with-files
      '(("m.json" . "{\"packages\": [{\"name\": \"zt-here\"}, {\"name\": \"zt-gone\"}]}")
        ("zt-here/zt-here-autoloads.el" . ";;; -*- lexical-binding: t -*-"))
    (let ((before load-path)
          (err (should-error (zettel-packages-activate (expand-file-name "m.json" dir) dir))))
      (should (string-match-p "the package zt-gone, named by .*/m\\.json, is not installed in .*; run .zettel-emacs-refresh."
                              (error-message-string err)))
      (should (equal load-path before)))))

(ert-deftest zettel-test-packages-read-names-a-manifest-it-cannot-read ()
  "A manifest that is missing, no JSON, or no package list is an error naming it."
  (zettel-test-packages--with-files '(("broken.json" . "{\"packages\": [") ("other.json" . "{\"package\": []}"))
    (pcase-dolist (`(,name . ,why) '(("gone.json" . "No such file") ("broken.json" . "") ("other.json" . "no \"packages\"")))
      (let* ((file (expand-file-name name dir))
             (message (error-message-string (should-error (zettel-packages-read file)))))
        (should (string-prefix-p (format "zettel: %s could not be read: " file) message))
        (should (string-match-p why message))))))

(ert-deftest zettel-test-packages-build-compiles-the-sources-named ()
  "The sources the wildcards match are compiled and autoloaded, tests never."
  (zettel-test-packages--with-files
      '(("zt-main.el" . ";;; zt-main.el --- x -*- lexical-binding: t -*-\n(require 'zt-dep)\n;;;###autoload\n(defun zt-main-go () (interactive))\n(provide 'zt-main)")
        ("zt-other.el" . ";;; zt-other.el --- x -*- lexical-binding: t -*-\n;;;###autoload\n(defun zt-other-go () (interactive))")
        ("modes/a/zt-a.el" . ";;; zt-a.el --- x -*- lexical-binding: t -*-")
        ("zt-main-tests.el" . "(this does not (compile")
        ("dep/zt-dep.el" . ";;; zt-dep.el --- x -*- lexical-binding: t -*-\n(provide 'zt-dep)"))
    (let ((inhibit-message t))
      (zettel-packages-build "zt-main" dir '("zt-main*.el" "modes/*/*.el") (list (expand-file-name "dep" dir))))
    (dolist (compiled '("zt-main.elc" "modes/a/zt-a.elc"))
      (should (file-exists-p (expand-file-name compiled dir))))
    (dolist (left '("zt-other.elc" "zt-main-tests.elc" "dep/zt-dep.elc"))
      (should-not (file-exists-p (expand-file-name left dir))))
    (unwind-protect
        (progn
          (load (expand-file-name "zt-main-autoloads" dir) nil t)
          (should (autoloadp (symbol-function 'zt-main-go)))
          (should-not (fboundp 'zt-other-go)))
      (fmakunbound 'zt-main-go))))

(ert-deftest zettel-test-packages-build-marks-a-package-with-no-autoloads ()
  "A package with nothing to autoload still has the file that says it is built."
  (zettel-test-packages--with-files '(("zt-quiet.el" . ";;; zt-quiet.el --- x -*- lexical-binding: t -*-"))
    (let ((inhibit-message t))
      (zettel-packages-build "zt-quiet" dir '("*.el") nil))
    (should (file-exists-p (expand-file-name "zt-quiet-autoloads.el" dir)))))

(ert-deftest zettel-test-packages-build-names-each-source-that-does-not-compile ()
  "A source that does not compile is an error naming it."
  (zettel-test-packages--with-files '(("zt-bad.el" . "(defun zt-bad ("))
    (let ((inhibit-message t))
      (should (string-match-p "zt-bad did not compile: .*/zt-bad\\.el\\'"
                              (error-message-string
                               (should-error (zettel-packages-build "zt-bad" dir '("*.el") nil))))))))

(ert-deftest zettel-test-packages-build-refuses-wildcards-that-match-nothing ()
  "A package none of whose sources is found is an error, never an empty build."
  (zettel-test-packages--with-files '((".dir-locals.el" . "((nil . ((a . t))))"))
    (should (string-match-p "zt-none has no source matching (\\*\\.el)"
                            (error-message-string (should-error (zettel-packages-build "zt-none" dir '("*.el") nil)))))))

(ert-deftest zettel-test-packages-build-command-reads-the-command-line ()
  "The command line gives the name, the Lisp, the wildcards and the needs."
  (let ((command-line-args-left (list "zt" "/p/zt" "a.el b/*.el" "/p/x" "/p/y")) got)
    (cl-letf (((symbol-function 'zettel-packages-build) (lambda (&rest args) (setq got args))))
      (zettel-packages-build-command))
    (should (equal got '("zt" "/p/zt" ("a.el" "b/*.el") ("/p/x" "/p/y"))))
    (should-not command-line-args-left)))

(provide 'test-zettel-packages)

;;; test-zettel-packages.el ends here
