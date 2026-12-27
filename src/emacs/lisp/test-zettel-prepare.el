;;; test-zettel-prepare.el --- ERT tests for src/emacs/init/zettel-prepare.el -*- lexical-binding: t; -*-

;;; Commentary:

;; What a start makes of what is prepared here is tools/install/test-zettel-emacs.sh's.

;;; Code:

(require 'ert)
(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))
(load (expand-file-name "user-config.el" (file-name-directory (or load-file-name buffer-file-name))) nil t)
(defvar zettel-init-checkout)
(let ((zettel-init-checkout (expand-file-name "../../../" (file-name-directory (or load-file-name buffer-file-name)))))
  (load (expand-file-name "src/emacs/init/zettel-prepare.el" zettel-init-checkout) nil t))

(defvar cl--generic-compiler)
(defvar cl--generic-dispatchers)
(defvar doom-themes--faces)
(defvar native-comp-enable-subr-trampolines)
(defvar zettel-test-prepare-autoloads nil "The autoloads file a test's start loads.")
(defvar zettel-test-prepare-loaded nil "What the files of a test evaluated, newest first.")

(defmacro zettel-test-prepare--with-files (files &rest body)
  "Run BODY with FILES in a checkout and a home, `checkout' and `home'.
Each is (NAME . TEXT), NAME beginning with either."
  (declare (indent 1))
  `(zettel-workspace-test--with-temp-dir dir "zettel-prepare"
     (let* ((checkout (concat dir "checkout/"))
            (home (concat dir "home/"))
            (prepared (concat home "emacs/prepared/"))
            (zettel-init-checkout checkout)
            (process-environment (cons (concat "ZETTEL_HOME=" (directory-file-name home)) process-environment))
            (load-path load-path)
            (load-history load-history)
            (inhibit-message t)
            (zettel-test-prepare-loaded nil))
       (ignore checkout)
       (make-directory prepared t)
       (make-directory (concat checkout "src/emacs/init") t)
       (zettel-workspace-test--write-layout checkout)
       (pcase-dolist (`(,name . ,text) ,files)
         (let ((file (expand-file-name name dir)))
           (make-directory (file-name-directory file) t)
           (write-region text nil file nil 'quiet)))
       ,@body)))

;;;; ---- What it is made from --------------------------------------------

(defconst zettel-test-prepare--packages
  '(("checkout/src/emacs/init/packages.json" . "{\"packages\": [{\"name\": \"zt-one\"}, {\"name\": \"zt-two\"}]}")
    ("checkout/src/emacs/init/init.el" . "")
    ("checkout/src/emacs/init/.#init.el" . "")
    ("checkout/src/emacs/init/README" . "")
    ("home/emacs/packages/zt-one/zt-one-autoloads.el" . "")
    ("home/emacs/packages/zt-two/zt-two-autoloads.el" . ""))
  "A checkout with two packages, both installed.")

(ert-deftest zettel-test-prepare-inputs-are-every-file-a-start-follows-from ()
  "The init directory's Lisp and data, the checkout's files, how each package
stands, the person's own too, the theme, and the site's Lisp."
  (zettel-test-prepare--with-files
      (append '(("home/config/packages.json" . "{\"packages\": [{\"name\": \"zt-mine\"}]}")) zettel-test-prepare--packages)
    (let* ((load-path (list "/site/lisp" lisp-directory (concat checkout "src/emacs/lisp")))
           (packages (concat home "emacs/packages/"))
           (inputs (zettel-prepare--inputs)))
      (dolist (file (list (concat checkout ".zettel/layout.json")
                          (concat checkout "src/emacs/init/packages.json") (concat checkout "src/emacs/init/init.el")
                          (concat checkout "src/emacs/lisp/keys.el")
                          (concat packages "zt-one/zt-one-autoloads.el") (concat packages "zt-two/zt-two-autoloads.el")
                          (concat packages "zt-one/.git/zettel-built")
                          (concat packages "zt-mine/.git/zettel-built") (concat packages "zt-mine/zt-mine-autoloads.el")
                          (concat packages "doom-themes/doom-themes-base.el")
                          (concat home "config/packages.json")
                          "/site/lisp"))
        (ert-info (file)
          (should (member file inputs))))
      (dolist (file (list (concat checkout "src/emacs/init/.#init.el") (concat checkout "src/emacs/init/README")
                          lisp-directory (concat checkout "src/emacs/lisp")))
        (ert-info (file)
          (should-not (member file inputs)))))))

(ert-deftest zettel-test-prepare-inputs-hold-a-persons-list-that-cannot-be-read ()
  "A broken list of the person's is the start's to report, and mending it a change."
  (zettel-test-prepare--with-files
      (append '(("home/config/packages.json" . "{\"packages\": [")) zettel-test-prepare--packages)
    (should (member (concat home "config/packages.json") (zettel-prepare--inputs)))))

;;;; ---- Compiling -------------------------------------------------------

(ert-deftest zettel-test-prepare-forms-are-all-of-a-file-or-an-error ()
  "Comments and blank lines end a file, and the middle of a form does not."
  (pcase-dolist (`(,text . ,forms) '(("" . nil)
                                     (";; none" . nil)
                                     ("(a) ; c\n\f\n(b)\n;; end" . ((a) (b)))
                                     ("(a)\n(b (c)" . end-of-file)))
    (zettel-test-prepare--with-files `(("checkout/zt.el" . ,text))
      (ert-info (text)
        (should (equal (condition-case err (zettel-prepare--forms (concat checkout "zt.el")) (error (car err)))
                       forms))))))

(ert-deftest zettel-test-prepare-compile-keeps-docstrings-in-the-file ()
  "A docstring is read though the prepared file is gone by then."
  (zettel-test-prepare--with-files nil
    (zettel-prepare--compile-forms
     '((autoload 'zettel-test-prepare-auto "zt" "What auto does." t)
       (defun zettel-test-prepare-documented () "What it does." nil))
     "zt" prepared)
    (unwind-protect
        (progn
          (load (concat prepared "zt.elc") nil t t)
          (delete-file (concat prepared "zt.elc"))
          (should (equal (documentation 'zettel-test-prepare-auto) "What auto does."))
          (should (equal (documentation 'zettel-test-prepare-documented) "What it does.")))
      (fmakunbound 'zettel-test-prepare-auto)
      (fmakunbound 'zettel-test-prepare-documented))))

(ert-deftest zettel-test-prepare-compile-names-a-source-that-does-not-compile ()
  "A source that does not compile is an error naming it."
  (zettel-test-prepare--with-files '(("checkout/bad.el" . "(defun zt-bad ("))
    (should (string-match-p "bad\\.el did not compile\\'"
                            (error-message-string
                             (should-error (zettel-prepare--compile (concat checkout "bad.el") prepared)))))))

(ert-deftest zettel-test-prepare-compile-writes-beside-no-source ()
  "The checkout keeps its sources alone."
  (zettel-test-prepare--with-files '(("checkout/zt.el" . ";;; -*- lexical-binding: t -*-\n(defvar zt-value 1)"))
    (zettel-prepare--compile (concat checkout "zt.el") prepared)
    (should (file-exists-p (concat prepared "zt.elc")))
    (should-not (file-exists-p (concat checkout "zt.elc")))))

(ert-deftest zettel-test-prepare-autoloads-run-under-their-own-names ()
  "Every package's forms run in order, under its own file's name, and Emacs is
told as each ends."
  (zettel-test-prepare--with-files
      '(("home/one/one-autoloads.el" . "(push (list 'one load-file-name) zettel-test-prepare-loaded)\n;; no-byte-compile: t")
        ("home/two/two-autoloads.el" . "(push (list 'two load-file-name) zettel-test-prepare-loaded)")
        ("home/start.el" . "(load zettel-test-prepare-autoloads nil t t)\n(push (list 'start load-file-name) zettel-test-prepare-loaded)"))
    (let* ((one (concat home "one/one-autoloads.el"))
           (two (concat home "two/two-autoloads.el"))
           (start (concat home "start.el"))
           (autoloads (concat prepared "autoloads.elc"))
           (after-load-functions (list (lambda (file) (push (list 'after file) zettel-test-prepare-loaded)))))
      (zettel-prepare--autoloads (list (cons "one" one) (cons "two" two)) prepared)
      (setq zettel-test-prepare-loaded nil)
      (let ((zettel-test-prepare-autoloads autoloads))
        (load start nil t t))
      (should (equal (reverse zettel-test-prepare-loaded)
                     `((one ,one) (after ,one) (two ,two) (after ,two) (after ,autoloads)
                       (start ,start) (after ,start)))))))

(ert-deftest zettel-test-prepare-theme-forms-load-the-expansion ()
  "The theme's macro is expanded ahead, and its faces are read when asked for."
  (dolist (already '(nil ((another :foreground red))))
    (cl-letf (((symbol-function 'def-doom-theme)
               (cons 'macro (lambda (name)
                              (setq doom-themes--faces (list (list name :foreground 'blue)))
                              `(push ',name zettel-test-prepare-loaded))))
              ((symbol-function 'doom-ref) (lambda (face) (cdr (assq face doom-themes--faces)))))
      (let* ((doom-themes--faces nil) (zettel-test-prepare-loaded nil)
             (forms (zettel-prepare--theme-forms '(def-doom-theme zt-theme))))
        (should-not zettel-test-prepare-loaded)
        (fmakunbound 'def-doom-theme)
        (setq doom-themes--faces nil)
        (dolist (form forms) (eval form t))
        (should (equal zettel-test-prepare-loaded '(zt-theme)))
        (should-not doom-themes--faces)
        (setq doom-themes--faces already)   ; what another theme left
        (should (equal (doom-ref 'zt-theme) (unless already '(:foreground blue))))
        (should-not (advice--p (symbol-function 'doom-ref)))))))

(cl-defgeneric zettel-test-prepare-kind (value) "Return what kind VALUE is.")
(cl-defmethod zettel-test-prepare-kind ((_ integer)) 'integer)
(cl-defmethod zettel-test-prepare-kind ((_ (eql zt))) 'this-very-symbol)

(ert-deftest zettel-test-prepare-dispatchers-are-the-ones-emacs-would-compile ()
  "Emacs finds a prepared dispatcher under its own key, and compiles none."
  (zettel-test-prepare--with-files nil
    (let* ((generic (cl--generic 'zettel-test-prepare-kind))
           (dispatch (car (cl--generic-dispatches generic))))
      (zettel-prepare--dispatchers
       (list (cons (car dispatch) (mapcar #'cl--generic-generalizer-name (cdr dispatch)))) prepared)
      (let ((cl--generic-dispatchers (make-hash-table :test #'equal))
            (cl--generic-compiler (lambda (_) (error "A dispatcher was compiled"))))
        (should-error (cl--generic-make-function generic))
        (load (concat prepared "dispatchers.elc") nil t t)
        (let ((kind (cl--generic-make-function generic)))
          (should (eq (funcall kind 3) 'integer))
          (should (eq (funcall kind 'zt) 'this-very-symbol)))))))

;;;; ---- What a start loads ----------------------------------------------

(ert-deftest zettel-test-prepare-record-reads-what-the-start-printed ()
  "The start runs in an Emacs of its own, told the directory to run from."
  (zettel-test-prepare--with-files nil
    (let ((native-comp-enable-subr-trampolines nil) ran)
      (cl-letf (((symbol-function 'call-process)
                 (lambda (program _in out _display &rest arguments)
                   (setq ran (cons program arguments))
                   (write-region "a warning" nil (cadr out) nil 'quiet)
                   (insert "(a word of the site's)\nzettel-prepare-record: (:ahead ((files \"/a.elc\")))")
                   0)))
        (should (equal (zettel-prepare--record "7-x") '(:ahead ((files "/a.elc"))))))
      (should (equal (car ran) (expand-file-name invocation-name invocation-directory)))
      (should (equal (last ran 3) '("--eval" "(zettel-prepare-record-command)" "7-x")))
      (should-not (member "-Q" ran)))))

(ert-deftest zettel-test-prepare-record-refuses-a-start-that-told-nothing ()
  "What a package or the site prints is never taken for what the start loaded."
  (zettel-test-prepare--with-files nil
    (let ((native-comp-enable-subr-trampolines nil))
      (cl-letf (((symbol-function 'call-process) (lambda (&rest _) (insert "(a word)") 0)))
        (should (equal (error-message-string (should-error (zettel-prepare--record "7-x")))
                       "zettel: the start ended without saying what it loaded: (a word)"))))))

(ert-deftest zettel-test-prepare-record-command-saves-nothing-of-the-persons ()
  "The run leaves the person's history alone, whether it ended well or not."
  (dolist (run (list #'ignore (lambda () (error "The start failed"))))
    (let ((kill-emacs-hook '(recentf-save-list)))
      (cl-letf (((symbol-function 'zettel-prepare--run-start) run))
        (ignore-errors (zettel-prepare-record-command)))
      (should-not kill-emacs-hook))))

(ert-deftest zettel-test-prepare-record-names-why-the-start-failed ()
  "A start that fails is an error with its status and what it said."
  (zettel-test-prepare--with-files nil
    (let ((native-comp-enable-subr-trampolines nil) errors)
      (cl-letf (((symbol-function 'call-process)
                 (lambda (_program _in out _display &rest _)
                   (write-region "Cannot open load file" nil (setq errors (cadr out)) nil 'quiet)
                   255)))
        (should (equal (error-message-string (should-error (zettel-prepare--record "7-x")))
                       "zettel: the start did not run from what was prepared (status 255): Cannot open load file")))
      (should-not (file-exists-p errors)))))

;;;; ---- Putting it in place ---------------------------------------------

(defmacro zettel-test-prepare--with-stand-ins (record &rest body)
  "Run BODY with nothing compiled, and RECORD the form that answers the start.
RECORD sees the directory being prepared as `name'."
  (declare (indent 1))
  `(let ((zettel-prepare-sources nil))
     (cl-letf (((symbol-function 'zettel-env-load) #'ignore)
               ((symbol-function 'zettel-packages-activate) #'ignore)
               ((symbol-function 'zettel-prepare--theme) #'ignore)
               ((symbol-function 'zettel-prepare--stubs) (lambda (primitives _dir) (mapcar #'list primitives)))
               ((symbol-function 'zettel-prepare--record) (lambda (name) (ignore name) ,record)))
       ,@body)))

(defun zettel-test-prepare--directories (prepared)
  "Return the names of the directories in PREPARED."
  (seq-filter (lambda (name) (file-directory-p (concat prepared name)))
              (directory-files prepared nil "\\`[^.]")))

(ert-deftest zettel-test-prepare-puts-an-index-in-place-that-a-start-can-use ()
  "The index names the directory, and all a start checks and loads.
A library of neither Emacs nor a package is among the files it was made from."
  (zettel-test-prepare--with-files (append '(("home/site/zt.elc" . "")) zettel-test-prepare--packages)
    (let ((site (concat home "site/zt.elc")))
      (zettel-test-prepare--with-stand-ins `(:ahead ((files ,site)) :primitives (select-window))
        (zettel-prepare))
      (let ((index (zettel-prepared-current)))
        (should index)
        (should (equal (plist-get index :ahead) `((files ,site))))
        (should (equal (plist-get index :stubs) '((select-window))))
        (should (member site (plist-get index :files)))
        (should (equal (zettel-test-prepare--directories prepared) (list (plist-get index :directory))))
        (should (string-prefix-p (format "%d-" (emacs-pid)) (plist-get index :directory)))
        (should-not (file-exists-p (concat prepared (plist-get index :directory) "/index.el")))
        ;; It lost a file of what was prepared, and is of no use without it.
        (delete-file (concat prepared (plist-get index :directory) "/autoloads.elc"))
        (should-not (zettel-prepared-current))))))

(ert-deftest zettel-test-prepare-by-two-at-once-leaves-an-index-that-can-be-used ()
  "Another Emacs that puts its index in place while this one does harms neither.
It does so between this one's writing its index and moving it into place."
  (zettel-test-prepare--with-files zettel-test-prepare--packages
    (let ((rename (symbol-function 'rename-file)) (native-comp-enable-subr-trampolines nil) others)
      (zettel-test-prepare--with-stand-ins nil
        (cl-letf (((symbol-function 'rename-file)
                   ;; The compiler renames what it writes too, and one compile
                   ;; inside another would kill the buffer the outer one is in.
                   (lambda (file newname &rest args)
                     (when (equal newname (concat prepared "index.el"))
                       (cl-letf (((symbol-function 'rename-file) rename))
                         (zettel-prepare)
                         (setq others (plist-get (zettel-prepared-current) :directory))))
                     (apply rename file newname args))))
          (zettel-prepare)))
      (let ((index (zettel-prepared-current)))
        (should index)
        (should others)
        (should-not (equal (plist-get index :directory) others))
        ;; An editor may be starting from the one that was just replaced.
        (should (member others (zettel-test-prepare--directories prepared)))))))

(ert-deftest zettel-test-prepare-is-undone-by-a-package-installed-since ()
  "The person's package, named before it was installed, is prepared for once it is."
  (zettel-test-prepare--with-files
      (append '(("home/config/packages.json" . "{\"packages\": [{\"name\": \"zt-mine\"}]}")) zettel-test-prepare--packages)
    (zettel-test-prepare--with-stand-ins nil
      (zettel-prepare))
    (should (zettel-prepared-current))
    (make-directory (concat home "emacs/packages/zt-mine/.git") t)
    (write-region "built" nil (concat home "emacs/packages/zt-mine/.git/zettel-built") nil 'quiet)
    (should-not (zettel-prepared-current))))

(ert-deftest zettel-test-prepare-that-fails-leaves-the-earlier-index ()
  "A start that fails, or a file changed meanwhile, leaves what was in place."
  (pcase-dolist (`(,why . ,record)
                 `(("the start failed" . ,(lambda (_) (error "The start failed")))
                   ("a file changed while the start was being prepared from it"
                    . ,(lambda (checkout) (write-region "changed" nil (concat checkout "src/emacs/init/init.el") nil 'quiet) nil))))
    (zettel-test-prepare--with-files
        (append '(("home/emacs/prepared/index.el" . "(:directory \"7-x\")")
                  ("home/emacs/prepared/7-x/keys.elc" . ""))
                zettel-test-prepare--packages)
      (zettel-test-prepare--with-stand-ins (funcall record checkout)
        (let ((case-fold-search t))
          (should (string-match-p why (error-message-string (should-error (zettel-prepare)))))))
      (should (equal (zettel-test-prepare--directories prepared) '("7-x")))
      (should (equal (zettel-prepare--in-place) "7-x")))))

(ert-deftest zettel-test-prepare-sweep-removes-what-nothing-uses ()
  "A directory stays while the index names it or its maker still runs."
  (zettel-test-prepare--with-files '(("home/emacs/prepared/index.el" . "(:directory \"7-placed\")")
                                     ("home/emacs/prepared/7-placed/a" . "")
                                     ("home/emacs/prepared/7-replaced/a" . "")
                                     ("home/emacs/prepared/8-running/a" . ""))
    (let ((native-comp-enable-subr-trampolines nil))
      (cl-letf (((symbol-function 'process-attributes) (lambda (pid) (when (eql pid 8) '((comm . "emacs"))))))
        (zettel-prepare--sweep)))
    (should (equal (zettel-test-prepare--directories prepared) '("7-placed" "8-running")))))

(ert-deftest zettel-test-prepare-replaces-an-index-it-cannot-read ()
  "A broken index is said to be one, and prepared again."
  (zettel-test-prepare--with-files (append '(("home/emacs/prepared/index.el" . "(:directory "))
                                           zettel-test-prepare--packages)
    (let ((native-comp-enable-subr-trampolines nil) said)
      (cl-letf (((symbol-function 'message) (lambda (&rest args) (push (apply #'format args) said))))
        (zettel-test-prepare--with-stand-ins nil
          (zettel-prepare-command)))
      (should (zettel-prepared-current))
      (should (seq-some (lambda (line) (string-match-p "the index could not be read, and is made again: End of file" line))
                        said)))))

(ert-deftest zettel-test-prepare-command-prepares-only-what-is-not-prepared ()
  "A second run finds the start prepared, and a changed file undoes that."
  (zettel-test-prepare--with-files zettel-test-prepare--packages
    (let ((records 0))
      (zettel-test-prepare--with-stand-ins (progn (setq records (1+ records)) nil)
        (zettel-prepare-command)
        (zettel-prepare-command)
        (should (eql records 1))
        (write-region "changed" nil (concat checkout "src/emacs/init/init.el") nil 'quiet)
        (zettel-prepare-command)
        (should (eql records 2))))))

(ert-deftest zettel-test-prepare-command-takes-the-environment-of-a-start ()
  "What is prepared is made in the environment a start reads for itself."
  (zettel-test-prepare--with-files zettel-test-prepare--packages
    (let (read)
      (zettel-test-prepare--with-stand-ins (progn (should read) nil)
        (cl-letf (((symbol-function 'zettel-env-load) (lambda (file) (push file read))))
          (zettel-prepare-command)))
      (should (equal read (list (expand-file-name "env" (zettel-home-state-dir))))))))

(ert-deftest zettel-test-prepare-check-command-prints-how-the-start-stands ()
  "The installer reads whether the start is prepared, and nothing is prepared."
  (zettel-test-prepare--with-files zettel-test-prepare--packages
    (should (equal (with-output-to-string (zettel-prepare-check-command)) "not prepared"))
    (should-not (zettel-test-prepare--directories prepared))
    (zettel-test-prepare--with-stand-ins nil
      (zettel-prepare))
    (should (equal (with-output-to-string (zettel-prepare-check-command)) "prepared"))))

(provide 'test-zettel-prepare)

;;; test-zettel-prepare.el ends here
