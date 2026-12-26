;;; zettel-after-start.el --- what a start of Zettel Emacs leaves for a pause -*- lexical-binding: t; -*-

;;; Commentary:

;; A start that ran from what was prepared loaded its libraries as bytecode
;; (zettel-prepared.el), and their native code is put in place here, one library
;; at a pause.  A start that found nothing prepared for it has a child Emacs
;; prepare the next one (zettel-prepare.el).
;;
;; THE NATIVE CODE GOES IN AS EMACS PUTS ITS OWN IN, when it has compiled a
;; library in the background: only over a definition that is still the one the
;; library made, and without running the library again.  So a function redefined
;; or removed since stays so, and an advised one keeps its advice.  A library
;; without such a native file is handed to that same background compile, once.

;;; Code:

(require 'log-site)

(defvar comp-deferred-pending-h)
(defvar native-comp-jit-compilation)
(defvar zettel-init-checkout)
(defvar zettel-prepared--bytecode)
(defvar zettel-prepared--index)
(defvar zettel-prepared--load-path)
(defvar zettel-prepared--problem)
(declare-function comp-el-to-eln-filename "comp.c" (filename &optional base-dir))
(declare-function native--compile-async "comp-run" (files &optional recursively load selector))
(declare-function native-elisp-load "comp.c" (filename &optional late-load))
(declare-function zettel-home "home" (&optional path))
(declare-function zettel-prepared-current "zettel-prepared" ())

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

(defun zettel-after-start--expect-native (functions)
  "Have Emacs put native code over each of FUNCTIONS that nothing changed since.
FUNCTIONS are as `zettel-prepared--bytecode' has them.  Emacs compares what a
function is with what this table holds, and with nil for one that is not there,
which a removed function equals.  So a function to be left alone gets a value no
function can be."
  (let ((changed (make-symbol "changed")))
    (pcase-dolist (`(,name . ,definition) functions)
      (puthash name (if (and (byte-code-function-p definition)
                             (eq (symbol-function name) definition))
                        definition
                      changed)
               comp-deferred-pending-h))))

(defun zettel-after-start--defined-once (libraries)
  "Return LIBRARIES, with nil for the definition of a function defined twice.
LIBRARIES are as `zettel-prepared--bytecode' has them.  What the function is now
does not say which of the two definitions it came from, and the native code of
the other one would replace it.  So it keeps its bytecode, whether one library
defines it twice or two do."
  (let ((times (make-hash-table :test #'eq)))
    (pcase-dolist (`(,_ . ,functions) libraries)
      (pcase-dolist (`(,name . ,_) functions)
        (puthash name (1+ (gethash name times 0)) times)))
    (mapcar (pcase-lambda (`(,library . ,functions))
              (cons library (mapcar (pcase-lambda (`(,name . ,definition))
                                      (cons name (and (eql (gethash name times) 1) definition)))
                                    functions)))
            libraries)))

(defun zettel-after-start--go-native (library functions)
  "Put the native code of LIBRARY in place, or have Emacs compile it.
FUNCTIONS are those it defined, as `zettel-prepared--bytecode' has them."
  (when-let* ((source (zettel-after-start--source library)))
    (zettel-after-start--expect-native functions)
    (unless (when-let* ((file (zettel-after-start--native-file library source)))
              (condition-case nil
                  (progn (native-elisp-load file 'late) t)
                ;; Compiled by hand, so without what a late load needs.
                (native-lisp-file-inconsistent nil)))
      (when native-comp-jit-compilation
        (native--compile-async source nil 'late)))))

(defun zettel-after-start--next (libraries)
  "Put the native code of each of LIBRARIES in place, one at a pause.
LIBRARIES are as `zettel-prepared--bytecode' has them."
  (when libraries
    (condition-case err
        (zettel-after-start--go-native (caar libraries) (cdar libraries))
      (error (zettel-after-start--failed (format "the native code of %s did not load" (caar libraries))
                                         (error-message-string err))))
    (run-with-idle-timer (time-add (or (current-idle-time) 0) zettel-after-start-pause-seconds)
                         nil #'zettel-after-start--next (cdr libraries))))

;;;; ---- Preparing the next start ----------------------------------------

(defun zettel-after-start--not-prepared (why)
  "Report that the next start could not be prepared, and WHY."
  (zettel-after-start--failed "the next start could not be prepared, so it will be slow" why))

(defun zettel-after-start--check-prepared ()
  "Report it when a start like this one still could not use what was prepared.
Every start would prepare again otherwise, and none would say so."
  (condition-case err
      ;; Reported with this Emacs's own load path, which the report may load from.
      (unless (let ((load-path zettel-prepared--load-path)) (zettel-prepared-current))
        (zettel-after-start--not-prepared
         "the Emacs that prepared it has another load path, or a file changed since"))
    (error (zettel-after-start--not-prepared (error-message-string err)))))

(defun zettel-after-start--prepared (process _event)
  "Report how PROCESS, which prepared the next start, ended."
  (when (memq (process-status process) '(exit signal))
    (let ((said (with-current-buffer (process-buffer process) (string-trim (buffer-string)))))
      (kill-buffer (process-buffer process))
      (if (and (eq (process-status process) 'exit) (eq (process-exit-status process) 0))
          (zettel-after-start--check-prepared)
        (zettel-after-start--not-prepared (format "status %s: %s" (process-exit-status process) said))))))

(defun zettel-after-start--prepare ()
  "Have a child Emacs prepare the next start, below the editor's own priority."
  (let ((buffer (generate-new-buffer " *zettel-prepare*"))
        ;; The current buffer's may be gone by now, and no process starts there.
        (default-directory zettel-init-checkout))
    (condition-case err
        (make-process
         :name "zettel-prepare" :buffer buffer
         :command (list "nice" "-n" "10" (expand-file-name invocation-name invocation-directory)
                        "--init-directory" (zettel-home "emacs") "--batch"
                        "--load" (expand-file-name "emacs/early-init.el" zettel-init-checkout)
                        "--load" (expand-file-name "emacs/zettel-prepare.el" zettel-init-checkout)
                        "--eval" "(zettel-prepare-command)")
         :connection-type 'pipe :noquery t :sentinel #'zettel-after-start--prepared)
      (error
       (kill-buffer buffer)
       (zettel-after-start--not-prepared (error-message-string err))))))

(defun zettel-after-start ()
  "Do what this start left over."
  (when zettel-prepared--problem
    (zettel-after-start--failed "what was prepared for this start could not be read" zettel-prepared--problem))
  (cond
   ((not zettel-prepared--index) (zettel-after-start--prepare))
   ;; An Emacs built without native compilation runs bytecode for good.
   ((native-comp-available-p)
    (zettel-after-start--next (zettel-after-start--defined-once (reverse zettel-prepared--bytecode)))))
  ;; The bytecode it holds is garbage once the native code is in place.
  (setq zettel-prepared--bytecode nil))

(provide 'zettel-after-start)

;;; zettel-after-start.el ends here
