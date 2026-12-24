;;; zettel-after-start.el --- what a start of Zettel Emacs leaves for a pause -*- lexical-binding: t; -*-

;;; Commentary:

;; A start that ran from what was prepared loaded its libraries as bytecode
;; (zettel-prepared.el), and their native code is put in place here, one library
;; at a pause.  A start that found nothing prepared for it has a child Emacs
;; prepare the next one (zettel-prepare.el).
;;
;; THE NATIVE CODE GOES IN AS EMACS PUTS ITS OWN IN, when it has compiled a
;; library in the background: only over a definition that is still the one the
;; library made, and without running the library again.  So a function advised or
;; redefined since keeps what it has.  A library without such a native file is
;; handed to that same background compile, once.

;;; Code:

(require 'log-site)

(defvar comp-deferred-pending-h)
(defvar native-comp-jit-compilation)
(defvar zettel-init-checkout)
(defvar zettel-prepared--bytecode)
(defvar zettel-prepared--index)
(defvar zettel-prepared--problem)
(declare-function comp-el-to-eln-filename "comp.c" (filename &optional base-dir))
(declare-function native--compile-async "comp-run" (files &optional recursively load selector))
(declare-function native-elisp-load "comp.c" (filename &optional late-load))
(declare-function zettel-home "home" (&optional path))

(defconst zettel-after-start-pause-seconds 0.05
  "Seconds between two libraries, for the editor to take what is typed.")

(defun zettel-after-start--failed (what why)
  "Report that WHAT failed, and WHY, on screen and in Zettel's log.
On screen alone when Zettel did not load, and so has no log."
  (display-warning 'zettel (format "%s: %s" what why) :error)
  (when (fboundp 'zettel-workspace--emit-log-record)
    (zettel-workspace--error '(:zettel-workspace-central "a start is process-wide")
                       "after-start: {what}: {why}" :what what :why why)))

;;;; ---- Native code -----------------------------------------------------

(defun zettel-after-start--source (library)
  "Return the source of LIBRARY, a compiled file, or nil when it has none."
  (let ((source (concat (file-name-sans-extension library) ".el")))
    (seq-find #'file-exists-p (list source (concat source ".gz")))))

(defun zettel-after-start--native-file (library source)
  "Return the native file of LIBRARY, compiled from SOURCE, or nil.
Its name holds the hash of the source, so another version's is never found."
  (let ((file (comp-el-to-eln-filename source)))
    (and (file-exists-p file)
         (not (file-newer-than-file-p library file))
         file)))

(defun zettel-after-start--expect-native (library)
  "Have Emacs put native code over each function LIBRARY defined as bytecode."
  (dolist (entry (cdr (assoc library load-history)))
    (when (eq (car-safe entry) 'defun)
      (let ((definition (symbol-function (cdr entry))))
        (when (byte-code-function-p definition)
          (puthash (cdr entry) definition comp-deferred-pending-h))))))

(defun zettel-after-start--go-native (library)
  "Put the native code of LIBRARY in place, or have Emacs compile it."
  (when-let* ((source (zettel-after-start--source library)))
    (zettel-after-start--expect-native library)
    (unless (when-let* ((file (zettel-after-start--native-file library source)))
              (condition-case nil
                  (progn (native-elisp-load file 'late) t)
                ;; Compiled by hand, so without what a late load needs.
                (native-lisp-file-inconsistent nil)))
      (when native-comp-jit-compilation
        (native--compile-async source nil 'late)))))

(defun zettel-after-start--next (libraries)
  "Put the native code of each of LIBRARIES in place, one at a pause."
  (when libraries
    (condition-case err
        (zettel-after-start--go-native (car libraries))
      (error (zettel-after-start--failed (format "the native code of %s did not load" (car libraries))
                                         (error-message-string err))))
    (run-with-idle-timer (time-add (or (current-idle-time) 0) zettel-after-start-pause-seconds)
                         nil #'zettel-after-start--next (cdr libraries))))

;;;; ---- Preparing the next start ----------------------------------------

(defun zettel-after-start--prepared (process _event)
  "Report how PROCESS, which prepared the next start, ended."
  (when (memq (process-status process) '(exit signal))
    (let ((said (with-current-buffer (process-buffer process) (string-trim (buffer-string)))))
      (kill-buffer (process-buffer process))
      (unless (and (eq (process-status process) 'exit) (eq (process-exit-status process) 0))
        (zettel-after-start--failed "the next start could not be prepared, so it will be slow"
                                    (format "status %s: %s" (process-exit-status process) said))))))

(defun zettel-after-start--prepare ()
  "Have a child Emacs prepare the next start, below the editor's own priority."
  (make-process
   :name "zettel-prepare" :buffer (generate-new-buffer " *zettel-prepare*")
   :command (list "nice" "-n" "10" (expand-file-name invocation-name invocation-directory)
                  "--init-directory" (zettel-home "emacs") "--batch"
                  "--load" (expand-file-name "emacs/early-init.el" zettel-init-checkout)
                  "--load" (expand-file-name "emacs/zettel-prepare.el" zettel-init-checkout)
                  "--eval" "(zettel-prepare-command)")
   :connection-type 'pipe :noquery t :sentinel #'zettel-after-start--prepared))

(defun zettel-after-start ()
  "Do what this start left over."
  (when zettel-prepared--problem
    (zettel-after-start--failed "what was prepared for this start could not be read" zettel-prepared--problem))
  (cond
   ((not zettel-prepared--index) (zettel-after-start--prepare))
   ;; An Emacs built without native compilation runs bytecode for good.
   ((native-comp-available-p) (zettel-after-start--next (reverse zettel-prepared--bytecode)))))

(provide 'zettel-after-start)

;;; zettel-after-start.el ends here
