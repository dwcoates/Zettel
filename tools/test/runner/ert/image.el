;;; image.el --- Dump the Emacs a run's ERT chunks start from -*- lexical-binding: t; -*-

;;; Commentary:

;; A run of several ERT chunks loads the shared helpers, and with them every
;; module, once, and dumps that Emacs.  Each chunk then starts from the image
;; and loads only its own files:
;;
;;   emacs -batch -Q -l tools/test/runner/ert/driver.el -l tools/test/runner/ert/image.el \
;;     --eval '(zettel-workspace-testrun-ert-dump "LISP-DIR" "IMAGE")'
;;   emacs --dump-file IMAGE -batch -Q --eval '(zettel-workspace-testrun-ert ...)'
;;
;; THE IMAGE IS THE RUN'S OWN, never kept for another: what the modules read
;; from the environment as they load is then what the run's chunks would read.
;; What it may carry of the process that made it is src/emacs/lisp/test-helpers.el's to
;; say ("The preloaded image").

;;; Code:

(require 'cl-lib)

(declare-function zettel-workspace-testrun-ert--load-helpers "driver" (dir))
(declare-function zettel-workspace-test--prepare-image "test-helpers" (primitives))

(defvar native-comp-enable-subr-trampolines)

(defun zettel-workspace-testrun-ert-dump (dir image)
  "Load DIR's shared helpers and dump this Emacs to the file IMAGE.
Exits 0 once the image is written, 2 when it could not be.

An image names each file of native code it holds by its place beside the Emacs
program, and Emacs does not start from one that names a file kept elsewhere.
So the driver's load leaves only the program's own native code to take, the
run's directory of it is not named here, and no trampoline is loaded on the way.
The primitives a normal load would have given one are noted instead, for each
process that adopts the image to give them theirs: without it, native code
would call past the modules' advice."
  (or noninteractive
      (user-error "This function is only for use in batch mode"))
  (condition-case err
      (progn
        (let ((native-comp-enable-subr-trampolines t)
              (primitives nil))
          ;; Emacs calls this for each primitive about to be redefined.
          (cl-letf (((symbol-function 'comp-subr-trampoline-install)
                     (lambda (name)
                       (unless (assq name primitives)
                         (push (cons name (symbol-function name)) primitives)))))
            (zettel-workspace-testrun-ert--load-helpers dir))
          (zettel-workspace-test--prepare-image primitives))
        (make-directory (file-name-directory image) t)
        (dump-emacs-portable image)
        (kill-emacs 0))
    (error
     (message "zettel-workspace-testrun: dumping the image %s failed: %s" image (error-message-string err))
     (kill-emacs 2))))

(provide 'zettel-workspace-testrun-ert-image)

;;; image.el ends here
