;;; compiled-modules.el --- the gate over the compiled modules -*- lexical-binding: t; -*-

;;; Commentary:

;; What tools/lint/byte-compile.sh runs src/emacs/lisp/elisp-cache.el through, after loading it:
;;
;;   emacs -Q --batch -l src/emacs/lisp/home.el -l src/emacs/lisp/elisp-cache.el \
;;     -l tools/lint/compiled-modules.el -f zettel-compiled-modules-compile ROOT/ JOBS
;;
;; compiles the modules, and `zettel-compiled-modules-load' loads what was
;; compiled.
;;
;; THE CACHE IS THE RUN'S OWN, removed with it.  What outlives the run is the
;; directory ZETTEL_UNIT_KEPT names, when it is set: one file for each module
;; that compiled, named by its key, holding the SHA-256 of the compiled code, a
;; newline and the code.  Every run and checkout of the host shares it.  A run
;; copies what it uses into its own cache, in one read that is checked, and adds
;; what it compiled, each file renamed into place whole.  So no run depends on a
;; kept file after it has read it, and another may delete any at any moment.
;;
;; THE EDITOR'S CACHE KEEPS WHAT THE GATE MUST NOT.  A module that compiles with
;; a warning runs, so the editor keeps its code and hears the warning once.  A
;; gate that kept it would pass the module at its next run.  So here a compile
;; that said anything made nothing, and never reaches the kept directory: there
;; is no moment at which a killed run, or a second one beside it, could leave it.
;;
;; WHAT DECIDES A CLEAN COMPILE IS IN EVERY KEY of this gate's: this file and
;; home.el, which each compile's Emacs loads, beside what the cache's own keys
;; hold.  So a branch that judges a compile another way shares no entry with one
;; that does not, though both keep theirs in one directory.

;;; Code:

(defvar zettel-elisp-cache--retention-seconds)
(declare-function zettel-elisp-cache--file-bytes "elisp-cache" (file))
(declare-function zettel-elisp-cache--write "elisp-cache" (file bytes))
(declare-function zettel-elisp-cache-file "elisp-cache" (kind name))
(declare-function zettel-elisp-cache-answer "elisp-cache" (output))
(declare-function zettel-elisp-cache-apply "elisp-cache" (file forms))
(declare-function zettel-elisp-cache-batch "elisp-cache" ())
(declare-function zettel-elisp-cache-forms "elisp-cache" (artifact))
(declare-function zettel-elisp-cache-read-manifest "elisp-cache" (file build))
(declare-function zettel-workspace--elisp-file-sha256 "elisp-cache" (file))
(declare-function zettel-workspace--elisp-module-file "elisp-cache" (root module))

(defconst zettel-compiled-modules--judges
  (cons load-file-name
        (mapcar (lambda (name) (expand-file-name name (file-name-directory load-file-name)))
                '("../../src/emacs/lisp/home.el" "../../src/emacs/lisp/checkout-layout.el")))
  "The files that decide what a clean compile is, beside elisp-cache.el.")

(defun zettel-compiled-modules--environment (environment)
  "Return ENVIRONMENT, the cache's hash of what every compile depends on, for here.
It holds `zettel-compiled-modules--judges' as well."
  (secure-hash 'sha256
               (string-join
                (cons environment
                      (mapcar (lambda (file)
                                (or (zettel-workspace--elisp-file-sha256 file) (error "%s is gone" file)))
                              zettel-compiled-modules--judges))
                "\n")))

(defun zettel-compiled-modules--only-clean (result)
  "Return RESULT, a finished compile's (ARTIFACT . SAID), with no artifact if it spoke."
  (if (string-empty-p (cdr result)) result (cons nil (cdr result))))

(defvar zettel-compiled-modules--taken nil
  "The keys whose modules this run took from the kept directory.")

(defun zettel-compiled-modules--kept ()
  "Return the directory of what earlier runs compiled, or nil for none."
  (let ((kept (getenv "ZETTEL_UNIT_KEPT")))
    (and kept (not (string-empty-p kept)) (file-name-as-directory kept))))

(defun zettel-compiled-modules--take (key)
  "Copy what an earlier run kept under KEY into this run's cache, if it is whole."
  (when-let* ((kept (zettel-compiled-modules--kept)))
    (condition-case nil
        (let* ((file (concat kept key))
               (bytes (zettel-elisp-cache--file-bytes file))
               (end (string-search "\n" bytes))
               (artifact (substring bytes 0 (or end 0)))
               (code (substring bytes (if end (1+ end) 0))))
          (when (string= artifact (secure-hash 'sha256 code))
            (zettel-elisp-cache--write (zettel-elisp-cache-file 'artifacts artifact) code)
            (zettel-elisp-cache--write (zettel-elisp-cache-file 'keys key) artifact)
            (push key zettel-compiled-modules--taken)
            ;; Used now, so kept for another retention.
            (set-file-times file)))
      ;; Never kept, or another run deleted it.
      (file-missing nil))))

(defun zettel-compiled-modules--keep (answer)
  "Keep what this run compiled, of the cache's ANSWER, for the next; return ANSWER.
Deletes what no run used for as long as the cache keeps a key."
  (when-let* ((kept (zettel-compiled-modules--kept)))
    (dolist (entry (zettel-elisp-cache-read-manifest (plist-get answer :manifest) (plist-get answer :build)))
      (let ((key (plist-get entry :key)) (artifact (plist-get entry :artifact)))
        (when (and artifact (not (member key zettel-compiled-modules--taken)))
          (zettel-elisp-cache--write
           (concat kept key)
           (concat artifact "\n" (zettel-elisp-cache--file-bytes (zettel-elisp-cache-file 'artifacts artifact)))))))
    (let ((oldest (- (float-time) (alist-get 'keys zettel-elisp-cache--retention-seconds))))
      (dolist (file (directory-files kept t "\\`[^.]" t))
        (let ((attributes (file-attributes file)))
          (when (and attributes (< (float-time (file-attribute-modification-time attributes)) oldest))
            ;; A directory is another branch's: this gate makes none here.
            (if (eq t (file-attribute-type attributes)) (delete-directory file t) (delete-file file)))))))
  answer)

(defun zettel-compiled-modules-compile ()
  "Run `zettel-elisp-cache-batch', keeping only what compiled without a word."
  (pcase-dolist (`(,function ,how ,advice)
                 '((zettel-elisp-cache-environment :filter-return zettel-compiled-modules--environment)
                   (zettel-elisp-cache--collect :filter-return zettel-compiled-modules--only-clean)
                   (zettel-elisp-cache--kept :before zettel-compiled-modules--take)
                   (zettel-elisp-cache-compile :filter-return zettel-compiled-modules--keep)))
    ;; Advice on a name nothing defines says nothing, and would keep them all.
    (unless (fboundp function) (error "src/emacs/lisp/elisp-cache.el defines no `%s' for the gate to advise" function))
    (advice-add function how advice))
  (zettel-elisp-cache-batch))

(defun zettel-compiled-modules-load ()
  "Load every module the answer in ZETTEL_COMPILED names, compiled, in order.
Prints one that does not load as a compile that said something is printed, and
exits 3 when there is one."
  (let ((answer (zettel-elisp-cache-answer (getenv "ZETTEL_COMPILED")))
        (failed nil))
    (dolist (entry (zettel-elisp-cache-read-manifest (plist-get answer :manifest) (plist-get answer :build)))
      (when (plist-get entry :artifact)
        (condition-case err
            (zettel-elisp-cache-apply
             (zettel-workspace--elisp-module-file default-directory (plist-get entry :module))
             (zettel-elisp-cache-forms (plist-get entry :artifact)))
          (error
           (setq failed t)
           (princ (format "=== src/emacs/lisp/%s.el\nits compiled code does not load: %S\n" (plist-get entry :module) err))))))
    (setq kill-emacs-hook nil)
    (kill-emacs (if failed 3 0))))

(provide 'compiled-modules)

;;; compiled-modules.el ends here
