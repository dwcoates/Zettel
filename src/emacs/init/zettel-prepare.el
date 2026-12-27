;;; zettel-prepare.el --- do ahead what every start of Zettel Emacs repeats -*- lexical-binding: t; -*-

;;; Commentary:

;; What zettel-prepared.el starts from is made here, in a batch Emacs of its own:
;; tools/install/requirements.sh runs it at an install and `zettel-emacs-refresh', and
;; zettel-after-start.el after a start that found nothing prepared for it.
;;
;;   emacs --batch --load early-init.el --load zettel-prepare.el \
;;         --eval '(zettel-prepare-command)'
;;
;; WITHOUT -Q, which would take the site's Lisp off the load path a start has.
;;
;; A SECOND EMACS RUNS THE START, as compiled here, and reports what it loaded.
;; This one has loaded the compiler by then, and would not notice a library that
;; a start loads and the compiler had already.

;;; Code:

(defvar byte-compile-dest-file-function)
(defvar byte-compile-dynamic-docstrings)
(defvar byte-compile-warnings)
(defvar cl--generic-compiler)
(defvar cl--generic-dispatchers)
(defvar doom-themes--faces)
(defvar native-comp-speed)
(defvar zettel-checkout-layout-file)
(defvar zettel-init-checkout)
(declare-function cl--generic-generalizer-name "cl-generic" (generalizer))
(declare-function cl--generic-get-dispatcher "cl-generic" (dispatch))
(declare-function comp--make-lambda-list-from-subr "comp" (subr))
(declare-function comp--native-compile "comp" (function-or-file &optional with-late-load output))
(declare-function zettel-checkout-source "checkout-layout" (name &optional root))
(declare-function zettel-env-load "zettel-env" (file))
(declare-function zettel-home "home" (&optional path))
(declare-function zettel-home-state-dir "home" ())
(declare-function zettel-user-config-file "user-config" (name))
(declare-function zettel-user-config-try "user-config" (name read))
(declare-function zettel-packages-activate "zettel-packages" (manifest dir &optional together))
(declare-function zettel-packages-installed "zettel-packages" (manifest dir))
(declare-function zettel-packages-state-files "zettel-packages" (manifest dir))
(declare-function zettel-prepared-current "zettel-prepared" ())
(declare-function zettel-prepared-directory "zettel-prepared" ())
(declare-function zettel-prepared-emacs "zettel-prepared" ())
(declare-function zettel-prepared-file "zettel-prepared" (name))
(declare-function zettel-prepared-hash "zettel-prepared" (files))
(declare-function zettel-prepared-load "zettel-prepared" (area name))
(declare-function zettel-prepared-source "zettel-prepared" (area name))
(defvar zettel-prepared--index)
(defvar zettel-prepared-recorder)

(load (expand-file-name "zettel-prepared.el" (zettel-checkout-source "emacs_init" zettel-init-checkout)) nil 'nomessage 'nosuffix)
(load (expand-file-name "zettel-packages.el" (zettel-checkout-source "emacs_init" zettel-init-checkout)) nil 'nomessage 'nosuffix)
(load (expand-file-name "zettel-env.el" (zettel-checkout-source "emacs_init" zettel-init-checkout)) nil 'nomessage 'nosuffix)
(require 'user-config)

(defconst zettel-prepare-sources
  '(("elisp" . "log-site.el") ("elisp" . "user-config.el") ("elisp" . "keys.el")
    ("emacs_init" . "zettel-env.el") ("emacs_init" . "zettel-packages.el")
    ("emacs_init" . "zettel-defaults.el") ("emacs_init" . "zettel-after-start.el"))
  "The (AREA . NAME) of each file a start loads with `zettel-prepared-load'.")

(defconst zettel-prepare-theme "doom-tomorrow-night"
  "The theme zettel-defaults.el loads.")

(defconst zettel-prepare-theme-sources
  (list (format "doom-themes/themes/%s-theme.el" zettel-prepare-theme)
        "doom-themes/doom-themes.el" "doom-themes/doom-themes-base.el")
  "The theme, then what its macro expands with, in the packages' directory.")

(defun zettel-prepare--packages ()
  "Return the directory the packages are installed in."
  (zettel-home "emacs/packages"))

(defun zettel-prepare--installed ()
  "Return Zettel's own packages, as `zettel-packages-installed' does."
  (zettel-packages-installed (zettel-prepared-source "emacs_init" "packages.json")
                             (zettel-prepare--packages)))

(defun zettel-prepare--inputs ()
  "Return every file that what is prepared here follows from.
The person's own packages are among them, though they load as they always do:
a library of theirs may stand before one of Emacs's own on the load path."
  (append (list (expand-file-name zettel-checkout-layout-file zettel-init-checkout))
          (directory-files (zettel-checkout-source "emacs_init" zettel-init-checkout) t "\\`[^.].*\\.\\(?:el\\|json\\)\\'")
          (mapcar (lambda (source) (zettel-prepared-source (car source) (cdr source)))
                  (seq-filter (lambda (source) (equal (car source) "elisp")) zettel-prepare-sources))
          (zettel-packages-state-files (zettel-prepared-source "emacs_init" "packages.json")
                                       (zettel-prepare--packages))
          (mapcar (lambda (name) (expand-file-name name (zettel-prepare--packages)))
                  zettel-prepare-theme-sources)
          (list (zettel-user-config-file "packages.json"))
          (zettel-prepare--persons-packages)
          (zettel-prepare--elsewhere load-path)))

(defun zettel-prepare--persons-packages ()
  "Return the files that tell how the person's own packages stand.
None when their list is not there or cannot be read, which the start reports."
  (let ((manifest (zettel-user-config-file "packages.json")))
    (when (file-exists-p manifest)
      (condition-case err
          (zettel-packages-state-files manifest (zettel-prepare--packages))
        (error (message "zettel: the user's packages could not be read: %s" (error-message-string err))
               nil)))))

(defun zettel-prepare--elsewhere (files)
  "Return those of FILES that belong to neither Emacs, the checkout nor a package.
Emacs's own are fixed by its build, the checkout's come last on the load path,
and a package's by its commit."
  (seq-remove (lambda (file)
                (seq-some (lambda (dir) (file-in-directory-p file dir))
                          (list lisp-directory zettel-init-checkout (zettel-prepare--packages))))
              files))

;;;; ---- Compiling -------------------------------------------------------

(defun zettel-prepare--compile (source dir)
  "Compile SOURCE into the directory DIR."
  (let ((byte-compile-dest-file-function
         (lambda (file) (expand-file-name (concat (file-name-base file) ".elc") dir)))
        ;; In the file itself, not read from it later: it may be gone by then.
        (byte-compile-dynamic-docstrings nil)
        (byte-compile-warnings nil))
    (unless (eq (byte-compile-file source) t)
      (error "zettel: %s did not compile" source))))

(defun zettel-prepare--forms (file)
  "Return the forms of the Lisp in FILE.
A file that ends inside a form signals, as loading it does."
  (with-temp-buffer
    (let ((coding-system-for-read 'utf-8-unix))
      (insert-file-contents file))
    (with-syntax-table emacs-lisp-mode-syntax-table
      (let (forms)
        (while (progn (forward-comment (buffer-size)) (not (eobp)))
          (push (read (current-buffer)) forms))
        (nreverse forms)))))

(defun zettel-prepare--compile-forms (forms name dir)
  "Compile FORMS as the file NAME.el of the directory DIR, leaving NAME.elc."
  (let ((source (expand-file-name (concat name ".el") dir))
        (coding-system-for-write 'utf-8-unix)
        (print-length nil) (print-level nil) (print-circle nil))
    (make-directory (file-name-directory source) t)
    (with-temp-file source
      (insert ";;; -*- coding: utf-8; lexical-binding: t -*-\n")
      (dolist (form forms) (print form (current-buffer))))
    (zettel-prepare--compile source (file-name-directory source))
    (delete-file source)))

(defun zettel-prepare--autoloads (installed dir)
  "Put the autoloads of the packages INSTALLED into one file in DIR.
Each package's forms run as if its own file were loading, and Emacs is told
when they end as it is of any file: magit's wait for that."
  (zettel-prepare--compile-forms
   ;; `load' binds both names, so they are its caller's again once this file ends.
   (seq-mapcat (lambda (file)
                 `((setq load-file-name ,file load-true-file-name ,(file-truename file))
                   ,@(zettel-prepare--forms file)
                   (do-after-load-evaluation ,file)))
               (mapcar #'cdr installed))
   "autoloads" dir))

(defun zettel-prepare--theme-forms (theme)
  "Return the forms that load what THEME, a `def-doom-theme' form, defines.
The expansion is evaluated and never compiled: it is too long a function for
the byte compiler.  Expanding also leaves the theme's faces in a variable that
`doom-ref' alone reads, in a user's own face settings, so the forms carry them
as text, read when `doom-ref' is first called.  Another theme may have set its
own by then."
  (let ((expansion (macroexpand-all theme)))
    `((eval ',expansion t)
      (define-advice doom-ref (:before (&rest _) zettel-prepared-faces)
        (advice-remove 'doom-ref 'doom-ref@zettel-prepared-faces)
        (unless doom-themes--faces
          (setq doom-themes--faces (car (read-from-string ,(prin1-to-string doom-themes--faces)))))))))

(defun zettel-prepare--theme (dir)
  "Put the theme, its macro expanded, into DIR."
  (require 'doom-themes)
  (zettel-prepare--compile-forms
   (seq-mapcat (lambda (form)
                 (if (eq (car-safe form) 'def-doom-theme)
                     (zettel-prepare--theme-forms form)
                   (list form)))
               (zettel-prepare--forms
                (expand-file-name (car zettel-prepare-theme-sources) (zettel-prepare--packages))))
   (format "themes/%s-theme" zettel-prepare-theme) dir))

(defun zettel-prepare--dispatchers (dispatches dir)
  "Compile the method dispatchers of DISPATCHES into one file in DIR.
Each is (ARGUMENT . GENERALIZERS), the generalizers by name, and its
dispatcher the one `cl--generic-get-dispatcher' would compile."
  (let ((cl--generic-dispatchers (make-hash-table :test #'equal))
        (cl--generic-compiler #'byte-compile))
    (zettel-prepare--compile-forms
     (mapcar (lambda (dispatch)
               `(puthash (list ',(car dispatch) ,@(cdr dispatch))
                         ',(cl--generic-get-dispatcher (cons (car dispatch) (mapcar #'symbol-value (cdr dispatch))))
                         cl--generic-dispatchers))
             dispatches)
     "dispatchers" dir)))

(defun zettel-prepare--stub (primitive)
  "Return the name of the stub of PRIMITIVE."
  (intern (format "zettel-prepared-stub--%s" primitive)))

(defun zettel-prepare--stubs (primitives dir)
  "Compile a native stub for each of PRIMITIVES into one file in DIR.
Return them as (PRIMITIVE . STUB).  Each is what `comp-trampoline-compile'
makes, of which Emacs would make one file each."
  (when primitives
    (require 'comp)
    (let ((source (expand-file-name "stubs.el" dir))
          (byte-optimize nil)
          ;; A higher speed takes the call in the stub for one to the primitive.
          (native-comp-speed 1)
          (byte-compile-warnings nil))
      (with-temp-file source
        (insert ";;; -*- lexical-binding: t -*-\n")
        (dolist (primitive primitives)
          (let* ((names 0)
                 (arguments (mapcar (lambda (argument)
                                      (if (memq argument '(&optional &rest)) argument
                                        (intern (format "argument%d" (setq names (1+ names))))))
                                    (comp--make-lambda-list-from-subr (symbol-function primitive)))))
            (print `(defalias ',(zettel-prepare--stub primitive)
                      (lambda ,arguments
                        (let ((advised #',primitive))
                          (,(if (memq '&rest arguments) 'apply 'funcall) advised
                           ,@(seq-difference arguments '(&optional &rest))))))
                   (current-buffer)))))
      (comp--native-compile source nil (expand-file-name "stubs.eln" dir))
      (delete-file source)
      (mapcar (lambda (primitive) (cons primitive (zettel-prepare--stub primitive))) primitives))))

;;;; ---- What a start loads ----------------------------------------------

(defun zettel-prepare--batch (&rest arguments)
  "Return the command that runs a batch Emacs on this file with ARGUMENTS."
  (append (list (expand-file-name invocation-name invocation-directory)
                "--init-directory" (zettel-home "emacs") "--batch"
                "--load" (zettel-prepared-source "emacs_init" "early-init.el")
                "--load" (zettel-prepared-source "emacs_init" "zettel-prepare.el"))
          arguments))

(defconst zettel-prepare--record-mark "\nzettel-prepare-record: "
  "What the start prints before what it loaded.")

(defun zettel-prepare--record (name)
  "Return what a start from the prepared directory NAME loads and advises.
A plist: `:ahead', each part of the start with its libraries,
`:primitives', the primitives it advises, and `:dispatches', the method
dispatchers it compiles, as `zettel-prepare--dispatchers' takes them."
  (with-temp-buffer
    (let* ((errors (make-temp-file "zettel-prepare"))
           (command (zettel-prepare--batch "--eval" "(zettel-prepare-record-command)" name))
           (status (apply #'call-process (car command) nil (list t errors) nil (cdr command))))
      (unwind-protect
          (progn
            (unless (eq status 0)
              (error "zettel: the start did not run from what was prepared (status %s): %s" status
                     (with-temp-buffer (insert-file-contents errors) (buffer-string))))
            ;; A package or the site may print something of its own before it.
            (goto-char (point-max))
            (unless (search-backward zettel-prepare--record-mark nil t)
              (error "zettel: the start ended without saying what it loaded: %s" (buffer-string)))
            (goto-char (match-end 0))
            (read (current-buffer)))
        (delete-file errors)))))

(defun zettel-prepare-record-command ()
  "Run the prepared part of a start from the directory the command line names.
Print what `zettel-prepare--record' returns."
  ;; The person's recent files and history are theirs, not this run's to save,
  ;; however it ends.
  (unwind-protect
      (zettel-prepare--run-start)
    (setq kill-emacs-hook nil)))

(defun zettel-prepare--run-start ()
  "Do what `zettel-prepare-record-command' says, and leave the start's modes on."
  (let ((backtrace-on-error-noninteractive nil) (compile cl--generic-compiler)
        part ahead primitives dispatches compiling)
    (setq zettel-prepared--index (list :directory (pop command-line-args-left))
          zettel-prepared-recorder (lambda (reached) (setq part reached) (push (list reached) ahead)))
    ;; An editor's start is not over at this point, and magit's autoloads ask.
    (setq after-init-time nil)
    (zettel-prepared-load "elisp" "log-site.el")
    (zettel-packages-activate (zettel-prepared-source "emacs_init" "packages.json")
                              (zettel-prepare--packages) (zettel-prepared-file "autoloads.elc"))
    ;; An editor goes on without one that does not load, and reports it itself.
    (condition-case err
        (zettel-user-config-try "packages.json"
                                (lambda (file) (zettel-packages-activate file (zettel-prepare--packages))))
      (error (message "zettel: the user's packages did not load: %s" (error-message-string err))))
    (add-hook 'after-load-functions
              (lambda (file)
                (when (and part (not compiling) (string-suffix-p ".elc" file)
                           (not (file-in-directory-p file (zettel-prepared-directory))))
                  (push file (cdr (assq part ahead))))))
    ;; What is prepared for a start is not among what it loads: the compiler that
    ;; would make a dispatcher, or a stub.
    (advice-add 'cl--generic-get-dispatcher :before
                (lambda (dispatch)
                  (unless (gethash dispatch cl--generic-dispatchers)
                    (push (cons (car dispatch) (mapcar #'cl--generic-generalizer-name (cdr dispatch)))
                          dispatches))))
    (setq cl--generic-compiler (lambda (form)
                                 (setq compiling t)
                                 (prog1 (funcall compile form) (setq compiling nil))))
    (defalias 'comp-subr-trampoline-install
      (lambda (primitive) (unless (memq primitive primitives) (push primitive primitives))))
    (zettel-prepared-load "emacs_init" "zettel-defaults.el")
    (princ zettel-prepare--record-mark)
    (prin1 (list :ahead (mapcar (lambda (entry) (cons (car entry) (nreverse (cdr entry)))) (nreverse ahead))
                 :primitives (nreverse primitives) :dispatches (nreverse dispatches)))))

;;;; ---- Putting it in place ---------------------------------------------

(defun zettel-prepare--in-place ()
  "Return the name of the directory the index in place names, or nil.
An index that cannot be read names none, and is replaced."
  (condition-case err
      (plist-get (car (zettel-prepare--forms (concat (zettel-prepared-directory) "index.el"))) :directory)
    (file-missing nil)
    (error (message "zettel: the earlier index could not be read: %s" (error-message-string err))
           nil)))

(defun zettel-prepare--sweep ()
  "Remove each prepared directory that is not in place and that no Emacs is making.
Its name begins with the process id of its maker.  Done before preparing and
never after, so an editor that is starting from the directory an index just
replaced keeps it."
  (let ((in-place (zettel-prepare--in-place)))
    (dolist (dir (directory-files (zettel-prepared-directory) t "\\`[0-9]+-"))
      (unless (or (equal (file-name-nondirectory dir) in-place)
                  (process-attributes (string-to-number (file-name-nondirectory dir))))
        (delete-directory dir t)))))

(defun zettel-prepare--publish (index dir)
  "Make INDEX, of the prepared directory DIR, the one in place, whole.
It is written in DIR, so two Emacs that prepare at once never share a file."
  (let ((written (expand-file-name "index.el" dir))
        (coding-system-for-write 'utf-8-unix)
        (print-length nil) (print-level nil))
    (write-region (concat (prin1-to-string index) "\n") nil written nil 'quiet)
    (rename-file written (concat (zettel-prepared-directory) "index.el") t)))

(defun zettel-prepare ()
  "Prepare the starts of this Emacs, on this checkout, from its files as they are."
  (make-directory (zettel-prepared-directory) t)
  (zettel-prepare--sweep)
  (let* ((path (copy-sequence load-path))
         (inputs (zettel-prepare--inputs))
         (hash (zettel-prepared-hash inputs))
         (dir (make-temp-file (format "%s%d-" (zettel-prepared-directory) (emacs-pid)) t))
         (name (file-name-nondirectory dir))
         (done nil))
    (unwind-protect
        (progn
          (zettel-packages-activate (zettel-prepared-source "emacs_init" "packages.json")
                                    (zettel-prepare--packages))
          (dolist (source zettel-prepare-sources)
            (zettel-prepare--compile (zettel-prepared-source (car source) (cdr source)) dir))
          (zettel-prepare--autoloads (zettel-prepare--installed) dir)
          (zettel-prepare--theme dir)
          (zettel-prepare--dispatchers nil dir) ; none known yet, for the start below
          (let* ((record (zettel-prepare--record name))
                 (ahead (plist-get record :ahead))
                 (stubs (zettel-prepare--stubs (plist-get record :primitives) dir)))
            (zettel-prepare--dispatchers (plist-get record :dispatches) dir)
            (unless (equal (zettel-prepared-hash inputs) hash)
              (error "zettel: a file changed while the start was being prepared from it"))
            ;; With what was prepared itself, so an index that lost a file of it
            ;; is not used either.
            (let ((files (append inputs (zettel-prepare--elsewhere (seq-mapcat #'cdr ahead))
                                 (list dir (expand-file-name "themes" dir)))))
              (zettel-prepare--publish
               (list :directory name :emacs (zettel-prepared-emacs) :checkout zettel-init-checkout :load-path path
                     :hash (zettel-prepared-hash files) :files files :ahead ahead :stubs stubs)
               dir)))
          (setq done t))
      (unless done (delete-directory dir t)))))

(defun zettel-prepare--done-p ()
  "Return non-nil when the starts of this Emacs are prepared.
An index that cannot be read counts as none, since preparing replaces it."
  (condition-case err
      (zettel-prepared-current)
    (error (message "zettel: the index could not be read, and is made again: %s" (error-message-string err))
           nil)))

(defun zettel-prepare-command ()
  "Prepare the starts of this Emacs, unless they are prepared already.
In the environment a start gives itself, whose PATH names the compiler Emacs's
native code is made with."
  (let ((backtrace-on-error-noninteractive nil)) ; what failed is said in one line
    (unless (zettel-prepare--done-p)
      (zettel-env-load (expand-file-name "env" (zettel-home-state-dir)))
      (zettel-prepare))))

(defun zettel-prepare-check-command ()
  "Print whether the starts of this Emacs are prepared.
It is for tools/install/requirements.sh."
  (princ (if (zettel-prepare--done-p) "prepared" "not prepared")))

(provide 'zettel-prepare)

;;; zettel-prepare.el ends here
