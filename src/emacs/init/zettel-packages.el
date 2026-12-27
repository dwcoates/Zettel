;;; zettel-packages.el --- the packages Zettel Emacs runs with -*- lexical-binding: t; -*-

;;; Commentary:

;; `packages.json' beside this file names each package Zettel uses, its git
;; repository and its commit.  `tools/install/requirements.sh' clones each one into
;; `emacs/packages/' under Zettel's home and has this file compile it, and
;; init.el has this file put them on the load path.  The user's own packages
;; are named the same way, in `config/packages.json' under Zettel's home.

;;; Code:

(require 'seq)

(defvar byte-compile-warnings)

(declare-function loaddefs-generate "loaddefs-gen"
                  (dir output-file &optional excluded-files extra-data include-package-version generate-full))

(defun zettel-packages-read (manifest)
  "Return the packages the file MANIFEST names, a plist each."
  (condition-case err
      (with-temp-buffer
        (insert-file-contents manifest)
        (let ((read (json-parse-buffer :object-type 'plist :array-type 'list)))
          (or (plist-member read :packages) (error "It has no \"packages\""))
          (plist-get read :packages)))
    (error (error "zettel: %s could not be read: %s" manifest (error-message-string err)))))

(defun zettel-packages--autoloads (name lisp)
  "Return the autoloads file of the package NAME, whose Lisp is in LISP."
  (expand-file-name (concat name "-autoloads.el") lisp))

(defun zettel-packages--lisp (package dir)
  "Return the directory of the Lisp of PACKAGE, a plist, installed in DIR."
  (expand-file-name (or (plist-get package :lisp) ".") (expand-file-name (plist-get package :name) dir)))

(defun zettel-packages-installed (manifest dir)
  "Return (LISP . AUTOLOADS) for every package MANIFEST names, installed in DIR.
LISP is the directory of its Lisp, and AUTOLOADS its autoloads file.
Signals when one of them is not installed."
  (mapcar (lambda (package)
            (let* ((name (plist-get package :name))
                   (lisp (zettel-packages--lisp package dir))
                   (autoloads (zettel-packages--autoloads name lisp)))
              (unless (file-exists-p autoloads)
                (error "zettel: the package %s, named by %s, is not installed in %s; run `zettel-emacs-refresh'"
                       name manifest dir))
              (cons (directory-file-name lisp) autoloads)))
          (zettel-packages-read manifest)))

(defun zettel-packages-state-files (manifest dir)
  "Return the files that tell how each package MANIFEST names stands in DIR.
They are its autoloads, and the stamp tools/install/requirements.sh writes once it has
built the package, which holds its commit and the build of Emacs.  A package
that is not installed has neither, and its files are named all the same."
  (seq-mapcat (lambda (package)
                (let ((name (plist-get package :name)))
                  (list (expand-file-name (concat name "/.git/zettel-built") dir)
                        (zettel-packages--autoloads name (zettel-packages--lisp package dir)))))
              (zettel-packages-read manifest)))

(defun zettel-packages-activate (manifest dir &optional together)
  "Make every package MANIFEST names, installed in DIR, ready to load.
TOGETHER is one file holding the autoloads of them all (zettel-prepare.el),
loaded in place of each package's own.
Signals, before touching the load path, when one of them is not installed."
  (let ((installed (zettel-packages-installed manifest dir)))
    (dolist (package installed)
      (add-to-list 'load-path (car package)))
    (dolist (autoloads (if together (list together) (mapcar #'cdr installed)))
      (load autoloads nil 'nomessage 'nosuffix))))

;;;; ---- Compiling one package, for tools/install/requirements.sh ------------------

(defun zettel-packages--sources (lisp files)
  "Return the sources in LISP that the wildcards FILES match, less its tests."
  (seq-remove (lambda (file)
                (string-match-p "\\(?:-tests?\\|-pkg\\|-autoloads\\)\\.el\\'\\|\\(?:\\`\\|/\\)\\." (file-relative-name file lisp)))
              (seq-mapcat (lambda (files) (file-expand-wildcards (expand-file-name files lisp) t)) files)))

(defun zettel-packages-build (name lisp files needs)
  "Compile the package NAME, whose Lisp is in LISP, and write its autoloads.
FILES are wildcards naming its sources in LISP, and NEEDS the Lisp
directories of the packages it loads.  Signals, naming each source, when one
does not compile."
  (require 'bytecomp)
  (require 'loaddefs-gen)
  (let* ((load-path (append (list lisp) needs load-path))
         (sources (or (zettel-packages--sources lisp files)
                      (error "zettel: %s has no source matching %s in %s" name files lisp)))
         (autoloads (zettel-packages--autoloads name lisp))
         (byte-compile-warnings nil))
    (loaddefs-generate lisp autoloads (seq-difference (directory-files lisp t "\\.el\\'") sources)
                       nil nil t)
    ;; A package with no command to autoload has no file written for it, and
    ;; the file is how `zettel-packages-activate' knows it is installed.
    (unless (file-exists-p autoloads)
      (write-region ";; This package autoloads nothing.  -*- lexical-binding: t; -*-\n" nil autoloads nil 'quiet))
    (when-let* ((failed (seq-remove #'byte-compile-file sources)))
      (error "zettel: %s did not compile: %s" name (string-join failed ", ")))))

(defun zettel-packages-build-command ()
  "Compile the package the command line names: NAME LISP FILES NEED...
FILES is the package's wildcards, separated by spaces."
  (let ((args command-line-args-left))
    (setq command-line-args-left nil)
    (zettel-packages-build (nth 0 args) (nth 1 args) (split-string (nth 2 args) " " t) (nthcdr 3 args))))

(provide 'zettel-packages)

;;; zettel-packages.el ends here
