;;; test-zettel-prepared.el --- ERT tests for src/emacs/init/zettel-prepared.el -*- lexical-binding: t; -*-

;;; Code:

(require 'ert)
(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))
(load (expand-file-name "../init/zettel-prepared.el" (file-name-directory (or load-file-name buffer-file-name))) nil t)

(defvar zettel-init-checkout)
(defvar comp-installed-trampolines-h)
(defvar load-no-native)
(defvar native-comp-enable-subr-trampolines)
(defvar native-comp-jit-compilation)
(defvar zettel-test-prepared-loaded nil "What the files of a test evaluated, newest first.")

(defconst zettel-test-prepared--compiled-header ";ELC\^^\0\0\0\n;;; in Emacs version 30\n"
  "How a compiled file begins.")

(defmacro zettel-test-prepared--with-files (files &rest body)
  "Run BODY as a start whose `checkout' and `home' hold FILES.
Each is (NAME . TEXT), NAME beginning with either, and a compiled file is given
the header Emacs looks for.  BODY's loads leave the load history as it stood."
  (declare (indent 1))
  `(zettel-workspace-test--with-temp-dir dir "zettel-prepared"
     (let* ((checkout (concat dir "checkout/"))
            (home (concat dir "home/"))
            (zettel-init-checkout checkout)
            (process-environment (cons (concat "ZETTEL_HOME=" (directory-file-name home)) process-environment))
            (load-history load-history)
            (zettel-prepared--index nil)
            (zettel-prepared--problem nil)
            (zettel-prepared--load-path nil)
            (zettel-prepared--bytecode nil)
            (zettel-prepared-recorder nil)
            (zettel-test-prepared-loaded nil))
       (ignore checkout)
       (make-directory (zettel-prepared-directory) t)
       (zettel-workspace-test--write-layout checkout)
       (pcase-dolist (`(,name . ,text) ,files)
         (let ((file (expand-file-name name dir)))
           (make-directory (file-name-directory file) t)
           (write-region (concat (and (string-suffix-p ".elc" name) zettel-test-prepared--compiled-header) text)
                         nil file nil 'quiet)))
       ,@body)))

(defun zettel-test-prepared--index (files &rest changes)
  "Write and return an index this Emacs can use, made from FILES.
CHANGES are properties to give another value."
  (let ((index (list :directory "7-x" :emacs (zettel-prepared-emacs) :checkout zettel-init-checkout
                     :load-path load-path :hash (zettel-prepared-hash files) :files files)))
    (while changes
      (setq index (plist-put index (pop changes) (pop changes))))
    (write-region (prin1-to-string index) nil (concat (zettel-prepared-directory) "index.el") nil 'quiet)
    index))

;;;; ---- What a start may use --------------------------------------------

(ert-deftest zettel-test-prepared-hash-tells-every-change-of-a-file ()
  "A file's text, its coming and going, and the names in a directory all count."
  (pcase-dolist (`(,what . ,change)
                 `(("another text" . ,(lambda (dir) (write-region "two" nil (concat dir "a") nil 'quiet)))
                   ("a file gone" . ,(lambda (dir) (delete-file (concat dir "a"))))
                   ("a file emptied" . ,(lambda (dir) (write-region "" nil (concat dir "a") nil 'quiet)))
                   ("a file come" . ,(lambda (dir) (write-region "" nil (concat dir "none") nil 'quiet)))
                   ("a name in a directory" . ,(lambda (dir) (write-region "" nil (concat dir "site/b") nil 'quiet)))))
    (zettel-workspace-test--with-temp-dir dir "zettel-prepared"
      (make-directory (concat dir "site"))
      (write-region "one" nil (concat dir "a") nil 'quiet)
      (let* ((files (list (concat dir "a") (concat dir "none") (concat dir "site")))
             (before (zettel-prepared-hash files)))
        (should (equal (zettel-prepared-hash files) before))
        (funcall change dir)
        (ert-info ((format "after %s" what))
          (should-not (equal (zettel-prepared-hash files) before)))))))

(ert-deftest zettel-test-prepared-hash-keeps-two-files-apart ()
  "Text that moves from one file to the next is a change."
  (zettel-workspace-test--with-temp-dir dir "zettel-prepared"
    (let ((files (list (concat dir "a") (concat dir "b"))))
      (write-region "one two" nil (car files) nil 'quiet)
      (write-region "" nil (cadr files) nil 'quiet)
      (let ((before (zettel-prepared-hash files)))
        (write-region "one" nil (car files) nil 'quiet)
        (write-region " two" nil (cadr files) nil 'quiet)
        (should-not (equal (zettel-prepared-hash files) before))))))

(ert-deftest zettel-test-prepared-open-takes-an-index-made-from-what-stands ()
  "An index for this Emacs, checkout, load path and files is the start's."
  (zettel-test-prepared--with-files '(("checkout/a.el" . "one"))
    (let ((index (zettel-test-prepared--index (list (concat checkout "a.el")))))
      (zettel-prepared-open)
      (should (equal zettel-prepared--index index))
      (should (equal zettel-prepared--load-path load-path))
      (should-not zettel-prepared--problem))))

(ert-deftest zettel-test-prepared-open-refuses-an-index-made-from-anything-else ()
  "Another Emacs, checkout, load path or file leaves the start to its sources."
  (pcase-dolist (`(,key ,value) '((:emacs ("29.1")) (:checkout "/elsewhere/") (:load-path ("/lisp")) (:hash "0")))
    (zettel-test-prepared--with-files '(("checkout/a.el" . "one"))
      (zettel-test-prepared--index (list (concat checkout "a.el")) key value)
      (zettel-prepared-open)
      (ert-info ((format "%s" key))
        (should-not zettel-prepared--index)
        (should-not zettel-prepared--problem)))))

(ert-deftest zettel-test-prepared-open-without-an-index-is-no-problem ()
  "A start that finds nothing prepared runs from its sources."
  (zettel-test-prepared--with-files nil
    (zettel-prepared-open)
    (should-not zettel-prepared--index)
    (should-not zettel-prepared--problem)))

(ert-deftest zettel-test-prepared-open-keeps-why-an-index-could-not-be-read ()
  "A broken index leaves the start to its sources, and its error to be reported."
  (zettel-test-prepared--with-files '(("home/emacs/prepared/index.el" . "(:directory "))
    (let ((load-true-file-name "/c/emacs/init.el")) ; the file that asks, which is not at fault
      (zettel-prepared-open))
    (should-not zettel-prepared--index)
    (should (equal zettel-prepared--problem
                   (concat (zettel-prepared-directory) "index.el: End of file during parsing")))))

;;;; ---- What a start loads ----------------------------------------------

(ert-deftest zettel-test-prepared-load-takes-a-home-however-it-is-named ()
  "A home named with a double slash, or by way of its parent, is the same home."
  (dolist (named '("/home" "x/../home"))
    (zettel-test-prepared--with-files
        '(("checkout/src/emacs/lisp/zt.el" . "(push 'source zettel-test-prepared-loaded)")
          ("home/emacs/prepared/7-x/zt.elc" . "(push 'prepared zettel-test-prepared-loaded)"))
      (let ((process-environment (cons (concat "ZETTEL_HOME=" dir named) process-environment)))
        (ert-info ((format "the home %s" named))
          (should (equal (zettel-prepared-directory) (concat home "emacs/prepared/")))
          (setq zettel-prepared--index '(:directory "7-x"))
          (zettel-prepared-load "elisp" "zt.el")
          (should (equal zettel-test-prepared-loaded '(prepared)))
          (should (assoc (concat checkout "src/emacs/lisp/zt.el") load-history)))))))

(ert-deftest zettel-test-prepared-load-takes-the-compiled-file-when-there-is-one ()
  "The checkout's file loads from its source, or as it was prepared."
  (zettel-test-prepared--with-files
      '(("checkout/src/emacs/lisp/zt.el" . "(push 'source zettel-test-prepared-loaded)")
        ("home/emacs/prepared/7-x/zt.elc" . "(push 'prepared zettel-test-prepared-loaded)"))
    (zettel-prepared-load "elisp" "zt.el")
    (setq zettel-prepared--index '(:directory "7-x"))
    (zettel-prepared-load "elisp" "zt.el")
    (should (equal zettel-test-prepared-loaded '(prepared source)))))

(ert-deftest zettel-test-prepared-load-leaves-a-file-known-by-its-source ()
  "A definition is found in the checkout's file, however it was loaded."
  (zettel-test-prepared--with-files
      '(("checkout/src/emacs/lisp/zt.el" . "")
        ("home/emacs/prepared/7-x/zt.elc" . "(defalias 'zettel-test-prepared-from-zt #'ignore)"))
    (setq zettel-prepared--index '(:directory "7-x"))
    (unwind-protect
        (progn
          (zettel-prepared-load "elisp" "zt.el")
          (should (equal (symbol-file 'zettel-test-prepared-from-zt 'defun) (concat checkout "src/emacs/lisp/zt.el")))
          (should-not (assoc (zettel-prepared-file "zt.elc") load-history)))
      (fmakunbound 'zettel-test-prepared-from-zt))))

(ert-deftest zettel-test-prepared-theme-path-names-the-prepared-theme-alone ()
  "The theme is looked for among what was prepared, and nowhere more without it."
  (zettel-test-prepared--with-files nil
    (should-not (zettel-prepared-theme-path))
    (setq zettel-prepared--index '(:directory "7-x"))
    (should (equal (zettel-prepared-theme-path) (list (concat (zettel-prepared-directory) "7-x/themes/"))))))

(ert-deftest zettel-test-prepared-load-ahead-loads-a-part-as-bytecode ()
  "A part's libraries load once, in order, with no native code, and are kept.
A library one of them loads itself is kept too, and each with its functions."
  (zettel-test-prepared--with-files
      '(("home/one.elc" . "(push (list 'one load-no-native native-comp-jit-compilation) zettel-test-prepared-loaded)
(load (expand-file-name \"inner.elc\" (file-name-directory load-file-name)) nil t t)")
        ("home/inner.elc" . "(push 'inner zettel-test-prepared-loaded)")
        ("home/two.elc" . "(push 'two zettel-test-prepared-loaded)\n(defalias 'zettel-test-prepared-two #'ignore)")
        ("home/there.elc" . "(push 'again zettel-test-prepared-loaded)")
        ("home/other.elc" . "(push 'other zettel-test-prepared-loaded)"))
    (let ((native-comp-jit-compilation t)
          (load-no-native nil)
          (in-home (lambda (name) (concat home name))))
      (push (list (funcall in-home "there.elc")) load-history)
      (setq zettel-prepared--index
            (list :ahead `((part ,@(mapcar in-home '("one.elc" "there.elc" "two.elc")))
                           (later ,(funcall in-home "other.elc")))))
      (unwind-protect
          (zettel-prepared-load-ahead 'part)
        (fmakunbound 'zettel-test-prepared-two))
      (should (equal (reverse zettel-test-prepared-loaded) '((one t nil) inner two)))
      (should (equal (reverse zettel-prepared--bytecode)
                     (list (list (funcall in-home "inner.elc")) (list (funcall in-home "one.elc"))
                           (list (funcall in-home "two.elc") '(zettel-test-prepared-two . ignore))))))))

(ert-deftest zettel-test-prepared-load-ahead-without-an-index-loads-nothing ()
  "A start from its sources leaves each library to what asks for it."
  (zettel-test-prepared--with-files nil
    (zettel-prepared-load-ahead 'part)
    (should-not zettel-prepared--bytecode)))

(ert-deftest zettel-test-prepared-load-ahead-tells-the-recorder-first ()
  "The child that records a start is told of each part as it is reached."
  (zettel-test-prepared--with-files nil
    (let (reached)
      (setq zettel-prepared-recorder (lambda (part) (push part reached)))
      (zettel-prepared-load-ahead 'one)
      (zettel-prepared-load-ahead 'two)
      (should (equal reached '(two one))))))

;;;; ---- Stubs and dispatchers -------------------------------------------

(defmacro zettel-test-prepared--with-stubs (installed &rest body)
  "Run BODY with a stub of `select-window' prepared, in an Emacs with none.
INSTALLED gathers each (PRIMITIVE . STUB) Emacs is given, newest first, and
`asked' each primitive its own way is asked for."
  (declare (indent 1))
  `(let ((native-comp-enable-subr-trampolines nil) ; the primitives below stay plain functions
         (comp-installed-trampolines-h (make-hash-table))
         (own (and (fboundp 'comp-subr-trampoline-install) (symbol-function 'comp-subr-trampoline-install)))
         (asked nil))
     (unwind-protect
         (cl-letf (((symbol-function 'native-elisp-load)
                    (lambda (file &rest _) (push file zettel-test-prepared-loaded)))
                   ((symbol-function 'comp--install-trampoline)
                    (lambda (primitive stub)
                      (push (cons primitive stub) ,installed)
                      (puthash primitive stub comp-installed-trampolines-h)))
                   ((symbol-function 'zettel-prepared-stub--select-window) #'ignore))
           (fset 'comp-subr-trampoline-install (lambda (primitive) (push primitive asked)))
           (setq zettel-prepared--index
                 '(:directory "7-x" :stubs ((select-window . zettel-prepared-stub--select-window))))
           ,@body)
       (if own (fset 'comp-subr-trampoline-install own) (fmakunbound 'comp-subr-trampoline-install)))))

(ert-deftest zettel-test-prepared-install-compiled-puts-each-stub-in-place ()
  "The dispatchers load, and each stub is installed for its primitive."
  (zettel-test-prepared--with-files
      '(("home/emacs/prepared/7-x/dispatchers.elc" . "(push 'dispatchers zettel-test-prepared-loaded)"))
    (let (installed)
      (zettel-test-prepared--with-stubs installed
        (zettel-prepared-install-compiled)
        (should (equal zettel-test-prepared-loaded
                       (list (concat (zettel-prepared-directory) "7-x/stubs.eln") 'dispatchers)))
        (should (equal installed '((select-window . ignore))))))))

(ert-deftest zettel-test-prepared-install-compiled-leaves-other-primitives-to-emacs ()
  "A primitive with a stub asks Emacs nothing, and one without is Emacs's own."
  (zettel-test-prepared--with-files '(("home/emacs/prepared/7-x/dispatchers.elc" . ""))
    (let (installed)
      (zettel-test-prepared--with-stubs installed
        (zettel-prepared-install-compiled)
        (comp-subr-trampoline-install 'select-window)
        (should-not asked)
        (comp-subr-trampoline-install 'message)
        (comp-subr-trampoline-install 'select-window)
        (should (equal asked '(select-window message)))))))

(ert-deftest zettel-test-prepared-install-compiled-without-an-index-does-nothing ()
  "A start from its sources has Emacs compile what it needs."
  (zettel-test-prepared--with-files nil
    (let (installed)
      (zettel-test-prepared--with-stubs installed
        (setq zettel-prepared--index nil)
        (zettel-prepared-install-compiled)
        (should-not installed)
        (should-not zettel-test-prepared-loaded)
        (comp-subr-trampoline-install 'select-window)
        (should (equal asked '(select-window)))))))

;;;; ---- The end of the start --------------------------------------------

(ert-deftest zettel-test-prepared-finish-leaves-the-rest-for-a-pause ()
  "An editor's first pause after its start does what the start left over."
  (zettel-test-prepared--with-files
      '(("checkout/src/emacs/init/zettel-after-start.el" . "(push 'after-start zettel-test-prepared-loaded)"))
    (let ((emacs-startup-hook nil) timers)
      (cl-letf (((symbol-function 'run-with-idle-timer) (lambda (&rest timer) (push timer timers))))
        (let ((noninteractive nil))
          (zettel-prepared-finish))
        (should (equal zettel-test-prepared-loaded '(after-start)))
        (should-not timers)
        (run-hooks 'emacs-startup-hook))
      (should (equal timers (list (list zettel-prepared-idle-seconds nil 'zettel-after-start)))))))

(ert-deftest zettel-test-prepared-finish-leaves-a-batch-run-nothing ()
  "A batch run has no pause, and nothing is left for one."
  (zettel-test-prepared--with-files nil
    (let ((emacs-startup-hook nil) (noninteractive t))
      (zettel-prepared-finish)
      (should-not emacs-startup-hook))))

(ert-deftest zettel-test-prepared-finish-has-a-batch-run-say-its-problem ()
  "A batch run says at once that what was prepared could not be read."
  (zettel-test-prepared--with-files nil
    (let ((native-comp-enable-subr-trampolines nil) (noninteractive t) said)
      (setq zettel-prepared--problem "/p/index.el: End of file during parsing")
      (cl-letf (((symbol-function 'message) (lambda (&rest args) (push (apply #'format args) said))))
        (zettel-prepared-finish))
      (should (equal said '("zettel: what was prepared for this start could not be read: /p/index.el: End of file during parsing"))))))

(provide 'test-zettel-prepared)

;;; test-zettel-prepared.el ends here
