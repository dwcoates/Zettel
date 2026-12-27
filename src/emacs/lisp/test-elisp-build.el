;;; test-elisp-build.el --- ERT tests for elisp-build.el -*- lexical-binding: t; -*-

;;; Commentary:

;; Run with:
;;   zettel test run -ert src/emacs/lisp/test-elisp-build.el
;;
;; The pushed reload is driven with its external boundaries (the `load', the
;; compile's child) and the heartbeat assertion stubbed, against a module root
;; built in a temp dir.  The cache it reads is test-elisp-cache.el's.

;;; Code:

(require 'ert)
(require 'cl-lib)

(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

(defmacro zettel-workspace-test-eb--with-root (var &rest body)
  "Bind VAR to a fresh temp module root for BODY, deleted afterwards."
  (declare (indent 1))
  `(zettel-workspace-test--with-temp-dir ,var "zettel-workspace-eb-root"
     (zettel-workspace-test--write-layout ,var)
     ;; An Emacs loaded from this root, so a reload of it moves nothing.
     (let ((zettel-workspace--elisp-lisp-dir (concat ,var "src/emacs/lisp/")))
       ,@body)))

(defun zettel-workspace-test-eb--write-root (root modules &optional absent)
  "Write a module root at ROOT: loader.el naming MODULES, and their sources.
Every module in ABSENT is named by loader.el but gets no file.  The root
also gets the three files every compile of it needs."
  (zettel-workspace-test--write-bytes
   (expand-file-name "src/emacs/lisp/loader.el" root)
   (concat ";;; loader.el\n"
           (mapconcat (lambda (m) (format "(zettel-workspace--load-module \"%s\")\n" m))
                      modules "")))
  (dolist (m modules)
    (unless (member m absent)
      (zettel-workspace-test--write-bytes
       (expand-file-name (format "src/emacs/lisp/%s.el" m) root)
       (format ";;; %s.el\n" m))))
  (dolist (m '("home" "checkout-layout" "elisp-cache"))
    (zettel-workspace-test--write-bytes
     (expand-file-name (format "src/emacs/lisp/%s.el" m) root) (format ";;; %s.el\n" m))))

;;;; ---- Harness for the logger and the reload's boundaries ----

(defvar zettel-workspace-test-eb--logs nil
  "Log records captured by the harness, newest first: (LEVEL . TEXT).")

(defvar zettel-workspace-test-eb--messages nil
  "Echo-area messages captured by the harness, newest first.")

(defvar zettel-workspace-test-eb--loaded nil
  "Files the stubbed load boundary was asked to load, newest first.")

(defvar zettel-workspace-test-eb--heartbeat nil
  "What the stubbed heartbeat assertion answers.")

(defvar zettel-workspace-test-eb--heartbeat-ran nil
  "Non-nil once the stubbed heartbeat assertion ran.")

(defvar zettel-workspace-test-eb--timers nil
  "`run-at-time' calls captured by the harness, newest first: (SECS FN ARGS).")

(defvar zettel-workspace-test-eb--failing-loads nil
  "Base names whose load the stubbed boundary fails.")

(defun zettel-workspace-test-eb--logged-p (level substring)
  "Return non-nil when a LEVEL record containing SUBSTRING was captured."
  (and (seq-some (lambda (entry)
                   (and (eq (car entry) level) (string-search substring (cdr entry))))
                 zettel-workspace-test-eb--logs)
       t))

(defvar zettel-workspace-test-eb--compiles nil
  "The root of every compile the finish asked for, newest first.")

(defvar zettel-workspace-test-eb--idle-timers nil
  "`run-with-idle-timer' calls captured by the harness, newest first: (SECS FN ARGS).")

(defvar zettel-workspace-test-eb--children nil
  "Every child the reload started, newest first: (DIR COMMAND CALLBACK).")

(defconst zettel-workspace-test-eb--real-compile-loaded
  (symbol-function 'zettel-workspace-elisp-compile-loaded)
  "The real asker for the compile of what runs from source.")

(defvar zettel-workspace-test-eb--reported nil
  "Every editor latency the reload reported, newest first, as (KIND SECONDS).")

(defconst zettel-workspace-test-eb--real-undefined-functions
  (symbol-function 'zettel-workspace--elisp-undefined-functions)
  "The real collector of Zettel functions no loaded file defines.")

(defvar zettel-workspace-test-eb--retirable []
  "The symbols a case lets the retirement reach.
The retirement walks the whole obarray of the batch Emacs, so every case
confines it to the symbols the case itself defines: the real collector
still decides, and its answer is narrowed to these, so no other definition
of the batch Emacs is ever retired.  A VECTOR, never a list: the retirement
clears every list variable holding a retired symbol, this one included.")

(defun zettel-workspace-test-eb--confined-undefined-functions ()
  "Answer the real collector's functions that are
`zettel-workspace-test-eb--retirable'.
A case that lets none be retired is answered nil without asking the
collector, whose walk of the whole obarray was 69% of this file's CPU
\(2026-12-23)."
  (unless (seq-empty-p zettel-workspace-test-eb--retirable)
    (seq-filter (lambda (symbol) (seq-contains-p zettel-workspace-test-eb--retirable symbol #'eq))
                (funcall zettel-workspace-test-eb--real-undefined-functions))))

(defmacro zettel-workspace-test-eb--with-retirable (symbols &rest body)
  "Run BODY with the retirement confined to SYMBOLS, each unbound afterwards."
  (declare (indent 1))
  `(let ((zettel-workspace-test-eb--retirable (vconcat ,symbols)))
     (unwind-protect
         (cl-letf (((symbol-function 'zettel-workspace--elisp-undefined-functions)
                    #'zettel-workspace-test-eb--confined-undefined-functions))
           ,@body)
       (seq-do #'fmakunbound zettel-workspace-test-eb--retirable))))

(defmacro zettel-workspace-test-eb--with-harness (&rest body)
  "Run BODY with the logger, `message', the load and the assertion stubbed.
The retirement is confined to `zettel-workspace-test-eb--retirable', empty
unless
a case binds it."
  (declare (indent 0))
  `(let ((zettel-workspace-test-eb--logs nil)
         (zettel-workspace-test-eb--messages nil)
         (zettel-workspace-test-eb--loaded nil)
         (zettel-workspace-test-eb--heartbeat '(:armed (a) :rearmed nil :failed nil :unavailable nil))
         (zettel-workspace-test-eb--heartbeat-ran nil)
         (zettel-workspace-test-eb--timers nil)
         (zettel-workspace-test-eb--failing-loads nil)
         (zettel-workspace-test-eb--reported nil)
         (zettel-workspace-test-eb--compiles nil)
         (zettel-workspace-test-eb--idle-timers nil)
         (zettel-workspace-test-eb--children nil)
         (zettel-workspace--elisp-reload nil)
         (zettel-workspace--elisp-reloads-waiting nil)
         (zettel-workspace--elisp-loaded-artifacts nil)
         (zettel-workspace--elisp-module-builds zettel-workspace--elisp-module-builds)
         (zettel-workspace--elisp-dropped-modules nil)
         (zettel-workspace--timers nil)
         (zettel-workspace--keyed-timers nil)
         ;; No case reads the host's own cache.
         (process-environment (cons "ZETTEL_HOME=/nowhere/zettel" process-environment)))
     (cl-letf (((symbol-function 'zettel-workspace--elisp-undefined-functions)
                #'zettel-workspace-test-eb--confined-undefined-functions)
               ((symbol-function 'zettel-workspace-elisp-compile-loaded)
                (lambda (root) (push root zettel-workspace-test-eb--compiles)))
               ((symbol-function 'zettel-workspace--async-command)
                (lambda (_label dir command callback &optional _input)
                  (push (list dir command callback) zettel-workspace-test-eb--children)
                  'child))
               ((symbol-function 'run-with-idle-timer)
                (lambda (secs _repeat fn &rest args)
                  (push (list secs fn args) zettel-workspace-test-eb--idle-timers)
                  (timer-create)))
               ((symbol-function 'zettel-workspace-latency-report-editor)
                (lambda (kind seconds) (push (list kind seconds) zettel-workspace-test-eb--reported)))
               ((symbol-function 'zettel-workspace--emit-log)
                (lambda (_ws fmt &rest args)
                  (push (cons :log (zettel-workspace-log-site-render fmt args)) zettel-workspace-test-eb--logs)))
               ((symbol-function 'zettel-workspace--emit-info)
                (lambda (_ws fmt &rest args)
                  (push (cons :info (zettel-workspace-log-site-render fmt args)) zettel-workspace-test-eb--logs)))
               ((symbol-function 'zettel-workspace--emit-warn)
                (lambda (_ws fmt &rest args)
                  (push (cons :warn (zettel-workspace-log-site-render fmt args)) zettel-workspace-test-eb--logs)))
               ((symbol-function 'zettel-workspace--emit-error)
                (lambda (_ws fmt &rest args)
                  (push (cons :error (zettel-workspace-log-site-render fmt args)) zettel-workspace-test-eb--logs)))
               ((symbol-function 'message)
                (lambda (fmt &rest args)
                  (push (apply #'format fmt args) zettel-workspace-test-eb--messages)))
               ((symbol-function 'run-at-time)
                (lambda (secs _repeat fn &rest args)
                  (push (list secs fn args) zettel-workspace-test-eb--timers)
                  (timer-create)))
               ((symbol-function 'zettel-workspace--elisp-reload-load-file)
                (lambda (file)
                  (push file zettel-workspace-test-eb--loaded)
                  (when (member (file-name-base file) zettel-workspace-test-eb--failing-loads)
                    (error "Boom in %s" (file-name-base file)))))
               ((symbol-function 'zettel-workspace--assert-heartbeat-armed)
                (lambda ()
                  (setq zettel-workspace-test-eb--heartbeat-ran t)
                  zettel-workspace-test-eb--heartbeat)))
       ,@body)))

;;;; ---- The current build ----

(ert-deftest zettel-workspace-test-eb-current-build-is-the-recorded-modules-build ()
  "The running Emacs's build is the build of what loader.el recorded."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (setq zettel-workspace--elisp-module-builds '(("core" . "aa") ("status" . "bb")))
    ;; Act / Assert
    (should (equal (zettel-workspace-elisp-build)
                   (zettel-workspace-elisp-build-of '(("core" . "aa") ("status" . "bb")))))))

(ert-deftest zettel-workspace-test-eb-current-build-refuses-an-empty-record ()
  "No recorded module is a loud failure, never an empty build."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (setq zettel-workspace--elisp-module-builds nil)
    ;; Act / Assert
    (should-error (zettel-workspace-elisp-build))))

(ert-deftest zettel-workspace-test-eb-harness-records-the-loaded-module-set ()
  "The batch load of loader.el recorded one entry per module source, log-site
first.
loader.el loads log-site.el as its first module: every later source's log
calls are log-site macros."
  ;; Arrange / Act / Assert
  (should (equal (caar zettel-workspace--elisp-module-builds) "log-site")))

;;;; ---- loader.el's module list ----

(ert-deftest zettel-workspace-test-eb-config-modules-match-the-real-loader ()
  "The reader finds exactly the modules the batch load of loader.el recorded."
  ;; Arrange
  (let ((config (expand-file-name "loader.el" zettel-workspace-test--module-dir)))
    ;; Act / Assert
    (should (equal (zettel-workspace--elisp-config-modules config)
                   (mapcar #'car zettel-workspace--elisp-module-builds)))))

;;;; ---- The pushed reload: the root check ----

(ert-deftest zettel-workspace-test-eb-reload-refused-on-a-root-mismatch ()
  "A reload naming another checkout is refused at ERROR with both roots."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((zettel-workspace--frontend-root "/ours/zettel/"))
      ;; Act
      (zettel-workspace-elisp-reload-handle '(:module-root "/theirs/zettel" :build "b1"))
      ;; Assert
      (should (zettel-workspace-test-eb--logged-p
               :error "reload-refused reason=root-mismatch pushed-root=\"/theirs/zettel/\" running-root=\"/ours/zettel/\"")))))

(ert-deftest zettel-workspace-test-eb-reload-refusal-tells-the-user ()
  "A refused reload is a user-visible message naming both roots."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((zettel-workspace--frontend-root "/ours/zettel/"))
      ;; Act
      (zettel-workspace-elisp-reload-handle '(:module-root "/theirs/zettel" :build "b1"))
      ;; Assert
      (should (equal zettel-workspace-test-eb--messages
                     '("zettel: elisp reload REFUSED -- the deploy is for /theirs/zettel/, this Emacs runs /ours/zettel/"))))))

(ert-deftest zettel-workspace-test-eb-reload-refusal-loads-nothing ()
  "A refused reload schedules nothing and loads nothing."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((zettel-workspace--frontend-root "/ours/zettel/"))
      ;; Act
      (zettel-workspace-elisp-reload-handle '(:module-root "/theirs/zettel" :build "b1"))
      ;; Assert
      (should (equal (list zettel-workspace-test-eb--timers zettel-workspace-test-eb--loaded)
                     '(nil nil))))))

(ert-deftest zettel-workspace-test-eb-reload-root-compared-as-directory-names ()
  "The same root spelled without its trailing slash is still this Emacs's."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((zettel-workspace--frontend-root "/ours/zettel/"))
      ;; Act / Assert
      (should (zettel-workspace-elisp-reload-handle
               '(:module-root "/ours/zettel" :build "b1"))))))

;;;; ---- The pushed reload: its steps ----
;;
;; These cases drive a whole reload: a push, the timers it schedules and the
;; child it starts, over a checkout and a cache of their own.  The child is
;; played by `zettel-workspace-test-eb--compile', which writes what it writes.

(defmacro zettel-workspace-test-eb--with-checkout (names modules &rest body)
  "Run BODY in the harness on a checkout of MODULES this Emacs runs.
NAMES is (ROOT BUILD): the variables bound to the checkout's root and its
elisp build.  The cache is empty."
  (declare (indent 2))
  `(zettel-workspace-test-eb--with-harness
     (zettel-workspace-test-eb--with-root ,(car names)
       (zettel-workspace-test--with-temp-dir home "zettel-workspace-eb-home"
         (zettel-workspace-test-eb--write-root ,(car names) ,modules)
         (let* ((process-environment (cons (concat "ZETTEL_HOME=" home) process-environment))
                (zettel-workspace--frontend-root ,(car names))
                (,(cadr names) (zettel-workspace-elisp-build-of
                                (zettel-workspace-elisp-build-entries ,(car names) ,modules))))
           (ignore ,(cadr names))
           ,@body)))))

(defun zettel-workspace-test-eb--compile (root &optional failing)
  "Compile ROOT into the cache as the child does; return what it prints.
Each module's compiled code records its own load.  A module of FAILING did
not compile."
  (let* ((named (zettel-workspace--elisp-config-modules (zettel-workspace--elisp-loader-file root)))
         (entries (zettel-workspace-elisp-build-entries root named))
         (build (zettel-workspace-elisp-build-of entries))
         (manifest (zettel-elisp-cache--manifest-file (zettel-elisp-cache-environment root) build))
         (modules nil))
    (dolist (module named)
      (let* ((sha (cdr (assoc module entries)))
             (bytes (format "(push '(compiled %S) zettel-workspace-test-eb--loaded)\n" module))
             (artifact (secure-hash 'sha256 bytes)))
        (zettel-elisp-cache--write (zettel-elisp-cache-file 'artifacts artifact) bytes)
        (push (append (list :module module)
                      (cond ((null sha) '(:absent t))
                            ((member module failing) (list :sha sha :error "it says so"))
                            (t (list :sha sha :artifact artifact))))
              modules)))
    (zettel-elisp-cache--write
     manifest (prin1-to-string (list :emacs (zettel-elisp-cache-emacs) :modules (nreverse modules))))
    (format "%S\n" (list :build build :manifest manifest :compiled (- (length entries) (length failing))
                                :reused 0 :failed (length failing)))))

(defun zettel-workspace-test-eb--loads ()
  "Return what was loaded, in order: (compiled MODULE) or (source MODULE) each."
  (mapcar (lambda (load) (if (stringp load) (list 'source (file-name-base load)) load))
          (reverse zettel-workspace-test-eb--loaded)))

(defun zettel-workspace-test-eb--fire ()
  "Run the oldest step a reload scheduled; return non-nil when there was one.
The bound on the child is no step."
  (when-let ((timer (car (last (seq-filter (lambda (timer) (< (car timer) 1))
                                           zettel-workspace-test-eb--timers)))))
    (setq zettel-workspace-test-eb--timers (delq timer zettel-workspace-test-eb--timers))
    (apply (nth 1 timer) (nth 2 timer))
    t))

(defun zettel-workspace-test-eb--settle ()
  "Run every step the reload schedules, until none is left."
  (while (zettel-workspace-test-eb--fire)))

(defun zettel-workspace-test-eb--push (root build done)
  "Push a reload of ROOT's BUILD; its success goes onto DONE's car."
  (zettel-workspace-elisp-reload-handle (list :module-root root :build build)
                                  (lambda (ok) (push ok (car done)))))

(defun zettel-workspace-test-eb--child-ends (ok output)
  "End the child the reload started, with OK and OUTPUT, and what follows."
  (funcall (nth 2 (pop zettel-workspace-test-eb--children)) ok output)
  (zettel-workspace-test-eb--settle))

(ert-deftest zettel-workspace-test-eb-reload-is-scheduled-out-of-the-filter ()
  "A reload for this root begins from a zero-delay timer, never in the filter."
  (zettel-workspace-test-eb--with-checkout (root build) '("core")
    (zettel-workspace-test-eb--push root build (list nil))
    (should (equal (mapcar #'car zettel-workspace-test-eb--timers) '(0)))
    (should-not zettel-workspace-test-eb--loaded)))

(ert-deftest zettel-workspace-test-eb-reload-of-a-cached-build-loads-its-compiled-code ()
  "A build the cache holds whole loads compiled, with no child, and succeeds."
  (zettel-workspace-test-eb--with-checkout (root build) '("core" "status")
    (let ((done (list nil)))
      (zettel-workspace-test-eb--compile root)
      (zettel-workspace-test-eb--push root build done)
      (zettel-workspace-test-eb--settle)
      (should (equal (list (zettel-workspace-test-eb--loads) zettel-workspace-test-eb--children (car done))
                     '(((compiled "core") (compiled "status")) nil (t)))))))

(ert-deftest zettel-workspace-test-eb-reload-records-what-runs-compiled ()
  "After the reload the module builds and the loaded artifacts name every module."
  (zettel-workspace-test-eb--with-checkout (root build) '("core" "status")
    (zettel-workspace-test-eb--compile root)
    (zettel-workspace-test-eb--push root build (list nil))
    (zettel-workspace-test-eb--settle)
    (should (equal (list (zettel-workspace-elisp-build) (mapcar #'car zettel-workspace--elisp-loaded-artifacts))
                   (list build '("core" "status"))))))

(ert-deftest zettel-workspace-test-eb-reload-reads-in-slices-and-loads-in-one-piece ()
  "Reading yields between modules and defines nothing; one step loads them all."
  (zettel-workspace-test-eb--with-checkout (root build) '("core" "status" "autosave")
    (let ((zettel-workspace--elisp-read-slice-seconds 0)
          (loaded-after-step nil))
      (zettel-workspace-test-eb--compile root)
      (zettel-workspace-test-eb--push root build (list nil))
      (while (zettel-workspace-test-eb--fire)
        (push (length zettel-workspace-test-eb--loaded) loaded-after-step))
      ;; Prepare, three slices, commit.
      (should (equal (nreverse loaded-after-step) '(0 0 0 0 3))))))

(ert-deftest zettel-workspace-test-eb-reload-of-an-uncached-build-asks-a-child ()
  "A build the cache lacks is compiled by a child, and nothing loads meanwhile."
  (zettel-workspace-test-eb--with-checkout (root build) '("core")
    (zettel-workspace-test-eb--push root build (list nil))
    (zettel-workspace-test-eb--settle)
    (should (equal (mapcar #'butlast zettel-workspace-test-eb--children)
                   (list (list root (zettel-elisp-cache-command root)))))
    (should-not zettel-workspace-test-eb--loaded)))

(ert-deftest zettel-workspace-test-eb-reload-loads-what-the-child-compiled ()
  "Once the child ends, its compiled modules load, and it is recorded at INFO."
  (zettel-workspace-test-eb--with-checkout (root build) '("core" "status")
    (let ((done (list nil)))
      (zettel-workspace-test-eb--push root build done)
      (zettel-workspace-test-eb--settle)
      (zettel-workspace-test-eb--child-ends t (zettel-workspace-test-eb--compile root))
      (should (equal (list (zettel-workspace-test-eb--loads) (car done))
                     '(((compiled "core") (compiled "status")) (t))))
      (should (zettel-workspace-test-eb--logged-p :info "compiled=2 reused=0 failed=0 wall-ms=")))))

(ert-deftest zettel-workspace-test-eb-reload-bounds-the-child ()
  "The child has a time limit, which its end takes away."
  (zettel-workspace-test-eb--with-checkout (root build) '("core")
    (zettel-workspace-test-eb--push root build (list nil))
    (zettel-workspace-test-eb--settle)
    (should (equal zettel-workspace-test-eb--timers
                   `((,zettel-workspace--elisp-compile-seconds zettel-workspace--elisp-compile-overran (child)))))
    (let ((cancelled 0))
      (cl-letf (((symbol-function 'cancel-timer) (lambda (_timer) (setq cancelled (1+ cancelled)))))
        (zettel-workspace-test-eb--child-ends t (zettel-workspace-test-eb--compile root)))
      (should (= 1 cancelled)))))

(ert-deftest zettel-workspace-test-eb-reload-ends-a-child-past-its-time ()
  "A child past its bound is told to end, at ERROR, and given a while to."
  (zettel-workspace-test-eb--with-harness
    (let ((told nil))
      (cl-letf (((symbol-function 'zettel-workspace--signal-process) (lambda (&rest args) (push args told))))
        (zettel-workspace--elisp-compile-overran 'child))
      (should (equal told '((child SIGTERM))))
      (should (equal zettel-workspace-test-eb--timers
                     `((,zettel-workspace--elisp-compile-end-seconds zettel-workspace--elisp-compile-kill (child)))))
      (should (zettel-workspace-test-eb--logged-p :error "compile-overran bound-seconds=")))))

(ert-deftest zettel-workspace-test-eb-reload-kills-only-a-child-that-does-not-end ()
  "A child still there after its while is killed, at ERROR; one that ended is not."
  (dolist (live '(t nil))
    (ert-info ((format "live=%s" live))
      (zettel-workspace-test-eb--with-harness
        (let ((killed nil))
          (cl-letf (((symbol-function 'process-live-p) (lambda (_process) live))
                    ((symbol-function 'delete-process) (lambda (process) (push process killed))))
            (zettel-workspace--elisp-compile-kill 'child))
          (should (equal (list killed (zettel-workspace-test-eb--logged-p :error "compile-killed"))
                         (list (and live '(child)) live))))))))

(ert-deftest zettel-workspace-test-eb-reload-whose-child-does-not-start-loads-the-sources ()
  "A child that cannot be started is a failed compile: an ERROR, and the sources."
  (zettel-workspace-test-eb--with-checkout (root build) '("core")
    (let ((done (list nil)))
      (cl-letf (((symbol-function 'zettel-workspace--async-command)
                 (lambda (&rest _) (signal 'file-missing '("Doing vfork" "No such file or directory")))))
        (zettel-workspace-test-eb--push root build done)
        (zettel-workspace-test-eb--settle))
      (should (equal (list (zettel-workspace-test-eb--loads) (car done) zettel-workspace-test-eb--timers)
                     '(((source "core")) (t) nil)))
      (should (zettel-workspace-test-eb--logged-p :error "output=\"the compile did not start: Doing vfork")))))

(ert-deftest zettel-workspace-test-eb-reload-records-what-the-compiler-said ()
  "What a compile printed is a WARNING, though every module compiled."
  (zettel-workspace-test-eb--with-checkout (root build) '("core")
    (zettel-workspace-test-eb--push root build (list nil))
    (zettel-workspace-test-eb--settle)
    (zettel-workspace-test-eb--child-ends
     t (concat "=== lisp/core.el\ncore.el: Warning: odd\n" (zettel-workspace-test-eb--compile root)))
    (should (zettel-workspace-test-eb--logged-p :warn "compile-said module=core build="))
    (should (zettel-workspace-test-eb--logged-p :warn "said=\"core.el: Warning: odd\""))))

(ert-deftest zettel-workspace-test-eb-reload-with-a-silent-compiler-warns-of-nothing ()
  "A compile that printed only its answer is no WARNING."
  (zettel-workspace-test-eb--with-checkout (root build) '("core")
    (zettel-workspace-test-eb--push root build (list nil))
    (zettel-workspace-test-eb--settle)
    (zettel-workspace-test-eb--child-ends t (zettel-workspace-test-eb--compile root))
    (should-not (zettel-workspace-test-eb--logged-p :warn ""))))

(ert-deftest zettel-workspace-test-eb-reload-takes-its-modules-from-the-compile ()
  "A loader.el gone since the compile changes nothing: the manifest names the modules."
  (zettel-workspace-test-eb--with-checkout (root build) '("core" "status")
    (let ((done (list nil)))
      (zettel-workspace-test-eb--push root build done)
      (zettel-workspace-test-eb--settle)
      (let ((output (zettel-workspace-test-eb--compile root)))
        (delete-file (expand-file-name "src/emacs/lisp/loader.el" root))
        (zettel-workspace-test-eb--child-ends t output))
      (should (equal (list (zettel-workspace-test-eb--loads) (car done))
                     '(((compiled "core") (compiled "status")) (t)))))))

(ert-deftest zettel-workspace-test-eb-reload-of-a-checkout-that-moved-on-loads-nothing ()
  "Another build than the pushed one never loads, compiled or from source."
  (dolist (compiled '(t nil))
    (ert-info ((format "compiled=%s" compiled))
      (zettel-workspace-test-eb--with-checkout (root build) '("core")
        (let ((done (list nil))
              (before zettel-workspace--elisp-module-builds))
          (zettel-workspace-test-eb--push root build done)
          (zettel-workspace-test-eb--settle)
          (zettel-workspace-test--write-bytes (expand-file-name "src/emacs/lisp/core.el" root) ";; the next deploy's\n")
          (if compiled
              (zettel-workspace-test-eb--child-ends t (zettel-workspace-test-eb--compile root))
            (zettel-workspace-test-eb--child-ends nil "died"))
          (should (equal (list zettel-workspace-test-eb--loaded (car done)) '(nil (nil))))
          (should (eq before zettel-workspace--elisp-module-builds))
          (should (zettel-workspace-test-eb--logged-p :error (format "reload-moved-on pushed=%S" build))))))))

(ert-deftest zettel-workspace-test-eb-reload-hashes-a-source-as-it-loads-it ()
  "A module that did not compile is hashed at its load, so a late edit is seen."
  (zettel-workspace-test-eb--with-checkout (root build) '("core" "status")
    (let ((done (list nil)))
      (zettel-workspace-test-eb--push root build done)
      (zettel-workspace-test-eb--settle)
      ;; The child's end schedules the read; the edit lands before the load.
      (funcall (nth 2 (pop zettel-workspace-test-eb--children)) t (zettel-workspace-test-eb--compile root '("status")))
      (zettel-workspace-test--write-bytes (expand-file-name "src/emacs/lisp/status.el" root) ";; edited\n")
      (zettel-workspace-test-eb--settle)
      (should (equal (list zettel-workspace-test-eb--loaded (car done)) '(nil (nil)))))))

(ert-deftest zettel-workspace-test-eb-reload-whose-child-fails-loads-the-sources ()
  "A child that fails, or answers nonsense, is an ERROR; the build still loads."
  (dolist (end '((nil . "No space left") (t . "not an answer")))
    (ert-info ((cdr end))
      (zettel-workspace-test-eb--with-checkout (root build) '("core" "status")
        (let ((done (list nil)))
          (zettel-workspace-test-eb--push root build done)
          (zettel-workspace-test-eb--settle)
          (zettel-workspace-test-eb--child-ends (car end) (cdr end))
          (should (equal (list (zettel-workspace-test-eb--loads) (car done))
                         '(((source "core") (source "status")) (t))))
          (should (zettel-workspace-test-eb--logged-p :error (format "output=%S" (cdr end))))
          (should (string-prefix-p "zettel: the elisp could not be compiled"
                                   (car (last zettel-workspace-test-eb--messages)))))))))

(ert-deftest zettel-workspace-test-eb-reload-loads-a-module-that-did-not-compile-from-source ()
  "A module that did not compile is an ERROR naming it, and loads from source."
  (zettel-workspace-test-eb--with-checkout (root build) '("core" "status")
    (let ((done (list nil)))
      (zettel-workspace-test-eb--push root build done)
      (zettel-workspace-test-eb--settle)
      (zettel-workspace-test-eb--child-ends
       t (concat "=== lisp/status.el\nit says so\n" (zettel-workspace-test-eb--compile root '("status"))))
      (should (equal (list (zettel-workspace-test-eb--loads) (car done) (mapcar #'car zettel-workspace--elisp-loaded-artifacts))
                     '(((compiled "core") (source "status")) (t) ("core"))))
      (should (zettel-workspace-test-eb--logged-p :error "module-compile-failed module=status error=\"it says so\""))
      ;; Said once, by the ERROR.
      (should-not (zettel-workspace-test-eb--logged-p :warn ""))
      (should (equal zettel-workspace-test-eb--messages
                     '("zettel: status.el did not compile, so it runs from source"))))))

(ert-deftest zettel-workspace-test-eb-reload-asks-again-for-a-module-that-did-not-compile ()
  "A cached build with a failed module is compiled again, not loaded as it is."
  (zettel-workspace-test-eb--with-checkout (root build) '("core")
    (zettel-workspace-test-eb--compile root '("core"))
    (zettel-workspace-test-eb--push root build (list nil))
    (zettel-workspace-test-eb--settle)
    (should (= 1 (length zettel-workspace-test-eb--children)))))

(ert-deftest zettel-workspace-test-eb-reload-loads-a-damaged-artifacts-module-from-source ()
  "Compiled code that cannot be read is an ERROR, and that module loads from source."
  (zettel-workspace-test-eb--with-checkout (root build) '("core" "status")
    (zettel-workspace-test-eb--compile root)
    (zettel-workspace-test--write-bytes
     (zettel-elisp-cache-file 'artifacts
                              (secure-hash 'sha256 "(push '(compiled \"core\") zettel-workspace-test-eb--loaded)\n"))
     "damaged")
    (zettel-workspace-test-eb--push root build (list nil))
    (zettel-workspace-test-eb--settle)
    (should (equal (zettel-workspace-test-eb--loads) '((source "core") (compiled "status"))))
    (should (zettel-workspace-test-eb--logged-p :error "artifact-unreadable module=core"))))

(ert-deftest zettel-workspace-test-eb-reload-compiled-code-that-signals-is-a-failed-module ()
  "Compiled code that signals as it runs fails its module, which is not recorded as running."
  (zettel-workspace-test-eb--with-checkout (root build) '("core" "status")
    (let ((done (list nil)))
      (zettel-workspace-test-eb--compile root)
      (cl-letf (((symbol-function 'zettel-elisp-cache-forms) (lambda (_artifact) '((error "Boom")))))
        (zettel-workspace-test-eb--push root build done)
        (zettel-workspace-test-eb--settle))
      (should (equal (list (car done) zettel-workspace--elisp-loaded-artifacts) '((nil) nil)))
      (should (zettel-workspace-test-eb--logged-p :error "reload-module-failed module=status")))))

(ert-deftest zettel-workspace-test-eb-reload-unreadable-cache-asks-the-child ()
  "A cache that cannot be asked is an ERROR, and the child compiles."
  (zettel-workspace-test-eb--with-checkout (root build) '("core")
    (delete-file (expand-file-name "src/emacs/lisp/elisp-cache.el" root))
    (zettel-workspace-test-eb--push root build (list nil))
    (zettel-workspace-test-eb--settle)
    (should (zettel-workspace-test-eb--logged-p :error "elisp.elisp-build.cache-unreadable"))
    (should (= 1 (length zettel-workspace-test-eb--children)))))

(ert-deftest zettel-workspace-test-eb-reload-of-an-absent-module-is-a-failure ()
  "A module loader.el names without a file is an ERROR among compiled ones."
  (zettel-workspace-test-eb--with-checkout (root _build) '("core" "ghost")
    (delete-file (expand-file-name "src/emacs/lisp/ghost.el" root))
    (let ((done (list nil)))
      (zettel-workspace-test-eb--compile root)
      (zettel-workspace-test-eb--push
       root (zettel-workspace-elisp-build-of (zettel-workspace-elisp-build-entries root '("core"))) done)
      (zettel-workspace-test-eb--settle)
      ;; A manifest with an absent module is not whole, so the child is asked.
      (zettel-workspace-test-eb--child-ends t (zettel-workspace-test-eb--compile root))
      (should (equal (list (zettel-workspace-test-eb--loads) (car done)) '(((compiled "core")) (nil))))
      (should (zettel-workspace-test-eb--logged-p :error "reload-module-absent module=ghost")))))

(ert-deftest zettel-workspace-test-eb-reload-of-the-running-build-loads-nothing ()
  "A push of the build that already runs compiled loads nothing and succeeds."
  (zettel-workspace-test-eb--with-checkout (root build) '("core" "status")
    (let ((done (list nil)))
      (zettel-workspace-test-eb--compile root)
      (zettel-workspace-test-eb--push root build done)
      (zettel-workspace-test-eb--settle)
      (setq zettel-workspace-test-eb--loaded nil
            zettel-workspace-test-eb--heartbeat-ran nil)
      (zettel-workspace-test-eb--push root build done)
      (zettel-workspace-test-eb--settle)
      (should (equal (list zettel-workspace-test-eb--loaded zettel-workspace-test-eb--heartbeat-ran (car done))
                     '(nil nil (t t))))
      (should (zettel-workspace-test-eb--logged-p :info "reload-unchanged modules=2")))))

(ert-deftest zettel-workspace-test-eb-reload-that-changes-nothing-still-tells-another-build ()
  "Nothing to load for a push whose build the checkout no longer is, is a failure."
  (zettel-workspace-test-eb--with-checkout (root build) '("core")
    (let ((done (list nil)))
      (zettel-workspace-test-eb--compile root)
      (zettel-workspace-test-eb--push root build (list nil))
      (zettel-workspace-test-eb--settle)
      (zettel-workspace-test-eb--push root "another" done)
      (zettel-workspace-test-eb--settle)
      (zettel-workspace-test-eb--child-ends t (zettel-workspace-test-eb--compile root))
      (should (equal (car done) '(nil)))
      (should (zettel-workspace-test-eb--logged-p :error "reload-build-mismatch pushed=\"another\"")))))

(ert-deftest zettel-workspace-test-eb-reload-of-a-changed-comment-loads ()
  "A source that changed without changing its compiled code still loads."
  (zettel-workspace-test-eb--with-checkout (root build) '("core")
    (zettel-workspace-test-eb--compile root)
    (zettel-workspace-test-eb--push root build (list nil))
    (zettel-workspace-test-eb--settle)
    (setq zettel-workspace-test-eb--loaded nil)
    (zettel-workspace-test--write-bytes (expand-file-name "src/emacs/lisp/core.el" root) ";; another comment\n")
    (zettel-workspace-test-eb--compile root)
    (zettel-workspace-test-eb--push
     root (zettel-workspace-elisp-build-of (zettel-workspace-elisp-build-entries root '("core"))) (list nil))
    (zettel-workspace-test-eb--settle)
    (should (equal (zettel-workspace-test-eb--loads) '((compiled "core"))))))

(ert-deftest zettel-workspace-test-eb-a-push-during-a-reload-waits-for-its-end ()
  "A second push starts nothing until the first has ended, then runs."
  (zettel-workspace-test-eb--with-checkout (root build) '("core")
    (let ((first (list nil)) (second (list nil)))
      (zettel-workspace-test-eb--compile root)
      (zettel-workspace-test-eb--push root build first)
      (should (zettel-workspace-test-eb--push root build second))
      (should (= 1 (length zettel-workspace-test-eb--timers)))
      (should (zettel-workspace-test-eb--logged-p :info "reload-waits"))
      (while (not (car first)) (zettel-workspace-test-eb--fire))
      (should-not (car second))
      (zettel-workspace-test-eb--settle)
      (should (equal (list (car second) zettel-workspace--elisp-reload zettel-workspace--elisp-reloads-waiting)
                     '((t) nil nil))))))

(ert-deftest zettel-workspace-test-eb-a-step-that-signals-ends-the-reload ()
  "A signalling step tells the asker it failed, hands on the waiting push, and
the signal propagates."
  (zettel-workspace-test-eb--with-checkout (root build) '("core")
    (let ((first (list nil)) (second (list nil)))
      (zettel-workspace-test-eb--compile root)
      (zettel-workspace-test-eb--push root build first)
      (zettel-workspace-test-eb--push root build second)
      (cl-letf (((symbol-function 'zettel-workspace--elisp-reload-read) (lambda (&rest _) (error "Boom"))))
        (should-error (zettel-workspace-test-eb--fire)))
      (should (equal (car first) '(nil)))
      (zettel-workspace-test-eb--settle)
      (should (equal (car second) '(t))))))

(ert-deftest zettel-workspace-test-eb-an-asker-that-signals-keeps-no-push-waiting ()
  "The waiting push is handed on even when the first's asker signals."
  (zettel-workspace-test-eb--with-checkout (root build) '("core")
    (let ((second (list nil)))
      (zettel-workspace-test-eb--compile root)
      (zettel-workspace-elisp-reload-handle (list :module-root root :build build) (lambda (_ok) (error "Boom")))
      (zettel-workspace-test-eb--push root build second)
      (should-error (zettel-workspace-test-eb--settle))
      (zettel-workspace-test-eb--settle)
      (should (equal (car second) '(t))))))

(ert-deftest zettel-workspace-test-eb-a-step-of-an-ended-reload-does-nothing ()
  "A timer left over from a reload that has ended runs no step."
  (zettel-workspace-test-eb--with-harness
    (let ((ran nil))
      (zettel-workspace--elisp-reload-step '(:build "gone") (lambda (&rest _) (setq ran t)))
      (should-not ran))))

(ert-deftest zettel-workspace-test-eb-compiled-reload-calls-nothing-by-name-between-loads ()
  "Compiled code that breaks every zettel function as it loads stops nothing."
  (zettel-workspace-test-eb--with-harness
    (let ((saved nil) (outcomes nil))
      (unwind-protect
          (setq outcomes
                (zettel-workspace--elisp-load-files
                 `((:module "a" :file "/m/lisp/a.el" :sha "aa" :artifact "x"
                    :forms ((funcall ,(lambda () (setq saved (zettel-workspace-test-eb--break-zettel))))))
                   (:module "b" :file "/m/lisp/b.el" :sha "bb" :artifact "y" :forms ((ignore))))))
        (dolist (entry saved) (fset (car entry) (cdr entry)))
        (dolist (file '("/m/lisp/a.el" "/m/lisp/b.el"))
          (setq load-history (assoc-delete-all file load-history))))
      (should (equal (mapcar (lambda (o) (list (plist-get o :outcome) (plist-get o :artifact))) outcomes)
                     '((loaded "x") (loaded "y")))))))

;;;; ---- What runs from source is compiled ----

(ert-deftest zettel-workspace-test-eb-compile-loaded-waits-until-the-editor-is-idle ()
  "A module that runs from source schedules the compile on an idle timer."
  (zettel-workspace-test-eb--with-harness
    (setq zettel-workspace--elisp-module-builds '(("core" . "aa") ("status" . "bb"))
          zettel-workspace--elisp-loaded-artifacts '(("core" . "x")))
    (should (funcall zettel-workspace-test-eb--real-compile-loaded "/ours/zettel/"))
    (should (equal zettel-workspace-test-eb--idle-timers
                   '((1 zettel-workspace--elisp-compile-loaded-begin ("/ours/zettel/")))))))

(ert-deftest zettel-workspace-test-eb-compile-loaded-does-nothing-when-all-runs-compiled ()
  "With every module compiled nothing is scheduled, and that is recorded."
  (zettel-workspace-test-eb--with-harness
    (setq zettel-workspace--elisp-module-builds '(("core" . "aa"))
          zettel-workspace--elisp-loaded-artifacts '(("core" . "x")))
    (should-not (funcall zettel-workspace-test-eb--real-compile-loaded "/ours/zettel/"))
    (should-not zettel-workspace-test-eb--idle-timers)
    (should (zettel-workspace-test-eb--logged-p :info "runs-compiled modules=1"))))

(ert-deftest zettel-workspace-test-eb-compile-loaded-asks-the-child-though-the-cache-answers ()
  "It asks the child even for a cached build, whose files may be damaged."
  (zettel-workspace-test-eb--with-checkout (root _build) '("core")
    (setq zettel-workspace--elisp-module-builds (zettel-workspace-elisp-build-entries root '("core")))
    (let ((output (zettel-workspace-test-eb--compile root)))
      (zettel-workspace--elisp-compile-loaded-begin root)
      (zettel-workspace-test-eb--settle)
      (should (= 1 (length zettel-workspace-test-eb--children)))
      (zettel-workspace-test-eb--child-ends t output)
      (should (equal (zettel-workspace-test-eb--loads) '((compiled "core")))))))

(ert-deftest zettel-workspace-test-eb-compile-loaded-that-fails-loads-nothing ()
  "When the child fails, what runs from source already is not loaded again."
  (zettel-workspace-test-eb--with-checkout (root _build) '("core")
    (setq zettel-workspace--elisp-module-builds (zettel-workspace-elisp-build-entries root '("core")))
    (zettel-workspace--elisp-compile-loaded-begin root)
    (zettel-workspace-test-eb--settle)
    (zettel-workspace-test-eb--child-ends nil "died")
    (should (equal (list zettel-workspace-test-eb--loaded zettel-workspace--elisp-reload) '(nil nil)))
    (should (zettel-workspace-test-eb--logged-p :error "compile-failed"))))

(ert-deftest zettel-workspace-test-eb-compile-loaded-takes-no-other-build ()
  "A checkout that changed since the start is left to its deploy, which is no ERROR."
  (zettel-workspace-test-eb--with-checkout (root _build) '("core")
    (setq zettel-workspace--elisp-module-builds (zettel-workspace-elisp-build-entries root '("core")))
    (zettel-workspace--elisp-compile-loaded-begin root)
    (zettel-workspace-test-eb--settle)
    (zettel-workspace-test--write-bytes (expand-file-name "src/emacs/lisp/core.el" root) ";; the next deploy's\n")
    (zettel-workspace-test-eb--child-ends t (zettel-workspace-test-eb--compile root))
    (should (equal (list zettel-workspace-test-eb--loaded zettel-workspace--elisp-reload) '(nil nil)))
    (should (zettel-workspace-test-eb--logged-p :info "own-build-gone"))
    (should-not (zettel-workspace-test-eb--logged-p :error ""))))

(ert-deftest zettel-workspace-test-eb-compile-loaded-leaves-a-reload-under-way ()
  "It begins nothing while a reload is under way."
  (zettel-workspace-test-eb--with-harness
    (let ((zettel-workspace--elisp-reload '(:build "b1")))
      (zettel-workspace--elisp-compile-loaded-begin "/ours/zettel/")
      (should (equal (list zettel-workspace-test-eb--timers zettel-workspace--elisp-reload) '(nil (:build "b1")))))))

(ert-deftest zettel-workspace-test-eb-reload-has-its-sources-compiled-only-when-untried ()
  "The finish asks for the compile when none was tried, and not after one."
  (zettel-workspace-test-eb--with-checkout (root build) '("core")
    (zettel-workspace--elisp-reload-run root build nil t)
    (should (equal zettel-workspace-test-eb--compiles (list root)))
    (zettel-workspace--elisp-reload-run root build)
    (should (equal zettel-workspace-test-eb--compiles (list root)))))

(ert-deftest zettel-workspace-test-eb-hot-load-forgets-its-files-compiled-code ()
  "A hot-loaded file no longer runs the compiled code of the build."
  (zettel-workspace-test-eb--with-harness
    (setq zettel-workspace--elisp-loaded-artifacts '(("a" . "x") ("b" . "y")))
    (zettel-workspace-elisp-hot-load '("/m/lisp/a.el"))
    (should (equal zettel-workspace--elisp-loaded-artifacts '(("b" . "y"))))))

;;;; ---- The pushed reload: the load ----

(ert-deftest zettel-workspace-test-eb-reload-loads-the-module-set-in-config-order ()
  "Every module loader.el names is loaded from ROOT, in loader.el's order."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status" "autosave"))
      ;; Act
      (zettel-workspace--elisp-reload-run root "any")
      ;; Assert
      (should (equal (reverse zettel-workspace-test-eb--loaded)
                     (mapcar (lambda (m) (expand-file-name (format "src/emacs/lisp/%s.el" m) root))
                             '("core" "status" "autosave")))))))

(ert-deftest zettel-workspace-test-eb-reload-runs-the-heartbeat-assertion ()
  "The heartbeat assertion runs after the load."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core"))
      ;; Act
      (zettel-workspace--elisp-reload-run root "any")
      ;; Assert
      (should zettel-workspace-test-eb--heartbeat-ran))))

(ert-deftest zettel-workspace-test-eb-reload-reports-its-span-as-an-elisp-reload ()
  "The span of the one piece that loads the build is reported as
`elisp_reload'."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status"))
      ;; Time passes only as a module loads: the stall timing reads the clock too.
      (zettel-workspace-test--with-clock 10.0
        (cl-letf (((symbol-function 'zettel-workspace--elisp-reload-load-file)
                   (lambda (_file)
                     (setq zettel-workspace-test--clock (+ zettel-workspace-test--clock 0.125)))))
          ;; Act
          (zettel-workspace--elisp-reload-run root "any")))
      ;; Assert
      (should (equal zettel-workspace-test-eb--reported '((:elisp-reload 0.25)))))))

(ert-deftest zettel-workspace-test-eb-reload-under-a-clock-set-back-reports-nothing ()
  "A reload whose clock went backwards completes, and its length is not claimed."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core"))
      (zettel-workspace-test--with-clock 10.0
        (cl-letf (((symbol-function 'zettel-workspace--elisp-reload-load-file)
                   (lambda (_file)
                     (setq zettel-workspace-test--clock (- zettel-workspace-test--clock 5.0)))))
          ;; Act
          (zettel-workspace--elisp-reload-run root "any")))
      ;; Assert
      (should-not zettel-workspace-test-eb--reported)
      (should (cl-some (lambda (record)
                         (string-match-p "reload-complete .* held-ms=nil" (cdr record)))
                       zettel-workspace-test-eb--logs)))))

(ert-deftest zettel-workspace-test-eb-reload-of-no-module-reports-nothing ()
  "A reload whose config names no module loads nothing and reports no span."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root nil)
      ;; Act
      (zettel-workspace--elisp-reload-run root "any")
      ;; Assert
      (should-not zettel-workspace-test-eb--reported))))

(ert-deftest zettel-workspace-test-eb-reload-logs-the-heartbeat-counts ()
  "The assertion's armed/rearmed/failed/unavailable counts are logged."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core"))
      (setq zettel-workspace-test-eb--heartbeat '(:armed (a b) :rearmed nil :failed nil :unavailable nil))
      ;; Act
      (zettel-workspace--elisp-reload-run root "any")
      ;; Assert
      (should (zettel-workspace-test-eb--logged-p
               :info "reload-heartbeat armed=2 rearmed=0 failed=0 unavailable=0")))))

(ert-deftest zettel-workspace-test-eb-reload-failed-timers-are-an-error ()
  "A timer the assertion could not re-arm is an ERROR naming it."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core"))
      (setq zettel-workspace-test-eb--heartbeat '(:armed nil :rearmed nil :failed (status) :unavailable nil))
      ;; Act
      (zettel-workspace--elisp-reload-run root "any")
      ;; Assert
      (should (zettel-workspace-test-eb--logged-p :error "reload-heartbeat-failed keys=(status)")))))

(ert-deftest zettel-workspace-test-eb-reload-failed-timers-tell-the-user ()
  "A timer the assertion could not re-arm is a user-visible message."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core"))
      (setq zettel-workspace-test-eb--heartbeat '(:armed nil :rearmed nil :failed (status) :unavailable nil))
      ;; Act
      (zettel-workspace--elisp-reload-run root (zettel-workspace-elisp-build-of
                                          (zettel-workspace-elisp-build-entries root '("core"))))
      ;; Assert
      (should (equal zettel-workspace-test-eb--messages
                     '("zettel: elisp reload left required timers unarmed: status"))))))

(ert-deftest zettel-workspace-test-eb-reload-rearmed-timers-are-named-at-info ()
  "A timer the assertion re-armed is an INFO naming it, not an error."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core"))
      (setq zettel-workspace-test-eb--heartbeat '(:armed nil :rearmed (heartbeat) :failed nil :unavailable nil))
      ;; Act
      (zettel-workspace--elisp-reload-run root "any")
      ;; Assert
      (should (zettel-workspace-test-eb--logged-p :info "reload-heartbeat-rearmed keys=(heartbeat)")))))

(ert-deftest zettel-workspace-test-eb-reload-failing-module-is-an-error ()
  "A module whose load signals is logged at ERROR with its error."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status" "autosave"))
      (setq zettel-workspace-test-eb--failing-loads '("status"))
      ;; Act
      (zettel-workspace--elisp-reload-run root "any")
      ;; Assert
      (should (zettel-workspace-test-eb--logged-p :error "reload-module-failed module=status")))))

(ert-deftest zettel-workspace-test-eb-reload-continues-past-a-failing-module ()
  "The modules after a failing one still load, and the assertion still runs."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status" "autosave"))
      (setq zettel-workspace-test-eb--failing-loads '("status"))
      ;; Act
      (zettel-workspace--elisp-reload-run root "any")
      ;; Assert
      (should (equal (list (mapcar #'file-name-base (reverse zettel-workspace-test-eb--loaded))
                           zettel-workspace-test-eb--heartbeat-ran)
                     '(("core" "status" "autosave") t))))))

(ert-deftest zettel-workspace-test-eb-reload-reports-the-failures-together ()
  "Every failed module is reported in one ERROR and one user-visible line."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status" "autosave"))
      (setq zettel-workspace-test-eb--failing-loads '("core" "autosave"))
      ;; Act
      (zettel-workspace--elisp-reload-run root "any")
      ;; Assert
      (should (zettel-workspace-test-eb--logged-p :error "reload-module-failures count=2"))
      (should (member "zettel: elisp reload: 2 module(s) failed to load: core, autosave"
                      zettel-workspace-test-eb--messages)))))

(ert-deftest zettel-workspace-test-eb-reload-absent-module-is-a-failure ()
  "A module loader.el names without a file is reported and not loaded."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "ghost") '("ghost"))
      ;; Act
      (zettel-workspace--elisp-reload-run root "any")
      ;; Assert
      (should (equal (list (mapcar #'file-name-base zettel-workspace-test-eb--loaded)
                           (zettel-workspace-test-eb--logged-p :error "reload-module-absent module=ghost"))
                     (list '("core") t))))))

(ert-deftest zettel-workspace-test-eb-reload-never-loads-a-test-file ()
  "A `test-' module is refused at ERROR and never loaded."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "test-helpers"))
      ;; Act
      (zettel-workspace--elisp-reload-run root "any")
      ;; Assert
      (should (equal (list (mapcar #'file-name-base zettel-workspace-test-eb--loaded)
                           (zettel-workspace-test-eb--logged-p
                            :error "reload-test-module-refused module=test-helpers"))
                     (list '("core") t))))))

(ert-deftest zettel-workspace-test-eb-reload-unreadable-config-loads-nothing ()
  "A root with no readable loader.el is an ERROR and loads nothing."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange: no loader.el is written.
      ;; Act
      (zettel-workspace--elisp-reload-run root "any")
      ;; Assert
      (should (equal (list zettel-workspace-test-eb--loaded
                           (zettel-workspace-test-eb--logged-p :error "reload-config-unreadable"))
                     '(nil t))))))

(ert-deftest zettel-workspace-test-eb-reload-config-naming-no-module-is-an-error ()
  "A loader.el naming no module is an ERROR, not a silent no-op."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '())
      ;; Act
      (zettel-workspace--elisp-reload-run root "any")
      ;; Assert
      (should (zettel-workspace-test-eb--logged-p :error "reload-config-names-no-module")))))

;;;; ---- The pushed reload: the recorded build ----

(ert-deftest zettel-workspace-test-eb-reload-recomputes-the-recorded-builds ()
  "After the reload the recorded builds are those of the files just loaded."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status"))
      ;; Act
      (zettel-workspace--elisp-reload-run root "any")
      ;; Assert
      (should (equal zettel-workspace--elisp-module-builds
                     (zettel-workspace-elisp-build-entries root '("core" "status")))))))

(ert-deftest zettel-workspace-test-eb-reload-matching-build-is-no-error ()
  "A loaded build equal to the pushed one completes without an ERROR."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status"))
      (let ((build (zettel-workspace-elisp-build-of
                    (zettel-workspace-elisp-build-entries root '("core" "status")))))
        ;; Act
        (zettel-workspace--elisp-reload-run root build)
        ;; Assert
        (should-not (seq-some (lambda (e) (eq (car e) :error)) zettel-workspace-test-eb--logs))))))

(ert-deftest zettel-workspace-test-eb-reload-build-mismatch-is-an-error ()
  "A loaded build other than the pushed one means the files moved: ERROR."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core"))
      ;; Act
      (zettel-workspace--elisp-reload-run root "the-deploy-built-something-else")
      ;; Assert
      (should (zettel-workspace-test-eb--logged-p
               :error "reload-build-mismatch pushed=\"the-deploy-built-something-else\"")))))

;;;; ---- The hard bounce's reload of stale elisp ----

(ert-deftest zettel-workspace-test-eb-reload-if-stale-loads-nothing-when-current ()
  "An Emacs already on ROOT's elisp loads nothing."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status"))
      (let ((zettel-workspace--frontend-root root)
            (zettel-workspace--elisp-module-builds (zettel-workspace-elisp-build-entries root '("core" "status"))))
        ;; Act
        (let ((outcome (zettel-workspace-elisp-reload-if-stale root)))
          ;; Assert
          (should (and (equal outcome "current") (null zettel-workspace-test-eb--loaded))))))))

(ert-deftest zettel-workspace-test-eb-reload-if-stale-loads-the-set-when-stale ()
  "An Emacs on older elisp hot-loads ROOT's whole module set."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status"))
      (let ((zettel-workspace--frontend-root root)
            (zettel-workspace--elisp-module-builds '(("core" . "old") ("status" . "old"))))
        ;; Act
        (let ((outcome (zettel-workspace-elisp-reload-if-stale root)))
          ;; Assert
          (should (and (equal outcome "reloaded") (= (length zettel-workspace-test-eb--loaded) 2))))))))

(ert-deftest zettel-workspace-test-eb-reload-if-stale-reports-a-failed-load ()
  "A module that fails to load makes the outcome failed."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status"))
      (setq zettel-workspace-test-eb--failing-loads '("status"))
      (let ((zettel-workspace--frontend-root root)
            (zettel-workspace--elisp-module-builds '(("core" . "old"))))
        ;; Act
        (let ((outcome (zettel-workspace-elisp-reload-if-stale root)))
          ;; Assert
          (should (equal outcome "failed")))))))

(ert-deftest zettel-workspace-test-eb-reload-if-stale-leaves-another-checkouts-emacs-alone ()
  "An Emacs running another checkout's elisp loads nothing from ROOT."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core"))
      (let ((zettel-workspace--frontend-root "/elsewhere/zettel/")
            (zettel-workspace--elisp-module-builds '(("core" . "old"))))
        ;; Act
        (let ((outcome (zettel-workspace-elisp-reload-if-stale root)))
          ;; Assert
          (should (and (equal outcome "other-root") (null zettel-workspace-test-eb--loaded))))))))

;; The stale-elisp reload's own code is the replaced build's once the reload
;; ran, so it records that the elisp is stale BEFORE the reload and calls
;; nothing of Zettel's by name after it.

(ert-deftest zettel-workspace-test-eb-reload-if-stale-records-stale-before-the-reload ()
  "The stale record is written before the first module loads."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status"))
      (let ((zettel-workspace--frontend-root root)
            (zettel-workspace--elisp-module-builds '(("core" . "old") ("status" . "old")))
            (loads-at-record nil))
        (cl-letf* ((emit-info (symbol-function 'zettel-workspace--emit-info))
                   ((symbol-function 'zettel-workspace--emit-info)
                    (lambda (ws site &rest values)
                      (when (string-prefix-p "elisp.elisp-build.reload-if-stale outcome=stale"
                                             (zettel-workspace-log-site-render site values))
                        (push (length zettel-workspace-test-eb--loaded) loads-at-record))
                      (apply emit-info ws site values))))
          ;; Act
          (zettel-workspace-elisp-reload-if-stale root))
        ;; Assert
        (should (equal loads-at-record '(0)))))))

(ert-deftest zettel-workspace-test-eb-reload-if-stale-calls-nothing-by-name-after-the-reload ()
  "A reload that leaves every Zettel function broken still answers reloaded."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status"))
      (let ((zettel-workspace--frontend-root root)
            (zettel-workspace--elisp-module-builds '(("core" . "old") ("status" . "old")))
            (outcome nil)
            (saved nil))
        (cl-letf (((symbol-function 'zettel-workspace--elisp-reload-run)
                   (lambda (&rest _)
                     (setq saved (zettel-workspace-test-eb--break-zettel))
                     t)))
          (unwind-protect
              ;; Act
              (setq outcome (zettel-workspace-elisp-reload-if-stale root))
            (dolist (entry saved)
              (fset (car entry) (cdr entry)))))
        ;; Assert
        (should (equal outcome "reloaded"))))))

(ert-deftest zettel-workspace-test-eb-reload-if-stale-loads-compiled-code-the-cache-has ()
  "A stale Emacs loads the compiled code when the cache holds the build."
  (zettel-workspace-test-eb--with-checkout (root _build) '("core" "status")
    (setq zettel-workspace--elisp-module-builds '(("core" . "old")))
    (zettel-workspace-test-eb--compile root)
    (should (equal (list (zettel-workspace-elisp-reload-if-stale root) (zettel-workspace-test-eb--loads))
                   '("reloaded" ((compiled "core") (compiled "status")))))))

(ert-deftest zettel-workspace-test-eb-reload-if-stale-has-its-sources-compiled ()
  "What a stale Emacs loaded from source is compiled afterwards."
  (zettel-workspace-test-eb--with-checkout (root _build) '("core")
    (setq zettel-workspace--elisp-module-builds '(("core" . "old")))
    (zettel-workspace-elisp-reload-if-stale root)
    (should (equal zettel-workspace-test-eb--compiles (list root)))))

(ert-deftest zettel-workspace-test-eb-reload-if-stale-ends-a-reload-under-way ()
  "A reload under way ends with the stale one's success, and its child is not
awaited."
  (zettel-workspace-test-eb--with-checkout (root build) '("core")
    (setq zettel-workspace--elisp-module-builds '(("core" . "old")))
    (let ((done (list nil)))
      (zettel-workspace-test-eb--push root build done)
      (zettel-workspace-test-eb--settle)
      (zettel-workspace-elisp-reload-if-stale root)
      (should (equal (list (car done) zettel-workspace--elisp-reload) '((t) nil)))
      (setq zettel-workspace-test-eb--loaded nil)
      (zettel-workspace-test-eb--child-ends t (zettel-workspace-test-eb--compile root))
      (should-not zettel-workspace-test-eb--loaded))))

;;;; ---- A reload's changed defaults ----
;;
;; Each case declares its own option: an UNINTERNED symbol for the apply
;; step, which only reads the symbol it is handed, and the one interned
;; `zettel-workspace-test-eb--option' for the snapshot, which walks the obarray.

(defun zettel-workspace-test-eb--option (value default &rest props)
  "Return a fresh uninterned option holding VALUE whose declared default is
DEFAULT.
PROPS are more (PROPERTY VALUE) pairs to put on it, as `saved-value'."
  (let ((symbol (make-symbol "zettel-workspace-test-eb-option")))
    (set-default symbol value)
    (put symbol 'standard-value (list (list 'quote default)))
    (while props
      (put symbol (pop props) (pop props)))
    symbol))

(defun zettel-workspace-test-eb--logged (kind prefix)
  "Return every record of KIND (:log :info :error) whose text starts with PREFIX."
  (seq-filter (lambda (record) (and (eq (car record) kind) (string-prefix-p prefix (cdr record))))
              zettel-workspace-test-eb--logs))

(ert-deftest zettel-workspace-test-eb-defaults-uncustomized-option-takes-the-new-default ()
  "An option still holding the old default, which no one customized, takes the new
one."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((option (zettel-workspace-test-eb--option "#1a1a1a" "#171717")))
      ;; Act
      (let ((applied (zettel-workspace--elisp-defaults-apply (list (cons option "#1a1a1a")))))
        ;; Assert
        (should (equal (list applied (default-value option)) (list (list option) "#171717")))))))

(ert-deftest zettel-workspace-test-eb-defaults-new-default-goes-through-the-options-set ()
  "The new default is set through the option's `:set', so its owner repaints."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let* ((set nil)
           (option (zettel-workspace-test-eb--option "#1a1a1a" "#171717"
                                               'custom-set (lambda (symbol value)
                                                             (push value set)
                                                             (set-default symbol value)))))
      ;; Act
      (zettel-workspace--elisp-defaults-apply (list (cons option "#1a1a1a")))
      ;; Assert
      (should (equal set '("#171717"))))))

(ert-deftest zettel-workspace-test-eb-defaults-new-default-is-logged ()
  "A default given is recorded at INFO with the option and both defaults."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((option (zettel-workspace-test-eb--option "#1a1a1a" "#171717")))
      ;; Act
      (zettel-workspace--elisp-defaults-apply (list (cons option "#1a1a1a")))
      ;; Assert
      (should (equal (zettel-workspace-test-eb--logged :info "elisp.elisp-build.default-applied")
                     '((:info . "elisp.elisp-build.default-applied symbol=zettel-workspace-test-eb-option from=\"#1a1a1a\" to=\"#171717\"")))))))

(ert-deftest zettel-workspace-test-eb-defaults-saved-option-keeps-its-value ()
  "An option with a saved value keeps it through a changed default."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((option (zettel-workspace-test-eb--option "#1a1a1a" "#171717" 'saved-value '("#1a1a1a"))))
      ;; Act
      (let ((applied (zettel-workspace--elisp-defaults-apply (list (cons option "#1a1a1a")))))
        ;; Assert
        (should (equal (list applied (default-value option)) '(nil "#1a1a1a")))))))

(ert-deftest zettel-workspace-test-eb-defaults-customized-option-keeps-its-value ()
  "An option customized this session keeps its value through a changed default."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((option (zettel-workspace-test-eb--option "#1a1a1a" "#171717" 'customized-value '("#1a1a1a"))))
      ;; Act
      (zettel-workspace--elisp-defaults-apply (list (cons option "#1a1a1a")))
      ;; Assert
      (should (equal (default-value option) "#1a1a1a")))))

(ert-deftest zettel-workspace-test-eb-defaults-theme-set-option-keeps-its-value ()
  "An option a theme set keeps its value through a changed default."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((option (zettel-workspace-test-eb--option "#1a1a1a" "#171717" 'theme-value '((user "#1a1a1a")))))
      ;; Act
      (zettel-workspace--elisp-defaults-apply (list (cons option "#1a1a1a")))
      ;; Assert
      (should (equal (default-value option) "#1a1a1a")))))

(ert-deftest zettel-workspace-test-eb-defaults-customized-option-logs-the-kept-value ()
  "A customized option kept through a changed default is recorded with the reason."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((option (zettel-workspace-test-eb--option "#1a1a1a" "#171717" 'customized-value '("#1a1a1a"))))
      ;; Act
      (zettel-workspace--elisp-defaults-apply (list (cons option "#1a1a1a")))
      ;; Assert
      (should (equal (zettel-workspace-test-eb--logged :log "elisp.elisp-build.default-kept")
                     '((:log . "elisp.elisp-build.default-kept symbol=zettel-workspace-test-eb-option reason=customized default=\"#171717\"")))))))

(ert-deftest zettel-workspace-test-eb-defaults-option-set-outside-custom-keeps-its-value ()
  "An option no longer holding the old default (an `add-to-list' in an init file)
keeps its value."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((option (zettel-workspace-test-eb--option '(("repo" . ("a.el"))) '(("other")))))
      ;; Act
      (let ((applied (zettel-workspace--elisp-defaults-apply (list (cons option nil)))))
        ;; Assert
        (should (equal (list applied (default-value option)) '(nil (("repo" . ("a.el"))))))))))

(ert-deftest zettel-workspace-test-eb-defaults-option-set-outside-custom-logs-the-kept-value ()
  "An option set outside Custom kept through a changed default is recorded with the
reason."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((option (zettel-workspace-test-eb--option "#222222" "#171717")))
      ;; Act
      (zettel-workspace--elisp-defaults-apply (list (cons option "#1a1a1a")))
      ;; Assert
      (should (equal (zettel-workspace-test-eb--logged :log "elisp.elisp-build.default-kept")
                     '((:log . "elisp.elisp-build.default-kept symbol=zettel-workspace-test-eb-option reason=set-outside-custom value=\"#222222\" default=\"#171717\"")))))))

(ert-deftest zettel-workspace-test-eb-defaults-unchanged-default-is-left-alone ()
  "An option whose default did not change is neither set nor logged, whatever its
value."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let* ((set nil)
           (option (zettel-workspace-test-eb--option "#222222" "#171717"
                                               'custom-set (lambda (_symbol value) (push value set)))))
      ;; Act
      (zettel-workspace--elisp-defaults-apply (list (cons option "#171717")))
      ;; Assert
      (should (equal (list set (default-value option) zettel-workspace-test-eb--logs)
                     '(nil "#222222" nil))))))

(ert-deftest zettel-workspace-test-eb-defaults-unevaluable-default-is-an-error ()
  "A default that does not evaluate is an ERROR, and the option keeps its value."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((option (zettel-workspace-test-eb--option "#1a1a1a" nil)))
      (put option 'standard-value '((error "Broken default")))
      ;; Act
      (let ((applied (zettel-workspace--elisp-defaults-apply (list (cons option "#1a1a1a")))))
        ;; Assert
        (should (equal (list applied (default-value option)) '(nil "#1a1a1a")))
        (should (string-match-p
                 "\\`elisp\\.elisp-build\\.default-unevaluable symbol=zettel-workspace-test-eb-option form=(error \"Broken default\") error=(error \"Broken default\")"
                 (cdar (zettel-workspace-test-eb--logged :error "elisp.elisp-build.default-unevaluable"))))))))

(defcustom zettel-workspace-test-eb--option "old"
  "A Zettel option the snapshot cases change the default of."
  :type 'string
  :group 'zettel-workspace)

(defmacro zettel-workspace-test-eb--with-option (value &rest body)
  "Run BODY with `zettel-workspace-test-eb--option' holding VALUE, its default
\"old\".
Its value and declared default are restored afterwards."
  (declare (indent 1))
  `(let ((standard (get 'zettel-workspace-test-eb--option 'standard-value)))
     (unwind-protect
         (progn
           (put 'zettel-workspace-test-eb--option 'standard-value (list (list 'quote "old")))
           (set-default 'zettel-workspace-test-eb--option ,value)
           ,@body)
       (put 'zettel-workspace-test-eb--option 'standard-value standard)
       (set-default 'zettel-workspace-test-eb--option "old"))))

(defun zettel-workspace-test-eb--declare-default (default)
  "Re-declare `zettel-workspace-test-eb--option''s default as DEFAULT, as a reload
does."
  (put 'zettel-workspace-test-eb--option 'standard-value (list (list 'quote default))))

(ert-deftest zettel-workspace-test-eb-the-symbols-are-the-prefixed-ones ()
  "Every interned symbol named `zettel...' is answered once, and no other.
A user's completion settings change nothing."
  (let ((completion-ignore-case t)
        (completion-regexp-list '("nothing-matches-this"))
        (expected nil))
    (mapatoms (lambda (symbol)
                (when (string-prefix-p "zettel" (symbol-name symbol)) (push symbol expected))))
    (should (equal (sort (zettel-workspace--elisp-symbols) #'string<) (sort expected #'string<)))))

(ert-deftest zettel-workspace-test-eb-the-kinds-are-those-of-the-functions ()
  "A function and a macro are answered with their kind, a symbol of neither not."
  (should (equal (zettel-workspace--elisp-function-kinds
                  '(zettel-workspace-test-eb--with-harness zettel-workspace-test-eb--settle zettel-workspace-test-eb--logs))
                 '((zettel-workspace-test-eb--settle . function)
                   (zettel-workspace-test-eb--with-harness . macro)))))

(ert-deftest zettel-workspace-test-eb-defaults-snapshot-holds-each-options-default ()
  "The snapshot holds every Zettel option with its declared default evaluated."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-option "set by hand"
      ;; Act
      (let ((snapshot (zettel-workspace--elisp-defaults-snapshot (zettel-workspace--elisp-symbols))))
        ;; Assert
        (should (equal (assq 'zettel-workspace-test-eb--option snapshot)
                       '(zettel-workspace-test-eb--option . "old")))))))

(ert-deftest zettel-workspace-test-eb-defaults-snapshot-holds-no-other-packages-option ()
  "An option outside Zettel is never in the snapshot."
  (zettel-workspace-test-eb--with-harness
    ;; Act
    (let ((snapshot (zettel-workspace--elisp-defaults-snapshot (zettel-workspace--elisp-symbols))))
      ;; Assert
      (should (and (custom-variable-p 'fill-column) (null (assq 'fill-column snapshot)))))))

(ert-deftest zettel-workspace-test-eb-defaults-hot-load-loads-every-file-in-order ()
  "The runtime's hot load loads each file it is handed, in order, and answers t."
  (zettel-workspace-test-eb--with-harness
    ;; Act
    (let ((answer (zettel-workspace-elisp-hot-load '("/m/lisp/a.el" "/m/lisp/b.el"))))
      ;; Assert
      (should (equal (list answer (reverse zettel-workspace-test-eb--loaded))
                     '(t ("/m/lisp/a.el" "/m/lisp/b.el")))))))

(ert-deftest zettel-workspace-test-eb-defaults-hot-load-logs-each-file ()
  "Each file the hot load loads is recorded at INFO."
  (zettel-workspace-test-eb--with-harness
    ;; Act
    (zettel-workspace-elisp-hot-load '("/m/lisp/a.el" "/m/lisp/b.el"))
    ;; Assert
    (should (equal (reverse (zettel-workspace-test-eb--logged :info "elisp.elisp-build.hot-load"))
                   '((:info . "elisp.elisp-build.hot-load file=\"/m/lisp/a.el\"")
                     (:info . "elisp.elisp-build.hot-load file=\"/m/lisp/b.el\""))))))

(ert-deftest zettel-workspace-test-eb-defaults-hot-load-applies-a-changed-default ()
  "A default one of the hot-loaded files changed reaches the running editor."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-option "old"
      (cl-letf (((symbol-function 'zettel-workspace--elisp-reload-load-file)
                 (lambda (_file) (zettel-workspace-test-eb--declare-default "new"))))
        ;; Act
        (zettel-workspace-elisp-hot-load '("/m/lisp/a.el"))
        ;; Assert
        (should (equal zettel-workspace-test-eb--option "new"))))))

(ert-deftest zettel-workspace-test-eb-defaults-hot-load-failure-signals ()
  "A file that fails to load signals out of the hot load, so the verb fails loudly."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (setq zettel-workspace-test-eb--failing-loads '("a"))
    ;; Act + Assert
    (should-error (zettel-workspace-elisp-hot-load '("/m/lisp/a.el")))))

(ert-deftest zettel-workspace-test-eb-defaults-hot-load-continues-past-a-failing-file ()
  "The files after one that fails to load are still loaded before the hot load
signals."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (setq zettel-workspace-test-eb--failing-loads '("a"))
    ;; Act
    (ignore-errors (zettel-workspace-elisp-hot-load '("/m/lisp/a.el" "/m/lisp/b.el")))
    ;; Assert
    (should (equal (reverse zettel-workspace-test-eb--loaded) '("/m/lisp/a.el" "/m/lisp/b.el")))))

(ert-deftest zettel-workspace-test-eb-defaults-hot-load-failure-is-recorded-before-the-signal ()
  "A failing file's records are written before the hot load signals: every file at
INFO, the failure at ERROR."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (setq zettel-workspace-test-eb--failing-loads '("a"))
    (let ((records-at-signal nil))
      ;; Act
      (condition-case nil
          (zettel-workspace-elisp-hot-load '("/m/lisp/a.el" "/m/lisp/b.el"))
        (error (setq records-at-signal (reverse zettel-workspace-test-eb--logs))))
      ;; Assert
      (should (equal (seq-filter (lambda (record) (string-prefix-p "elisp.elisp-build.hot-load" (cdr record)))
                                 records-at-signal)
                     '((:info . "elisp.elisp-build.hot-load file=\"/m/lisp/a.el\"")
                       (:error . "elisp.elisp-build.hot-load-failed file=\"/m/lisp/a.el\" error=(error \"Boom in a\")")
                       (:info . "elisp.elisp-build.hot-load file=\"/m/lisp/b.el\"")))))))

(ert-deftest zettel-workspace-test-eb-defaults-hot-load-failure-signal-names-the-file ()
  "The hot load's signal names each file that failed and its error's message."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (setq zettel-workspace-test-eb--failing-loads '("a"))
    ;; Act
    (let ((err (should-error (zettel-workspace-elisp-hot-load '("/m/lisp/a.el" "/m/lisp/b.el")))))
      ;; Assert
      (should (equal (error-message-string err)
                     "zettel: hot load: 1 file(s) failed to load: /m/lisp/a.el: Boom in a")))))

;;;; ---- The shared load loop ----
;;
;; The loop is the replaced build's code, and every load may redefine any
;; Zettel symbol, so from the first load to the last it calls none of
;; them by name.  The breaking load proves it: its first load makes EVERY
;; fbound Zettel symbol signal when called, as a build that changed
;; their kinds or signatures would, and its last load restores them, as the
;; new build's definitions would stand.

(defun zettel-workspace-test-eb--break-zettel ()
  "Make every fbound Zettel symbol signal when called; answer what each held.
Answers ((SYMBOL . DEFINITION) ...) for restoring them."
  (let (saved)
    (mapatoms (lambda (symbol)
                (when (and (fboundp symbol)
                           (string-prefix-p "zettel" (symbol-name symbol)))
                  (push (cons symbol (symbol-function symbol)) saved))))
    (dolist (entry saved)
      (let ((name (car entry)))
        (fset name (lambda (&rest _) (error "%s was called by name between loads" name)))))
    saved))

(defmacro zettel-workspace-test-eb--with-breaking-load (first last &rest body)
  "Run BODY with a load stub breaking zettel at file FIRST and restoring it at
LAST.
Each load is recorded as the harness's stub records it.  The loop's own
code must not reach a broken symbol; whatever happens, BODY's end
restores every symbol still broken."
  (declare (indent 2))
  (let ((saved (make-symbol "saved"))
        (first-file (make-symbol "first-file"))
        (last-file (make-symbol "last-file")))
    `(let ((,saved nil)
           (,first-file ,first)
           (,last-file ,last))
       (cl-letf (((symbol-function 'zettel-workspace--elisp-reload-load-file)
                  (lambda (file)
                    (push file zettel-workspace-test-eb--loaded)
                    (when (equal file ,first-file)
                      (setq ,saved (zettel-workspace-test-eb--break-zettel)))
                    (when (equal file ,last-file)
                      (dolist (entry ,saved) (fset (car entry) (cdr entry)))
                      (setq ,saved nil)))))
         (unwind-protect
             (progn ,@body)
           (dolist (entry ,saved) (fset (car entry) (cdr entry))))))))

(ert-deftest zettel-workspace-test-eb-reload-calls-nothing-by-name-between-loads ()
  "A reload whose first load breaks every zettel function still loads every module
and succeeds."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status" "autosave"))
      (let ((build (zettel-workspace-elisp-build-of
                    (zettel-workspace-elisp-build-entries root '("core" "status" "autosave"))))
            (file (lambda (m) (expand-file-name (format "src/emacs/lisp/%s.el" m) root))))
        (zettel-workspace-test-eb--with-breaking-load (funcall file "core") (funcall file "autosave")
          ;; Act
          (let ((answer (zettel-workspace--elisp-reload-run root build)))
            ;; Assert
            (should (equal (list answer (mapcar #'file-name-base (reverse zettel-workspace-test-eb--loaded)))
                           '(t ("core" "status" "autosave"))))))))))

(ert-deftest zettel-workspace-test-eb-reload-records-each-module-after-a-breaking-load ()
  "A reload whose first load breaks every zettel function still records each module
afterwards."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status" "autosave"))
      (let ((file (lambda (m) (expand-file-name (format "src/emacs/lisp/%s.el" m) root))))
        (zettel-workspace-test-eb--with-breaking-load (funcall file "core") (funcall file "autosave")
          ;; Act
          (zettel-workspace--elisp-reload-run root "any")
          ;; Assert
          (should (equal (mapcar (lambda (record) (car (split-string (cdr record) " sha256=")))
                                 (reverse (zettel-workspace-test-eb--logged :log "elisp.elisp-build.reload-module-loaded")))
                         '("elisp.elisp-build.reload-module-loaded module=core"
                           "elisp.elisp-build.reload-module-loaded module=status"
                           "elisp.elisp-build.reload-module-loaded module=autosave"))))))))

(ert-deftest zettel-workspace-test-eb-hot-load-calls-nothing-by-name-between-loads ()
  "A hot load whose first load breaks every zettel function still loads every file
and records each."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-breaking-load "/m/lisp/a.el" "/m/lisp/c.el"
      ;; Act
      (let ((answer (zettel-workspace-elisp-hot-load '("/m/lisp/a.el" "/m/lisp/b.el" "/m/lisp/c.el"))))
        ;; Assert
        (should (equal (list answer
                             (reverse zettel-workspace-test-eb--loaded)
                             (reverse (zettel-workspace-test-eb--logged :info "elisp.elisp-build.hot-load")))
                       '(t ("/m/lisp/a.el" "/m/lisp/b.el" "/m/lisp/c.el")
                           ((:info . "elisp.elisp-build.hot-load file=\"/m/lisp/a.el\"")
                            (:info . "elisp.elisp-build.hot-load file=\"/m/lisp/b.el\"")
                            (:info . "elisp.elisp-build.hot-load file=\"/m/lisp/c.el\"")))))))))

(ert-deftest zettel-workspace-test-eb-reload-failed-module-is-recorded-after-the-loads ()
  "A failed module's ERROR is written once every module has been tried, and the
rest still load."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status" "autosave"))
      (setq zettel-workspace-test-eb--failing-loads '("status"))
      (let ((loads-at-record nil))
        (cl-letf* ((emit-error (symbol-function 'zettel-workspace--emit-error))
                   ((symbol-function 'zettel-workspace--emit-error)
                    (lambda (ws site &rest values)
                      (when (string-prefix-p "elisp.elisp-build.reload-module-failed"
                                             (zettel-workspace-log-site-render site values))
                        (push (length zettel-workspace-test-eb--loaded) loads-at-record))
                      (apply emit-error ws site values))))
          ;; Act
          (zettel-workspace--elisp-reload-run root "any"))
        ;; Assert
        (should (equal loads-at-record '(3)))))))

(defun zettel-workspace-test-eb--shared-loop-stub (plans)
  "Answer a stand-in for the shared loop recording each plan in the cons PLANS.
It answers every item loaded without loading anything."
  (lambda (plan)
    (push plan (car plans))
    (mapcar (lambda (item)
              (list :module (plist-get item :module) :file (plist-get item :file)
                    :sha (plist-get item :sha) :outcome (or (plist-get item :skip) 'loaded)
                    :message nil :error nil))
            plan)))

(ert-deftest zettel-workspace-test-eb-reload-loads-only-through-the-shared-loop ()
  "A reload hands every module to the shared loop and loads nothing itself."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status"))
      (let ((plans (list nil)))
        (cl-letf (((symbol-function 'zettel-workspace--elisp-load-files)
                   (zettel-workspace-test-eb--shared-loop-stub plans)))
          ;; Act
          (zettel-workspace--elisp-reload-run root "any"))
        ;; Assert
        (should (equal (list (mapcar (lambda (plan) (mapcar (lambda (item) (plist-get item :module)) plan))
                                     (car plans))
                             zettel-workspace-test-eb--loaded)
                       '((("core" "status")) nil)))))))

(ert-deftest zettel-workspace-test-eb-hot-load-loads-only-through-the-shared-loop ()
  "A hot load hands every file to the shared loop and loads nothing itself."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((plans (list nil)))
      (cl-letf (((symbol-function 'zettel-workspace--elisp-load-files)
                 (zettel-workspace-test-eb--shared-loop-stub plans)))
        ;; Act
        (zettel-workspace-elisp-hot-load '("/m/lisp/a.el" "/m/lisp/b.el")))
      ;; Assert
      (should (equal (list (mapcar (lambda (plan) (mapcar (lambda (item) (plist-get item :file)) plan))
                                   (car plans))
                           zettel-workspace-test-eb--loaded)
                     '((("/m/lisp/a.el" "/m/lisp/b.el")) nil))))))

(ert-deftest zettel-workspace-test-eb-load-files-answers-a-skipped-item-unloaded ()
  "An item with a :skip is not loaded and answers its skip as its outcome."
  (zettel-workspace-test-eb--with-harness
    ;; Act
    (let ((outcomes (zettel-workspace--elisp-load-files
                     '((:module "ghost" :file "/m/lisp/ghost.el" :sha nil :skip absent)))))
      ;; Assert
      (should (equal (list outcomes zettel-workspace-test-eb--loaded)
                     '(((:module "ghost" :file "/m/lisp/ghost.el" :sha nil :seconds nil :artifact nil :outcome absent
                         :message nil :error nil))
                       nil))))))

(ert-deftest zettel-workspace-test-eb-load-files-answers-a-failed-loads-message-and-error ()
  "A load that signals answers `failed' with the error's message and its `prin1'
text."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (setq zettel-workspace-test-eb--failing-loads '("a"))
    ;; Act
    (let ((outcomes (zettel-workspace--elisp-load-files '((:module "a" :file "/m/lisp/a.el" :sha "aa")))))
      ;; Assert
      (should (numberp (plist-get (car outcomes) :seconds)))
      (should (equal (list (cl-loop for (key value) on (car outcomes) by #'cddr
                                    unless (eq key :seconds) append (list key value)))
                     '((:module "a" :file "/m/lisp/a.el" :sha "aa" :artifact nil :outcome failed
                        :message "Boom in a" :error "(error \"Boom in a\")")))))))

(ert-deftest zettel-workspace-test-eb-load-files-hands-on-the-resolved-name ()
  "Compiled forms are applied under the true name resolved as they were read."
  (zettel-workspace-test-eb--with-harness
    (let ((applied nil))
      (cl-letf (((symbol-function 'zettel-elisp-cache-forms) (lambda (_artifact) '((ignore))))
                ((symbol-function 'zettel-elisp-cache-apply) (lambda (&rest args) (push args applied))))
        (zettel-workspace--elisp-load-files
         (list (zettel-workspace--elisp-item-read '(:module "a" :file "/m/lisp/a.el" :artifact "x")))))
      (should (equal applied (list (list "/m/lisp/a.el" '((ignore)) (file-truename "/m/lisp/a.el"))))))))

(ert-deftest zettel-workspace-test-eb-load-times-names-the-slowest-first ()
  "The loads' sum and the slowest modules are told; an untimed outcome is none."
  (should (equal (zettel-workspace--elisp-load-times
                  '((:module "a" :seconds 0.001) (:module "old") (:module "b" :seconds 0.0125)
                    (:module "c" :seconds 0.0005) (:module "d" :seconds 0.002)))
                 '(16 . "b=12.5,d=2.0,a=1.0")))
  (should (equal (zettel-workspace--elisp-load-times '((:module "old"))) '(0 . ""))))

(ert-deftest zettel-workspace-test-eb-reload-records-what-its-loads-took ()
  "The record of a finished reload has the loads' share and the slowest module."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      (zettel-workspace-test-eb--write-root root '("core"))
      (zettel-workspace--elisp-reload-run root "any")
      (should (cl-some (lambda (record)
                         (string-match-p "reload-complete .* loads-ms=[0-9]+ slowest=core=[0-9.]+\\'" (cdr record)))
                       zettel-workspace-test-eb--logs)))))

;;;; ---- The finish is the loaded build's ----

(defconst zettel-workspace-test-eb--reload-finish-keys
  '(:root :build :outcomes :defaults-snapshot :started :kinds :compile-tried :keyed-timers)
  "The keys `zettel-workspace--elisp-reload-finish''s docstring promises.")

(defconst zettel-workspace-test-eb--hot-load-finish-keys
  '(:outcomes :defaults-snapshot :kinds)
  "The keys `zettel-workspace--elisp-hot-load-finish''s docstring promises.")

(defmacro zettel-workspace-test-eb--with-finish-replaced-by-load (finish result &rest body)
  "Run BODY with a load stub that redefines FINISH to record its argument in
RESULT.
RESULT is a variable bound to a cons whose car receives the argument; the
redefined finish answers `new-finish'.  FINISH is restored afterwards."
  (declare (indent 2))
  `(cl-letf (((symbol-function ,finish) (symbol-function ,finish))
             ((symbol-function 'zettel-workspace--elisp-reload-load-file)
              (lambda (file)
                (push file zettel-workspace-test-eb--loaded)
                (fset ,finish (lambda (plist) (setcar ,result plist) 'new-finish)))))
     ,@body))

(defun zettel-workspace-test-eb--missing-keys (plist keys)
  "Return the KEYS PLIST does not hold."
  (seq-remove (lambda (key) (plist-member plist key)) keys))

(ert-deftest zettel-workspace-test-eb-reload-runs-the-loaded-builds-finish ()
  "The finish a reload runs is the one its loads defined, handed one plist of the
documented keys."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status"))
      (let ((result (list nil)))
        (zettel-workspace-test-eb--with-finish-replaced-by-load 'zettel-workspace--elisp-reload-finish result
          ;; Act
          (let ((answer (zettel-workspace--elisp-reload-run root "b1")))
            ;; Assert
            (should (equal (list answer
                                 (zettel-workspace-test-eb--missing-keys (car result) zettel-workspace-test-eb--reload-finish-keys)
                                 (plist-get (car result) :build)
                                 (mapcar (lambda (o) (plist-get o :module)) (plist-get (car result) :outcomes)))
                           '(new-finish nil "b1" ("core" "status"))))))))))

(ert-deftest zettel-workspace-test-eb-hot-load-runs-the-loaded-builds-finish ()
  "The finish a hot load runs is the one its loads defined, handed one plist of the
documented keys."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((result (list nil)))
      (zettel-workspace-test-eb--with-finish-replaced-by-load 'zettel-workspace--elisp-hot-load-finish result
        ;; Act
        (let ((answer (zettel-workspace-elisp-hot-load '("/m/lisp/a.el"))))
          ;; Assert
          (should (equal (list answer
                               (zettel-workspace-test-eb--missing-keys (car result) zettel-workspace-test-eb--hot-load-finish-keys)
                               (mapcar (lambda (o) (plist-get o :file)) (plist-get (car result) :outcomes)))
                         '(new-finish nil ("/m/lisp/a.el")))))))))

;;;; ---- A finished reload redraws the tab bar ----

(ert-deftest zettel-workspace-test-eb-a-finished-reload-redraws-the-tab-bar ()
  "A reload may change only a function the bar is drawn with, so its end asks for
one redraw."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status"))
      (let ((zettel-workspace--tab-bar-redraws 0))
        ;; Act
        (zettel-workspace--elisp-reload-run root "b1")
        ;; Assert
        (should (= zettel-workspace--tab-bar-redraws 1))))))

;;;; ---- A symbol whose kind the load changed ----

(defmacro zettel-workspace-test-eb--with-kind-change (before after &rest body)
  "Run BODY with `zettel-workspace-test-eb--shape' defined as BEFORE, each load
defining it as AFTER.
BEFORE and AFTER are definitions for `fset'; the symbol is unbound afterwards."
  (declare (indent 2))
  `(unwind-protect
       (progn
         (fset 'zettel-workspace-test-eb--shape ,before)
         (cl-letf (((symbol-function 'zettel-workspace--elisp-reload-load-file)
                    (lambda (file)
                      (push file zettel-workspace-test-eb--loaded)
                      (fset 'zettel-workspace-test-eb--shape ,after))))
           ,@body))
     (fmakunbound 'zettel-workspace-test-eb--shape)))

(defconst zettel-workspace-test-eb--a-function (lambda () 'function)
  "A definition whose kind is `function'.")

(defconst zettel-workspace-test-eb--a-macro (cons 'macro (lambda () ''macro))
  "A definition whose kind is `macro'.")

(ert-deftest zettel-workspace-test-eb-reload-names-a-function-that-became-a-macro ()
  "A function the reload turned into a macro is named in one ERROR."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status"))
      (zettel-workspace-test-eb--with-kind-change zettel-workspace-test-eb--a-function zettel-workspace-test-eb--a-macro
        ;; Act
        (zettel-workspace--elisp-reload-run root "any")
        ;; Assert
        (should (equal (zettel-workspace-test-eb--logged :error "elisp.elisp-build.reload-kind-changed")
                       '((:error . "elisp.elisp-build.reload-kind-changed count=1 symbols=(zettel-workspace-test-eb--shape)"))))))))

(ert-deftest zettel-workspace-test-eb-reload-names-a-macro-that-became-a-function ()
  "A macro the reload turned into a function is named in one ERROR."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core" "status"))
      (zettel-workspace-test-eb--with-kind-change zettel-workspace-test-eb--a-macro zettel-workspace-test-eb--a-function
        ;; Act
        (zettel-workspace--elisp-reload-run root "any")
        ;; Assert
        (should (equal (zettel-workspace-test-eb--logged :error "elisp.elisp-build.reload-kind-changed")
                       '((:error . "elisp.elisp-build.reload-kind-changed count=1 symbols=(zettel-workspace-test-eb--shape)"))))))))

(ert-deftest zettel-workspace-test-eb-reload-with-no-kind-change-records-none ()
  "A reload whose loads redefine a function as a function writes no kind-change
record."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      ;; Arrange
      (zettel-workspace-test-eb--write-root root '("core"))
      (zettel-workspace-test-eb--with-kind-change zettel-workspace-test-eb--a-function (lambda () 'redefined)
        ;; Act
        (zettel-workspace--elisp-reload-run root "any")
        ;; Assert
        (should-not (zettel-workspace-test-eb--logged :error "elisp.elisp-build.reload-kind-changed"))))))

(ert-deftest zettel-workspace-test-eb-hot-load-names-a-kind-change ()
  "A function a hot load turned into a macro is named in one ERROR."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-kind-change zettel-workspace-test-eb--a-function zettel-workspace-test-eb--a-macro
      ;; Act
      (zettel-workspace-elisp-hot-load '("/m/lisp/a.el"))
      ;; Assert
      (should (equal (zettel-workspace-test-eb--logged :error "elisp.elisp-build.reload-kind-changed")
                     '((:error . "elisp.elisp-build.reload-kind-changed count=1 symbols=(zettel-workspace-test-eb--shape)")))))))

(ert-deftest zettel-workspace-test-eb-load-files-uses-the-wrapper-captured-before-the-first-load ()
  "A load that redefines the load wrapper does not change what the loop loads with."
  (zettel-workspace-test-eb--with-harness
    ;; Arrange
    (let ((redefined-calls nil))
      (cl-letf (((symbol-function 'zettel-workspace--elisp-reload-load-file)
                 (lambda (file)
                   (push file zettel-workspace-test-eb--loaded)
                   (fset 'zettel-workspace--elisp-reload-load-file
                         (lambda (other) (push other redefined-calls))))))
        ;; Act
        (zettel-workspace--elisp-load-files '((:file "/m/lisp/a.el") (:file "/m/lisp/b.el"))))
      ;; Assert
      (should (equal (list (reverse zettel-workspace-test-eb--loaded) redefined-calls)
                     '(("/m/lisp/a.el" "/m/lisp/b.el") nil))))))

(ert-deftest zettel-workspace-test-eb-defaults-reload-applies-a-changed-default ()
  "A pushed reload that changes an untouched option's default leaves the option on
the new one."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      (zettel-workspace-test-eb--with-option "old"
        ;; Arrange
        (zettel-workspace-test-eb--write-root root '("core"))
        (cl-letf (((symbol-function 'zettel-workspace--elisp-reload-load-file)
                   (lambda (_file) (zettel-workspace-test-eb--declare-default "new"))))
          ;; Act
          (zettel-workspace--elisp-reload-run root "any")
          ;; Assert
          (should (equal zettel-workspace-test-eb--option "new")))))))

(ert-deftest zettel-workspace-test-eb-defaults-reload-keeps-a-customized-option ()
  "A pushed reload leaves a customized option on its value through a changed
default."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      (zettel-workspace-test-eb--with-option "old"
        ;; Arrange
        (zettel-workspace-test-eb--write-root root '("core"))
        (put 'zettel-workspace-test-eb--option 'customized-value '("old"))
        (unwind-protect
            (cl-letf (((symbol-function 'zettel-workspace--elisp-reload-load-file)
                       (lambda (_file) (zettel-workspace-test-eb--declare-default "new"))))
              ;; Act
              (zettel-workspace--elisp-reload-run root "any")
              ;; Assert
              (should (equal zettel-workspace-test-eb--option "old")))
          (put 'zettel-workspace-test-eb--option 'customized-value nil))))))

;;;; ---- A reload's retired definitions ----
;;
;; A retired definition is a function defined OUTSIDE any load, as the one
;; a reloaded file no longer defines is: `defalias' at run time leaves no
;; `load-history' entry, so `symbol-file' answers nil.  Every case confines
;; the retirement to its own symbols (`zettel-workspace-test-eb--with-retirable').

(defvar zettel-workspace-test-eb--hook nil
  "A hook the retirement cases put their functions on; each case let-binds it.")

(defun zettel-workspace-test-eb--define-orphan (symbol)
  "Define SYMBOL outside any load, so no loaded file defines it."
  (defalias symbol (lambda () 'orphan)))

(defun zettel-workspace-test-eb--timer-pending-p (timer)
  "Return non-nil when TIMER is still in `timer-list'."
  (and (memq timer timer-list) t))

(ert-deftest zettel-workspace-test-eb-retire-unbinds-a-function-no-file-defines ()
  "A Zettel function no loaded file defines is unbound by the retirement."
  (zettel-workspace-test-eb--with-retirable '(zettel-workspace-test-eb--orphan)
    ;; Arrange
    (zettel-workspace-test-eb--define-orphan 'zettel-workspace-test-eb--orphan)
    ;; Act
    (zettel-workspace--elisp-retire-undefined)
    ;; Assert
    (should-not (fboundp 'zettel-workspace-test-eb--orphan))))

(ert-deftest zettel-workspace-test-eb-retire-removes-it-from-a-hook-keeping-the-others ()
  "The retired function leaves every hook holding it; the hook's other functions
stay."
  (zettel-workspace-test-eb--with-retirable '(zettel-workspace-test-eb--orphan)
    ;; Arrange
    (zettel-workspace-test-eb--define-orphan 'zettel-workspace-test-eb--orphan)
    (let ((zettel-workspace-test-eb--hook (list #'ignore 'zettel-workspace-test-eb--orphan #'identity)))
      ;; Act
      (let ((result (zettel-workspace--elisp-retire-undefined)))
        ;; Assert
        (should (equal (list zettel-workspace-test-eb--hook (plist-get result :hooks))
                       '((ignore identity)
                         ((zettel-workspace-test-eb--hook . zettel-workspace-test-eb--orphan)))))))))

(ert-deftest zettel-workspace-test-eb-retire-cancels-a-timer-calling-it-keeping-the-others ()
  "A timer whose function is the retired one is cancelled; another timer stays."
  (zettel-workspace-test-eb--with-retirable '(zettel-workspace-test-eb--orphan)
    ;; Arrange
    (zettel-workspace-test-eb--define-orphan 'zettel-workspace-test-eb--orphan)
    (let ((retired (run-at-time 3600 nil 'zettel-workspace-test-eb--orphan))
          (kept (run-at-time 3600 nil #'ignore)))
      (unwind-protect
          ;; Act
          (let ((result (zettel-workspace--elisp-retire-undefined)))
            ;; Assert
            (should (equal (list (zettel-workspace-test-eb--timer-pending-p retired)
                                 (zettel-workspace-test-eb--timer-pending-p kept)
                                 (plist-get result :timers))
                           '(nil t (zettel-workspace-test-eb--orphan)))))
        (cancel-timer retired)
        (cancel-timer kept)))))

(ert-deftest zettel-workspace-test-eb-retire-keeps-a-function-a-loaded-file-defines ()
  "A Zettel function a loaded file defines stays defined and on its hook."
  (zettel-workspace-test-eb--with-root root
    (zettel-workspace-test-eb--with-retirable '(zettel-workspace-test-eb--file-defined)
      ;; Arrange
      (let ((file (expand-file-name "defines.el" root)))
        (zettel-workspace-test--write-bytes
         file ";;; -*- lexical-binding: t; -*-\n(defun zettel-workspace-test-eb--file-defined () 'defined)\n")
        (unwind-protect
            (progn
              (load file nil t t)
              (let ((zettel-workspace-test-eb--hook (list 'zettel-workspace-test-eb--file-defined)))
                ;; Act
                (zettel-workspace--elisp-retire-undefined)
                ;; Assert
                (should (equal (list (fboundp 'zettel-workspace-test-eb--file-defined)
                                     zettel-workspace-test-eb--hook)
                               '(t (zettel-workspace-test-eb--file-defined))))))
          (setq load-history (assoc-delete-all file load-history)))))))

(ert-deftest zettel-workspace-test-eb-retire-keeps-an-unprefixed-function-no-file-defines ()
  "A function outside the Zettel prefix is kept though no loaded file defines it."
  (zettel-workspace-test-eb--with-retirable '(test-eb-unprefixed--orphan)
    ;; Arrange
    (zettel-workspace-test-eb--define-orphan 'test-eb-unprefixed--orphan)
    ;; Act
    (zettel-workspace--elisp-retire-undefined)
    ;; Assert
    (should (fboundp 'test-eb-unprefixed--orphan))))

(ert-deftest zettel-workspace-test-eb-reload-retires-after-a-clean-load ()
  "A reload whose every module loaded retires the leftover and records it at INFO."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      (zettel-workspace-test-eb--with-retirable '(zettel-workspace-test-eb--orphan)
        ;; Arrange
        (zettel-workspace-test-eb--write-root root '("core" "status"))
        (zettel-workspace-test-eb--define-orphan 'zettel-workspace-test-eb--orphan)
        ;; Act
        (zettel-workspace--elisp-reload-run root "any")
        ;; Assert
        (should (equal (list (fboundp 'zettel-workspace-test-eb--orphan)
                             (zettel-workspace-test-eb--logged :info "elisp.elisp-build.retired"))
                       '(nil ((:info . "elisp.elisp-build.retired count=1 functions=(zettel-workspace-test-eb--orphan) hooks=nil watchers=nil timers=nil")))))))))

(ert-deftest zettel-workspace-test-eb-reload-with-a-failed-module-retires-nothing ()
  "A reload in which a module failed to load leaves the leftover defined."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      (zettel-workspace-test-eb--with-retirable '(zettel-workspace-test-eb--orphan)
        ;; Arrange
        (zettel-workspace-test-eb--write-root root '("core" "status"))
        (setq zettel-workspace-test-eb--failing-loads '("status"))
        (zettel-workspace-test-eb--define-orphan 'zettel-workspace-test-eb--orphan)
        ;; Act
        (zettel-workspace--elisp-reload-run root "any")
        ;; Assert
        (should (fboundp 'zettel-workspace-test-eb--orphan))))))

(ert-deftest zettel-workspace-test-eb-reload-with-a-failed-module-records-the-skip ()
  "A reload in which a module failed to load records at INFO that it retired
nothing, and why."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      (zettel-workspace-test-eb--with-retirable '(zettel-workspace-test-eb--orphan)
        ;; Arrange
        (zettel-workspace-test-eb--write-root root '("core" "status"))
        (setq zettel-workspace-test-eb--failing-loads '("status"))
        (zettel-workspace-test-eb--define-orphan 'zettel-workspace-test-eb--orphan)
        ;; Act
        (zettel-workspace--elisp-reload-run root "any")
        ;; Assert
        (should (equal (list (zettel-workspace-test-eb--logged :info "elisp.elisp-build.retire")
                             (zettel-workspace-test-eb--logged :log "elisp.elisp-build.retire"))
                       '(((:info . "elisp.elisp-build.retire-skipped failed=1 reason=a module failed to load, so its functions may still be needed"))
                         nil)))))))

(ert-deftest zettel-workspace-test-eb-reload-with-nothing-to-retire-records-the-quiet-outcome ()
  "A clean reload that finds nothing to retire records so at the debug rung, not at
INFO."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      (zettel-workspace-test-eb--with-retirable nil
        ;; Arrange
        (zettel-workspace-test-eb--write-root root '("core"))
        ;; Act
        (zettel-workspace--elisp-reload-run root "any")
        ;; Assert
        (should (equal (list (zettel-workspace-test-eb--logged :log "elisp.elisp-build.retire")
                             (zettel-workspace-test-eb--logged :info "elisp.elisp-build.retire"))
                       '(((:log . "elisp.elisp-build.retired-none reason=every Zettel function is defined by a loaded file"))
                         nil)))))))

;;;; ---- Modules and timers the new build dropped ----

(ert-deftest zettel-workspace-test-eb-reload-retires-a-dropped-modules-functions ()
  "A module the new loader.el does not name leaves nothing of its own running."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      (zettel-workspace-test-eb--with-retirable '(zettel-workspace-test-eb--dropped)
        (zettel-workspace-test-eb--write-root root '("core"))
        (let ((file (expand-file-name "src/emacs/lisp/gone.el" root)))
          (unwind-protect
              (progn
                (zettel-elisp-cache-apply file '((defalias 'zettel-workspace-test-eb--dropped #'ignore)))
                (setq zettel-workspace--elisp-module-builds '(("core" . "aa") ("gone" . "bb")))
                (zettel-workspace--elisp-reload-run root "any")
                (should-not (fboundp 'zettel-workspace-test-eb--dropped))
                (should (zettel-workspace-test-eb--logged-p :info "modules-dropped modules=(\"gone\")")))
            (setq load-history (assoc-delete-all file load-history))))))))

(ert-deftest zettel-workspace-test-eb-dropped-modules-wait-for-a-reload-without-a-failure ()
  "What a reload with a failure could not forget, the next clean one does.
The module that failed is not dropped: the clean reload loads it."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      (zettel-workspace-test-eb--write-root root '("core" "status"))
      (setq zettel-workspace--elisp-module-builds '(("core" . "aa") ("gone" . "bb") ("status" . "cc"))
            zettel-workspace-test-eb--failing-loads '("status"))
      (zettel-workspace--elisp-reload-run root "any")
      (should-not (zettel-workspace-test-eb--logged-p :info "modules-dropped"))
      (setq zettel-workspace-test-eb--failing-loads nil)
      (zettel-workspace--elisp-reload-run root "any")
      (should (zettel-workspace-test-eb--logged-p :info "modules-dropped modules=(\"gone\")"))
      (should-not zettel-workspace--elisp-dropped-modules))))

(ert-deftest zettel-workspace-test-eb-a-module-named-again-is-not-dropped ()
  "A dropped module that a later build has again is forgotten by nobody."
  (let ((zettel-workspace--elisp-dropped-modules '("back" "gone")))
    (zettel-workspace--elisp-note-dropped-modules '(("core" . "aa") ("gone" . "bb")) '(("back" . "cc") ("core" . "aa")))
    (should (equal zettel-workspace--elisp-dropped-modules '("gone")))))

(ert-deftest zettel-workspace-test-eb-reload-with-a-failed-module-drops-nothing ()
  "While a module failed to load, dropped modules and timers are kept."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      (zettel-workspace-test-eb--write-root root '("core"))
      (setq zettel-workspace-test-eb--failing-loads '("core")
            zettel-workspace--elisp-module-builds '(("core" . "aa") ("gone" . "bb"))
            zettel-workspace--keyed-timers (list (cons :job (timer-create))))
      (timer-set-time (cdar zettel-workspace--keyed-timers) (current-time) 60)
      (zettel-workspace--elisp-reload-run root "any")
      (should (assq :job zettel-workspace--keyed-timers))
      (should-not (zettel-workspace-test-eb--logged-p :info "dropped")))))

(ert-deftest zettel-workspace-test-eb-reload-cancels-only-the-repeating-timers-no-load-armed ()
  "A repeating job the loads armed again stays, as does a one-shot; the rest end."
  (zettel-workspace-test-eb--with-harness
    (zettel-workspace-test-eb--with-root root
      (zettel-workspace-test-eb--write-root root '("core"))
      (let ((arm (lambda (key repeat)
                   (let ((timer (timer-create)))
                     (timer-set-time timer (current-time) repeat)
                     (setf (alist-get key zettel-workspace--keyed-timers) timer)))))
        (funcall arm :renamed 60)
        (funcall arm :kept 60)
        (funcall arm :one-shot nil)
        (cl-letf (((symbol-function 'zettel-workspace--elisp-reload-load-file) (lambda (_file) (funcall arm :kept 60))))
          (zettel-workspace--elisp-reload-run root "any"))
        (should (equal (sort (mapcar #'car zettel-workspace--keyed-timers) #'string<) '(:kept :one-shot)))
        (should (zettel-workspace-test-eb--logged-p :info "timers-dropped keys=(:renamed)"))))))

(ert-deftest zettel-workspace-test-eb-retire-removes-its-variable-watchers-keeping-the-others ()
  "A retired function leaves every variable it watched; other watchers stay."
  (zettel-workspace-test-eb--with-retirable '(zettel-workspace-test-eb--orphan)
    (zettel-workspace-test-eb--define-orphan 'zettel-workspace-test-eb--orphan)
    (add-variable-watcher 'zettel-workspace-test-eb--hook 'zettel-workspace-test-eb--orphan)
    (add-variable-watcher 'zettel-workspace-test-eb--hook #'ignore)
    (unwind-protect
        (let ((result (zettel-workspace--elisp-retire-undefined)))
          (should (equal (list (get-variable-watchers 'zettel-workspace-test-eb--hook) (plist-get result :watchers))
                         '((ignore) ((zettel-workspace-test-eb--hook . zettel-workspace-test-eb--orphan))))))
      (remove-variable-watcher 'zettel-workspace-test-eb--hook 'zettel-workspace-test-eb--orphan)
      (remove-variable-watcher 'zettel-workspace-test-eb--hook #'ignore))))

(ert-deftest zettel-workspace-test-eb-undefined-functions-keeps-symbol-files-rule ()
  "A function, a macro and an autoload are defined; one no file defines is not."
  (unwind-protect
      (progn
        (zettel-workspace-test-eb--define-orphan 'zettel-workspace-test-eb--orphan)
        (autoload 'zettel-workspace-test-eb--autoloaded "nowhere")
        (let ((undefined (funcall zettel-workspace-test-eb--real-undefined-functions))
              (symbols '(zettel-workspace-elisp-build zettel-workspace--log
                         zettel-workspace-test-eb--autoloaded zettel-workspace-test-eb--orphan)))
          (dolist (symbol symbols)
            (ert-info ((symbol-name symbol))
              (should (eq (null (symbol-file symbol 'defun)) (and (memq symbol undefined) t)))))
          (should (memq 'zettel-workspace-test-eb--orphan undefined))))
    (fmakunbound 'zettel-workspace-test-eb--orphan)
    (fmakunbound 'zettel-workspace-test-eb--autoloaded)))

;;;; ---- A Lisp directory that moved -------------------------------------

(defmacro zettel-test-elisp-build--with-moved-lisp (&rest body)
  "Run BODY with `checkout', whose layout moved its Lisp from `old' to `new'.
zettel.el and core.el stand in `new'; `old' is gone."
  `(zettel-workspace-test--with-temp-dir checkout "zettel-moved"
     (zettel-workspace-test--write-layout checkout '(("elisp" . "new")))
     (make-directory (concat checkout "new") t)
     (dolist (name '("new/zettel.el" "new/core.el"))
       (write-region "" nil (concat checkout name) nil 'quiet))
     (let ((old (concat checkout "old/"))
           (new (concat checkout "new/"))
           (zettel-workspace--elisp-lisp-dir (concat checkout "old/"))
           (load-path load-path)
           (load-history load-history))
       (ignore old new)
       ,@body)))

(ert-deftest zettel-test-elisp-build-a-moved-lisp-dir-takes-its-load-path-place ()
  "The new directory stands where the old one stood, with or without a slash."
  (zettel-test-elisp-build--with-moved-lisp
    (setq load-path (list "/before" (directory-file-name old) "/after"))
    (zettel-workspace--elisp-path-lisp-dir checkout)
    (should (equal load-path (list "/before" new "/after")))))

(ert-deftest zettel-test-elisp-build-a-moved-lisp-dir-moves-the-load-history ()
  "An entry loaded again or gone is dropped, one only moved is renamed."
  (zettel-test-elisp-build--with-moved-lisp
    (setq load-history
          (list (list (concat new "core.el") '(defun . zettel-test-moved-new))
                (list (concat old "core.el") '(defun . zettel-test-moved-old))
                (list (concat old "zettel.el") '(defun . zettel-test-moved-kept))
                (list (concat old "gone.el") '(defun . zettel-test-moved-gone))
                (list "/elsewhere/other.el")))
    (zettel-workspace--elisp-follow-lisp-dir checkout)
    (should (equal load-history
                   (list (list (concat new "core.el") '(defun . zettel-test-moved-new))
                         (list (concat new "zettel.el") '(defun . zettel-test-moved-kept))
                         (list "/elsewhere/other.el"))))
    (should (zettel-workspace--elisp-same-dir-p zettel-workspace--elisp-lisp-dir new))))

(ert-deftest zettel-test-elisp-build-a-moved-lisp-dir-takes-the-loader-path-with-it ()
  "The version is read beside the loader, so its path moves and is asked again."
  (zettel-test-elisp-build--with-moved-lisp
    (let ((zettel-workspace--config-file (concat old "loader.el"))
          (zettel-workspace--version nil)
          (zettel-workspace--version-computed t))
      (zettel-workspace--elisp-follow-lisp-dir checkout)
      (should (equal zettel-workspace--config-file (concat new "loader.el")))
      (should-not zettel-workspace--version-computed))))

(ert-deftest zettel-test-elisp-build-a-loader-outside-the-moved-lisp-dir-stays ()
  "A loader that did not stand in the old directory is not repointed."
  (zettel-test-elisp-build--with-moved-lisp
    (let ((zettel-workspace--config-file "/elsewhere/loader.el")
          (zettel-workspace--version "abc")
          (zettel-workspace--version-computed t))
      (zettel-workspace--elisp-follow-lisp-dir checkout)
      (should (equal zettel-workspace--config-file "/elsewhere/loader.el"))
      (should (equal zettel-workspace--version "abc")))))

(ert-deftest zettel-test-elisp-build-an-unmoved-lisp-dir-changes-nothing ()
  "Neither the load path nor the history is touched."
  (zettel-test-elisp-build--with-moved-lisp
    (setq zettel-workspace--elisp-lisp-dir new
          load-path (list new)
          load-history (list (list (concat new "gone.el"))))
    (zettel-workspace--elisp-path-lisp-dir checkout)
    (zettel-workspace--elisp-follow-lisp-dir checkout)
    (should (equal load-path (list new)))
    (should (equal load-history (list (list (concat new "gone.el")))))))

(provide 'test-elisp-build)

;;; test-elisp-build.el ends here
