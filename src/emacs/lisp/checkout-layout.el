;;; checkout-layout.el --- where Zettel's own files stand in its checkout -*- lexical-binding: t; -*-

;;; Commentary:

;; The tracked file .zettel/layout.json names where Zettel's own files stand,
;; and marks a directory as a checkout of Zettel.  This is elisp's resolver of
;; src/proto/vocab/layout.json's contract, which every other runtime's resolver is
;; asserted against too.
;;
;; A source is asked for at each use, never kept: a landing moves it under a
;; running Emacs.  The root is the one of whichever checkout this file was last
;; loaded from, so a reload from another worktree answers that worktree.
;;
;; Nothing here has a default: a missing or malformed file, or a missing
;; entry, signals an error naming the file.
;;
;; Pure definitions, and loaded by hand before anything resolves a path
;; (loader.el, early-init.el, the compile child's elisp-cache.el).

;;; Code:

(defconst zettel-checkout-layout-file ".zettel/layout.json"
  "The layout file, relative to the repository root.  It never moves.")

(defconst zettel-checkout-installed-file ".zettel/installed.json"
  "The record of where the installed artifacts are, relative to the root.")

(defconst zettel-checkout--loaded-from
  (file-name-directory (or load-file-name buffer-file-name
                           (bound-and-true-p byte-compile-current-file)
                           default-directory))
  "The directory this file was loaded from, where the search for the root starts.")

(defun zettel-checkout-holds (dir)
  "Return non-nil when DIR carries the layout file, and so is a checkout."
  (file-regular-p (expand-file-name zettel-checkout-layout-file dir)))

(defun zettel-checkout-find (from)
  "Return the root of the checkout FROM stands in, as a directory name.
It is the nearest directory at or above FROM that holds the layout file.
FROM need not exist any more: a landing may have moved what stood there."
  (let ((root (locate-dominating-file from #'zettel-checkout-holds)))
    (unless root
      (error "zettel: no directory at or above %s holds %s, so it stands in no checkout of Zettel"
             from zettel-checkout-layout-file))
    (file-name-as-directory (expand-file-name root))))

(defun zettel-checkout-root ()
  "Return the root of the checkout this Zettel was loaded from."
  (zettel-checkout-find zettel-checkout--loaded-from))

(defun zettel-checkout--object (file)
  "Return the one JSON object FILE holds, as a hash table."
  (let ((value
         (condition-case err
             (with-temp-buffer
               (insert-file-contents file)
               (prog1 (json-parse-buffer :null-object :null :false-object :false)
                 (skip-chars-forward " \t\r\n")
                 (unless (eobp) (error "More than one value"))))
           (error (error "zettel: %s cannot be read: %s" file (error-message-string err))))))
    (unless (hash-table-p value)
      (error "zettel: %s is not a JSON object" file))
    value))

(defun zettel-checkout--path (root file table name)
  "Return ROOT's path of TABLE's NAME, TABLE being read from FILE."
  (let ((relative (gethash name table :missing)))
    (when (eq relative :missing)
      (error "zettel: %s has no entry %s" file name))
    (unless (and (stringp relative)
                 (not (seq-some (lambda (step) (member step '("" "." "..")))
                                (split-string relative "/"))))
      (error "zettel: %s: the entry %s is %S, not a clean path relative to the repository root"
             file name relative))
    (concat (file-name-as-directory (expand-file-name root)) relative)))

(defun zettel-checkout-path (root group name)
  "Return the path of GROUP's NAME in ROOT's layout, read from the file now.
GROUP is \"sources\" or \"artifacts\"."
  (let* ((file (expand-file-name zettel-checkout-layout-file root))
         (entries (gethash group (zettel-checkout--object file))))
    (unless (hash-table-p entries)
      (error "zettel: %s has no %s object" file group))
    (zettel-checkout--path root file entries name)))

(defun zettel-checkout-source (name &optional root)
  "Return where source NAME stands now in ROOT, by default this checkout."
  (zettel-checkout-path (or root (zettel-checkout-root)) "sources" name))

(defun zettel-checkout-installed (artifact &optional root)
  "Return where ARTIFACT is installed in ROOT, by default this checkout.
ARTIFACT is \"daemon\", \"shim\" or \"webapp\".  The installed record's answer
is taken when there is one, else the layout's."
  (let* ((root (or root (zettel-checkout-root)))
         (record (expand-file-name zettel-checkout-installed-file root)))
    (if (file-exists-p record)
        (zettel-checkout--path root record (zettel-checkout--object record) artifact)
      (zettel-checkout-path root "artifacts" artifact))))

(provide 'checkout-layout)
;;; checkout-layout.el ends here
