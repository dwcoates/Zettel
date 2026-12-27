;;; test-zettel-after-start.el --- ERT tests for src/emacs/init/zettel-after-start.el -*- lexical-binding: t; -*-

;;; Code:

(require 'ert)
(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))
(load (expand-file-name "../init/zettel-prepared.el" (file-name-directory (or load-file-name buffer-file-name))) nil t)
(load (expand-file-name "../init/zettel-after-start.el" (file-name-directory (or load-file-name buffer-file-name))) nil t)

(defvar comp-deferred-pending-h)
(defvar native-comp-enable-subr-trampolines)
(defvar native-comp-jit-compilation)
(defvar zettel-init-checkout)
(defvar zettel-prepared--bytecode)
(defvar zettel-prepared--index)
(defvar zettel-prepared--load-path)
(defvar zettel-prepared--problem)

(defmacro zettel-test-after-start--reporting (reported &rest body)
  "Run BODY, gathering in REPORTED each failure as (SCREEN . LOG), newest first.
SCREEN is what was shown, which is nothing."
  (declare (indent 1))
  `(let (shown)
     (cl-letf (((symbol-function 'zettel-workspace--emit-log-record) #'ignore)
               ((symbol-function 'display-warning)
                (lambda (&rest args) (setq shown args)))
               ((symbol-function 'zettel-workspace--emit-error)
                (lambda (_scope site &rest values)
                  (push (cons shown (zettel-workspace-log-site-render site values)) ,reported))))
       ,@body)))

;;;; ---- Native code -----------------------------------------------------

(defmacro zettel-test-after-start--with-library (native &rest body)
  "Run BODY with a compiled `library' and the `functions' it defined.
They are one function, whose `definition' is bytecode.  The native file `eln'
stands there when NATIVE is non-nil.  `loaded' and `compiled' gather what Emacs
is asked to load and to compile, and `load-error' is what a native load signals,
when set."
  (declare (indent 1))
  `(zettel-workspace-test--with-temp-dir dir "zettel-after-start"
     (let* ((library (concat dir "zt.elc"))
            (eln (concat dir "zt.eln"))
            (definition (byte-compile (lambda () 'bytecode)))
            (functions (list (cons 'zettel-test-after-start-defined definition)))
            (comp-deferred-pending-h (make-hash-table :test #'eq))
            (native-comp-enable-subr-trampolines nil) ; the primitives below stay plain functions
            (native-comp-jit-compilation t)
            (load-error nil)
            loaded compiled)
       (write-region "" nil (concat dir "zt.el") nil 'quiet)
       (write-region "" nil library nil 'quiet)
       (when ,native (write-region "" nil eln nil 'quiet))
       (cl-letf (((symbol-function 'zettel-test-after-start-defined) definition)
                 ((symbol-function 'comp-el-to-eln-filename) (lambda (_source &rest _) eln))
                 ((symbol-function 'native-elisp-load)
                  (lambda (&rest args) (when load-error (signal load-error (list eln))) (push args loaded)))
                 ((symbol-function 'native--compile-async) (lambda (&rest args) (push args compiled))))
         ,@body))))

(ert-deftest zettel-test-after-start-go-native-loads-the-native-file-late ()
  "The native code goes over the functions that are still the library's bytecode."
  (zettel-test-after-start--with-library t
    (zettel-after-start--go-native library functions)
    (should (equal loaded (list (list eln 'late))))
    (should-not compiled)
    (should (eq (gethash 'zettel-test-after-start-defined comp-deferred-pending-h) definition))))

(ert-deftest zettel-test-after-start-go-native-leaves-a-changed-function-alone ()
  "Emacs is told a definition no function has, for one that is not as it was.
It compares the two, and a function that was removed equals a missing entry."
  (dolist (change '(compiled-again interpreted removed never-bytecode))
    (zettel-test-after-start--with-library t
      (pcase change
        ('compiled-again (fset 'zettel-test-after-start-defined (byte-compile (lambda () 'patched))))
        ('interpreted (fset 'zettel-test-after-start-defined (lambda () 'patched)))
        ('removed (fmakunbound 'zettel-test-after-start-defined))
        ('never-bytecode (fset 'zettel-test-after-start-defined #'ignore)
                         (setq functions '((zettel-test-after-start-defined . ignore)))))
      (zettel-after-start--go-native library functions)
      (let ((told (gethash 'zettel-test-after-start-defined comp-deferred-pending-h 'nothing)))
        (ert-info ((format "%s: Emacs is told %S" change told))
          (should loaded)
          (should-not (memq told '(nothing nil)))
          (should-not (eq told (symbol-function 'zettel-test-after-start-defined))))))))

(ert-deftest zettel-test-after-start-defined-once-forgets-what-is-defined-twice ()
  "A function with two definitions, in one library or in two, keeps its bytecode."
  (should (equal (zettel-after-start--defined-once
                  '(("one" (alone . 1) (in-two . 2)) ("none") ("two" (in-two . 3) (in-one . 4) (in-one . 5))))
                 '(("one" (alone . 1) (in-two)) ("none") ("two" (in-two) (in-one) (in-one))))))

(ert-deftest zettel-test-after-start-go-native-has-a-missing-file-compiled ()
  "A library with no native file it can use is compiled in the background."
  (dolist (case '(none older unusable))
    (zettel-test-after-start--with-library (not (eq case 'none))
      (pcase case
        ('older (set-file-times eln 0))
        ('unusable (setq load-error 'native-lisp-file-inconsistent)))
      (zettel-after-start--go-native library functions)
      (ert-info ((format "%s" case))
        (should-not loaded)
        (should (equal compiled (list (list (concat dir "zt.el") nil 'late))))))))

(ert-deftest zettel-test-after-start-go-native-compiles-nothing-when-told-not-to ()
  "A person who turned Emacs's background compiling off keeps the bytecode."
  (zettel-test-after-start--with-library nil
    (let ((native-comp-jit-compilation nil))
      (zettel-after-start--go-native library functions))
    (should-not compiled)))

(ert-deftest zettel-test-after-start-go-native-leaves-a-library-without-a-source ()
  "Native code is found by the source, so a library with none keeps its bytecode."
  (zettel-test-after-start--with-library t
    (delete-file (concat dir "zt.el"))
    (zettel-after-start--go-native library functions)
    (should-not loaded)
    (should-not compiled)))

(ert-deftest zettel-test-after-start-go-native-finds-a-compressed-source ()
  "Emacs's own sources may be compressed."
  (zettel-test-after-start--with-library nil
    (rename-file (concat dir "zt.el") (concat dir "zt.el.gz"))
    (zettel-after-start--go-native library functions)
    (should (equal compiled (list (list (concat dir "zt.el.gz") nil 'late))))))

(ert-deftest zettel-test-after-start-next-takes-one-library-at-a-pause ()
  "Each library waits for a pause of its own, reckoned from this one."
  (let ((native-comp-enable-subr-trampolines nil) timers went)
    (cl-letf (((symbol-function 'zettel-after-start--go-native) (lambda (&rest library) (push library went)))
              ((symbol-function 'current-idle-time) (lambda () 4))
              ((symbol-function 'run-with-idle-timer) (lambda (&rest timer) (push timer timers))))
      (zettel-after-start--next '(("one" (f . 1)) ("two")))
      (should (equal went '(("one" ((f . 1))))))
      (pcase-let ((`((,seconds nil ,function . ,arguments)) timers))
        (should (< (abs (- (float-time seconds) (+ 4 zettel-after-start-pause-seconds))) 0.001))
        (apply function arguments))
      (should (equal went '(("two" nil) ("one" ((f . 1))))))
      (apply (nthcdr 2 (car timers)))
      (should (eql (length timers) 2)))))

(ert-deftest zettel-test-after-start-next-reports-a-library-and-goes-on ()
  "Native code that does not load is reported, and the next library's turn comes."
  (let (reported timers)
    (zettel-test-after-start--reporting reported
      (cl-letf (((symbol-function 'zettel-after-start--go-native) (lambda (&rest _) (error "Broken file")))
                ((symbol-function 'run-with-idle-timer) (lambda (&rest timer) (push timer timers))))
        (zettel-after-start--next '(("/p/zt.elc") ("/p/two.elc")))))
    (should (equal reported
                   '((nil . "after-start: the native code of /p/zt.elc did not load: Broken file"))))
    (should (equal (nthcdr 3 (car timers)) '((("/p/two.elc")))))))

;;;; ---- Preparing the next start ----------------------------------------

(defun zettel-test-after-start--end-child (status code said)
  "Have the preparing child end with STATUS and CODE, having SAID something.
Return whether its buffer is gone."
  (let ((buffer (generate-new-buffer " *zettel-test-prepare*"))
        (native-comp-enable-subr-trampolines nil))
    (with-current-buffer buffer (insert said))
    (cl-letf (((symbol-function 'process-status) (lambda (_) status))
              ((symbol-function 'process-exit-status) (lambda (_) code))
              ((symbol-function 'process-buffer) (lambda (_) buffer)))
      (zettel-after-start--prepared 'child "event"))
    (prog1 (not (buffer-live-p buffer))
      (when (buffer-live-p buffer) (kill-buffer buffer)))))

(ert-deftest zettel-test-after-start-prepared-reports-a-child-that-failed ()
  "A child that did not prepare the next start is reported with what it said."
  (pcase-dolist (`(,status ,code) '((exit 255) (signal 9)))
    (let (reported)
      (zettel-test-after-start--reporting reported
        (should (zettel-test-after-start--end-child status code "a file changed\n")))
      (let ((message (format "the next start could not be prepared, so it will be slow: status %s: a file changed" code)))
        (should (equal reported `((nil . ,(concat "after-start: " message)))))))))

(ert-deftest zettel-test-after-start-prepared-says-nothing-of-one-that-did ()
  "A child that prepared the next start, for the load path of this one, says nothing."
  (let ((zettel-prepared--load-path '("/began/with")) reported asked)
    (zettel-test-after-start--reporting reported
      (cl-letf (((symbol-function 'zettel-prepared-current) (lambda () (setq asked load-path) '(:directory "7-x"))))
        (should (zettel-test-after-start--end-child 'exit 0 "Wrote it\n"))))
    (should (equal asked '("/began/with")))
    (should-not reported)))

(ert-deftest zettel-test-after-start-prepared-reports-a-start-that-stays-slow ()
  "What was prepared and still cannot be used is reported, or every start would
prepare again and none say so."
  (pcase-dolist (`(,current . ,why)
                 `((ignore . "the Emacs that prepared it has another load path, or a file changed since")
                   (,(lambda () (error "End of file")) . "End of file")))
    (let ((zettel-prepared--load-path nil) reported)
      (zettel-test-after-start--reporting reported
        (cl-letf (((symbol-function 'zettel-prepared-current) current))
          (zettel-test-after-start--end-child 'exit 0 "")))
      (let ((message (concat "the next start could not be prepared, so it will be slow: " why)))
        (should (equal reported `((nil . ,(concat "after-start: " message)))))))))

(ert-deftest zettel-test-after-start-prepared-reports-with-this-emacss-load-path ()
  "The report may load a library, which the path the start began with lacks."
  (let ((zettel-prepared--load-path '("/began/with")) (load-path '("/packages")) with)
    (cl-letf (((symbol-function 'zettel-prepared-current) #'ignore)
              ((symbol-function 'zettel-after-start--failed) (lambda (&rest _) (setq with load-path))))
      (zettel-after-start--check-prepared))
    (should (equal with '("/packages")))))

(ert-deftest zettel-test-after-start-prepared-waits-for-the-end ()
  "A child that is still running is left alone."
  (let (reported)
    (zettel-test-after-start--reporting reported
      (should-not (zettel-test-after-start--end-child 'run 0 "")))
    (should-not reported)))

(ert-deftest zettel-test-after-start-prepare-starts-the-child-below-the-editor ()
  "The child is this Emacs in batch, at a low priority, with the site's Lisp."
  (zettel-workspace-test--with-temp-dir checkout "zettel-after-start"
    (zettel-workspace-test--write-layout checkout)
    (let ((process-environment (cons "ZETTEL_HOME=/h" process-environment))
          (zettel-init-checkout checkout)
          (default-directory "/gone/")
          (native-comp-enable-subr-trampolines nil)
          started in)
      (cl-letf (((symbol-function 'make-process) (lambda (&rest args) (setq started args in default-directory))))
        (zettel-after-start--prepare))
      (should (equal in checkout))
      (kill-buffer (plist-get started :buffer))
      (should (equal (plist-get started :command)
                     (list "nice" "-n" "10" (expand-file-name invocation-name invocation-directory)
                           "--init-directory" "/h/emacs" "--batch"
                           "--load" (concat checkout "src/emacs/init/early-init.el")
                           "--load" (concat checkout "src/emacs/init/zettel-prepare.el")
                           "--eval" "(zettel-prepare-command)")))
      (should (plist-get started :noquery))
      (should (eq (plist-get started :sentinel) #'zettel-after-start--prepared)))))

(ert-deftest zettel-test-after-start-prepare-reports-a-child-that-cannot-start ()
  "A child that could not be started is reported, and leaves no buffer."
  (zettel-workspace-test--with-temp-dir checkout "zettel-after-start"
    (zettel-workspace-test--write-layout checkout)
    (let ((zettel-init-checkout checkout) (native-comp-enable-subr-trampolines nil) reported buffer)
      (zettel-test-after-start--reporting reported
        (cl-letf (((symbol-function 'make-process)
                   (lambda (&rest args)
                     (setq buffer (plist-get args :buffer))
                     (signal 'file-missing '("Searching for program" "No such file or directory" "nice")))))
          (zettel-after-start--prepare)))
      (should-not (buffer-live-p buffer))
      (let ((message (concat "the next start could not be prepared, so it will be slow: "
                             "Searching for program: No such file or directory, nice")))
        (should (equal reported `((nil . ,(concat "after-start: " message)))))))))

;;;; ---- What a start left -----------------------------------------------

(defun zettel-test-after-start--run (index problem native)
  "Return what a start with INDEX and PROBLEM leaves, in an Emacs with NATIVE code.
Its libraries are no longer held once they are handed on."
  (let ((zettel-prepared--index index) (zettel-prepared--problem problem)
        (zettel-prepared--bytecode (list (list "two" '(f . 1)) (list "one" '(f . 2))))
        (native-comp-enable-subr-trampolines nil)
        did)
    (cl-letf (((symbol-function 'zettel-after-start--next) (lambda (libraries) (push libraries did)))
              ((symbol-function 'zettel-after-start--prepare) (lambda () (push 'prepare did)))
              ((symbol-function 'native-comp-available-p) (lambda () native)))
      (zettel-after-start))
    (should-not zettel-prepared--bytecode)
    did))

(ert-deftest zettel-test-after-start-goes-native-or-prepares ()
  "A prepared start has its native code left, and any other the preparing."
  (pcase-dolist (`(,index ,native ,did) '(((:directory "7-x") t ((("one" (f)) ("two" (f)))))
                                          ((:directory "7-x") nil nil)
                                          (nil t (prepare))
                                          (nil nil (prepare))))
    (ert-info ((format "index %S, native %s" index native))
      (should (equal (zettel-test-after-start--run index nil native) did)))))

(ert-deftest zettel-test-after-start-reports-an-index-that-could-not-be-read ()
  "A broken index is reported, and the next start prepared again."
  (let (reported)
    (zettel-test-after-start--reporting reported
      (should (equal (zettel-test-after-start--run nil "End of file" t) '(prepare))))
    (should (equal reported
                   '((nil . "after-start: what was prepared for this start could not be read: End of file"))))))

(ert-deftest zettel-test-after-start-without-a-log-records-the-failure ()
  "Zettel's log missing, the failure reaches the central warnings file."
  (let* ((state (make-temp-file "zettel-after-start" t))
         (process-environment (cons (concat "ZETTEL_STATE_DIR=" state) process-environment)))
    (unwind-protect
        (cl-letf (((symbol-function 'zettel-workspace--emit-log-record) nil))
          (zettel-after-start--failed "it broke" "why")
          (with-temp-buffer
            (insert-file-contents (expand-file-name "logs/emacs.central.warn.log" state))
            (should (search-forward "after-start: it broke: why" nil t))))
      (delete-directory state t))))

(provide 'test-zettel-after-start)

;;; test-zettel-after-start.el ends here
