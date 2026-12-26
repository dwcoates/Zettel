;;; test-elisp-cache.el --- ERT tests for elisp-cache.el -*- lexical-binding: t; -*-

;;; Commentary:

;; Run through the daemon: zettel test run -ert lisp/test-elisp-cache.el
;;
;; The elisp build is a CROSS-LANGUAGE contract: `proto/vocab/elisp-build.json'
;; is the vector the daemon's Go side asserts too, so both the pure build
;; function and the per-file hashing are held to every case in it.
;;
;; The workers are fakes here: each writes what it could see, so what a compile
;; may depend on is asserted without one.  The worker's own code compiles for
;; real, in this process.  `bin/byte-compile.sh' compiles every module through
;; the cache with real workers and loads what they made.

;;; Code:

(require 'ert)
(require 'cl-lib)
(require 'json)
(require 'bytecomp)

(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

(defconst zettel-workspace-test-ec--vector-file
  (expand-file-name "../proto/vocab/elisp-build.json"
                    (file-name-directory (or load-file-name buffer-file-name)))
  "The cross-language elisp-build vector.")

(defun zettel-workspace-test-ec--cases ()
  "Return the vector's cases, each an alist with `name', `modules' and `want'."
  (alist-get 'cases
             (json-parse-string
              (with-temp-buffer
                (insert-file-contents zettel-workspace-test-ec--vector-file)
                (buffer-string))
              :object-type 'alist :array-type 'list :null-object nil)))

(defun zettel-workspace-test-ec--utf8-sha256 (content)
  "Return the SHA-256 of CONTENT's UTF-8 bytes."
  (secure-hash 'sha256 (encode-coding-string content 'utf-8)))

(defmacro zettel-workspace-test-ec--with-root (var &rest body)
  "Bind VAR to a fresh temp module root for BODY, deleted afterwards."
  (declare (indent 1))
  `(zettel-workspace-test--with-temp-dir ,var "zettel-workspace-ec-root" ,@body))

;;;; ---- Harness for the cache ----

(defmacro zettel-workspace-test-ec--with-home (&rest body)
  "Run BODY with a fresh home of Zettel's, so a fresh cache."
  (declare (indent 0))
  `(zettel-workspace-test--with-temp-dir home "zettel-workspace-ec-home"
     (let ((process-environment (cons (concat "ZETTEL_HOME=" home) process-environment)))
       ,@body)))

(defun zettel-workspace-test-ec--write-tree (root files)
  "Write FILES, ((NAME . CONTENT) ...), as ROOT's modules, with their loader.
ROOT also gets a home.el and an elisp-cache.el, which every compile reads."
  (zettel-workspace-test--write-bytes
   (expand-file-name "lisp/loader.el" root)
   (mapconcat (lambda (file) (format "(zettel-workspace--load-module \"%s\")\n" (car file))) files ""))
  (dolist (file (append files '(("home" . ";; home\n") ("elisp-cache" . ";; the compiler\n"))))
    (zettel-workspace-test--write-bytes (expand-file-name (format "lisp/%s.el" (car file)) root) (cdr file))))

(defvar zettel-workspace-test-ec--spawned nil
  "The modules the fake workers were started for, newest first.")

(defvar zettel-workspace-test-ec--live nil
  "The fake workers that have not ended.")

(defvar zettel-workspace-test-ec--most-live 0
  "The most fake workers that were live at once.")

(defun zettel-workspace-test-ec--fake-worker (directory module output foreign)
  "Stand in for a worker: \"compile\" MODULE of DIRECTORY into OUTPUT.
What it writes is every file it could see and the FOREIGN macros it was told
to refuse, so a test reads off the output what a compile could depend on.  A module whose source says `fail' ends with
status 3, one that says `warn' prints, and one that says `hang' never ends."
  (push module zettel-workspace-test-ec--spawned)
  (let* ((seen (mapconcat (lambda (file)
                            (format "%s: %s" (file-name-base file) (zettel-elisp-cache--file-bytes file)))
                          (directory-files directory t "\\.el\\'")
                          ""))
         (refused (if foreign (format "refused: %S\n" foreign) ""))
         (source (zettel-elisp-cache--file-bytes (expand-file-name (concat module ".el") directory)))
         (process (list 'fake :status (if (string-search "fail" source) 3 0)
                        :hangs (string-match-p "\\_<hang\\_>" source)
                        :buffer (generate-new-buffer " *fake-worker*"))))
    (with-current-buffer (plist-get (cdr process) :buffer)
      (when (string-search "warn" source) (insert (format "%s.el: Warning: odd\n" module)))
      (when (string-search "fail" source) (insert (format "%s.el: Error: bad\n" module))))
    (unless (string-search "fail" source)
      (zettel-workspace-test--write-bytes output (concat seen refused)))
    (push process zettel-workspace-test-ec--live)
    (setq zettel-workspace-test-ec--most-live
          (max zettel-workspace-test-ec--most-live (length zettel-workspace-test-ec--live)))
    process))

(defmacro zettel-workspace-test-ec--with-workers (&rest body)
  "Run BODY with a fresh cache whose workers are fake.
A fake worker ends as the orchestrator next waits, unless it hangs."
  (declare (indent 0))
  `(zettel-workspace-test-ec--with-home
     (let ((zettel-workspace-test-ec--spawned nil)
           (zettel-workspace-test-ec--live nil)
           (zettel-workspace-test-ec--most-live 0)
           (temporary-file-directory (file-name-as-directory home)))
       (cl-letf (((symbol-function 'zettel-elisp-cache--spawn-worker) #'zettel-workspace-test-ec--fake-worker)
                 ((symbol-function 'accept-process-output)
                  (lambda (&optional process &rest _)
                    (unless process
                      (setq zettel-workspace-test-ec--live
                            (seq-filter (lambda (p) (plist-get (cdr p) :hangs)) zettel-workspace-test-ec--live)))
                    nil))
                 ((symbol-function 'process-live-p) (lambda (p) (memq p zettel-workspace-test-ec--live)))
                 ((symbol-function 'process-status) (lambda (p) (if (process-live-p p) 'run 'exit)))
                 ((symbol-function 'process-exit-status) (lambda (p) (plist-get (cdr p) :status)))
                 ((symbol-function 'process-buffer) (lambda (p) (plist-get (cdr p) :buffer)))
                 ((symbol-function 'process-put) (lambda (p key value) (plist-put (cdr p) key value)))
                 ((symbol-function 'process-get) (lambda (p key) (plist-get (cdr p) key)))
                 ((symbol-function 'kill-process)
                  (lambda (p) (setq zettel-workspace-test-ec--live (delq p zettel-workspace-test-ec--live)))))
         ,@body))))

(defun zettel-workspace-test-ec--manifest (answer)
  "Return the modules of the manifest a compile's ANSWER names."
  (zettel-elisp-cache-read-manifest (plist-get answer :manifest) (plist-get answer :build)))

(defun zettel-workspace-test-ec--counts (answer)
  "Return ANSWER's (COMPILED REUSED FAILED)."
  (mapcar (lambda (key) (plist-get answer key)) '(:compiled :reused :failed)))

(defun zettel-workspace-test-ec--keep (text)
  "Keep TEXT in the cache as an artifact; return its name."
  (let ((bytes (encode-coding-string text 'utf-8)))
    (prog1 (secure-hash 'sha256 bytes)
      (zettel-elisp-cache--write (zettel-elisp-cache-file 'artifacts (secure-hash 'sha256 bytes)) bytes))))

;;;; ---- The build, and the sources it is of ----

(ert-deftest zettel-workspace-test-ec-vector-pure-build ()
  "The pure build reproduces every case of the vector."
  (dolist (case (zettel-workspace-test-ec--cases))
    ;; Arrange
    (let ((entries (delq nil
                         (mapcar (lambda (m)
                                   (let ((content (alist-get 'content m)))
                                     (and content
                                          (cons (alist-get 'name m)
                                                (zettel-workspace-test-ec--utf8-sha256 content)))))
                                 (alist-get 'modules case)))))
      ;; Act / Assert
      (should (equal (list (alist-get 'name case)
                           (zettel-workspace-elisp-build-of entries))
                     (list (alist-get 'name case) (alist-get 'want case)))))))

(ert-deftest zettel-workspace-test-ec-vector-per-file-hashing ()
  "Hashing each case's files, written as UTF-8 bytes, reproduces the vector."
  (dolist (case (zettel-workspace-test-ec--cases))
    (zettel-workspace-test-ec--with-root root
      ;; Arrange
      (let ((names (mapcar (lambda (m) (alist-get 'name m)) (alist-get 'modules case))))
        (dolist (m (alist-get 'modules case))
          (when (alist-get 'content m)
            (zettel-workspace-test--write-bytes
             (expand-file-name (format "lisp/%s.el" (alist-get 'name m)) root)
             (alist-get 'content m))))
        ;; Act
        (let ((build (zettel-workspace-elisp-build-of
                      (zettel-workspace-elisp-build-entries root names))))
          ;; Assert
          (should (equal (list (alist-get 'name case) build)
                         (list (alist-get 'name case) (alist-get 'want case)))))))))

(ert-deftest zettel-workspace-test-ec-vector-is-not-empty ()
  "The vector the two suites above iterate actually carries cases."
  ;; Arrange / Act / Assert
  (should (>= (length (zettel-workspace-test-ec--cases)) 5)))

(ert-deftest zettel-workspace-test-ec-config-modules-in-load-order ()
  "The module list is loader.el's top-level load forms, in order."
  (zettel-workspace-test-ec--with-root root
    ;; Arrange
    (zettel-workspace-test-ec--write-tree root '(("core" . "") ("wire-common" . "") ("status" . "")))
    ;; Act / Assert
    (should (equal (zettel-workspace--elisp-config-modules (expand-file-name "lisp/loader.el" root))
                   '("core" "wire-common" "status")))))

(ert-deftest zettel-workspace-test-ec-config-modules-skip-indented-mentions ()
  "Only top-level lines count: an indented or commented mention is no module."
  (zettel-workspace-test-ec--with-root root
    ;; Arrange
    (zettel-workspace-test--write-bytes
     (expand-file-name "lisp/loader.el" root)
     (concat "(zettel-workspace--load-module \"core\")\n"
             "  (zettel-workspace--load-module \"nested\")\n"
             ";; (zettel-workspace--load-module \"commented\")\n"))
    ;; Act / Assert
    (should (equal (zettel-workspace--elisp-config-modules (expand-file-name "lisp/loader.el" root))
                   '("core")))))

(ert-deftest zettel-workspace-test-ec-loader-file-is-the-lisp-loader-when-there-is-one ()
  "The module list is read from lisp/loader.el, else from the root's config.el."
  (pcase-dolist (`(,name ,files ,want)
                 '(("the loader beside a config.el" ("config.el" "lisp/loader.el") "lisp/loader.el")
                   ("a checkout from before the move" ("config.el") "config.el")))
    (ert-info (name)
      (zettel-workspace-test-ec--with-root root
        ;; Arrange
        (dolist (file files)
          (zettel-workspace-test--write-bytes (expand-file-name file root) ";;; a loader\n"))
        ;; Act / Assert
        (should (equal (zettel-workspace--elisp-loader-file root) (expand-file-name want root)))))))

(ert-deftest zettel-workspace-test-ec-file-sha256-hashes-the-bytes ()
  "A source's digest is the SHA-256 of its bytes on disk, non-ASCII included."
  (zettel-workspace-test-ec--with-root root
    ;; Arrange
    (let ((file (expand-file-name "lisp/glyphs.el" root))
          (content ";; ⟢ — tree glyphs ├── └──\n"))
      (zettel-workspace-test--write-bytes file content)
      ;; Act / Assert
      (should (equal (zettel-workspace--elisp-file-sha256 file)
                     (secure-hash 'sha256 (encode-coding-string content 'utf-8)))))))

(ert-deftest zettel-workspace-test-ec-file-sha256-of-an-absent-file-is-nil ()
  "An absent source has no digest."
  (zettel-workspace-test-ec--with-root root
    ;; Arrange / Act / Assert
    (should (null (zettel-workspace--elisp-file-sha256 (expand-file-name "lisp/ghost.el" root))))))

(ert-deftest zettel-workspace-test-ec-module-file-is-the-el-source ()
  "A module's source is `lisp/NAME.el' under the root, never a `.elc'."
  ;; Arrange / Act / Assert
  (should (equal (zettel-workspace--elisp-module-file "/root/" "core") "/root/lisp/core.el")))

;;;; ---- What a compile depends on ----

(ert-deftest zettel-workspace-test-ec-emacs-names-this-build ()
  "The name of this Emacs holds its version and is the same each time."
  (should (string-search emacs-version (zettel-elisp-cache-emacs)))
  (should (equal (zettel-elisp-cache-emacs) (zettel-elisp-cache-emacs))))

(ert-deftest zettel-workspace-test-ec-emacs-refuses-an-image-it-cannot-read ()
  "An Emacs whose image is gone cannot be named, which is an error."
  (cl-letf (((symbol-function 'pdumper-stats) (lambda () '((dump-file-name . "/nowhere/emacs.pdmp")))))
    (should-error (zettel-elisp-cache-emacs))))

(ert-deftest zettel-workspace-test-ec-environment-follows-the-emacs-and-the-compiler ()
  "Another Emacs, or another elisp-cache.el, is another environment."
  (zettel-workspace-test-ec--with-root root
    (let (seen)
      (dolist (step '(("emacs-a" . ";; one") ("emacs-b" . ";; one") ("emacs-b" . ";; two")))
        (zettel-workspace-test--write-bytes (expand-file-name "lisp/elisp-cache.el" root) (cdr step))
        (cl-letf (((symbol-function 'zettel-elisp-cache-emacs) (lambda () (car step))))
          (push (zettel-elisp-cache-environment root) seen)))
      (should (= 3 (length (delete-dups seen)))))))

(ert-deftest zettel-workspace-test-ec-environment-refuses-a-checkout-without-the-compiler ()
  "A checkout from before elisp-cache.el has no environment."
  (zettel-workspace-test-ec--with-root root
    (should-error (zettel-elisp-cache-environment root))))

(ert-deftest zettel-workspace-test-ec-sources-hold-no-suite ()
  "The sources are every Lisp file but the suites, each with its bytes' hash."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test--write-bytes (expand-file-name "lisp/a.el" root) ";; é\n")
    (zettel-workspace-test--write-bytes (expand-file-name "lisp/test-a.el" root) ";; a suite\n")
    (let ((sources (zettel-elisp-cache--sources root)))
      (should (equal (hash-table-keys sources) '("a")))
      (should (equal (gethash "a" sources)
                     (let ((bytes (encode-coding-string ";; é\n" 'utf-8)))
                       (cons bytes (secure-hash 'sha256 bytes))))))))

(defun zettel-workspace-test-ec--sources (files)
  "Return the sources table of FILES, ((NAME . CONTENT) ...)."
  (let ((sources (make-hash-table :test #'equal)))
    (dolist (file files sources)
      (puthash (car file) (cons (cdr file) (secure-hash 'sha256 (cdr file))) sources))))

(ert-deftest zettel-workspace-test-ec-closure-follows-every-require ()
  "A module's closure is itself and what it requires, directly or not."
  (let ((sources (zettel-workspace-test-ec--sources
                  '(("a" . "(require 'b)\n(eval-when-compile (require\n  'c))\n(require 'cl-lib)")
                    ("b" . "(require 'd nil t)") ("c" . "(require 'a)") ("d" . "") ("other" . "(require 'a)")))))
    (should (equal (zettel-elisp-cache--closure "a" sources) '("a" "b" "c" "d")))))

(ert-deftest zettel-workspace-test-ec-key-changes-with-everything-the-compile-reads ()
  "The key turns on the environment, the name, the source, the closure's and
the macros refused."
  (let* ((files '(("a" . "(require 'b)") ("b" . "1")))
         (key (lambda (environment name files &optional foreign)
                (let ((sources (zettel-workspace-test-ec--sources files)))
                  (zettel-elisp-cache--key environment name (zettel-elisp-cache--closure name sources)
                                            foreign sources))))
         (base (funcall key "e" "a" files)))
    (should (equal base (funcall key "e" "a" (append files '(("unread" . "x"))))))
    (dolist (other (list (funcall key "f" "a" files)
                         (funcall key "e" "b" files)
                         (funcall key "e" "a" '(("a" . "(require 'b) ") ("b" . "1")))
                         (funcall key "e" "a" '(("a" . "(require 'b)") ("b" . "2")))
                         (funcall key "e" "a" files '(("m" . "c")))))
      (should-not (equal base other)))
    (should-not (equal (funcall key "e" "a" files '(("m" . "c")))
                       (funcall key "e" "a" files '(("m" . "d")))))))

(ert-deftest zettel-workspace-test-ec-macros-are-every-form-that-defines-one ()
  "Each way a source defines a macro is read, with its file, and no template."
  (should (equal (zettel-elisp-cache--macros
                  (zettel-workspace-test-ec--sources
                   '(("a" . "(defmacro m-one (x) x)\n(eval-and-compile\n  (cl-defmacro\n   m-two (&key x) x))")
                     ("b" . "(zettel-workspace-log-site--define-rung m-rung emit (ws)\n  \"Doc.\")")
                     ("c" . "(defun f () `(defmacro ,name ()))\n(defun defmacro-like ())"))))
                 '(("m-one" . "a") ("m-rung" . "b") ("m-two" . "a")))))

(ert-deftest zettel-workspace-test-ec-names-are-whole-symbols ()
  "A name counts wherever a whole symbol of it stands, never inside another."
  (pcase-dolist (`(,source . ,want)
                 '(("(m-one x)" . t) ("m-one" . t) ("`m-one'" . t) ("(a\n m-one)" . t) ("m-one-more (m-one)" . t)
                   ("(m-one-more x)") ("(my-m-one x)") ("(m-on)") ("")))
    (ert-info (source)
      (should (eq want (zettel-elisp-cache--names-p source "m-one"))))))

(ert-deftest zettel-workspace-test-ec-foreign-macros-are-the-ones-no-seen-file-defines ()
  "A macro named is refused unless the module or what it requires defines it."
  (pcase-dolist (`(,name ,want . ,files)
                 '(("of a file not required" (("m" . "b")) ("a" . "(m 1)") ("b" . "(defmacro m (x) x)"))
                   ("of a file required" nil ("a" . "(require 'b)(m 1)") ("b" . "(defmacro m (x) x)"))
                   ("of its own" nil ("a" . "(defmacro m (x) x)(m 1)") ("b" . "(defmacro m (x) x)"))
                   ("not named" nil ("a" . "(f 1)") ("b" . "(defmacro m (x) x)"))
                   ("named by a file required" (("m" . "b"))
                    ("a" . "(require 'c)(n)") ("b" . "(defmacro m (x) x)") ("c" . "(defmacro n () '(m 1))"))))
    (ert-info (name)
      (let* ((sources (zettel-workspace-test-ec--sources files)) (macros (zettel-elisp-cache--macros sources)))
        (should (equal want (zettel-elisp-cache--foreign-macros
                             (zettel-elisp-cache--closure "a" sources) macros
                             (zettel-elisp-cache--mentions macros sources))))))))

;;;; ---- Reading and applying compiled code ----

(ert-deftest zettel-workspace-test-ec-forms-are-read-in-order ()
  "An artifact's forms are read in order, comments and blank ends aside."
  (zettel-workspace-test-ec--with-home
    (let ((artifact (zettel-workspace-test-ec--keep ";ELC\n;;; a comment\n(a \"é\")\n;; between\n(b)\n\n;; after\n")))
      (should (equal (zettel-elisp-cache-forms artifact) '((a "é") (b)))))))

(ert-deftest zettel-workspace-test-ec-a-damaged-artifact-is-refused ()
  "A file that does not hold the bytes it is named for is never read."
  (zettel-workspace-test-ec--with-home
    (let ((artifact (zettel-workspace-test-ec--keep "(a)")))
      (zettel-workspace-test--write-bytes (zettel-elisp-cache-file 'artifacts artifact) "(b)")
      (should-error (zettel-elisp-cache-forms artifact)))))

(ert-deftest zettel-workspace-test-ec-a-missing-artifact-is-an-error ()
  "An artifact the cache does not hold signals."
  (zettel-workspace-test-ec--with-home
    (should-error (zettel-elisp-cache-forms (make-string 64 ?0)) :type 'file-missing)))

(ert-deftest zettel-workspace-test-ec-a-cut-off-artifact-is-an-error ()
  "Forms that end mid-way signal, and are not taken for the whole."
  (zettel-workspace-test-ec--with-home
    (should-error (zettel-elisp-cache-forms (zettel-workspace-test-ec--keep "(a)\n(b")) :type 'end-of-file)))

(defvar zettel-workspace-test-ec--seen nil
  "What the applied forms of a case saw.")

(defmacro zettel-workspace-test-ec--with-applied (file &rest body)
  "Run BODY, then drop what it left of FILE and of the probe function."
  (declare (indent 1))
  `(let ((zettel-workspace-test-ec--seen nil))
     (unwind-protect (progn ,@body)
       (fmakunbound 'zettel-workspace-test-ec--probe)
       (setq load-history (assoc-delete-all ,file load-history)))))

(ert-deftest zettel-workspace-test-ec-apply-runs-the-forms-as-a-load-of-the-source ()
  "The forms see the source's name, and define under it."
  (zettel-workspace-test-ec--with-applied "/m/lisp/probe.el"
    (zettel-elisp-cache-apply
     "/m/lisp/probe.el"
     '((setq zettel-workspace-test-ec--seen (list load-file-name load-in-progress))
       (defalias 'zettel-workspace-test-ec--probe #'ignore)))
    (should (equal (list zettel-workspace-test-ec--seen (symbol-file 'zettel-workspace-test-ec--probe 'defun))
                   '(("/m/lisp/probe.el" t) "/m/lisp/probe.el")))))

(ert-deftest zettel-workspace-test-ec-apply-takes-the-name-resolved-beforehand ()
  "The forms see the true name the caller gives; without one it is resolved."
  (zettel-workspace-test-ec--with-applied "/m/lisp/probe.el"
    (let ((forms '((push load-true-file-name zettel-workspace-test-ec--seen))))
      (zettel-elisp-cache-apply "/m/lisp/probe.el" forms "/true/probe.el")
      (zettel-elisp-cache-apply "/m/lisp/probe.el" forms)
      (should (equal zettel-workspace-test-ec--seen
                     (list (file-truename "/m/lisp/probe.el") "/true/probe.el"))))))

(ert-deftest zettel-workspace-test-ec-apply-replaces-the-last-loads-definitions ()
  "A second apply leaves one `load-history' entry, of what it defined."
  (zettel-workspace-test-ec--with-applied "/m/lisp/probe.el"
    (zettel-elisp-cache-apply "/m/lisp/probe.el" '((defalias 'zettel-workspace-test-ec--probe #'ignore)))
    (zettel-elisp-cache-apply "/m/lisp/probe.el" '((provide 'zettel-workspace-test-ec-nothing)))
    (setq features (delq 'zettel-workspace-test-ec-nothing features))
    (should (equal (list (seq-count (lambda (entry) (equal (car entry) "/m/lisp/probe.el")) load-history)
                         (symbol-file 'zettel-workspace-test-ec--probe 'defun))
                   '(1 nil)))))

(ert-deftest zettel-workspace-test-ec-apply-runs-what-waits-for-the-file ()
  "The functions of `after-load-functions' are called with the source."
  (zettel-workspace-test-ec--with-applied "/m/lisp/probe.el"
    (let ((after-load-functions (list (lambda (file) (push file zettel-workspace-test-ec--seen)))))
      (zettel-elisp-cache-apply "/m/lisp/probe.el" '((ignore)))
      (should (equal zettel-workspace-test-ec--seen '("/m/lisp/probe.el"))))))

(ert-deftest zettel-workspace-test-ec-apply-that-signals-leaves-the-history ()
  "Forms that signal leave `load-history' as it was, and the signal goes on."
  (let ((before load-history))
    (should-error (zettel-elisp-cache-apply "/m/lisp/probe.el" '((error "Boom"))))
    (should (eq before load-history))))

;;;; ---- Manifests ----

(defun zettel-workspace-test-ec--write-manifest (emacs modules)
  "Write a manifest of MODULES by EMACS for the environment \"e\"; return its build."
  (let ((build (zettel-workspace-elisp-build-of
                (mapcar (lambda (m) (cons (plist-get m :module) (plist-get m :sha)))
                        (seq-remove (lambda (m) (plist-get m :absent)) modules)))))
    (zettel-workspace-test--write-bytes (zettel-elisp-cache--manifest-file "e" build)
                                  (prin1-to-string (list :emacs emacs :modules modules)))
    build))

(ert-deftest zettel-workspace-test-ec-manifest-answers-its-build ()
  "A build's manifest answers its modules; a build without one answers nil."
  (zettel-workspace-test-ec--with-home
    (let* ((modules '((:module "a" :sha "aa" :artifact "x")))
           (build (zettel-workspace-test-ec--write-manifest (zettel-elisp-cache-emacs) modules)))
      (should (equal (list (zettel-elisp-cache-manifest "e" build) (zettel-elisp-cache-manifest "f" build))
                     (list modules nil))))))

(ert-deftest zettel-workspace-test-ec-manifest-of-another-emacs-is-refused ()
  "What another build of Emacs compiled is never answered."
  (zettel-workspace-test-ec--with-home
    (let ((build (zettel-workspace-test-ec--write-manifest "another" '((:module "a" :sha "aa" :artifact "x")))))
      (should-error (zettel-elisp-cache-manifest "e" build)))))

(ert-deftest zettel-workspace-test-ec-manifest-of-another-build-is-refused ()
  "A manifest whose modules are not the build asked for is refused."
  (zettel-workspace-test-ec--with-home
    (let ((build (zettel-workspace-test-ec--write-manifest (zettel-elisp-cache-emacs) '((:module "a" :sha "aa")))))
      (should-error (zettel-elisp-cache-read-manifest (zettel-elisp-cache--manifest-file "e" build) "other")))))

(ert-deftest zettel-workspace-test-ec-asking-for-a-build-keeps-it ()
  "A manifest asked for is marked used, with the artifacts and keys it names."
  (zettel-workspace-test-ec--with-home
    (let* ((artifact (zettel-workspace-test-ec--keep "(a)"))
           (build (zettel-workspace-test-ec--write-manifest
                   (zettel-elisp-cache-emacs)
                   `((:module "a" :sha "aa" :artifact ,artifact :key "k")
                     (:module "b" :sha "bb" :artifact "gone" :key "gone")
                     (:module "c" :absent t))))
           (files (list (zettel-elisp-cache-file 'artifacts artifact) (zettel-elisp-cache-file 'keys "k") (zettel-elisp-cache--manifest-file "e" build))))
      (zettel-workspace-test--write-bytes (zettel-elisp-cache-file 'keys "k") artifact)
      (dolist (file files) (set-file-times file (time-subtract nil (* 20 24 60 60))))
      (should (zettel-elisp-cache-manifest "e" build))
      (zettel-elisp-cache--prune)
      (should (equal (mapcar #'file-exists-p files) '(t t t))))))

(ert-deftest zettel-workspace-test-ec-complete-manifests-name-an-artifact-for-each-module ()
  "A manifest with a module that did not compile, or none at all, is not complete."
  (should (zettel-elisp-cache-complete-p '((:module "a" :artifact "x"))))
  (should-not (zettel-elisp-cache-complete-p '((:module "a" :artifact "x") (:module "b" :error "bad"))))
  (should-not (zettel-elisp-cache-complete-p nil)))

(ert-deftest zettel-workspace-test-ec-a-failed-write-leaves-nothing ()
  "A write that cannot take the file's place leaves no part of itself."
  (zettel-workspace-test-ec--with-root root
    (cl-letf (((symbol-function 'rename-file) (lambda (&rest _) (error "No room"))))
      (should-error (zettel-elisp-cache--write (expand-file-name "made/x" root) "bytes")))
    (should-not (directory-files (expand-file-name "made" root) nil "\\`[^.]"))))

;;;; ---- Compiling a checkout ----

(ert-deftest zettel-workspace-test-ec-compile-gives-each-module-only-its-closure ()
  "A worker is given its module and what that requires, and nothing else."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test-ec--with-workers
      (zettel-workspace-test-ec--write-tree root '(("a" . "(require 'b)\n") ("b" . "two\n") ("c" . "three\n")))
      (let ((answer (zettel-elisp-cache-compile root 2)))
        (should (equal (mapcar (lambda (m) (zettel-elisp-cache--artifact-bytes (plist-get m :artifact)))
                               (zettel-workspace-test-ec--manifest answer))
                       '("a: (require 'b)\nb: two\n" "b: two\n" "c: three\n")))
        (should (equal (zettel-workspace-test-ec--counts answer) '(3 0 0)))))))

(ert-deftest zettel-workspace-test-ec-compile-answers-the-build-of-the-sources ()
  "The answer's build is the checkout's, a module without a file left out."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test-ec--with-workers
      (zettel-workspace-test-ec--write-tree root '(("a" . "1") ("ghost" . "2")))
      (delete-file (expand-file-name "lisp/ghost.el" root))
      (should (equal (plist-get (zettel-elisp-cache-compile root 2) :build)
                     (zettel-workspace-elisp-build-of (zettel-workspace-elisp-build-entries root '("a" "ghost"))))))))

(ert-deftest zettel-workspace-test-ec-compile-names-an-absent-module ()
  "A module loader.el names without a file is in the manifest as absent, in order."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test-ec--with-workers
      (zettel-workspace-test-ec--write-tree root '(("ghost" . "1") ("a" . "2")))
      (delete-file (expand-file-name "lisp/ghost.el" root))
      (let ((manifest (zettel-workspace-test-ec--manifest (zettel-elisp-cache-compile root 2))))
        (should (equal (car manifest) '(:module "ghost" :absent t)))
        (should (plist-get (cadr manifest) :artifact))
        (should-not (zettel-elisp-cache-complete-p manifest))))))

(ert-deftest zettel-workspace-test-ec-compile-of-no-module-is-an-error ()
  "A loader.el that names no module is no build to compile."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test-ec--with-workers
      (zettel-workspace-test-ec--write-tree root nil)
      (should-error (zettel-elisp-cache-compile root 2)))))

(ert-deftest zettel-workspace-test-ec-compile-again-compiles-nothing ()
  "A checkout the cache holds starts no worker and answers the same manifest."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test-ec--with-workers
      (zettel-workspace-test-ec--write-tree root '(("a" . "1") ("b" . "2")))
      (let ((first (zettel-elisp-cache-compile root 2)))
        (setq zettel-workspace-test-ec--spawned nil)
        (let ((second (zettel-elisp-cache-compile root 2)))
          (should (equal (list zettel-workspace-test-ec--spawned (zettel-workspace-test-ec--counts second)
                               (plist-get second :manifest))
                         (list nil '(0 2 0) (plist-get first :manifest)))))))))

(ert-deftest zettel-workspace-test-ec-compile-follows-a-changed-requirement ()
  "A changed module compiles again, with those that require it and no others."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test-ec--with-workers
      (zettel-workspace-test-ec--write-tree root '(("a" . "(require 'b)") ("b" . "2") ("c" . "3")))
      (zettel-elisp-cache-compile root 2)
      (setq zettel-workspace-test-ec--spawned nil)
      (zettel-workspace-test--write-bytes (expand-file-name "lisp/b.el" root) "changed")
      (zettel-elisp-cache-compile root 2)
      (should (equal (sort zettel-workspace-test-ec--spawned #'string<) '("a" "b"))))))

(ert-deftest zettel-workspace-test-ec-compile-follows-a-name-that-becomes-a-macro ()
  "A module whose call another file makes a macro of compiles again, told so."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test-ec--with-workers
      (zettel-workspace-test-ec--write-tree root '(("a" . "(m 1)\n") ("b" . "(defun m (x) x)\n") ("c" . "3")))
      (zettel-elisp-cache-compile root 2)
      (setq zettel-workspace-test-ec--spawned nil)
      (zettel-workspace-test--write-bytes (expand-file-name "lisp/b.el" root) "(defmacro m (x) x)\n")
      (let ((manifest (zettel-workspace-test-ec--manifest (zettel-elisp-cache-compile root 2))))
        (should (equal (sort zettel-workspace-test-ec--spawned #'string<) '("a" "b")))
        (should (equal (zettel-elisp-cache--artifact-bytes (plist-get (car manifest) :artifact))
                       "a: (m 1)\nrefused: ((\"m\" . \"b\"))\n"))))))

(ert-deftest zettel-workspace-test-ec-compile-replaces-a-damaged-artifact ()
  "A module whose kept code is damaged is compiled again and kept whole."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test-ec--with-workers
      (zettel-workspace-test-ec--write-tree root '(("a" . "1")))
      (let ((artifact (plist-get (car (zettel-workspace-test-ec--manifest (zettel-elisp-cache-compile root 2))) :artifact)))
        (zettel-workspace-test--write-bytes (zettel-elisp-cache-file 'artifacts artifact) "damaged")
        (zettel-elisp-cache-compile root 2)
        (should (equal (zettel-elisp-cache--artifact-bytes artifact) "a: 1"))))))

(ert-deftest zettel-workspace-test-ec-compile-records-a-module-that-fails ()
  "A module that does not compile is an :error of its own, tried again next time."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test-ec--with-workers
      (zettel-workspace-test-ec--write-tree root '(("a" . "fail") ("b" . "2")))
      (let* ((answer (zettel-elisp-cache-compile root 2))
             (manifest (zettel-workspace-test-ec--manifest answer)))
        (should (equal (zettel-workspace-test-ec--counts answer) '(1 0 1)))
        (should (equal (plist-get (car manifest) :error)
                       "the compile ended with status 3\na.el: Error: bad"))
        (should-not (plist-get (car manifest) :artifact))
        (should (plist-get (cadr manifest) :artifact))
        (setq zettel-workspace-test-ec--spawned nil)
        (zettel-elisp-cache-compile root 2)
        (should (equal zettel-workspace-test-ec--spawned '("a")))))))

(ert-deftest zettel-workspace-test-ec-compile-stops-a-worker-past-its-time ()
  "A worker past its bound is stopped, and its module did not compile."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test-ec--with-workers
      (zettel-workspace-test-ec--write-tree root '(("a" . "hang")))
      (let* ((zettel-elisp-cache--worker-seconds -1)
             (manifest (zettel-workspace-test-ec--manifest (zettel-elisp-cache-compile root 2))))
        (should (string-prefix-p "the compile ran past -1 s and was stopped" (plist-get (car manifest) :error)))))))

(ert-deftest zettel-workspace-test-ec-compile-answers-what-was-printed ()
  "What a compile that ended well printed is answered with its module."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test-ec--with-workers
      (zettel-workspace-test-ec--write-tree root '(("a" . "warn") ("b" . "2")))
      (should (equal (plist-get (zettel-elisp-cache-compile root 2) :said)
                     '(("a" . "a.el: Warning: odd")))))))

(ert-deftest zettel-workspace-test-ec-compile-runs-no-more-workers-than-asked ()
  "At most JOBS workers run at once."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test-ec--with-workers
      (zettel-workspace-test-ec--write-tree root '(("a" . "1") ("b" . "2") ("c" . "3") ("d" . "4") ("e" . "5")))
      (zettel-elisp-cache-compile root 2)
      (should (equal (list (length zettel-workspace-test-ec--spawned) zettel-workspace-test-ec--most-live) '(5 2))))))

(ert-deftest zettel-workspace-test-ec-compile-leaves-no-stage-behind ()
  "The directory the workers read from is gone once the compile ends."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test-ec--with-workers
      (zettel-workspace-test-ec--write-tree root '(("a" . "1")))
      (let ((kill-emacs-hook nil))
        (zettel-elisp-cache-compile root 1)
        (should-not kill-emacs-hook))
      (should-not (directory-files (zettel-elisp-cache-file 'stages "") nil "\\`[^.]")))))

(ert-deftest zettel-workspace-test-ec-compile-told-to-end-takes-its-workers-with-it ()
  "The exit a signal makes stops the workers and deletes the stage, unwinding nothing."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test-ec--with-workers
      (zettel-workspace-test-ec--write-tree root '(("a" . "hang") ("b" . "hang")))
      (let ((kill-emacs-hook nil) (stopped 0) (left 'unasked))
        (cl-letf (((symbol-function 'delete-process) (lambda (_process) (setq stopped (1+ stopped))))
                  ((symbol-function 'accept-process-output)
                   (lambda (&rest _)
                     (run-hooks 'kill-emacs-hook)
                     (setq left (cons stopped (directory-files (zettel-elisp-cache-file 'stages "") nil "\\`[^.]")))
                     (throw 'ended nil))))
          (catch 'ended (zettel-elisp-cache-compile root 2)))
        (should (equal left '(2)))))))

(ert-deftest zettel-workspace-test-ec-jobs-is-at-least-one ()
  "A host with one core still compiles."
  (cl-letf (((symbol-function 'num-processors) (lambda (&rest _) 1)))
    (should (= 1 (zettel-elisp-cache--jobs)))))

(ert-deftest zettel-workspace-test-ec-prune-deletes-a-killed-compiles-stage ()
  "A stage a day old, which only a killed compile leaves, goes whole."
  (zettel-workspace-test-ec--with-home
    (dolist (name '("fresh" "killed"))
      (zettel-workspace-test--write-bytes (zettel-elisp-cache-file 'stages (concat name "/see-a/a.el")) "x"))
    (set-file-times (zettel-elisp-cache-file 'stages "killed") (time-subtract nil (* 25 60 60)))
    (zettel-elisp-cache--prune)
    (should (equal (directory-files (zettel-elisp-cache-file 'stages "") nil "\\`[^.]") '("fresh")))))

(ert-deftest zettel-workspace-test-ec-prune-keeps-what-is-in-use ()
  "What nothing wrote for the retention goes, an artifact a day after the rest."
  (zettel-workspace-test-ec--with-home
    (let ((day (* 24 60 60)))
      (pcase-dolist (`(,name . ,age) `(("fresh" . 0) ("old" . ,(* 14.5 day)) ("older" . ,(* 15.5 day))))
        (dolist (kind '(builds keys artifacts))
          (let ((file (zettel-elisp-cache-file kind name)))
            (zettel-workspace-test--write-bytes file "x")
            (set-file-times file (time-subtract nil age)))))
      (zettel-elisp-cache--prune)
      (should (equal (mapcar (lambda (kind) (directory-files (zettel-elisp-cache-file kind "") nil "\\`[^.]"))
                             '(builds keys artifacts))
                     '(("fresh") ("fresh") ("fresh" "old")))))))

;;;; ---- The worker and the child's command ----

(defun zettel-workspace-test-ec--work (source &optional dir-locals foreign)
  "Compile SOURCE as the module `probe', in this process, as a worker does.
DIR-LOCALS is the text of a .dir-locals.el that applies to it, and FOREIGN the
macros the compile refuses.
Returns (STATUS . FORMS), FORMS nil when nothing was written."
  (pcase-let ((`(,status . ,bytes)
               (zettel-workspace-test--compile-as-worker
                "probe"
                (cons (cons "probe.el" source) (and dir-locals (list (cons ".dir-locals.el" dir-locals))))
                foreign)))
    (cons status
          (when bytes
            (zettel-workspace-test-ec--with-home
              (zettel-elisp-cache-forms
               (zettel-workspace-test-ec--keep (decode-coding-string bytes 'utf-8-emacs-unix))))))))

(ert-deftest zettel-workspace-test-ec-worker-writes-the-compiled-module ()
  "The worker writes byte-code, its docstring in the code, and exits 0."
  (let* ((done (zettel-workspace-test-ec--work
                ";;; -*- lexical-binding: t -*-\n(defun zettel-workspace-test-ec--probe () \"The doc.\" 'compiled)\n"))
         (definition (seq-find (lambda (form) (eq (car-safe form) 'defalias)) (cdr done))))
    (should (equal (list (car done) (cadr definition)) '(0 'zettel-workspace-test-ec--probe)))
    (should (byte-code-function-p (nth 2 definition)))
    (should (equal (documentation (nth 2 definition) t) "The doc."))))

(ert-deftest zettel-workspace-test-ec-worker-fails-on-a-source-that-does-not-compile ()
  "A source that cannot be read exits non-zero and writes nothing."
  (should (equal (zettel-workspace-test-ec--work ";;; -*- lexical-binding: t -*-\n(defun broken (") '(3))))

(ert-deftest zettel-workspace-test-ec-worker-heeds-no-directory-variables ()
  "A .dir-locals.el that applies to the stage changes nothing: no key covers it."
  (should (equal (car (zettel-workspace-test-ec--work ";;; -*- lexical-binding: t -*-\n(setq zettel-workspace-test-ec--x 1)\n"
                                                "((nil . ((no-byte-compile . t))))"))
                 0)))

(ert-deftest zettel-workspace-test-ec-worker-fails-on-a-file-it-was-not-given ()
  "A requirement the module's directory does not hold fails the compile."
  (should (equal (car (zettel-workspace-test-ec--work
                       ";;; -*- lexical-binding: t -*-\n(require 'zettel-workspace-test-ec-not-given)\n"))
                 3)))

(ert-deftest zettel-workspace-test-ec-worker-fails-on-a-macro-it-cannot-see ()
  "A call of a macro no seen file defines fails, though a declaration hides it.
Told of no macro, the compiler takes the call for a function's."
  (let ((source (concat ";;; -*- lexical-binding: t -*-\n(declare-function zettel-workspace-test-ec--m \"b\")\n"
                        "(defun zettel-workspace-test-ec--probe ()\n  (zettel-workspace-test-ec--m (ignore)))\n")))
    (should (equal (zettel-workspace-test-ec--work source nil '(("zettel-workspace-test-ec--m" . "b"))) '(3)))
    (should (equal (car (zettel-workspace-test-ec--work source)) 0))))

(ert-deftest zettel-workspace-test-ec-worker-compiles-what-only-names-a-macro ()
  "A name in a comment, and a macro the module defines itself, are no fault."
  (dolist (source '(";; zettel-workspace-test-ec--m\n(defun zettel-workspace-test-ec--probe () 1)\n"
                    "(defmacro zettel-workspace-test-ec--m (x) x)\n(defun zettel-workspace-test-ec--probe () (zettel-workspace-test-ec--m 1))\n"))
    (ert-info (source)
      (should (equal 0 (car (zettel-workspace-test-ec--work
                             (concat ";;; -*- lexical-binding: t -*-\n" source) nil
                             '(("zettel-workspace-test-ec--m" . "b")))))))))

(ert-deftest zettel-workspace-test-ec-a-refused-macro-names-its-file ()
  "The refusal says which macro, and which file to require."
  (unwind-protect
      (progn
        (zettel-elisp-cache--refuse-macro '("zettel-workspace-test-ec--m" . "b"))
        (should (string-search "is a macro of lisp/b.el, which this module does not require"
                               (error-message-string
                                (should-error (macroexpand '(zettel-workspace-test-ec--m 1)))))))
    (fmakunbound 'zettel-workspace-test-ec--m)))

(ert-deftest zettel-workspace-test-ec-spawn-hides-the-users-lisp-directories ()
  "A worker is this Emacs, bare, and hears of no Lisp directory of the user's."
  (let ((spawn (alist-get 'zettel-elisp-cache--spawn-worker zettel-workspace-test--external-original-functions))
        (asked nil))
    (cl-letf (((symbol-function 'make-process)
               (lambda (&rest args)
                 (kill-buffer (plist-get args :buffer))
                 (setq asked (cons (getenv "EMACSLOADPATH") (plist-get args :command))))))
      ;; Set only once the stub stands: Emacs compiles a trampoline for it in
      ;; a child of its own, which needs the real load path.
      (let ((process-environment (cons "EMACSLOADPATH=/users/own" process-environment)))
        (funcall spawn "/stage/see-a" "a" "/stage/a.compiled" '(("m" . "b")))))
    (should (equal asked
                   (list nil (expand-file-name invocation-name invocation-directory) "-Q" "--batch"
                         "-l" "/stage/compiler/home.el" "-l" "/stage/compiler/elisp-cache.el"
                         "-f" "zettel-elisp-cache-worker" "/stage/see-a" "a" "/stage/a.compiled"
                         "((\"m\" . \"b\"))")))))

(ert-deftest zettel-workspace-test-ec-the-spawn-is-a-registered-boundary ()
  "No test starts a worker by accident."
  (should (memq 'zettel-elisp-cache--spawn-worker zettel-workspace--external-boundary-functions)))

(ert-deftest zettel-workspace-test-ec-command-runs-the-checkouts-own-compiler ()
  "The child is this Emacs, loading ROOT's own files."
  (should (equal (zettel-elisp-cache-command "/r/" 3)
                 (list (expand-file-name invocation-name invocation-directory) "-Q" "--batch"
                       "-l" "/r/lisp/home.el" "-l" "/r/lisp/elisp-cache.el"
                       "-f" "zettel-elisp-cache-batch" "/r/" "3"))))

(ert-deftest zettel-workspace-test-ec-batch-prints-an-answer-the-editor-reads ()
  "The child prints what each compile said, then the answer on the last line."
  (zettel-workspace-test-ec--with-root root
    (zettel-workspace-test-ec--with-workers
      (zettel-workspace-test-ec--write-tree root '(("a" . "warn")))
      (let* ((command-line-args-left (list root "2"))
             (output (with-output-to-string (zettel-elisp-cache-batch)))
             (answer (zettel-elisp-cache-answer output)))
        (should (equal (zettel-elisp-cache-said output) '(("a" . "a.el: Warning: odd"))))
        (should (equal (zettel-workspace-test-ec--counts answer) '(1 0 0)))
        (should (= 1 (length (zettel-workspace-test-ec--manifest answer))))))))

(ert-deftest zettel-workspace-test-ec-said-names-who-said-what ()
  "Each module's words are its own, and the child's own come under no module."
  (pcase-dolist (`(,output . ,want)
                 '(("(:build \"b\")\n")
                   ("odd\n(:build \"b\")\n" (nil . "odd"))
                   ("=== lisp/a.el\none\ntwo\n=== lisp/b-c.el\nthree\n(:build \"b\")\n"
                    ("a" . "one\ntwo") ("b-c" . "three"))))
    (ert-info (output)
      (should (equal (zettel-elisp-cache-said output) want)))))

(ert-deftest zettel-workspace-test-ec-output-without-an-answer-is-an-error ()
  "A child that printed nothing, or something else last, gave no answer."
  (dolist (output '("" "Segmentation fault\n" "(:compiled 3)\n"))
    (ert-info (output)
      (should-error (zettel-elisp-cache-answer output)))))

(provide 'test-elisp-cache)

;;; test-elisp-cache.el ends here
