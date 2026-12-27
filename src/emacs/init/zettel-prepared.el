;;; zettel-prepared.el --- start Zettel Emacs from what was prepared ahead -*- lexical-binding: t; -*-

;;; Commentary:

;; A start of Zettel Emacs once spent two thirds of its own time on work that
;; comes out the same every time: expanding and compiling Lisp, reading eighteen
;; autoloads files, searching 45 directories for each library, and opening some
;; fifty native files (docs/optimization/ZETTEL-EMACS-INIT.md).  A child Emacs
;; does that work once (zettel-prepare.el), at an install and after a start that
;; found it not done, and a start takes what it made from here:
;;
;;   index.el     says which directory is current, and what it was made from
;;   DIRECTORY/   the compiled sources, one autoloads file for every package, the
;;                theme with its macro expanded, and one native file of stubs
;;
;; NOTHING STALE CAN RUN.  The index names every file its directory was made from,
;; and the hash of their contents.  A start hashes the files that stand there now
;; and takes the directory only when it gets the same hash, in the same build of
;; Emacs, for the same checkout and load path.  Otherwise everything loads from its source, as
;; it did before there was anything to prepare, and zettel-after-start.el has the
;; child prepare again.  The index is written last and replaced whole, so a child
;; that stopped halfway leaves the earlier one, or none.
;;
;; THE LIBRARIES LOAD AS BYTECODE, by their full names, in the order the child saw
;; them finish loading.  Opening a library's native file costs more than reading
;; its bytecode, so zettel-after-start.el puts the native code in place once the
;; editor is idle, as Emacs itself does in the first session after a library was
;; installed.  They are the files `require' would find, and nothing here holds a
;; copy of a library.
;;
;; init.el loads this file uncompiled at every start, so it is kept small.

;;; Code:

(defvar comp-installed-trampolines-h)
(defvar comp-native-version-dir)
(defvar load-no-native)
(defvar native-comp-jit-compilation)
(defvar zettel-init-checkout)
(declare-function comp--install-trampoline "comp.c" (subr-name trampoline))
(declare-function comp-subr-trampoline-install "comp-run" (subr-name))
(declare-function native-elisp-load "comp.c" (filename &optional late-load))
(declare-function zettel-checkout-source "checkout-layout" (name &optional root))
(declare-function zettel-after-start "zettel-after-start" ())
(declare-function zettel-home "home" (&optional path))

(defconst zettel-prepared-idle-seconds 3
  "Seconds without input, once Emacs has started, before the work left over.")

(defvar zettel-prepared--index nil
  "The index this start runs from, or nil when it runs from the sources.")

(defvar zettel-prepared--problem nil
  "Why an index that is there could not be read, or nil.")

(defvar zettel-prepared--bytecode nil
  "The libraries this start loaded as bytecode, newest first.
Each is (FILE . FUNCTIONS), and FUNCTIONS (NAME . DEFINITION) for each function
FILE defined, as the part of the start that loaded FILE left it.")

(defvar zettel-prepared--load-path nil
  "The load path this start began with, which an index must have been made for.")

(defvar zettel-prepared-recorder nil
  "The child's function, called with each part of the start as it is reached.")

(defun zettel-prepared-directory ()
  "Return the directory everything prepared stands in.
Its name is the one `load' gives a file in it, however the home was named."
  (file-name-as-directory (expand-file-name (zettel-home "emacs/prepared"))))

(defun zettel-prepared-emacs ()
  "Return what tells this build of Emacs from another."
  (list emacs-version emacs-repository-version system-configuration
        (bound-and-true-p comp-native-version-dir) lisp-directory))

(defun zettel-prepared-hash (files)
  "Return the hash of the names of FILES and what each holds.
A directory holds the names in it, and one that is not there is told from an
empty one, so a file that comes or goes is a change like any other."
  (with-temp-buffer
    (set-buffer-multibyte nil)
    (dolist (file files)
      (let ((size (cond
                   ((file-directory-p file)
                    (insert (encode-coding-string (format "%S" (directory-files file)) 'utf-8-unix)) 'directory)
                   ((file-exists-p file) (cadr (insert-file-contents-literally file)))
                   (t 'missing))))
        (goto-char (point-max))
        (insert (format "\0%s\0" size) (encode-coding-string file 'utf-8-unix) "\0")))
    (secure-hash 'sha256 (current-buffer))))

(defun zettel-prepared-current ()
  "Return the index when what it names can be used by this Emacs, else nil.
An index that is there and cannot be read signals."
  (let ((file (concat (zettel-prepared-directory) "index.el")))
    (when (file-exists-p file)
      (let ((index (with-temp-buffer
                     (let ((coding-system-for-read 'utf-8-unix)
                           (load-true-file-name nil)) ; which a broken read would name
                       (insert-file-contents file)
                       (read (current-buffer))))))
        (and (equal (plist-get index :emacs) (zettel-prepared-emacs))
             (equal (plist-get index :checkout) zettel-init-checkout)
             (equal (plist-get index :load-path) load-path)
             (equal (plist-get index :hash) (zettel-prepared-hash (plist-get index :files)))
             index)))))

(defun zettel-prepared-open ()
  "Find what this start can take from what was prepared."
  (setq zettel-prepared--load-path (copy-sequence load-path))
  (condition-case err
      (setq zettel-prepared--index (zettel-prepared-current))
    (error (setq zettel-prepared--problem
                 (format "%sindex.el: %s" (zettel-prepared-directory) (error-message-string err))))))

(defun zettel-prepared-file (name)
  "Return the prepared file NAME, or nil when this start runs from the sources."
  (when zettel-prepared--index
    (concat (zettel-prepared-directory) (plist-get zettel-prepared--index :directory) "/" name)))

(defun zettel-prepared-source (area name)
  "Return the path of NAME beneath the checkout's source AREA.
AREA is an entry of the layout, asked for now (checkout-layout.el)."
  (expand-file-name name (zettel-checkout-source area zettel-init-checkout)))

(defun zettel-prepared-load (area name)
  "Load NAME of the checkout's source AREA, compiled when it was prepared.
Emacs is left to know it as that source, where its definitions are found."
  (let* ((source (zettel-prepared-source area name))
        (prepared (zettel-prepared-file (concat (file-name-base source) ".elc"))))
    (load (or prepared source) nil 'nomessage 'nosuffix)
    (when prepared
      (setcar (assoc prepared load-history) source))))

(defun zettel-prepared-theme-path ()
  "Return the directories the prepared theme is in, for `custom-theme-load-path'."
  (when zettel-prepared--index
    (list (zettel-prepared-file "themes/"))))

(defun zettel-prepared-load-ahead (part)
  "Load the libraries PART of the start is known to load.
Without anything prepared they load as PART asks for them."
  (when zettel-prepared-recorder
    (funcall zettel-prepared-recorder part))
  (let ((load-no-native t)
        ;; Else Emacs compiles each of them again: it takes a library loaded as
        ;; bytecode for one that has no native code.
        (native-comp-jit-compilation nil)
        (before load-history))
    (dolist (file (cdr (assq part (plist-get zettel-prepared--index :ahead))))
      (unless (assoc file load-history)
        (load file nil 'nomessage 'nosuffix)))
    ;; One of them may have loaded another, so take what Emacs says it loaded.
    ;; Its functions are taken now, before a later part or the user's own files
    ;; can define one again.  What two of these libraries both define is for
    ;; zettel-after-start.el to tell.
    (setq zettel-prepared--bytecode
          (nconc (mapcar #'zettel-prepared--functions (butlast load-history (length before)))
                 zettel-prepared--bytecode))))

(defun zettel-prepared--functions (loaded)
  "Return LOADED, of `load-history', as `zettel-prepared--bytecode' has it."
  (let (functions)
    (dolist (entry (cdr loaded))
      (when (eq (car-safe entry) 'defun)
        (push (cons (cdr entry) (symbol-function (cdr entry))) functions)))
    (cons (car loaded) functions)))

(defun zettel-prepared-install-compiled ()
  "Put in place what Emacs would compile while the packages load.
The method dispatchers, for which it would load its byte compiler.  And the
native stubs, before anything advises a primitive: native code calls a
primitive directly and passes by its advice, unless a stub stands in the
primitive's place.  Emacs keeps a native file for each stub, and loads its
whole native compiler to work out that file's name."
  (when-let* ((dispatchers (zettel-prepared-file "dispatchers.elc")))
    (load dispatchers nil 'nomessage 'nosuffix))
  (when-let* ((stubs (plist-get zettel-prepared--index :stubs)))
    (native-elisp-load (zettel-prepared-file "stubs.eln"))
    (dolist (entry stubs)
      (comp--install-trampoline (car entry) (symbol-function (cdr entry))))
    (let ((install (symbol-function 'comp-subr-trampoline-install)))
      (defalias 'comp-subr-trampoline-install
        (lambda (primitive)
          (unless (gethash primitive comp-installed-trampolines-h)
            ;; One that was not prepared: Emacs's own way, from here on.
            (fset 'comp-subr-trampoline-install install)
            (comp-subr-trampoline-install primitive)))))))

(defun zettel-prepared--started ()
  "Have what the start left over done at the first pause."
  (run-with-idle-timer zettel-prepared-idle-seconds nil #'zettel-after-start))

(defun zettel-prepared-finish ()
  "End the part of the start that is prepared.
Nothing is read from the prepared directory after this, so a later one may
replace it.  A batch run has no pause, and says at once what it would report."
  (cond
   ((not noninteractive)
    (zettel-prepared-load "emacs_init" "zettel-after-start.el")
    (add-hook 'emacs-startup-hook #'zettel-prepared--started))
   (zettel-prepared--problem
    (message "zettel: what was prepared for this start could not be read: %s" zettel-prepared--problem))))

(provide 'zettel-prepared)

;;; zettel-prepared.el ends here
