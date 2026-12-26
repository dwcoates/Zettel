;;; compiled-modules.el --- the gate over the compiled modules -*- lexical-binding: t; -*-

;;; Commentary:

;; What bin/byte-compile.sh runs lisp/elisp-cache.el through, after loading it:
;;
;;   emacs -Q --batch -l lisp/home.el -l lisp/elisp-cache.el \
;;     -l bin/compiled-modules.el -f zettel-compiled-modules-compile ROOT/ JOBS
;;
;; compiles the modules, and `zettel-compiled-modules-load' loads what was
;; compiled.
;;
;; THE EDITOR'S CACHE KEEPS WHAT THE GATE MUST NOT.  A module that compiles with
;; a warning runs, so the editor keeps its code and hears the warning once.  A
;; gate that kept it would pass the module at its next run.  So here a compile
;; that said anything made nothing: no key is ever written for it, which leaves
;; no moment at which a killed run, or a second one beside it, could find one.
;;
;; WHAT DECIDES A CLEAN COMPILE IS IN EVERY KEY of this gate's: this file and
;; home.el, which each compile's Emacs loads, beside what the cache's own keys
;; hold.  So a branch that judges a compile another way shares no entry with one
;; that does not, though both keep theirs in one directory.

;;; Code:

(declare-function zettel-elisp-cache-answer "elisp-cache" (output))
(declare-function zettel-elisp-cache-apply "elisp-cache" (file forms))
(declare-function zettel-elisp-cache-batch "elisp-cache" ())
(declare-function zettel-elisp-cache-forms "elisp-cache" (artifact))
(declare-function zettel-elisp-cache-read-manifest "elisp-cache" (file build))
(declare-function zettel-workspace--elisp-file-sha256 "elisp-cache" (file))
(declare-function zettel-workspace--elisp-module-file "elisp-cache" (root module))

(defconst zettel-compiled-modules--judges
  (list load-file-name (expand-file-name "../lisp/home.el" (file-name-directory load-file-name)))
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

(defun zettel-compiled-modules-compile ()
  "Run `zettel-elisp-cache-batch', keeping only what compiled without a word."
  (pcase-dolist (`(,function . ,filter)
                 '((zettel-elisp-cache-environment . zettel-compiled-modules--environment)
                   (zettel-elisp-cache--collect . zettel-compiled-modules--only-clean)))
    ;; Advice on a name nothing defines says nothing, and would keep them all.
    (unless (fboundp function) (error "lisp/elisp-cache.el defines no `%s' for the gate to filter" function))
    (advice-add function :filter-return filter))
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
           (princ (format "=== lisp/%s.el\nits compiled code does not load: %S\n" (plist-get entry :module) err))))))
    (setq kill-emacs-hook nil)
    (kill-emacs (if failed 3 0))))

(provide 'compiled-modules)

;;; compiled-modules.el ends here
