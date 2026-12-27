;;; test-integration-daemon.el --- Integration: daemon.el cold start -*- lexical-binding: t; -*-

;;; Commentary:

;; Scenario 14 of elisp-fanout.md §14: EMACS OWNS COLD START of the daemon,
;; and nothing after boot — everything later is the daemon's own blue-green.
;;
;; The four cases the ruling names:
;;   - no daemon.addr        → build, then start, then the link comes up;
;;   - a stale daemon.addr   → treated as ABSENT (an address nothing answers);
;;   - a build failure       → surfaced in a buffer with a WARNING, NO start;
;;   - a daemon that ANSWERS → adopted, with no build and no start, healthy or
;;     unhealthy alike.  Emacs NEVER kills a daemon that answers.
;;
;; The build and daemon commands are stub SHELL SCRIPTS written into the test's
;; own temp dir: cold start's contract is "run this script, then wait for
;; daemon.addr", and a stub that publishes an address exercises exactly that
;; without pulling the real daemon (another system) into the run.  Reaching
;; those boundaries for real is what `zettel-workspace-itest--with-cold-start' is
;; for; it also reaps the poll timer, the spawned daemon and the link a cold
;; start leaves behind, so no scenario inherits another's in-flight boot.

;;; Code:

(require 'ert)
(require 'cl-lib)

(require 'test-integration-helpers (expand-file-name "test-integration-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

;; Production names this suite depends on (daemon.el, §11; daemon-link.el, §6).
(declare-function zettel-workspace-daemon-ensure "daemon")
(declare-function zettel-workspace-daemon--cancel-departure-wait "daemon")
(declare-function zettel-workspace-daemon--departure-tick "daemon")
(declare-function zettel-workspace-frontend-daemon-ensure "daemon")
(declare-function zettel-workspace-link-up-p "daemon-link")
(declare-function zettel-workspace-link-primary "daemon-link")
(defvar zettel-workspace-daemon-build-script)
(defvar zettel-workspace-daemon-command)
(defvar zettel-workspace-daemon-boot-timeout-seconds)
(defvar zettel-workspace-daemon-boot-poll-interval-seconds)
(defvar zettel-workspace-daemon--boot-deadline)
(defvar zettel-workspace-daemon--boot-timer)
(defvar zettel-workspace-daemon--departure-continuation)
(defvar zettel-workspace-daemon--departure-deadline)
(defvar zettel-workspace-daemon--departure-timer)
(defvar zettel-workspace-daemon-mode-line-segment)
(defvar zettel-workspace-link-up-functions)
(defvar zettel-workspace-link-no-daemon-functions)
(defvar zettel-workspace-link-reconnect-interval-seconds)
(defvar zettel-workspace-link-reconnect-max-interval-seconds)

;;;; ---- Stub scripts ----

(defun zettel-workspace-itest-daemon--write-script (path body)
  "Write an executable shell script at PATH whose body is BODY."
  (with-temp-file path
    (insert "#!/bin/sh\n" body "\n"))
  (set-file-modes path #o755)
  path)

(defun zettel-workspace-itest-daemon--write-build-script (path body)
  "Write a stub build script at PATH that owes a build, and runs BODY as one.
Asked `--looks-fresh', it exits 1 and runs nothing."
  (zettel-workspace-itest-daemon--write-script
   path (concat "[ \"$1\" != --looks-fresh ] || exit 1\n" body)))

(defmacro zettel-workspace-itest-daemon--with-stubs (dir &rest body)
  "Run BODY with DIR bound to a fresh temp dir holding the stub scripts.
The stubs record their invocations by appending to files in DIR, which
is how a test proves a script ran — or, just as importantly, did not.

THE BOOT POLL IS THE RESOLUTION OF EVERY WAIT HERE.  Production polls for
`daemon.addr' every `zettel-workspace-daemon-boot-poll-interval-seconds'
\(250ms by default), and both an address and a passed deadline are only
NOTICED on a tick, so every scenario would pay up to a quarter second for
what already stands.  Nothing being tested is about the interval's length,
so the poll runs at 20ms here."
  (declare (indent 1) (debug (symbolp body)))
  `(zettel-workspace-test--with-temp-dir ,dir "zettel-workspace-itest-boot-"
     (let ((zettel-workspace-daemon-boot-poll-interval-seconds 0.02)
           ;; Each scenario's spawns are its own, so no batch of them reads
           ;; as one launcher's crash loop.
           (zettel-workspace-daemon--recent-spawns nil))
       ,@body)))

(defun zettel-workspace-itest-daemon--record-shell (command path)
  "Return shell that runs COMMAND and lands its stdout at PATH ATOMICALLY.

A PLAIN REDIRECT CREATES THE FILE BEFORE THE CONTENT REACHES IT, and every
reader here waits on the file APPEARING and then asserts on its whole
content -- so a reader arriving inside that window sees an empty file or a
prefix of the answer and fails on a mismatch that has nothing to do with
what the scenario is testing.  Writing beside the target and renaming makes
the file's existence and its completeness the same fact, because a rename
within one directory is atomic."
  (format "%s > %s.partial\nmv %s.partial %s" command path path path))

(defun zettel-workspace-itest-daemon--ran-p (dir name)
  "Return non-nil when the stub NAME recorded a run in DIR."
  (file-exists-p (expand-file-name name dir)))

(defmacro zettel-workspace-itest-daemon--with-claim-probe (daemon &rest body)
  "Run BODY with the boot-claim probe answering for DAEMON\='s own process.

THE FAKE DAEMON TAKES NO REAL BOOT CLAIM -- it is not the daemon binary
and never touches `daemon.lock\=' -- so the probe cannot be run for real
against it.  What the claim MEANS is modelled exactly: the real daemon
holds it for the lifetime of its process and the kernel frees it when
that process ends, so the fake\='s own process liveness is the answer."
  (declare (indent 1) (debug (symbolp body)))
  `(cl-letf (((symbol-function 'zettel-workspace--frontend-probe-boot-claim)
              (lambda (_binary _state-dir on-exit)
                (funcall on-exit
                         (if (process-live-p (zettel-workspace-itest-daemon-process ,daemon))
                             zettel-workspace-daemon--claim-held-status
                           zettel-workspace-daemon--claim-free-status)))))
     ,@body))

(defun zettel-workspace-itest-daemon--expire-boot-wait ()
  "Bring the standing boot wait to its deadline, so its next poll finds it past.
No scenario lives through a timeout: what is asserted is that production's
own poll notices the deadline and how it is surfaced, never how long it was."
  (zettel-workspace-itest--wait-until
   (lambda () (timerp zettel-workspace-daemon--boot-timer))
   nil "the boot wait to stand")
  (setq zettel-workspace-daemon--boot-deadline 0))

(defun zettel-workspace-itest-daemon--expire-departure-wait ()
  "Bring the standing departure wait to its deadline, as
`zettel-workspace-itest-daemon--expire-boot-wait' does the boot wait."
  (zettel-workspace-itest--wait-until
   (lambda () (timerp zettel-workspace-daemon--departure-timer))
   nil "the departure wait to stand")
  (setq zettel-workspace-daemon--departure-deadline 0))

(defun zettel-workspace-itest-daemon--take-departure-tick ()
  "Cancel the scheduled departure tick without discarding its state.
The test can then call `zettel-workspace-daemon--departure-tick' at the exact
boundary it is asserting, without a scheduler race in between."
  (unless (and zettel-workspace-daemon--departure-timer
               (numberp zettel-workspace-daemon--departure-deadline)
               (functionp zettel-workspace-daemon--departure-continuation))
    (error "zettel-workspace-itest: incomplete departure wait timer=%S deadline=%S continuation=%S"
           zettel-workspace-daemon--departure-timer
           zettel-workspace-daemon--departure-deadline
           zettel-workspace-daemon--departure-continuation))
  (let ((deadline zettel-workspace-daemon--departure-deadline)
        (continuation zettel-workspace-daemon--departure-continuation))
    (zettel-workspace-daemon--cancel-departure-wait)
    (setq zettel-workspace-daemon--departure-deadline deadline
          zettel-workspace-daemon--departure-continuation continuation)))

(defun zettel-workspace-itest-daemon--lines (path)
  "Return the non-empty lines of the record a stub script left at PATH."
  (with-temp-buffer
    (insert-file-contents path)
    (split-string (buffer-string) "\n" t)))

(defun zettel-workspace-itest-daemon--line-count (path)
  "Return the number of lines PATH holds, or 0 when it does not exist yet.
A stub script appends one line per invocation, so this is how a scenario
counts exactly how many times it ran."
  (if (file-exists-p path)
      (length (zettel-workspace-itest-daemon--lines path))
    0))

;;;; ---- An answering daemon is adopted ----

(ert-deftest zettel-workspace-itest-daemon-answering-daemon-is-adopted ()
  "A daemon that answers DaemonHealth is ADOPTED: no build, no start.
Ruled at kickoff: Emacs adopts any daemon that answers and only builds
and starts one when daemon.addr is absent or answers nothing.  Adopting one
this Emacs did not spawn is the normal path and not a fault, but the log
says at INFO which daemon the session attached to."
  ;; Arrange.
  (zettel-workspace-itest--with-fake-daemon daemon
    (zettel-workspace-itest--with-cold-start
      (zettel-workspace-itest-daemon--with-stubs boot-dir
        (let* ((build (zettel-workspace-itest-daemon--write-build-script
                       (expand-file-name "build.sh" boot-dir)
                       (format "touch %sbuild-ran" boot-dir)))
               (start (zettel-workspace-itest-daemon--write-script
                       (expand-file-name "start.sh" boot-dir)
                       (format "touch %sstart-ran" boot-dir)))
               (zettel-workspace-daemon-build-script build)
               (zettel-workspace-daemon-command (list start))
               (zettel-workspace-link-up-functions nil)
               (zettel-workspace-link-no-daemon-functions nil))
          ;; Act.
          (zettel-workspace-daemon-ensure)
          (zettel-workspace-itest--await-call daemon "DaemonHealth")
          ;; Assert.
          (should-not (zettel-workspace-itest-daemon--ran-p boot-dir "build-ran"))
          (should-not (zettel-workspace-itest-daemon--ran-p boot-dir "start-ran"))
          ;; "adopt it ... `zettel-workspace-link-connect'" — adoption means the
          ;; link actually comes up, not merely that the probe was asked.
          (zettel-workspace-itest--wait-until (lambda () (zettel-workspace-link-up-p))
                                        nil "the link to come up")
          (should (zettel-workspace-link-up-p))
          ;; Adopting means standing the ONE `WatchDaemon' stream this link
          ;; holds, on the daemon that answered — not just answering the
          ;; probe and going no further.
          (zettel-workspace-itest--await-subscriber daemon "daemon")
          (should (zettel-workspace-itest--subscribers daemon "daemon"))
          (zettel-workspace-itest--await-log daemon "elisp.daemon.foreign-adopted" "info"))))))

(ert-deftest zettel-workspace-itest-daemon-unhealthy-daemon-is-still-adopted ()
  "An UNHEALTHY daemon is still a daemon: adopted, never killed.
UNHEALTHY IS AN ANSWER; only a transport failure means there is no
daemon there.  Its faults carry dynamic detail strings, and the user must be
able to see what is wrong with the daemon they just adopted."
  ;; Arrange.
  (zettel-workspace-itest--with-fake-daemon daemon
    (let* ((fault '((detail . "store socket unreachable")
                    (wsmReadOnly . ())))
           (response `((success . ((unhealthy . ((faults . [,fault]))))))))
      (zettel-workspace-itest--script daemon "DaemonHealth" response))
    (zettel-workspace-itest--with-cold-start
      (zettel-workspace-itest-daemon--with-stubs boot-dir
        (let* ((start (zettel-workspace-itest-daemon--write-script
                       (expand-file-name "start.sh" boot-dir)
                       (format "touch %sstart-ran" boot-dir)))
               (zettel-workspace-daemon-command (list start))
               (zettel-workspace-link-up-functions nil)
               (zettel-workspace-link-no-daemon-functions nil))
          ;; Act.
          (zettel-workspace-daemon-ensure)
          (zettel-workspace-itest--await-call daemon "DaemonHealth")
          ;; Assert.
          (should-not (zettel-workspace-itest-daemon--ran-p boot-dir "start-ran"))
          ;; "adopt it ... `zettel-workspace-link-connect'" — UNHEALTHY IS AN
          ;; ANSWER, so it is adopted the same way a healthy one is: link up,
          ;; `WatchDaemon' standing.
          (zettel-workspace-itest--wait-until (lambda () (zettel-workspace-link-up-p))
                                        nil "the link to come up")
          (should (zettel-workspace-link-up-p))
          (zettel-workspace-itest--await-subscriber daemon "daemon")
          (should (zettel-workspace-itest--subscribers daemon "daemon"))
          ;; Assert: the faults are surfaced, not swallowed.
          (zettel-workspace-itest--wait-until
           (lambda () (get-buffer "*zettel-workspace-health*"))
           nil "the health buffer")
          (with-current-buffer "*zettel-workspace-health*"
            (should (string-match-p "store socket unreachable" (buffer-string))))
          ;; The buffer alone is not a warning; the production log must carry
          ;; the unhealthy adoption at `warn' level too.
          (zettel-workspace-itest--await-log daemon "elisp.daemon.adopted-unhealthy" "warn"))))))

;;;; ---- No daemon.addr: build, then start ----

(ert-deftest zettel-workspace-itest-daemon-absent-addr-builds-then-spawns-the-daemon-command ()
  "With no daemon.addr, cold start runs the build script, then the daemon command.
The build script does its own build-if-stale work; Emacs only invokes it.
What the spawned process recorded is what the OS handed it, so a launcher
that composed a flag or an environment entry and then dropped it fails here:
- its argv is exactly the account-root flags the daemon requires, expanded;
- `ZETTEL_STATE_DIR' is this Emacs's one state root, for a daemon that
  inherited a different one would publish its address where nobody looks."
  ;; Arrange.
  (zettel-workspace-itest--with-fake-daemon daemon
    (let ((state-dir (zettel-workspace-itest-daemon-state-dir daemon)))
      (zettel-workspace-itest--stop-daemon daemon t)
      (zettel-workspace-itest--with-cold-start
        (zettel-workspace-itest-daemon--with-stubs boot-dir
          (let* ((build (zettel-workspace-itest-daemon--write-build-script
                         (expand-file-name "build.sh" boot-dir)
                         (format "touch %sbuild-ran" boot-dir)))
                 ;; The argv lands last, so its presence is all of the record's.
                 (start (zettel-workspace-itest-daemon--write-script
                         (expand-file-name "start.sh" boot-dir)
                         (concat
                          (zettel-workspace-itest-daemon--record-shell
                           "printf '%s' \"$ZETTEL_STATE_DIR\""
                           (expand-file-name "state-dir" boot-dir))
                          "\n"
                          (zettel-workspace-itest-daemon--record-shell
                           "printf '%s\\n' \"$@\""
                           (expand-file-name "argv" boot-dir)))))
                 (zettel-workspace-daemon-build-script build)
                 (zettel-workspace-daemon-command (list start))
                 (zettel-workspace-daemon-default-config-dir "~/itest-default-root")
                 (zettel-workspace-daemon-multi-repo-config-dir "~/itest-multi-root")
                 (zettel-workspace-link-up-functions nil)
                 (zettel-workspace-link-no-daemon-functions nil))
            ;; Act.
            (zettel-workspace-daemon-ensure)
            (zettel-workspace-itest--wait-until
             (lambda () (zettel-workspace-itest-daemon--ran-p boot-dir "argv"))
             nil "the daemon command to record its arguments")
            ;; Assert.
            (should (zettel-workspace-itest-daemon--ran-p boot-dir "build-ran"))
            (let ((argv (zettel-workspace-itest-daemon--lines
                         (expand-file-name "argv" boot-dir))))
              (should (equal argv (cdr (zettel-workspace-daemon--argv))))
              (should (equal (cadr (member "--default-config-dir" argv))
                             (expand-file-name "~/itest-default-root")))
              (should (equal (cadr (member "--multi-repo-config-dir" argv))
                             (expand-file-name "~/itest-multi-root"))))
            (should (equal (mapcar #'file-name-as-directory
                                   (zettel-workspace-itest-daemon--lines
                                    (expand-file-name "state-dir" boot-dir)))
                           (list (file-name-as-directory
                                  (expand-file-name state-dir)))))))))))

(ert-deftest zettel-workspace-itest-daemon-links-up-once-the-addr-appears ()
  "Cold start finishes by connecting, once the started daemon publishes.
Waiting is done with a timer against a deadline, never a sleep — the
whole point is that Emacs stays responsive while the daemon boots."
  ;; Arrange.
  (zettel-workspace-itest--with-fake-daemon daemon
    (let ((binary (zettel-workspace-itest--ensure-binary)))
      (zettel-workspace-itest--stop-daemon daemon t)
      (zettel-workspace-itest--with-cold-start
        (zettel-workspace-itest-daemon--with-stubs boot-dir
          (let* ((build (zettel-workspace-itest-daemon--write-build-script
                         (expand-file-name "build.sh" boot-dir) "exit 0"))
                 ;; The stub daemon IS the fake: `exec' replaces the stub, so
                 ;; the process Emacs spawned and supervises is the fake
                 ;; itself, and it publishes daemon.addr into the one state
                 ;; root exactly as the real daemon does.
                 (start (zettel-workspace-itest-daemon--write-script
                         (expand-file-name "start.sh" boot-dir)
                         (format "exec %s" (shell-quote-argument binary))))
                 (zettel-workspace-daemon-build-script build)
                 (zettel-workspace-daemon-command (list start))
                 (zettel-workspace-daemon-boot-timeout-seconds 10)
                 (zettel-workspace-link-reconnect-interval-seconds 0.05)
                 (zettel-workspace-link-reconnect-max-interval-seconds 0.2)
                 (zettel-workspace-link-up-functions nil)
                 (zettel-workspace-link-no-daemon-functions nil))
            ;; Act.
            (zettel-workspace-daemon-ensure)
            ;; Assert.
            (zettel-workspace-itest--wait-until (lambda () (zettel-workspace-link-up-p))
                                          nil "the link to come up")
            (should (zettel-workspace-link-up-p))
            ;; THIS Emacs spawned this daemon itself (cold start's
            ;; build-and-start path), so the log says at INFO that it is its
            ;; own, and never that it is foreign.
            (zettel-workspace-itest--await-log daemon "elisp.daemon.own-adopted" "info")
            (should-not (zettel-workspace-itest--logged-p daemon "elisp.daemon.foreign-adopted"))))))))

;;;; ---- A stale address ----

(ert-deftest zettel-workspace-itest-daemon-stale-addr-is-treated-as-absent ()
  "An address nothing answers is a STALE FILE: treated as absent, warned.
A transport failure against daemon.addr proves there is no daemon, which
is a different fact from an unhealthy one."
  ;; Arrange.
  (zettel-workspace-itest--with-fake-daemon daemon
    (let ((addr-file (zettel-workspace-itest--addr-file
                      (zettel-workspace-itest-daemon-state-dir daemon))))
      (zettel-workspace-itest--stop-daemon daemon t)
      ;; A leftover address pointing at a port nothing listens on.
      (with-temp-file addr-file (insert "127.0.0.1:1\n"))
      (zettel-workspace-itest--with-cold-start
        (zettel-workspace-itest-daemon--with-stubs boot-dir
          (let* ((build (zettel-workspace-itest-daemon--write-build-script
                         (expand-file-name "build.sh" boot-dir)
                         (format "touch %sbuild-ran" boot-dir)))
                 (start (zettel-workspace-itest-daemon--write-script
                         (expand-file-name "start.sh" boot-dir)
                         (format "touch %sstart-ran" boot-dir)))
                 (zettel-workspace-daemon-build-script build)
                 (zettel-workspace-daemon-command (list start))
                 (zettel-workspace-daemon-boot-timeout-seconds 2)
                 (zettel-workspace-link-up-functions nil)
                 (zettel-workspace-link-no-daemon-functions nil))
            ;; Act.
            (zettel-workspace-daemon-ensure)
            ;; Assert: the stale file is warned about and the build proceeds.
            (zettel-workspace-itest--wait-until
             (lambda () (zettel-workspace-itest--logged-p daemon "elisp.daemon.stale-addr"
                                                    "warn"))
             nil "the stale-addr warning")
            (zettel-workspace-itest--wait-until
             (lambda () (zettel-workspace-itest-daemon--ran-p boot-dir "build-ran"))
             nil "the build script to run")
            (should (zettel-workspace-itest-daemon--ran-p boot-dir "build-ran"))
            ;; "treated as absent" — absent means the FULL absent sequence,
            ;; build AND start, not merely the build half of it.
            (zettel-workspace-itest--wait-until
             (lambda () (zettel-workspace-itest-daemon--ran-p boot-dir "start-ran"))
             nil "the daemon command to run")
            (should (zettel-workspace-itest-daemon--ran-p boot-dir "start-ran"))))))))

;;;; ---- A boot that never publishes daemon.addr ----

(ert-deftest zettel-workspace-itest-daemon-boot-that-never-publishes-times-out-loudly ()
  "A started daemon that never publishes daemon.addr times out, not hangs.
The timeout is logged at ERROR, where the remediation loop that reads these
runs by level finds it, and told to the user who asked.  It is NOT reported
as a build failure: this build succeeded, and a mode line reading \"daemon:
build failed\" would send the user to fix a build that is fine."
  ;; Arrange.
  (zettel-workspace-itest--with-fake-daemon daemon
    (zettel-workspace-itest--stop-daemon daemon t)
    (zettel-workspace-itest--with-cold-start
      (zettel-workspace-itest-daemon--with-stubs boot-dir
        (let* ((build (zettel-workspace-itest-daemon--write-build-script
                       (expand-file-name "build.sh" boot-dir) "exit 0"))
               ;; Starts and idles WITHOUT ever writing daemon.addr.
               (start (zettel-workspace-itest-daemon--write-script
                       (expand-file-name "start.sh" boot-dir) "exec sleep 30"))
               (zettel-workspace-daemon-build-script build)
               (zettel-workspace-daemon-command (list start))
               (zettel-workspace-link-up-functions nil)
               (zettel-workspace-link-no-daemon-functions nil)
               (messages nil))
          (cl-letf (((symbol-function 'message)
                     (lambda (fmt &rest args)
                       (push (if args (apply #'format fmt args) fmt) messages)
                       nil)))
            ;; Act: the INTERACTIVE ensure, which is what a user reaches.
            (zettel-workspace-frontend-daemon-ensure)
            (zettel-workspace-itest-daemon--expire-boot-wait)
            ;; Assert: the timeout reaches the log and the echo area ...
            (zettel-workspace-itest--await-log daemon "elisp.daemon.boot-timeout" "error")
            (zettel-workspace-itest--wait-until
             (lambda () (seq-some (lambda (m) (string-match-p "NOT ready" m)) messages))
             nil "the boot timeout to be surfaced to the user"))
          ;; ... no link ever comes up from a daemon that never published ...
          (should-not (zettel-workspace-link-up-p))
          ;; ... and the build state is untouched.  The segment may be
          ;; carrying the short-lived "stack built in N.Ns" note from the
          ;; build that SUCCEEDED; what it must never say is that the build
          ;; failed.
          (should (null zettel-workspace-daemon-build-failure))
          (should-not (equal zettel-workspace-daemon-mode-line-segment
                             "daemon: build failed")))))))

;;;; ---- The default daemon command and no argv ----

(defconst zettel-workspace-itest-daemon--module-root
  (file-name-as-directory
   (expand-file-name "../../.." (file-name-directory (or load-file-name
                                                   buffer-file-name
                                                   default-directory))))
  "Absolute path to the repository's root directory.
Captured AT LOAD TIME, the way daemon.el captures its own root: inside an
ERT body `load-file-name' is already nil, so deriving it there would ask
the test to know the path the module derives for itself.")

(ert-deftest zettel-workspace-itest-daemon-command-defaults-to-the-module-binary ()
  "With no command set, the daemon started is the module's own binary.
A wrong default binary path would silently point cold start at nothing.
This suite file lives in the same `lisp/' directory as daemon.el, so the
root is derived here without the module's own notion of it."
  (let ((zettel-workspace-daemon-command nil))
    (should (equal (zettel-workspace-daemon--base-command)
                   (list (expand-file-name "src/daemon/bin/zettel"
                                           zettel-workspace-itest-daemon--module-root))))))

;;;; ---- A build failure ----

(ert-deftest zettel-workspace-itest-daemon-build-failure-is-surfaced-and-only-the-user-retries ()
  "A failed build stops cold start, is shown, and is retried by the user alone.
NO daemon command runs: starting a daemon from a build that failed would run
a stale or broken binary and call it success.  With no automatic retry the
failure's own surfaces are the whole recovery path: a warning, the build's
output in a buffer and the mode line.  The build runs exactly once from cold
start's own ensure, and once more from the interactive one."
  ;; Arrange.
  (zettel-workspace-itest--with-fake-daemon daemon
    (zettel-workspace-itest--stop-daemon daemon t)
    (zettel-workspace-itest--with-cold-start
      (zettel-workspace-itest-daemon--with-stubs boot-dir
        (let* ((counter (expand-file-name "build-count" boot-dir))
               (build (zettel-workspace-itest-daemon--write-build-script
                       (expand-file-name "build.sh" boot-dir)
                       (format "echo run >> %s\necho 'compile error: undefined symbol' >&2\nexit 1"
                               counter)))
               (start (zettel-workspace-itest-daemon--write-script
                       (expand-file-name "start.sh" boot-dir)
                       (format "touch %sstart-ran" boot-dir)))
               (zettel-workspace-daemon-build-script build)
               (zettel-workspace-daemon-command (list start))
               (zettel-workspace-link-up-functions nil)
               (zettel-workspace-link-no-daemon-functions nil))
          ;; Act: the automatic cold start.
          (zettel-workspace-daemon-ensure)
          ;; Assert: the warning, the output and the mode line, each its own
          ;; fact and waited for as one.
          (zettel-workspace-itest--await-log daemon "elisp.daemon.build-failed" "warn")
          (zettel-workspace-itest--wait-until
           (lambda ()
             (when-let* ((buffer (get-buffer "*zettel-workspace-build-frontend*")))
               (with-current-buffer buffer
                 (string-match-p "compile error" (buffer-string)))))
           nil "the build output to be captured")
          (zettel-workspace-itest--wait-until
           (lambda () (equal zettel-workspace-daemon-mode-line-segment "daemon: build failed"))
           nil "the build-failure mode-line segment")
          ;; Assert: one run so far, and nothing started from it.
          (should (= 1 (zettel-workspace-itest-daemon--line-count counter)))
          (should-not (zettel-workspace-itest-daemon--ran-p boot-dir "start-ran"))
          ;; Act: the interactive ensure is the retry.
          (zettel-workspace-frontend-daemon-ensure)
          ;; Assert.
          (zettel-workspace-itest--wait-until
           (lambda () (= 2 (zettel-workspace-itest-daemon--line-count counter)))
           nil "the interactive retry to run the build a second time"))))))

;;;; ---- Audit-2 additions (R-SUITE-2) ----
;;
;; Findings 39-42 of docs/archive/overhaul/reports/elisp-suite-audit-2.md.  Kept in
;; their own section so they merge cleanly beside concurrent edits above.

(declare-function zettel-workspace-frontend-daemon-restart "daemon")
(declare-function zettel-workspace-link-connect "daemon-link")
(declare-function zettel-workspace-itest--script "test-integration-helpers")
(defvar zettel-workspace-daemon-build-failure)

;; audit-2 #39
(ert-deftest zettel-workspace-itest-daemon-health-error-arm-is-still-adopted ()
  "A daemon that REFUSES the health question still answered it: adopt it.
elisp.md: \"Emacs adopts any daemon that answers DaemonHealth\".
`DaemonHealthError' declares no arms at all, so `{}' is the legal whole
of a refusal — something is serving on that address, which is the only
question cold start is asking, so the refusal is a WARNING beside the
adoption rather than a reason to build and start a second daemon."
  ;; Arrange.
  (zettel-workspace-itest--with-fake-daemon daemon
    (zettel-workspace-itest--script daemon "DaemonHealth" '((error . ())))
    (zettel-workspace-itest--with-cold-start
      (zettel-workspace-itest-daemon--with-stubs boot-dir
        (let* ((build (zettel-workspace-itest-daemon--write-build-script
                       (expand-file-name "build.sh" boot-dir)
                       (format "touch %sbuild-ran" boot-dir)))
               (start (zettel-workspace-itest-daemon--write-script
                       (expand-file-name "start.sh" boot-dir)
                       (format "touch %sstart-ran" boot-dir)))
               (zettel-workspace-daemon-build-script build)
               (zettel-workspace-daemon-command (list start))
               (zettel-workspace-link-up-functions nil)
               (zettel-workspace-link-no-daemon-functions nil))
          ;; Act.
          (zettel-workspace-daemon-ensure)
          (zettel-workspace-itest--await-call daemon "DaemonHealth")
          ;; Assert: the refusal is surfaced ...
          (zettel-workspace-itest--await-log daemon "elisp.daemon.health-error" "warn")
          ;; ... nothing was built or started ...
          (should-not (zettel-workspace-itest-daemon--ran-p boot-dir "build-ran"))
          (should-not (zettel-workspace-itest-daemon--ran-p boot-dir "start-ran"))
          ;; ... and the daemon that refused is nonetheless the link's.
          (zettel-workspace-itest--wait-until (lambda () (zettel-workspace-link-up-p))
                                        nil "the link to come up")
          (should (zettel-workspace-link-up-p))
          (zettel-workspace-itest--await-subscriber daemon "daemon")
          (should (zettel-workspace-itest--subscribers daemon "daemon")))))))

;; audit-2 #42
(ert-deftest zettel-workspace-itest-daemon-no-daemon-hook-is-globally-registered ()
  "Cold start hangs off `zettel-workspace-link-no-daemon-functions' at LOAD time.
daemon.el registers `zettel-workspace-daemon-ensure' there, and every other
cold-start test scratch-binds the hook to nil and calls the ensure
directly — so the registration itself is unpinned everywhere else.  Here
`zettel-workspace-link-connect' is the ONLY thing called: the absence of
`daemon.addr' has to reach cold start through production's own wiring."
  ;; Arrange.
  (zettel-workspace-itest--with-fake-daemon daemon
    (zettel-workspace-itest--stop-daemon daemon t)
    (zettel-workspace-itest--with-cold-start
      (zettel-workspace-itest-daemon--with-stubs boot-dir
        (let* ((build (zettel-workspace-itest-daemon--write-build-script
                       (expand-file-name "build.sh" boot-dir)
                       (format "touch %sbuild-ran\nexit 0" boot-dir)))
               (start (zettel-workspace-itest-daemon--write-script
                       (expand-file-name "start.sh" boot-dir)
                       (format "touch %sstart-ran" boot-dir)))
               (zettel-workspace-daemon-build-script build)
               (zettel-workspace-daemon-command (list start))
               (zettel-workspace-daemon-boot-timeout-seconds 1.0))
          ;; Assert the wiring exists at all, then drive it.
          (should (memq #'zettel-workspace-daemon-ensure
                        (default-value 'zettel-workspace-link-no-daemon-functions)))
          ;; Act: NO ensure call anywhere here.
          (zettel-workspace-link-connect)
          ;; Assert.
          (zettel-workspace-itest--wait-until
           (lambda () (zettel-workspace-itest-daemon--ran-p boot-dir "build-ran"))
           nil "the no-daemon hook to reach cold start's build script")
          (should (zettel-workspace-itest-daemon--ran-p boot-dir "build-ran")))))))

;;;; ---- Audit-3 additions (R-SUITE-3) ----
;;
;; Findings 12-17 of docs/archive/overhaul/reports/elisp-suite-audit-3.md.  Kept in
;; their own section so they merge cleanly beside concurrent edits above.

;; audit-3 #12
(ert-deftest zettel-workspace-itest-daemon-restart-awaits-departure-before-ensuring ()
  "A restart asks the daemon to exit, awaits its departure, then ensures.
EMACS NEVER KILLS A DAEMON: the stop is `UpdateShutdownSchedule{now}' with an
operator reason naming this editor, the only shutdown that strands nothing.
The departure wait is a GATE, not a race with the ack.
R-RED-MISC: \"stop ack -> teardown -> await the departure -> ensure\".
One departure tick while the fake still answers must show no re-probe and
no ensure at all -- only a poll after it actually exits may run the
build-and-start half of the restart, for an ensure that ran while the
departing daemon still answered would re-adopt the daemon it asked to leave."
  ;; Arrange.
  (zettel-workspace-itest--with-fake-daemon daemon
    (zettel-workspace-itest-daemon--with-claim-probe daemon
      (zettel-workspace-itest--with-cold-start
	(zettel-workspace-itest-daemon--with-stubs boot-dir
          (let* ((build (zettel-workspace-itest-daemon--write-build-script
			 (expand-file-name "build.sh" boot-dir)
			 (format "touch %sbuild-ran" boot-dir)))
		 (start (zettel-workspace-itest-daemon--write-script
			 (expand-file-name "start.sh" boot-dir)
			 (format "touch %sstart-ran" boot-dir)))
		 (zettel-workspace-daemon-build-script build)
		 (zettel-workspace-daemon-command (list start))
		 (zettel-workspace-link-up-functions nil)
		 (zettel-workspace-link-no-daemon-functions nil))
            (zettel-workspace-daemon-ensure)
            (zettel-workspace-itest--wait-until (lambda () (zettel-workspace-link-up-p))
                                          nil "the link to come up")
            (let ((health-calls-before (length (zettel-workspace-itest--calls daemon "DaemonHealth"))))
              ;; Act: restart, but the fake is left running past its ack.
              (zettel-workspace-frontend-daemon-restart)
              (zettel-workspace-itest--await-call daemon "UpdateShutdownSchedule")
              (let ((body (car (zettel-workspace-itest--call-bodies
                                daemon "UpdateShutdownSchedule"))))
                (should (assq 'now body))
                (should (equal (zettel-workspace-itest--body-field
                                body 'now 'reason 'operator 'note)
                               "emacs")))
              (zettel-workspace-itest--await-log daemon "elisp.daemon.departure-waiting")
              ;; Assert: drive a complete pre-deadline poll while the fake is
              ;; still alive.  The timeout behavior has its own test below; this
              ;; subject fixes the deadline in the future so a host suspend
              ;; cannot select that other branch between two assertions.
              (setq zettel-workspace-daemon--departure-deadline most-positive-fixnum)
              (zettel-workspace-itest-daemon--take-departure-tick)
              (zettel-workspace-daemon--departure-tick)
              (should zettel-workspace-daemon--departure-timer)
              (should (= health-calls-before (length (zettel-workspace-itest--calls daemon "DaemonHealth"))))
              (should-not (zettel-workspace-itest-daemon--ran-p boot-dir "build-ran"))
              (should-not (zettel-workspace-itest-daemon--ran-p boot-dir "start-ran"))
              ;; Act: only now does the fake actually leave, on its own
              ;; control endpoint, for it has no shutdown scheduler to run
              ;; down.  THE PROCESS ENDING IS THE DEPARTURE, not the address
              ;; going away: the daemon withdraws `daemon.addr' at the START
              ;; of its shutdown and holds the boot claim until it ends.
              (zettel-workspace-itest--exit daemon)
              (zettel-workspace-itest--wait-until
               (lambda () (not (process-live-p
				(zettel-workspace-itest-daemon-process daemon))))
               nil "the stopped daemon's process to end")
              ;; Assert: the poll left standing finds the claim free, and the
              ;; ensure half proceeds.
              (zettel-workspace-itest--wait-until
               (lambda () (zettel-workspace-itest-daemon--ran-p boot-dir "build-ran"))
               nil "the restart's own ensure to run the build script")
              (should (zettel-workspace-itest-daemon--ran-p boot-dir "build-ran"))
              (zettel-workspace-itest--wait-until
               (lambda () (zettel-workspace-itest-daemon--ran-p boot-dir "start-ran"))
               nil "the restart's own ensure to start a daemon")
              (should (zettel-workspace-itest-daemon--ran-p boot-dir "start-ran")))))))))

;; audit-3 #12
(ert-deftest zettel-workspace-itest-daemon-restart-departure-timeout-aborts-with-the-still-live-daemon ()
  "A departure wait that times out aborts without adopting the old daemon.
`zettel-workspace-daemon-boot-timeout-seconds' doubles as the departure-wait
deadline (cross-suite note); a daemon that still holds the boot claim
inside it is not gone, so the restart must remain failed rather than
re-linking to the same process and reporting success."
  ;; Arrange.
  (zettel-workspace-itest--with-fake-daemon daemon
    (zettel-workspace-itest-daemon--with-claim-probe daemon
      (zettel-workspace-itest--with-cold-start
	(zettel-workspace-itest-daemon--with-stubs boot-dir
          (let* ((build (zettel-workspace-itest-daemon--write-build-script
			 (expand-file-name "build.sh" boot-dir)
			 (format "touch %sbuild-ran" boot-dir)))
		 (start (zettel-workspace-itest-daemon--write-script
			 (expand-file-name "start.sh" boot-dir)
			 (format "touch %sstart-ran" boot-dir)))
		 (zettel-workspace-daemon-build-script build)
		 (zettel-workspace-daemon-command (list start))
		 (zettel-workspace-link-up-functions nil)
		 (zettel-workspace-link-no-daemon-functions nil)
		 (messages nil))
            (zettel-workspace-daemon-ensure)
            (zettel-workspace-itest--wait-until (lambda () (zettel-workspace-link-up-p))
                                          nil "the link to come up")
            ;; Act: restart, but the fake is NEVER asked to exit -- it answers
            ;; the stop and simply keeps running, exactly like a departure
            ;; that never actually completes.
            (cl-letf (((symbol-function 'message)
                       (lambda (fmt &rest args)
			 (push (if args (apply #'format fmt args) fmt) messages)
			 nil)))
              (zettel-workspace-frontend-daemon-restart)
              (zettel-workspace-itest--await-call daemon "UpdateShutdownSchedule")
              (zettel-workspace-itest-daemon--expire-departure-wait)
              ;; Assert: the wait gives up and preserves a failed restart.
              (zettel-workspace-itest--await-log daemon "elisp.daemon.departure-timeout" "warn")
              (zettel-workspace-itest--await-log daemon "elisp.daemon.restart-abandoned" "error")
              (should (member "zettel: not restarted: the accepted daemon stop never completed"
                              messages)))
            (should-not (zettel-workspace-link-up-p))
            (should-not (zettel-workspace-itest-daemon--ran-p boot-dir "build-ran"))
            (should-not (zettel-workspace-itest-daemon--ran-p boot-dir "start-ran"))
            (should (process-live-p (zettel-workspace-itest-daemon-process daemon)))))))))

;; audit-3 #13
(ert-deftest zettel-workspace-itest-daemon-restart-abandoned-on-stop-refusal ()
  "A `nothingScheduled' refusal of the stop abandons the restart outright.
daemon.el: \"the refusal stands and the link is left alone\" -- ensuring
here would adopt the daemon it just asked to leave and report a restart
that never happened."
  ;; Arrange.
  (zettel-workspace-itest--with-fake-daemon daemon
    (zettel-workspace-itest--script daemon "UpdateShutdownSchedule"
                              '((error . ((nothingScheduled . ())))))
    (zettel-workspace-itest--with-cold-start
      (zettel-workspace-itest-daemon--with-stubs boot-dir
        (let* ((build (zettel-workspace-itest-daemon--write-build-script
                       (expand-file-name "build.sh" boot-dir)
                       (format "touch %sbuild-ran" boot-dir)))
               (start (zettel-workspace-itest-daemon--write-script
                       (expand-file-name "start.sh" boot-dir)
                       (format "touch %sstart-ran" boot-dir)))
               (zettel-workspace-daemon-build-script build)
               (zettel-workspace-daemon-command (list start))
               (zettel-workspace-daemon-boot-timeout-seconds 2.0)
               (zettel-workspace-link-up-functions nil)
               (zettel-workspace-link-no-daemon-functions nil)
               (messages nil))
          (zettel-workspace-daemon-ensure)
          (zettel-workspace-itest--wait-until (lambda () (zettel-workspace-link-up-p))
                                        nil "the link to come up")
          (cl-letf (((symbol-function 'message)
                     (lambda (fmt &rest args)
                       (push (if args (apply #'format fmt args) fmt) messages)
                       nil)))
            ;; Act.
            (zettel-workspace-frontend-daemon-restart)
            (zettel-workspace-itest--await-call daemon "UpdateShutdownSchedule")
            ;; Assert: the refusal and the abandonment are both on the record.
            (zettel-workspace-itest--await-log daemon "elisp.daemon.stop-refused" "error")
            (zettel-workspace-itest--await-log daemon "elisp.daemon.restart-abandoned" "error")
            (zettel-workspace-itest--wait-until
             (lambda () (seq-some (lambda (m) (string-match-p "not restarted: daemon refused" m)) messages))
             3 "the abandonment to be told to the user"))
          ;; Assert: nothing was built or started, the link never came down,
          ;; and the fake is still there to prove nothing killed it.
          (should-not (zettel-workspace-itest-daemon--ran-p boot-dir "build-ran"))
          (should-not (zettel-workspace-itest-daemon--ran-p boot-dir "start-ran"))
          (should (zettel-workspace-link-up-p))
          (should (process-live-p (zettel-workspace-itest-daemon-process daemon))))))))

;; audit-3 #13
(ert-deftest zettel-workspace-itest-daemon-restart-abandoned-on-stop-transport-failure ()
  "An UNREACHABLE stop (a transport failure, not a refused arm) also abandons.
daemon.el treats a transport failure on the stop exactly like a refused
arm: the link is left alone rather than risk re-adopting a daemon that
never actually heard the ask."
  ;; Arrange.
  (zettel-workspace-itest--with-fake-daemon daemon
    (zettel-workspace-itest--with-cold-start
      (zettel-workspace-itest-daemon--with-stubs boot-dir
        (let* ((build (zettel-workspace-itest-daemon--write-build-script
                       (expand-file-name "build.sh" boot-dir)
                       (format "touch %sbuild-ran" boot-dir)))
               (start (zettel-workspace-itest-daemon--write-script
                       (expand-file-name "start.sh" boot-dir)
                       (format "touch %sstart-ran" boot-dir)))
               (zettel-workspace-daemon-build-script build)
               (zettel-workspace-daemon-command (list start))
               (zettel-workspace-daemon-boot-timeout-seconds 2.0)
               (zettel-workspace-link-up-functions nil)
               (zettel-workspace-link-no-daemon-functions nil))
          (zettel-workspace-daemon-ensure)
          (zettel-workspace-itest--wait-until (lambda () (zettel-workspace-link-up-p))
                                        nil "the link to come up")
          ;; Arrange: hold the stop's ANSWER open and sever its connection,
          ;; which is a transport failure and never a daemon-authored arm.
          (zettel-workspace-itest--gate daemon "UpdateShutdownSchedule")
          (unwind-protect
              (progn
                ;; Act.
                (zettel-workspace-itest--sever-call
                 daemon "UpdateShutdownSchedule" #'zettel-workspace-frontend-daemon-restart)
                ;; Assert: the transport failure, not a refusal, is what is
                ;; logged, and the restart still abandons.
                (zettel-workspace-itest--await-log daemon "elisp.daemon.stop-failed" "error")
                (zettel-workspace-itest--await-log daemon "elisp.daemon.restart-abandoned" "error"))
            (zettel-workspace-itest--release-gate daemon "UpdateShutdownSchedule"))
          ;; Assert: nothing was built or started and the link is untouched.
          (should-not (zettel-workspace-itest-daemon--ran-p boot-dir "build-ran"))
          (should-not (zettel-workspace-itest-daemon--ran-p boot-dir "start-ran"))
          (should (zettel-workspace-link-up-p)))))))

;; audit-3 #14
(ert-deftest zettel-workspace-itest-daemon-restart-with-no-link-is-just-the-ensure ()
  "With no link standing, a restart is nothing but the ensure.
fanout §11; daemon.el: \"nothing to stop\".  No `daemon.addr', no link ->
the restart never sends `UpdateShutdownSchedule' at all, and its whole
effect is cold start's own build-and-start-and-link sequence."
  ;; Arrange: no daemon.addr and no link.
  (zettel-workspace-itest--with-fake-daemon daemon
    (let ((binary (zettel-workspace-itest--ensure-binary))
          (state-dir (zettel-workspace-itest-daemon-state-dir daemon)))
      (zettel-workspace-itest--stop-daemon daemon t)
      (zettel-workspace-itest--with-cold-start
        (zettel-workspace-itest-daemon--with-stubs boot-dir
          (let* ((build (zettel-workspace-itest-daemon--write-build-script
                         (expand-file-name "build.sh" boot-dir)
                         (format "touch %sbuild-ran" boot-dir)))
                 (start (zettel-workspace-itest-daemon--write-script
                         (expand-file-name "start.sh" boot-dir)
                         (format "exec %s" (shell-quote-argument binary))))
                 (zettel-workspace-daemon-build-script build)
                 (zettel-workspace-daemon-command (list start))
                 (zettel-workspace-daemon-boot-timeout-seconds 10)
                 (zettel-workspace-link-reconnect-interval-seconds 0.05)
                 (zettel-workspace-link-reconnect-max-interval-seconds 0.2)
                 (zettel-workspace-link-up-functions nil)
                 (zettel-workspace-link-no-daemon-functions nil))
            (should-not (zettel-workspace-link-up-p))
            ;; Act.
            (zettel-workspace-frontend-daemon-restart)
            ;; Assert.
            (zettel-workspace-itest--await-log daemon "elisp.daemon.restart-nothing-to-stop" "info")
            (zettel-workspace-itest--wait-until
             (lambda () (zettel-workspace-itest-daemon--ran-p boot-dir "build-ran"))
             nil "the ensure's build script to run")
            (should (zettel-workspace-itest-daemon--ran-p boot-dir "build-ran"))
            (zettel-workspace-itest--wait-until (lambda () (zettel-workspace-link-up-p))
                                          nil "the link to come up")
            (should (zettel-workspace-link-up-p))
            ;; Assert: `UpdateShutdownSchedule' was never sent to the new
            ;; daemon -- there was never anything standing to stop.
            (let* ((address (zettel-workspace-itest--read-addr-file state-dir))
                   (live (zettel-workspace-itest--make-daemon :address address)))
              (should (null (zettel-workspace-itest--calls live "UpdateShutdownSchedule"))))))))))

;; audit-3 #14
(ert-deftest zettel-workspace-itest-daemon-stop-with-no-link-is-skipped-not-signalled ()
  "`zettel-workspace-frontend-daemon-stop' with no link stands never signals.
daemon.el: with `zettel-workspace-link-primary' nil there is nothing to stop --
a WARNING and a message are the whole reaction, and the callback still
runs (with nil) so a caller is never left hanging on one that will not
come."
  ;; Arrange: a fake stands but nothing ever links to it.
  (zettel-workspace-itest--with-fake-daemon daemon
    (should (null (zettel-workspace-link-primary)))
    (let (messages (outcome :unset))
      (cl-letf (((symbol-function 'message)
                 (lambda (fmt &rest args)
                   (push (if args (apply #'format fmt args) fmt) messages)
                   nil)))
        ;; Act.  A raw call, with no `condition-case': an unhandled signal
        ;; here would fail this test on its own, which is the whole proof
        ;; of "no signal".
        (zettel-workspace-frontend-daemon-stop (lambda (value) (setq outcome value)))
        ;; Assert: the callback ran with the explicit non-restart outcome.
        (should (eq (plist-get outcome :arm) :not-restarted))
        (should (equal (plist-get outcome :reason) "no daemon link is available")))
      (should (seq-some (lambda (m) (string-match-p "no daemon link to stop" m)) messages)))
    (should (zettel-workspace-itest--logged-p daemon "elisp.daemon.stop-skipped" "warn"))))

;; audit-3 #15
(ert-deftest zettel-workspace-itest-daemon-concurrent-ensure-is-single-flight ()
  "A second `zettel-workspace-daemon-ensure' while one is in flight is a no-op.
daemon.el `ensure-already-in-flight': a concurrent ensure is exactly how a
second daemon gets spawned beside a live one, so the daemon command must
run exactly once and only one `WatchDaemon' subscriber ever stands."
  ;; Arrange.
  (zettel-workspace-itest--with-fake-daemon daemon
    (let ((binary (zettel-workspace-itest--ensure-binary))
          (state-dir (zettel-workspace-itest-daemon-state-dir daemon)))
      (zettel-workspace-itest--stop-daemon daemon t)
      (zettel-workspace-itest--with-cold-start
        (zettel-workspace-itest-daemon--with-stubs boot-dir
          (let* ((build (zettel-workspace-itest-daemon--write-build-script
                         (expand-file-name "build.sh" boot-dir) "exit 0"))
                 (counter (expand-file-name "start-count" boot-dir))
                 (start (zettel-workspace-itest-daemon--write-script
                         (expand-file-name "start.sh" boot-dir)
                         (format "echo run >> %s\nexec %s"
                                 counter (shell-quote-argument binary))))
                 (zettel-workspace-daemon-build-script build)
                 (zettel-workspace-daemon-command (list start))
                 (zettel-workspace-daemon-boot-timeout-seconds 10)
                 (zettel-workspace-link-reconnect-interval-seconds 0.05)
                 (zettel-workspace-link-reconnect-max-interval-seconds 0.2)
                 (zettel-workspace-link-up-functions nil)
                 (zettel-workspace-link-no-daemon-functions nil))
            ;; Act: two back-to-back ensures, before the first has settled.
            (zettel-workspace-daemon-ensure)
            (zettel-workspace-daemon-ensure)
            ;; Assert: the second was refused as already in flight.
            (zettel-workspace-itest--await-log daemon "elisp.daemon.ensure-already-in-flight" "info")
            ;; Assert: the daemon command ran exactly once, and exactly one
            ;; `WatchDaemon' subscriber stands on the one daemon that came up.
            (zettel-workspace-itest--wait-until (lambda () (zettel-workspace-link-up-p))
                                          nil "the link to come up")
            (should (= 1 (zettel-workspace-itest-daemon--line-count counter)))
            (let* ((address (zettel-workspace-itest--read-addr-file state-dir))
                   (live (zettel-workspace-itest--make-daemon :address address)))
              (zettel-workspace-itest--await-subscriber live "daemon")
              (should (= 1 (length (zettel-workspace-itest--subscribers live "daemon")))))))))))

;; audit-3 #16
(ert-deftest zettel-workspace-itest-daemon-unhealthy-faults-all-kinds-reach-the-health-buffer ()
  "Every `DaemonFault' KIND, not just `wsmReadOnly', reaches the health buffer.
endpoint_daemon_health.proto declares seven typed kinds; whichever one a
daemon carries, adoption still happens (unhealthy is an answer) and the
fault's dynamic detail still renders -- the kind classifies the fault, it
does not gate whether the user gets to see it."
  (dolist (case
           (list (cons "adoption-window-expired"
                       '(adoptionWindowExpired
                         . ((workspace . ((id . "ws-1") (dir . "/tmp/ws-1"))))))
                 (cons "log-sink-poisoned"
                       '(logSinkPoisoned . ((sink . "emacs.jsonl"))))
                 (cons "successor-spawn-failed"
                       '(successorSpawnFailed . ((detail . "spawn refused: address in use"))))
                 (cons "prompts-dir-missing"
                       '(promptsDirMissing . ((path . "/does/not/exist/prompts"))))
                 (cons "wsm-read-only" '(wsmReadOnly . ()))
                 (cons "deploy-failed"
                       '(deployFailed
                         . ((build . ((step . "webapp") (detail . "tsc: 1 error") (log . "/l"))))))))
    (let* ((label (car case))
           (kind-cell (cdr case))
           (detail (format "audit-3-16 fault detail for %s" label))
           (fault (list (cons 'detail detail) kind-cell))
           (response `((success . ((unhealthy . ((faults . [,fault]))))))))
      ;; Arrange: a fresh fake and cold start per kind.
      (zettel-workspace-itest--with-fake-daemon daemon
        (zettel-workspace-itest--script daemon "DaemonHealth" response)
        (zettel-workspace-itest--with-cold-start
          (let ((zettel-workspace-link-up-functions nil)
                (zettel-workspace-link-no-daemon-functions nil))
            ;; Act.
            (zettel-workspace-daemon-ensure)
            (zettel-workspace-itest--await-call daemon "DaemonHealth")
            ;; Assert: adopted regardless of kind.
            (zettel-workspace-itest--wait-until
             (lambda () (zettel-workspace-link-up-p))
             nil (format "the link to come up for %s" label))
            (should (zettel-workspace-link-up-p))
            ;; Assert: this kind's own detail rendered.
            (zettel-workspace-itest--wait-until
             (lambda () (get-buffer "*zettel-workspace-health*"))
             nil (format "the health buffer for %s" label))
            (with-current-buffer "*zettel-workspace-health*"
              (should (string-match-p (regexp-quote detail) (buffer-string))))))))))

(provide 'test-integration-daemon)

;;; test-integration-daemon.el ends here
