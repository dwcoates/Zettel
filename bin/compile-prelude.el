;;; compile-prelude.el --- byte-compile environment for Zettel -*- lexical-binding: t; -*-

;;; Commentary:

;; Loaded by `bin/byte-compile.sh' before `batch-byte-compile'.
;;
;; A few of the packages Zettel calls hand it MACROS, and `emacs -Q' does not
;; have those packages: the byte-compiler would read each such form as a
;; function call and misreport its arguments.  This file supplies the macros'
;; shapes, so the compiler sees the forms as the macro calls they are.
;;
;; It defines MACROS only — nothing here stands in for a function or a
;; variable a source file references.  Those are declared at their point of
;; use with `declare-function' / `defvar', so the warnings stay honest.

;;; Code:

(require 'cl-lib)
(require 'subr-x)

;; magit is not installable under `emacs -Q', and `magit-insert-section' is
;; a macro whose first argument is a section TYPE, not a call.  Without the
;; macro shape the compiler reads `(commit sha)' as a call to `commit'.
(unless (fboundp 'magit-insert-section)
  (defmacro magit-insert-section (_type &rest body)
    "Compile-time stand-in for magit's `magit-insert-section' over BODY."
    (declare (indent defun))
    `(progn ,@body)))

(provide 'compile-prelude)
;;; compile-prelude.el ends here
