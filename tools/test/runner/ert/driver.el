;;; driver.el --- Run one chunk of the Zettel ERT suite -*- lexical-binding: t; -*-

;;; Commentary:

;; The test runner (testrun) splits the ERT suite into
;; chunks of test FILES and runs each chunk in its own batch Emacs, one core
;; each.  This is the chunk's entry point:
;;
;;   emacs -batch -Q -l tools/test/runner/ert/driver.el \
;;     --eval '(zettel-workspace-testrun-ert "LISP-DIR" (quote CHUNK))'
;;
;; A third argument, NAMES, narrows the chunk's files to single tests: an
;; alist of a chunk file to the test symbols of that file to run.  A file with
;; no entry runs whole.  Each file's names are checked against that file
;; alone, so a name its file does not define is an error, never a silently
;; empty run, and one file's names never narrow another (2026-11-13: two
;; `-ert FILE=NAMES' flags checked every name against each file).
;;
;; CHUNK is this process's share of the files `src/emacs/lisp/test-zettel.el' loads, in
;; its order, the helpers included (they define tests too).  The driver loads
;; the shared helpers and the chunk's files in that order, exactly as the
;; aggregator would, then runs each file's own tests and prints one line per
;; file:
;;
;;   TESTRUN-ITEM <file> <seconds>
;;
;; which is that file's load time plus its tests' run time, the cost the
;; planner splits the next run by.  It also names the file of every result
;; line printed since the previous file's line, since the files run one at a
;; time: that is how each result is put under its file's own inputs digest
;; (unitout.ParseERT).  As each test starts it prints
;;
;;   TESTRUN-TEST-START <unix seconds> <test>
;;
;; which places the test in its chunk's CPU over time, for its share of it
;; (testtimes.AttributeCPU).
;;
;; NATIVE CODE IS KEPT ACROSS PROCESSES, in the directory
;; ZETTEL_TEST_ELN_CACHE names.  A test that stubs a built-in function
;; (`cl-letf' over `kill-process', say) makes Emacs compile a trampoline for
;; it, 0.24s to 0.34s each time a process does it first and 0.002s once the
;; compiled one is on disk (2026-12-23).  A trampoline depends on the Emacs
;; build and the function's name alone, Emacs keeps each build's in a
;; subdirectory of its own, and it renames each into place whole, so chunks
;; running at once share the directory safely.
;;
;; A CHUNK'S EMACS LOADS NO OTHER NATIVE CODE but what ships beside the Emacs
;; program.  The user's own cache, which their Emacs fills at any time, stands
;; first on the load path of every Emacs that starts.  This file therefore takes
;; it off before it loads anything, and is the first thing loaded by an Emacs
;; that starts from no image; one that starts from an image loads nothing before
;; it runs this file's functions.  The Emacs that compiles a trampoline is a
;; process of Emacs's own, which does read the user's cache.  An image made by an Emacs that had taken a library from there names
;; that file by its place beside the program, where it is not, and no chunk
;; starts from it (2026-12-24, hours after the user's cache got its first
;; copies).
;;
;; A PROFILING RUN (testrun.v1.TestRunRequest.profile) names the unit's
;; profiles directory in ZETTEL_TEST_PROFILE_DIR (testenv.ProfileDir).
;; The driver then samples the chunk's whole life, its loads included, with
;; the elisp CPU profiler, and writes two files there before it exits:
;;
;;   ert.cpu.eprofile   the profile itself (M-x profiler-find-profile)
;;   ert.cpu.top.tsv    the hottest functions, readable without Emacs:
;;                      samples, share of all samples, kind (total or
;;                      self), function
;;
;; A test is "a file's own" by `ert-test-file-name'.  A loaded test of a file
;; that is neither of the chunk nor the helpers would run in NO chunk, or have
;; one file load another's tests, so it is an error.  THE DRIVER IS TOLD ITS OWN
;; FILES ALONE: while it was told every file of the suite, each file's reuse key
;; held all their names, and a test file added or removed ran the whole suite
;; again (15 of the 194 commits from 2026-12-09 to 2026-12-24).
;;
;; Exit status mirrors `ert-run-tests-batch-and-exit': 0 when every result was
;; expected, 1 on any unexpected result, 2 when the run itself broke.

;;; Code:

(defvar native-comp-eln-load-path)

(defun zettel-workspace-testrun-ert--take-native-code-from (&rest dirs)
  "Load native code from DIRS and from beside the Emacs program alone."
  (when (featurep 'native-compile)
    ;; The last entry is always the program's own.
    (setq native-comp-eln-load-path (append dirs (last native-comp-eln-load-path)))))

;; Before the first `require'.
(zettel-workspace-testrun-ert--take-native-code-from)

(require 'ert)

(defun zettel-workspace-testrun-ert--own-p (file test)
  "Whether TEST is defined in FILE (a bare file name)."
  (equal file (and (ert-test-file-name test)
                   (file-name-nondirectory (ert-test-file-name test)))))

(defun zettel-workspace-testrun-ert--own-tests (file &optional names)
  "Selector for the tests defined in FILE (a bare file name).
With NAMES, only those of them."
  `(satisfies ,(lambda (test)
                 (and (zettel-workspace-testrun-ert--own-p file test)
                      (or (null names) (memq (ert-test-name test) names))))))

(defun zettel-workspace-testrun-ert--stamp-start (test)
  "Print the line saying TEST starts now (unitout.StartLine)."
  (message "TESTRUN-TEST-START %.6f %s" (float-time) (ert-test-name test)))

(defconst zettel-workspace-testrun-ert--eln-env "ZETTEL_TEST_ELN_CACHE"
  "The variable naming the directory native code is kept in.")

(defun zettel-workspace-testrun-ert--keep-native-code ()
  "Keep what this Emacs compiles natively in the directory the runner names.
A run that names none, or names it relatively, is broken and signals: it
would compile every trampoline again in every process, or write into the
user's own cache."
  (when (featurep 'native-compile)
    (let ((dir (getenv zettel-workspace-testrun-ert--eln-env)))
      (unless (and dir (file-name-absolute-p dir))
        (error "zettel-workspace-testrun: %s names %S, which is not an absolute directory"
               zettel-workspace-testrun-ert--eln-env dir))
      (make-directory dir t)
      (zettel-workspace-testrun-ert--take-native-code-from (file-name-as-directory dir)))))

(declare-function zettel-workspace-test--adopt-image "test-helpers" ())

(defun zettel-workspace-testrun-ert--load-helpers (dir)
  "Load the shared helpers of DIR, and with them every module.
An Emacs started from the run's image (image.el) holds them already, and makes
them its own instead."
  (if (featurep 'test-helpers)
      (zettel-workspace-test--adopt-image)
    (load (expand-file-name "test-helpers.el" dir) nil t)))

(defconst zettel-workspace-testrun-ert--profile-env "ZETTEL_TEST_PROFILE_DIR"
  "The variable naming a profiling run's directory for this unit.")

(defconst zettel-workspace-testrun-ert--profile-top 80
  "How many functions each kind of `ert.cpu.top.tsv' lists.")

(defun zettel-workspace-testrun-ert--profile-dir ()
  "The profiles directory a profiling run gives this unit, or nil.
An empty value is no profiling run; a relative one is a broken run, which
signals rather than profiling into the working directory."
  (let ((dir (getenv zettel-workspace-testrun-ert--profile-env)))
    (cond ((or (null dir) (string-empty-p dir)) nil)
          ((not (file-name-absolute-p dir))
           (error "zettel-workspace-testrun: %s names %S, which is not absolute"
                  zettel-workspace-testrun-ert--profile-env dir))
          (t dir))))

(defun zettel-workspace-testrun-ert--profile-counts (log)
  "Return (TOTAL . SELF) sample counts per function from profiler LOG.
LOG maps each sampled backtrace (a vector, innermost frame first) to its
samples.  TOTAL counts a function once per backtrace it is anywhere on;
SELF counts only the innermost frame.  Both are hash tables keyed by the
function's printed name."
  (let ((total (make-hash-table :test 'equal))
        (self (make-hash-table :test 'equal)))
    (maphash
     (lambda (backtrace samples)
       (let ((seen nil) (innermost t))
         (seq-doseq (frame backtrace)
           (when frame
             (let ((name (if (symbolp frame) (symbol-name frame) (format "%S" frame))))
               (when innermost
                 (puthash name (+ samples (gethash name self 0)) self)
                 (setq innermost nil))
               (unless (member name seen)
                 (push name seen)
                 (puthash name (+ samples (gethash name total 0)) total)))))))
     log)
    (cons total self)))

(defun zettel-workspace-testrun-ert--profile-top-lines (counts kind all)
  "Return the hottest of COUNTS as `ert.cpu.top.tsv' lines labeled KIND.
ALL is every sample of the profile, which each share is of."
  (let (rows)
    (maphash (lambda (name samples) (push (cons name samples) rows)) counts)
    (setq rows (sort rows (lambda (a b) (> (cdr a) (cdr b)))))
    (mapcar (lambda (row)
              (format "%d\t%.1f%%\t%s\t%s" (cdr row)
                      (if (zerop all) 0.0 (/ (* 100.0 (cdr row)) all))
                      kind (car row)))
            (seq-take rows zettel-workspace-testrun-ert--profile-top))))

(defun zettel-workspace-testrun-ert--profile-write (profile dir)
  "Write PROFILE (`profiler-cpu-profile') and its hottest functions into DIR."
  (let* ((log (profiler-profile-log profile))
         (all 0))
    (maphash (lambda (_ samples) (setq all (+ all samples))) log)
    (profiler-write-profile profile (expand-file-name "ert.cpu.eprofile" dir))
    (let ((counts (zettel-workspace-testrun-ert--profile-counts log)))
      (with-temp-file (expand-file-name "ert.cpu.top.tsv" dir)
        (insert (format "# %d samples\n" all))
        (insert "samples\tshare\tkind\tfunction\n")
        (dolist (line (append (zettel-workspace-testrun-ert--profile-top-lines (car counts) "total" all)
                              (zettel-workspace-testrun-ert--profile-top-lines (cdr counts) "self" all)))
          (insert line "\n"))))))

(defun zettel-workspace-testrun-ert (dir chunk &optional names)
  "Run the ERT test files CHUNK from DIR, in their order.
NAMES is an alist of a CHUNK file to the tests of it to run; a file with
no entry runs whole."
  (or noninteractive
      (user-error "This function is only for use in batch mode"))
  (setq attempt-stack-overflow-recovery nil
        attempt-orderly-shutdown-on-fatal-signal nil)
  (advice-add 'ert-run-test :before #'zettel-workspace-testrun-ert--stamp-start)
  (unwind-protect
      (let ((profile-dir (zettel-workspace-testrun-ert--profile-dir))
            (load-seconds nil)
            (unexpected 0))
        (zettel-workspace-testrun-ert--keep-native-code)
        ;; A profiling run samples everything from here on: the helpers'
        ;; and the chunk's loads, and every test.
        (when profile-dir
          (require 'profiler)
          (profiler-start 'cpu))
        ;; The helpers load first in every chunk, as in the aggregator; they
        ;; are also a roster file, because they define tests of their own.
        (let ((start (float-time)))
          (zettel-workspace-testrun-ert--load-helpers dir)
          (push (cons "test-helpers.el" (- (float-time) start)) load-seconds))
        (dolist (file chunk)
          (unless (equal file "test-helpers.el")
            (let ((start (float-time)))
              (load (expand-file-name file dir) nil t)
              (push (cons file (- (float-time) start)) load-seconds))))
        (dolist (test (ert-select-tests t t))
          (let* ((path (ert-test-file-name test))
                 (file (and path (file-name-nondirectory path))))
            (unless (or (equal file "test-helpers.el") (member file chunk))
              (error "zettel-workspace-testrun: test `%s' is defined in %s, which is not of the chunk %s that loaded it: the run alone loads a file of tests, never another file"
                     (ert-test-name test) (or path "no file") chunk))))
        (dolist (entry names)
          (unless (member (car entry) chunk)
            (error "zettel-workspace-testrun: tests are named for %s, which is not in the chunk %s" (car entry) chunk))
          (dolist (name (cdr entry))
            (unless (and (ert-test-boundp name)
                         (zettel-workspace-testrun-ert--own-p (car entry) (ert-get-test name)))
              (error "zettel-workspace-testrun: %s defines no test `%s'" (car entry) name))))
        (dolist (file chunk)
          (let* ((start (float-time))
                 (stats (ert-run-tests-batch (zettel-workspace-testrun-ert--own-tests file (cdr (assoc file names))))))
            (setq unexpected (+ unexpected (ert-stats-completed-unexpected stats)))
            (message "TESTRUN-ITEM %s %.6f" file
                     (+ (cdr (assoc file load-seconds)) (- (float-time) start)))))
        (when profile-dir
          ;; The log is taken when the profiler stops, so the profile is
          ;; read after the stop, never before (profiler.el
          ;; `profiler-stop').
          (profiler-stop)
          (zettel-workspace-testrun-ert--profile-write (profiler-cpu-profile) profile-dir))
        (kill-emacs (if (zerop unexpected) 0 1)))
    (unwind-protect
        (progn
          (message "Error running tests")
          (backtrace))
      (kill-emacs 2))))

(defun zettel-workspace-testrun-ert-list (dir files)
  "Print the tests each of FILES in DIR defines, running none.
A rerun's existence check (testrun's suites.Lister.ERTNames): the shared
helpers load first and then each of FILES, as a chunk loads them, and each
test a file defines prints one line,

  TESTRUN-NAME <file> <test>

Exit status is 0 once every file loaded, 2 when one could not."
  (or noninteractive
      (user-error "This function is only for use in batch mode"))
  (condition-case err
      (progn
        (zettel-workspace-testrun-ert--keep-native-code)
        (zettel-workspace-testrun-ert--load-helpers dir)
        (dolist (file files)
          (unless (equal file "test-helpers.el")
            (load (expand-file-name file dir) nil t)))
        (dolist (test (ert-select-tests t t))
          (let* ((path (ert-test-file-name test))
                 (file (and path (file-name-nondirectory path))))
            (when (member file files)
              (princ (format "TESTRUN-NAME %s %s\n" file (ert-test-name test))))))
        (kill-emacs 0))
    (error
     (message "zettel-workspace-testrun: listing %s failed: %S" files err)
     (kill-emacs 2))))

(provide 'zettel-workspace-testrun-ert)

;;; driver.el ends here
