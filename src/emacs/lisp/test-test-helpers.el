;;; test-test-helpers.el --- ERT tests for test-helpers.el's batch-only contract -*- lexical-binding: t; -*-

;;; Commentary:

;; Tests for the interactive-session safety gates in test-helpers.el.
;;
;; test-helpers.el is batch-only scaffolding; loaded into a live
;; interactive Emacs it must be an inert, loudly-announced no-op.  Each
;; test here simulates an interactive session by let-binding
;; `noninteractive' to nil and re-loading test-helpers.el (or invoking
;; the guard machinery directly), then asserts that exactly one
;; dangerous side effect stayed un-fired.
;;
;; The re-load is cheap in the interactive-simulated case because the
;; module reload (the expensive part) is itself one of the gated side
;; effects.
;;
;; Run with:
;;   emacs -batch -Q -l ert -l test-test-helpers.el -f ert-run-tests-batch-and-exit

;;; Code:

(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

(defconst zettel-workspace-test-helpers--dir
  (file-name-directory (or load-file-name buffer-file-name))
  "Directory containing test-helpers.el, for re-load tests.")

(defun zettel-workspace-test-helpers--reload ()
  "Re-load test-helpers.el under the ambient dynamic environment."
  (load (expand-file-name "test-helpers.el" zettel-workspace-test-helpers--dir)
        nil t))

(defmacro zettel-workspace-test-helpers--with-interactive-reload (&rest body)
  "Re-load test-helpers.el with `noninteractive' bound to nil, then run BODY.
Silences the interactive-load `display-warning' so batch output stays
clean; BODY runs after the load with the same bindings still active."
  (declare (indent 0))
  `(let ((noninteractive nil))
     (cl-letf (((symbol-function 'display-warning) (lambda (&rest _args) nil)))
       (zettel-workspace-test-helpers--reload))
     ,@body))

;;;; ---- Interactive load is inert ----

(ert-deftest zettel-workspace-test-helpers-merged-answer-without-omitted-is-the-last ()
  "A merged answer with nothing after its rows is the last extent, rows wrapped."
  (should (equal (zettel-workspace-test--merged-answer 7 '((:id "a")))
                 '(:arm :success
                   :value (:revision (:revision 7)
                           :extent (:arm :last :value (:rows (:rows ((:row (:id "a")))))))))))

(ert-deftest zettel-workspace-test-helpers-merged-answer-with-omitted-is-more ()
  "A merged answer with rows after it is the more extent, naming how many."
  (should (equal (zettel-workspace-test--merged-answer 7 '((:id "a")) 4)
                 '(:arm :success
                   :value (:revision (:revision 7)
                           :extent (:arm :more :value (:rows (:rows ((:row (:id "a")))) :omitted 4)))))))

(ert-deftest zettel-workspace-test-helpers-interactive-load-skips-guard-install ()
  "Interactive load must not fset boundary wrappers to guards."
  ;; Arrange: plant a marker impl on one registered wrapper.
  (let* ((sym 'zettel-workspace--frontend-artifact-exists-p)
         (marker (lambda (&rest _args) 'marker-result))
         (saved (symbol-function sym)))
    (unwind-protect
        (progn
          (fset sym marker)
          ;; Act: interactive re-load with install state cleared.
          (let ((zettel-workspace-test--external-guards-installed nil)
                (zettel-workspace-test--external-original-functions nil))
            (zettel-workspace-test-helpers--with-interactive-reload))
          ;; Assert: the marker survived — no guard was installed.
          (should (eq (symbol-function sym) marker)))
      (fset sym saved))))

(ert-deftest zettel-workspace-test-helpers-interactive-load-preserves-log-to-file ()
  "Interactive load must not disable `zettel-workspace-log-to-file'."
  ;; Arrange / Act
  (let ((zettel-workspace-log-to-file t))
    (zettel-workspace-test-helpers--with-interactive-reload
      ;; Assert
      (should zettel-workspace-log-to-file))))

(ert-deftest zettel-workspace-test-helpers-interactive-load-preserves-state-dir-env ()
  "Interactive load must not redirect ZETTEL_STATE_DIR."
  ;; Arrange: a sentinel value in a let-bound copy of the environment.
  (let ((process-environment
         (cons "ZETTEL_STATE_DIR=/sentinel-state-dir" process-environment)))
    ;; Act
    (zettel-workspace-test-helpers--with-interactive-reload
      ;; Assert
      (should (equal (getenv "ZETTEL_STATE_DIR") "/sentinel-state-dir")))))

(ert-deftest zettel-workspace-test-helpers-interactive-load-preserves-log-level-env ()
  "Interactive load must not override ZETTEL_LOG_LEVEL."
  ;; Arrange: a sentinel value in a let-bound copy of the environment.
  (let ((process-environment
         (cons "ZETTEL_LOG_LEVEL=warn" process-environment)))
    ;; Act
    (zettel-workspace-test-helpers--with-interactive-reload
      ;; Assert
      (should (equal (getenv "ZETTEL_LOG_LEVEL") "warn")))))

(ert-deftest zettel-workspace-test-helpers-batch-log-level-enables-debug-files ()
  "Batch module reloads must retain the harness's debug file threshold."
  ;; Arrange / Act: loading test-helpers.el established the batch environment.
  ;; Assert
  (should (equal (getenv "ZETTEL_LOG_LEVEL") "debug"))
  (should (eq (zettel-workspace--log-level-from-environment) 'debug)))

(ert-deftest zettel-workspace-test-helpers-batch-log-level-clock-holds-the-arm-instant ()
  "The batch window is read at the instant it was armed, however long the process
runs."
  ;; Arrange: the harness armed the window to end 300s after its instant.
  (let ((until (string-to-number (getenv "ZETTEL_LOG_LEVEL_UNTIL"))))
    ;; Act / Assert
    (should (= (funcall zettel-workspace--log-level-clock) (- until 300)))))

(ert-deftest zettel-workspace-test-helpers-batch-global-log-is-process-isolated ()
  "Each batch process writes load-time records in a state dir under its own temp
root."
  (let ((state-dir (file-name-as-directory (getenv "ZETTEL_STATE_DIR"))))
    (should (string-prefix-p state-dir
                             (expand-file-name zettel-workspace-log-file-name)))
    (should (string-prefix-p (file-name-as-directory zettel-workspace-test--temp-root) state-dir))))

(ert-deftest zettel-workspace-test-helpers-interactive-load-adds-no-merge-advice ()
  "Interactive load must not advise `zettel-workspace--workspace-merge-async'."
  ;; Arrange: record every advice-add fired during the load.
  (let ((calls nil))
    (cl-letf (((symbol-function 'advice-add)
               (lambda (&rest args) (push args calls))))
      ;; Act
      (zettel-workspace-test-helpers--with-interactive-reload))
    ;; Assert
    (should-not (assq 'zettel-workspace--workspace-merge-async calls))))

(ert-deftest zettel-workspace-test-helpers-interactive-load-adds-no-defer-advice ()
  "Interactive load must not advise `zettel-workspace--defer-to-main-thread'."
  ;; Arrange
  (let ((calls nil))
    (cl-letf (((symbol-function 'advice-add)
               (lambda (&rest args) (push args calls))))
      ;; Act
      (zettel-workspace-test-helpers--with-interactive-reload))
    ;; Assert
    (should-not (assq 'zettel-workspace--defer-to-main-thread calls))))

(ert-deftest zettel-workspace-test-helpers-interactive-load-skips-module-reload ()
  "Interactive load must not re-load the production module (loader.el)."
  ;; Arrange: any module file logging during the load proves a reload.
  (let ((log-calls nil))
    (cl-letf (((symbol-function 'zettel-workspace--emit-log)
               (lambda (&rest args) (push args log-calls))))
      ;; Act
      (zettel-workspace-test-helpers--with-interactive-reload))
    ;; Assert
    (should (null log-calls))))

;;;; ---- Background-priority gate ----

(ert-deftest zettel-workspace-test-helpers-background-gate-refuses-unset-marker ()
  "A batch run with no background-priority marker is refused."
  ;; Arrange / Act / Assert
  (should-error (zettel-workspace-test--require-background-priority nil t)))

(ert-deftest zettel-workspace-test-helpers-background-gate-refuses-empty-marker ()
  "A batch run whose marker is the empty string is refused."
  ;; Arrange / Act / Assert
  (should-error (zettel-workspace-test--require-background-priority "" t)))

(ert-deftest zettel-workspace-test-helpers-background-gate-names-the-helper ()
  "The refusal tells the reader how to run the suite: through tools/test/background.sh."
  ;; Arrange / Act
  (let ((err (should-error (zettel-workspace-test--require-background-priority nil t))))
    ;; Assert
    (should (string-match-p "tools/test/background\\.sh" (error-message-string err)))))

(ert-deftest zettel-workspace-test-helpers-background-gate-admits-marked-batch-run ()
  "A batch run carrying the marker tools/test/background.sh exports is admitted."
  ;; Arrange / Act / Assert
  (should-not (zettel-workspace-test--require-background-priority "nice-19" t)))

(ert-deftest zettel-workspace-test-helpers-background-gate-ignores-interactive-load ()
  "An interactive load is already inert, so it is never refused."
  ;; Arrange / Act / Assert
  (should-not (zettel-workspace-test--require-background-priority nil nil)))

(ert-deftest zettel-workspace-test-helpers-background-gate-ran-for-this-run ()
  "This very batch run reached its tests only because it carried the marker."
  ;; Arrange / Act
  (let ((marker (getenv "ZETTEL_BACKGROUND_PRIORITY")))
    ;; Assert
    (should (and marker (not (string-empty-p marker))))))

(ert-deftest zettel-workspace-test-helpers-interactive-load-warns ()
  "Interactive load must announce itself via `display-warning'."
  ;; Arrange
  (let ((warnings nil)
        (noninteractive nil))
    (cl-letf (((symbol-function 'display-warning)
               (lambda (type message &rest _) (push (cons type message) warnings))))
      ;; Act
      (zettel-workspace-test-helpers--reload))
    ;; Assert
    (should (assq 'zettel-workspace-test warnings))))

(ert-deftest zettel-workspace-test-helpers-interactive-load-skips-aaa-registration ()
  "Interactive load must not register the AAA sanity ert-deftest."
  ;; Arrange
  (let ((zettel-workspace-test--AAA-test-registered nil))
    ;; Act
    (zettel-workspace-test-helpers--with-interactive-reload
      ;; Assert: the registration flag was never flipped.
      (should-not zettel-workspace-test--AAA-test-registered))))

;;;; ---- Guard machinery behavior per session type ----

(ert-deftest zettel-workspace-test-helpers-install-guards-refuses-interactive ()
  "`zettel-workspace-test--install-external-guards' must refuse outside batch."
  ;; Arrange
  (let ((noninteractive nil)
        (zettel-workspace-test--external-guards-installed nil)
        (zettel-workspace-test--external-original-functions nil))
    ;; Act / Assert
    (should-error (zettel-workspace-test--install-external-guards))))

(ert-deftest zettel-workspace-test-helpers-guard-errors-in-batch ()
  "A guarded wrapper invoked unmocked in batch must signal, as always."
  ;; Arrange: ambient batch session; wrapper carries the installed guard.
  ;; Act / Assert
  (let ((err (should-error
              (zettel-workspace--frontend-artifact-exists-p "list"))))
    (should (string-match-p "EXTERNAL BOUNDARY UNMOCKED"
                            (error-message-string err)))))

(ert-deftest zettel-workspace-test-helpers-guard-interactive-passthrough ()
  "A leaked guard invoked interactively must delegate to the original."
  ;; Arrange: fake captured original for one wrapper.
  (let* ((fake (lambda (&rest args) (cons 'fake-result args)))
         (noninteractive nil)
         (zettel-workspace-test--external-original-functions
          (list (cons 'zettel-workspace--frontend-artifact-exists-p fake))))
    (cl-letf (((symbol-function 'display-warning) (lambda (&rest _args) nil)))
      ;; Act / Assert
      (should (equal (zettel-workspace--frontend-artifact-exists-p "list")
                     '(fake-result "list"))))))

(ert-deftest zettel-workspace-test-helpers-guard-interactive-passthrough-warns ()
  "The interactive passthrough must warn so the leak is visible."
  ;; Arrange
  (let* ((warnings nil)
         (noninteractive nil)
         (zettel-workspace-test--external-original-functions
          (list (cons 'zettel-workspace--frontend-artifact-exists-p
                      (lambda (&rest _args) nil)))))
    (cl-letf (((symbol-function 'display-warning)
               (lambda (type message &rest _) (push (cons type message) warnings))))
      ;; Act
      (zettel-workspace--frontend-artifact-exists-p "list"))
    ;; Assert
    (let ((warning (assq 'zettel-workspace-test warnings)))
      (should warning)
      (should (string-match-p "zettel-workspace--frontend-artifact-exists-p" (cdr warning))))))

(ert-deftest zettel-workspace-test-helpers-guard-interactive-missing-original-errors ()
  "A leaked guard with no captured original must still signal, not return nil."
  ;; Arrange
  (let ((noninteractive nil)
        (zettel-workspace-test--external-original-functions nil))
    ;; Act / Assert
    (should-error (zettel-workspace--frontend-artifact-exists-p "list"))))

(ert-deftest zettel-workspace-test-helpers-reinstall-rearms-a-redefined-wrapper ()
  "Re-installing the guards re-arms a wrapper a production re-load re-`defun'-ed."
  ;; Arrange: simulate a production re-load putting the real impl back.
  (let ((guard (symbol-function 'zettel-workspace--frontend-artifact-exists-p)))
    (unwind-protect
        (progn
          (fset 'zettel-workspace--frontend-artifact-exists-p (lambda (&rest _args) 'real-impl))
          ;; Act
          (zettel-workspace-test--reinstall-external-guards)
          ;; Assert: the guard is back, so the boundary errors instead of running.
          (should-error (zettel-workspace--frontend-artifact-exists-p "list")))
      (fset 'zettel-workspace--frontend-artifact-exists-p guard))))

(ert-deftest zettel-workspace-test-helpers-reinstall-keeps-captured-original-real ()
  "Re-installing leaves the captured original as the REAL impl, not a guard."
  ;; Arrange
  (let ((guard (symbol-function 'zettel-workspace--frontend-artifact-exists-p))
        (before (cdr (assq 'zettel-workspace--frontend-artifact-exists-p
                           zettel-workspace-test--external-original-functions))))
    (unwind-protect
        (progn
          ;; Act
          (zettel-workspace-test--reinstall-external-guards)
          ;; Assert
          (should (eq before
                      (cdr (assq 'zettel-workspace--frontend-artifact-exists-p
                                 zettel-workspace-test--external-original-functions)))))
      (fset 'zettel-workspace--frontend-artifact-exists-p guard))))

;;;; ---- Generated protocol vocabulary readers ----

(ert-deftest zettel-workspace-test-helpers-generated-go-text-signals-when-absent ()
  "A missing generated binding signals: silently reading nothing would make
every vocabulary assertion built on it pass vacuously."
  ;; Act / Assert
  (should-error (zettel-workspace-test--generated-go-text "frontend/v1/nope.pb.go")))

(ert-deftest zettel-workspace-test-helpers-generated-oneof-arms-reads-a-json-name ()
  "The reader recovers a multi-word arm's lowerCamelCase protojson name."
  ;; Act
  (let ((arms (zettel-workspace-test--generated-oneof-arms
               "frontend/v1/sidebar.pb.go" "RosterRow")))
    ;; Assert
    (should (member "idleAsync" arms))))

(ert-deftest zettel-workspace-test-helpers-generated-oneof-arms-reads-a-bare-name ()
  "A single-word arm has no `json=' half, so its `name=' half must be read."
  ;; Act
  (let ((arms (zettel-workspace-test--generated-oneof-arms
               "frontend/v1/sidebar.pb.go" "RosterRow")))
    ;; Assert
    (should (member "submitting" arms))))

(ert-deftest zettel-workspace-test-helpers-generated-oneof-arms-are-message-scoped ()
  "Arms are read per message: a sibling message's arm is not reported here."
  ;; Act
  (let ((arms (zettel-workspace-test--generated-oneof-arms
               "frontend/v1/sidebar.pb.go" "RosterRowWhen")))
    ;; Assert
    (should (member "turnRunning" arms))
    (should-not (member "idleAsync" arms))))

(ert-deftest zettel-workspace-test-helpers-generated-message-fields-reads-every-field ()
  "The field reader returns tagged fields, optional ones included, and oneof arms."
  ;; Act
  (let ((fields (zettel-workspace-test--generated-message-fields
                 "zettel/v1/persistent_wifi.pb.go" "PersistentWifiState")))
    ;; Assert
    (should (equal (sort fields #'string<)
                   '("acHold" "joined" "lidClosed" "lidOpen" "lidUnwatched" "noLid"
                     "notJoined" "off" "on" "onHotspot" "quiet" "serviceUnreachable")))))

(ert-deftest zettel-workspace-test-helpers-generated-message-fields-are-message-scoped ()
  "Fields are read per message: a sibling message's field is not reported here."
  ;; Act
  (let ((fields (zettel-workspace-test--generated-message-fields
                 "zettel/v1/persistent_wifi.pb.go" "PersistentWifiQuiet")))
    ;; Assert
    (should (member "frozenApps" fields))
    (should-not (member "acHold" fields))))

(ert-deftest zettel-workspace-test-helpers-generated-message-fields-signals-an-absent-message ()
  "A message the binding does not hold signals rather than answering no fields."
  ;; Act / Assert
  (should-error (zettel-workspace-test--generated-message-fields
                 "zettel/v1/persistent_wifi.pb.go" "PersistentWifiNope")))

(ert-deftest zettel-workspace-test-helpers-generated-enum-names-reads-a-value-name ()
  "The enum reader recovers a prefixed value name from the generated bindings."
  ;; Act
  ;; PromptOrigin moved into conversation/v1 so replay resolvers can read
  ;; it; the shim/v1 copy is gone, and this fixture names where it lives.
  (let ((names (zettel-workspace-test--generated-enum-names
                "conversation/v1/prompt_origin.pb.go" "PROMPT_ORIGIN_")))
    ;; Assert
    (should (member "PROMPT_ORIGIN_USER_SENT" names))))

;;;; ---- the quit-deferral test helpers -----------------------------------

(ert-deftest zettel-workspace-test-helpers-quit-deferred-p-reports-an-armed-quit ()
  "A quit requested inside the body is reported as still armed."
  ;; Act / Assert
  (should (zettel-workspace-test--quit-deferred-p
            (setq quit-flag t))))

(ert-deftest zettel-workspace-test-helpers-quit-deferred-p-reports-no-quit ()
  "A body that never requests a quit is reported as having deferred none."
  ;; Act / Assert
  (should-not (zettel-workspace-test--quit-deferred-p
                (ignore))))

(ert-deftest zettel-workspace-test-helpers-quit-deferred-p-runs-body-under-inhibit-quit ()
  "The body runs with quitting inhibited, which is what defers the quit."
  ;; Arrange
  (let (observed)
    ;; Act
    (zettel-workspace-test--quit-deferred-p (setq observed inhibit-quit))
    ;; Assert
    (should observed)))

(ert-deftest zettel-workspace-test-helpers-quit-deferred-p-disarms-before-returning ()
  "The captured quit is cleared, so it cannot land on the caller."
  ;; Act
  (zettel-workspace-test--quit-deferred-p (setq quit-flag t))
  ;; Assert -- reaching here at all means no quit was taken on the way out.
  (should-not quit-flag))

(ert-deftest zettel-workspace-test-helpers-quit-deferred-p-disarms-past-a-signal ()
  "A body that signals still leaves no armed quit behind for the next test."
  ;; Act
  (ignore-errors
    (zettel-workspace-test--quit-deferred-p
      (setq quit-flag t)
      (error "boom")))
  ;; Assert
  (should-not quit-flag))

(ert-deftest zettel-workspace-test-helpers-with-pending-quit-arms-before-the-body ()
  "The body observes the quit as already requested when it starts."
  ;; Arrange
  (let (observed)
    ;; Act
    (zettel-workspace-test--with-pending-quit (setq observed quit-flag))
    ;; Assert
    (should observed)))

(ert-deftest zettel-workspace-test-helpers-with-pending-quit-returns-the-body-value ()
  "The body's value is handed back, so the Act can be asserted on directly."
  ;; Act / Assert
  (should (equal (zettel-workspace-test--with-pending-quit 'settled) 'settled)))

(ert-deftest zettel-workspace-test-helpers-with-pending-quit-disarms-past-a-signal ()
  "A signalling body leaves no armed quit behind for the next test."
  ;; Act
  (ignore-errors
    (zettel-workspace-test--with-pending-quit (error "boom")))
  ;; Assert
  (should-not quit-flag))

;;;; ---- the popup-recording test helper --------------------------------

(ert-deftest zettel-workspace-test-helpers-recording-popups-records-each-buffer ()
  "Every buffer handed to the popup inside the macro is recorded, newest first."
  ;; Arrange
  (with-temp-buffer
    (let ((first (current-buffer)))
      (with-temp-buffer
        (let ((second (current-buffer)))
          ;; Act
          (zettel-workspace-test--recording-popups
            (zettel-workspace-popup-show first)
            (zettel-workspace-popup-show second)
            ;; Assert
            (should (equal zettel-workspace-test--popups-shown (list second first)))))))))

(ert-deftest zettel-workspace-test-helpers-recording-popups-answers-a-window ()
  "The recorded popup answers the selected window, as a working popup does."
  (with-temp-buffer
    (zettel-workspace-test--recording-popups
      (should (eq (zettel-workspace-popup-show (current-buffer)) (selected-window))))))

(ert-deftest zettel-workspace-test-helpers-recording-popups-shows-the-buffer ()
  "The window the recorded popup answers shows the buffer it was handed."
  (let ((buffer (generate-new-buffer " *popup-shown*"))
        (before (window-buffer (selected-window))))
    (unwind-protect
        (zettel-workspace-test--recording-popups
          (should (eq (window-buffer (zettel-workspace-popup-show buffer)) buffer)))
      (set-window-buffer (selected-window) before)
      (kill-buffer buffer))))

(ert-deftest zettel-workspace-test-helpers-recording-popups-starts-empty ()
  "Each use starts with nothing recorded, whatever an earlier use saw."
  (with-temp-buffer
    (zettel-workspace-test--recording-popups (zettel-workspace-popup-show (current-buffer))))
  (zettel-workspace-test--recording-popups
    (should (null zettel-workspace-test--popups-shown))))

;;;; ---- The batch temp root ----

(ert-deftest zettel-workspace-test-helpers-batch-temp-files-land-in-the-private-root ()
  "In batch, `temporary-file-directory' is this process's private root."
  (should (equal temporary-file-directory
                 (file-name-as-directory zettel-workspace-test--temp-root))))

(ert-deftest zettel-workspace-test-helpers-batch-subprocesses-inherit-the-private-root ()
  "In batch, TMPDIR names the same private root, for every child process."
  (should (equal (getenv "TMPDIR") temporary-file-directory)))

(ert-deftest zettel-workspace-test-helpers-batch-temp-root-is-removed-with-its-contents ()
  "The exit hook removes the root and whatever a test left in it."
  ;; Arrange
  (let* ((root (make-temp-file "temp-root-test-" t))
         (zettel-workspace-test--temp-root root))
    (make-directory (expand-file-name "left/behind" root) t)
    ;; Act
    (zettel-workspace-test--delete-temp-root)
    ;; Assert
    (should-not (file-exists-p root))))

(ert-deftest zettel-workspace-test-helpers-batch-temp-root-removal-failure-is-printed ()
  "A root that cannot be removed is reported on stderr, not swallowed."
  ;; Arrange
  (let* ((root (make-temp-file "temp-root-test-" t))
         (zettel-workspace-test--temp-root root)
         (printed ""))
    (unwind-protect
        (cl-letf (((symbol-function 'delete-directory)
                   (lambda (&rest _) (signal 'file-error (list "Removing directory" "Permission denied" root))))
                  ((symbol-function 'princ)
                   (lambda (object &optional _stream) (setq printed (concat printed object)))))
          ;; Act
          (zettel-workspace-test--delete-temp-root))
      (delete-directory root t))
    ;; Assert
    (should (string-match-p "ERROR: could not remove the batch temp root" printed))))

(ert-deftest zettel-workspace-test-helpers-batch-temp-root-removal-is-hooked-on-exit ()
  "The removal runs when Emacs exits."
  (should (memq #'zettel-workspace-test--delete-temp-root kill-emacs-hook)))

(ert-deftest zettel-workspace-test-helpers-batch-temp-root-survives-a-reload ()
  "Re-loading test-helpers.el keeps the one root rather than nesting another."
  ;; Arrange
  (let ((before temporary-file-directory))
    ;; Act
    (load (expand-file-name "test-helpers.el" zettel-workspace-test-helpers--dir) nil t)
    ;; Assert
    (should (equal temporary-file-directory before))))

;;;; ---- The preloaded image ----

(ert-deftest zettel-workspace-test-helpers-a-root-is-found-wherever-it-is-reachable ()
  "Every structure an image could carry a path in is looked into."
  (let ((cyclic (list "elsewhere")))
    (setcdr cyclic cyclic)
    (pcase-dolist (`(,label ,object ,expected)
                   `(("a string under the root" "/root-of-image/state" t)
                     ("a string beside it" "/other/state" nil)
                     ("a list" (a (b . "/root-of-image/x")) t)
                     ("a vector" [1 "/root-of-image/x"] t)
                     ("a record" ,(record 'thing "/root-of-image/x") t)
                     ("a hash table's key" ,(let ((h (make-hash-table :test 'equal)))
                                              (puthash "/root-of-image/x" 1 h) h) t)
                     ("a hash table's value" ,(let ((h (make-hash-table)))
                                                (puthash 'x "/root-of-image/x" h) h) t)
                     ("a closure's own variable" ,(let ((x "/root-of-image/x")) (lambda () x)) t)
                     ("a list that is its own tail" ,cyclic nil)
                     ("a symbol of that name" ,(intern "/root-of-image/x") nil)
                     ("nothing" nil nil)))
      (ert-info (label)
        ;; Act / Assert
        (should (eq (zettel-workspace-test--names-root-p object "/root-of-image") expected))))))

(defvar zettel-workspace-test-helpers--image-probe nil
  "A variable the image tests put a path in.")

(ert-deftest zettel-workspace-test-helpers-an-image-tells-what-it-can-move-from-what-it-cannot ()
  "A variable that is a string moves; a path anywhere else is stuck."
  (let ((root "/root-of-image-probe")
        (variable 'zettel-workspace-test-helpers--image-probe)
        (function (make-symbol "probe-function")))
    (fset function (let ((x (concat root "/x"))) (lambda () x)))
    (put function 'path (concat root "/x"))
    (pcase-dolist (`(,label ,value ,symbols ,expected)
                   `(("a string" ,(concat root "/x") (,variable) ((,variable)))
                     ("inside a structure" (,(concat root "/x")) (,variable)
                      (nil "the value of zettel-workspace-test-helpers--image-probe"))
                     ("nowhere" "/elsewhere" (,variable) (nil))
                     ("a function and a property" nil (,variable ,function)
                      (nil "the properties of probe-function" "the function probe-function"))))
      (ert-info (label)
        (let ((zettel-workspace-test-helpers--image-probe value))
          ;; Act / Assert
          (should (equal (zettel-workspace-test--root-references root symbols) expected)))))))

(ert-deftest zettel-workspace-test-helpers-an-image-is-checked-over-every-symbol ()
  "With no symbols named, every one is looked at; the environment is not, since
Emacs reads it anew."
  (let ((zettel-workspace-test-helpers--image-probe (concat "/a-root-no-code-spells" "-out/x"))
        (process-environment (cons (concat "PROBE=/a-root-no-code-spells" "-out/x") process-environment)))
    ;; The walk inside a value has its own cases; over the whole state it
    ;; costs a second, so only the environment is walked here.
    (cl-letf* ((walk (symbol-function 'zettel-workspace-test--names-root-p))
               ((symbol-function 'zettel-workspace-test--names-root-p)
                (lambda (object &rest rest)
                  (and (eq object process-environment) (apply walk object rest)))))
      (should (equal (zettel-workspace-test--root-references (concat "/a-root-no-code-spells" "-out"))
                     '((zettel-workspace-test-helpers--image-probe)))))))

(ert-deftest zettel-workspace-test-helpers-an-image-forgets-the-logs-its-maker-proved ()
  "The maker's proven log files are gone before its state is looked over."
  (let ((zettel-workspace--log-files-taken-up (make-hash-table :test #'equal))
        (zettel-workspace-test--image-files nil)
        (zettel-workspace-test--image-variables nil)
        (zettel-workspace-test--image-primitives nil)
        (zettel-workspace-test--image-made-at nil)
        (looked-over nil))
    ;; Arrange: a log file proven under the maker's root.
    (puthash (expand-file-name "x.log" zettel-workspace-test--temp-root) '(1 2 "-rw-------")
             zettel-workspace--log-files-taken-up)
    (cl-letf (((symbol-function 'zettel-workspace-test--root-references)
               (lambda (_root)
                 (setq looked-over (hash-table-count zettel-workspace--log-files-taken-up))
                 nil)))
      ;; Act
      (zettel-workspace-test--prepare-image nil))
    ;; Assert
    (should (equal looked-over 0))))

(ert-deftest zettel-workspace-test-helpers-an-image-holds-no-record-a-later-one-could-repeat ()
  "The maker's open records are let go of before its state is looked over."
  (let* ((zettel-workspace-log-repeats--files (make-hash-table :test #'equal))
         (zettel-workspace-test--image-files nil)
         (zettel-workspace-test--image-variables nil)
         (zettel-workspace-test--image-primitives nil)
         (zettel-workspace-test--image-made-at nil)
         (path (expand-file-name "x.log" zettel-workspace-test--temp-root))
         (looked-over nil))
    ;; Arrange: a log written under the maker's root as the modules loaded.
    (zettel-workspace-log-repeats--open path path)
    (cl-letf (((symbol-function 'zettel-workspace-test--root-references)
               (lambda (_root)
                 (setq looked-over (hash-table-count zettel-workspace-log-repeats--files))
                 nil)))
      ;; Act
      (zettel-workspace-test--prepare-image nil))
    ;; Assert
    (should (equal looked-over 0))))

(ert-deftest zettel-workspace-test-helpers-an-image-with-a-stuck-path-is-refused ()
  "Preparing an image names what it cannot move, and prepares nothing."
  (let ((zettel-workspace-test--image-files nil)
        (zettel-workspace-test--image-variables nil))
    (cl-letf (((symbol-function 'zettel-workspace-test--root-references)
               (lambda (_root) '((fine) "the function b" "the value of a"))))
      ;; Act
      (let ((err (should-error (zettel-workspace-test--prepare-image nil))))
        ;; Assert
        (should (string-match-p "the function b, the value of a" (error-message-string err)))
        (should-not zettel-workspace-test--image-files)))))

(defmacro zettel-workspace-test-helpers--with-own-process-state (&rest body)
  "Run BODY with this process's private environment its own to replace."
  (declare (indent 0))
  `(let ((zettel-workspace-test--temp-root zettel-workspace-test--temp-root)
         (temporary-file-directory temporary-file-directory)
         (process-environment (copy-sequence process-environment))
         (kill-emacs-hook nil)
         (zettel-workspace--log-level-clock zettel-workspace--log-level-clock)
         (timer-list nil)
         (zettel-workspace-test--image-files nil)
         (zettel-workspace-test--image-variables nil)
         (zettel-workspace-test--image-primitives nil)
         (zettel-workspace-test--image-made-at nil))
     ,@body))

(ert-deftest zettel-workspace-test-helpers-adopting-an-image-moves-it-to-a-root-of-its-own ()
  "The process gets its own root, environment, moved paths, the root's files and trampolines."
  (zettel-workspace-test-helpers--with-own-process-state
    ;; Arrange: an image whose root held a directory and a file of raw bytes.
    (let* ((installed nil)
           (image-root (make-temp-file "image-root-" t))
           (zettel-workspace-test-helpers--image-probe (expand-file-name "dir/file" image-root)))
      (make-directory (expand-file-name "dir" image-root))
      (let ((coding-system-for-write 'no-conversion))
        (write-region (unibyte-string 104 255 10) nil zettel-workspace-test-helpers--image-probe nil 'silent))
      (setq zettel-workspace-test--temp-root image-root)
      (cl-letf (((symbol-function 'zettel-workspace-test--root-references)
                 (lambda (_root) '((zettel-workspace-test-helpers--image-probe)))))
        (zettel-workspace-test--prepare-image
         `((set-window-buffer . ,(advice--cd*r (symbol-function 'set-window-buffer))))))
      (delete-directory image-root t)
      ;; The image's temporary directory was its maker's, gone too.
      (setq temporary-file-directory (file-name-as-directory image-root))
      ;; Act
      (let ((native-comp-enable-subr-trampolines t))
        (cl-letf (((symbol-function 'comp-subr-trampoline-install)
                   (lambda (name) (push name installed))))
          (zettel-workspace-test--adopt-image)))
      ;; Assert
      (when (featurep 'native-compile)
        (should (equal installed '(set-window-buffer))))
      (let ((root zettel-workspace-test--temp-root))
        (should-not (equal root image-root))
        (should (equal (getenv "TMPDIR") (file-name-as-directory root)))
        (should (string-prefix-p (file-name-as-directory root) (getenv "ZETTEL_STATE_DIR")))
        (should (equal zettel-workspace-test-helpers--image-probe (expand-file-name "dir/file" root)))
        (should (equal (with-temp-buffer
                         (set-buffer-multibyte nil)
                         (insert-file-contents-literally zettel-workspace-test-helpers--image-probe)
                         (buffer-string))
                       (unibyte-string 104 255 10)))
        (should (memq #'zettel-workspace-test--delete-temp-root kill-emacs-hook))
        (should-not (file-exists-p image-root))))))

(ert-deftest zettel-workspace-test-helpers-an-images-timers-start-with-its-process ()
  "A timer the load armed falls due as long after the adoption as after the load."
  (zettel-workspace-test-helpers--with-own-process-state
    ;; Arrange: a timer due 60s after an image made an hour ago.
    (let* ((made (- (float-time) 3600))
           (timer (timer-create)))
      (timer-set-time timer (seconds-to-time (+ made 60)) 60)
      (push timer timer-list)
      (setq zettel-workspace-test--image-files (list (list ""))
            zettel-workspace-test--image-made-at made)
      ;; Act
      (let ((before (float-time)))
        (zettel-workspace-test--adopt-image)
        ;; Assert: the clock's own rounding is the only slack.
        (let ((due (float-time (timer--time timer))))
          (should (<= (+ before 59.999) due (+ (float-time) 60.001))))))))

(ert-deftest zettel-workspace-test-helpers-an-image-gives-redefined-primitives-their-trampolines ()
  "Each primitive the load left redefined is replaced once more, ending as it was."
  (skip-unless (featurep 'native-compile))
  (let ((advised (symbol-function 'set-window-buffer))
        (kept (symbol-function 'point))
        (native-comp-enable-subr-trampolines t)
        (installed nil))
    (cl-letf (((symbol-function 'comp-subr-trampoline-install)
               (lambda (name) (push name installed))))
      ;; Act: the panel's advice stands on the first, nothing on the second.
      (zettel-workspace-test--redefine-primitives
       `((set-window-buffer . ,(advice--cd*r advised)) (point . ,kept))))
    ;; Assert
    (should (equal installed '(set-window-buffer)))
    (should (eq (symbol-function 'set-window-buffer) advised))
    (should (eq (symbol-function 'point) kept))))

(ert-deftest zettel-workspace-test-helpers-only-a-prepared-image-is-adopted ()
  "A process that started from no image has nothing to adopt, and says so."
  (zettel-workspace-test-helpers--with-own-process-state
    (should-error (zettel-workspace-test--adopt-image))))

;;;; ---- Reaping a subprocess with its children ----

(defun zettel-workspace-test-helpers--spawn-parent-of-sleep ()
  "Spawn a shell that backgrounds a `sleep' child; return (PROCESS . CHILD-PID)."
  (let* ((buffer (generate-new-buffer " *reap-test*"))
         (process (make-process :name "zettel-workspace-reap-test" :buffer buffer
                                :command (list "/bin/sh" "-c" "sleep 30 & echo $!; wait")
                                :connection-type 'pipe :noquery t)))
    ;; The child's pid is the shell's output, the event this waits on: it
    ;; ends at the shell's death and at a bound rather than looping forever.
    (let ((deadline (+ (float-time) 5)))
      (while (not (with-current-buffer buffer
                    (string-match-p "[0-9]+\n" (buffer-string))))
        (unless (process-live-p process)
          (error "The shell exited before it printed its child's pid"))
        (when (> (float-time) deadline)
          (error "The shell printed no child pid within 5s"))
        (accept-process-output process 0.05)))
    (cons process (string-to-number (with-current-buffer buffer (buffer-string))))))

(defun zettel-workspace-test-helpers--pid-gone-p (pid)
  "Return non-nil once PID is no longer a running process.
A zombie awaiting its reaper counts as gone: it holds no fds."
  (let ((attributes (process-attributes pid)))
    (or (null attributes) (equal (alist-get 'state attributes) "Z"))))

(ert-deftest zettel-workspace-test-helpers-reap-process-kills-the-child-too ()
  "Reaping a live shell takes its backgrounded child with it."
  ;; Arrange
  (let* ((spawned (zettel-workspace-test-helpers--spawn-parent-of-sleep))
         (process (car spawned))
         (child (cdr spawned))
         (deadline (+ (float-time) 2)))
    (unwind-protect
        (progn
          ;; Act
          (zettel-workspace-test--reap-process process)
          (while (and (not (zettel-workspace-test-helpers--pid-gone-p child))
                      (< (float-time) deadline))
            (accept-process-output nil 0.01))
          ;; Assert
          (should-not (process-live-p process))
          (should (zettel-workspace-test-helpers--pid-gone-p child)))
      (signal-process child 'SIGKILL)
      (kill-buffer (process-buffer process)))))

(ert-deftest zettel-workspace-test-helpers-reap-process-deletes-a-dead-process ()
  "A process that already exited is deleted without a signal."
  ;; Arrange
  (let ((process (make-process :name "zettel-workspace-reap-dead" :command '("/usr/bin/true")
                               :connection-type 'pipe :noquery t))
        (signalled nil))
    (while (process-live-p process) (accept-process-output process 0.05))
    (cl-letf (((symbol-function 'signal-process)
               (lambda (&rest args) (push args signalled) 0)))
      ;; Act
      (zettel-workspace-test--reap-process process))
    ;; Assert
    (should-not signalled)
    (should-not (memq process (process-list)))))

(ert-deftest zettel-workspace-test-helpers-reap-process-ignores-nil ()
  "No process at all is a no-op."
  ;; Act / Assert
  (should-not (zettel-workspace-test--reap-process nil)))

(ert-deftest zettel-workspace-test-helpers-with-temp-dir-binds-a-fresh-directory-name ()
  "The variable names an existing, empty directory, as a directory name."
  (zettel-workspace-test--with-temp-dir dir "zettel-workspace-temp-dir-test-"
    ;; Assert
    (should (file-directory-p dir))
    (should (directory-name-p dir))
    (should (string-prefix-p "zettel-workspace-temp-dir-test-"
                             (file-name-nondirectory (directory-file-name dir))))
    (should-not (directory-files dir nil directory-files-no-dot-files-regexp))))

(ert-deftest zettel-workspace-test-helpers-with-temp-dir-deletes-it-with-its-contents ()
  "The directory and everything written into it are gone after the body."
  (let (seen)
    ;; Act
    (zettel-workspace-test--with-temp-dir dir "zettel-workspace-temp-dir-test-"
      (setq seen dir)
      (make-directory (expand-file-name "a/b" dir) t)
      (with-temp-file (expand-file-name "a/b/f.txt" dir) (insert "x")))
    ;; Assert
    (should-not (file-exists-p seen))))

(ert-deftest zettel-workspace-test-helpers-with-temp-dir-deletes-it-when-the-body-signals ()
  "A body that signals still leaves no directory behind."
  (let (seen)
    ;; Act
    (should-error
     (zettel-workspace-test--with-temp-dir dir "zettel-workspace-temp-dir-test-"
       (setq seen dir)
       (error "Boom")))
    ;; Assert
    (should-not (file-exists-p seen))))

;;;; ---- Written files ----

(ert-deftest zettel-workspace-test-helpers-write-bytes-writes-utf-8-under-a-new-directory ()
  "`zettel-workspace-test--write-bytes' makes the directory and writes UTF-8 bytes."
  (zettel-workspace-test--with-temp-dir dir "zettel-workspace-write-bytes-"
    ;; Arrange
    (let ((file (expand-file-name "made/probe.txt" dir)))
      ;; Act
      (zettel-workspace-test--write-bytes file "\u00e9\n")
      ;; Assert
      (should (equal (with-temp-buffer
                       (set-buffer-multibyte nil)
                       (insert-file-contents-literally file)
                       (buffer-string))
                     (unibyte-string #xc3 #xa9 ?\n))))))

(ert-deftest zettel-workspace-test-helpers-cancel-all-timers-empties-both-registries ()
  "`zettel-workspace-test--cancel-all-timers' cancels each timer and forgets it."
  (let* ((timer (run-with-timer 3600 nil #'ignore))
         (zettel-workspace--timers (list timer))
         (zettel-workspace--keyed-timers (list (cons :test-key timer))))
    (zettel-workspace-test--cancel-all-timers)
    (should-not (memq timer timer-list))
    (should (equal (list zettel-workspace--timers zettel-workspace--keyed-timers) '(nil nil)))))

;;;; ---- Source scans ----

(ert-deftest zettel-workspace-test-helpers-file-forms-reads-every-top-level-form ()
  "`zettel-workspace-test--file-forms' answers each form as data, comments skipped."
  (zettel-workspace-test--with-temp-dir dir "zettel-workspace-file-forms-"
    ;; Arrange
    (let ((file (expand-file-name "probe.el" dir)))
      (with-temp-file file
        (insert ";; a comment (not-a-form)
(defun probe ()
  \"Doc.\" 1)
(defvar probe-v 2)
"))
      ;; Act
      (let ((forms (zettel-workspace-test--file-forms file)))
        ;; Assert
        (should (equal forms '((defun probe () "Doc." 1) (defvar probe-v 2))))))))

(ert-deftest zettel-workspace-test-helpers-file-forms-answers-nil-for-an-empty-file ()
  "A file with no forms reads as no forms rather than signaling."
  (zettel-workspace-test--with-temp-dir dir "zettel-workspace-file-forms-"
    ;; Arrange
    (let ((file (expand-file-name "empty.el" dir)))
      (with-temp-file file (insert ";; nothing\n"))
      ;; Act / Assert
      (should (equal (zettel-workspace-test--file-forms file) nil)))))

;;;; ---- zettel-workspace-test--said ------------------------------------------

(ert-deftest zettel-workspace-test-helpers-said-drops-an-echoed-record ()
  "A record the logger built is the log's echo, not something the user was told."
  ;; Arrange
  (let ((record (zettel-workspace--build-log-text nil "elisp.verbs.send op=restart")))
    ;; Act / Assert
    (should-not (zettel-workspace-test--said (list record)))))

(ert-deftest zettel-workspace-test-helpers-said-drops-an-echoed-warning ()
  "A warning's level follows the prefix, so its echo is dropped too."
  ;; Arrange
  (let ((record (zettel-workspace--build-log-text nil "WARNING: elisp.verbs.refused")))
    ;; Act / Assert
    (should-not (zettel-workspace-test--said (list record)))))

(ert-deftest zettel-workspace-test-helpers-said-keeps-what-the-user-was-told ()
  "A message the user reads is kept, even one naming Zettel."
  ;; Act / Assert
  (should (equal (zettel-workspace-test--said '("zettel: remote control on for ws-one"
                                          "[zettel] ws-one is already tab 2"))
                 '("zettel: remote control on for ws-one"
                   "[zettel] ws-one is already tab 2"))))

(ert-deftest zettel-workspace-test-helpers-said-keeps-the-order ()
  "What the user was told keeps the order it was recorded in."
  ;; Arrange
  (let ((record (zettel-workspace--build-log-text nil "elisp.verbs.send")))
    ;; Act / Assert
    (should (equal (zettel-workspace-test--said (list "second" record "first"))
                   '("second" "first")))))

;;;; ---- zettel-workspace-test--user-said ------------------------------------

(ert-deftest zettel-workspace-test-helpers-user-said-is-one-text-block ()
  "The fixture is the decoded UserSaid of its text as one text block."
  (should (equal (zettel-workspace-test--user-said "fix the feed")
                 '(:content (:blocks ((:arm :text :value (:text "fix the feed"))))))))

;;;; ---- zettel-workspace-test--composer-marked ----

(ert-deftest zettel-workspace-test-test-helpers-composer-marked-reads-a-tags-words-in-order ()
  "Only TAG's overlays are read, as their text, in buffer order."
  (with-temp-buffer
    ;; Arrange
    (insert "aa bb cc")
    (overlay-put (make-overlay 7 9) 'tag-a t)
    (overlay-put (make-overlay 1 3) 'tag-a t)
    (overlay-put (make-overlay 4 6) 'tag-b t)
    ;; Act / Assert
    (should (equal (zettel-workspace-test--composer-marked 'tag-a) '("aa" "cc")))))

;;;; ---- zettel-workspace-test--code-match-lines ----

(defun zettel-workspace-test-helpers--with-source (text fn)
  "Call FN with a temporary file holding TEXT."
  (let ((file (make-temp-file "code-match" nil ".el" text)))
    (unwind-protect (funcall fn file) (delete-file file))))

(ert-deftest zettel-workspace-test-code-match-lines-finds-code ()
  "A call in code is found, on its line."
  (zettel-workspace-test-helpers--with-source
   "(defun a ()\n  (forbidden))\n"
   (lambda (file) (should (equal (zettel-workspace-test--code-match-lines file "(forbidden)") '(2))))))

(ert-deftest zettel-workspace-test-code-match-lines-skips-comments-and-strings ()
  "A call named in a comment or a docstring is not code."
  (zettel-workspace-test-helpers--with-source
   "(defun a ()\n  \"Never (forbidden).\"\n  ;; nor (forbidden)\n  nil)\n"
   (lambda (file) (should-not (zettel-workspace-test--code-match-lines file "(forbidden)")))))

(provide 'test-test-helpers)

;;; test-test-helpers.el ends here

;;;; ---- The color contract's one path ----

(ert-deftest zettel-workspace-test-helpers-render-colors-path-names-the-checked-in-contract ()
  "`zettel-workspace-test--render-colors-path' names a readable render-colors.json."
  ;; Arrange / Act
  (let ((path zettel-workspace-test--render-colors-path))
    ;; Assert
    (should (equal (file-name-nondirectory path) "render-colors.json"))
    (should (file-readable-p path))))

(ert-deftest zettel-workspace-test-helpers-record-into-records-formatted-newest-first ()
  "A rung stubbed with the recorder keeps each record's text, newest first."
  ;; Arrange
  (let ((records nil))
    (cl-letf (((symbol-function 'zettel-workspace--emit-info) (zettel-workspace-test--record-into records)))
      ;; Act
      (zettel-workspace--info "ws-1" "first n={n}" :n 1)
      (zettel-workspace--info nil "second s={s}" :s "x"))
    ;; Assert
    (should (equal records '("second s=x" "first n=1")))))

(ert-deftest zettel-workspace-test-helpers-fatal-into-records-then-signals ()
  "The fatal stand-in keeps the record's text, then signals it."
  ;; Arrange
  (let ((records nil))
    (cl-letf (((symbol-function 'zettel-workspace--emit-fatal) (zettel-workspace-test--fatal-into records)))
      ;; Act
      (let ((err (should-error (zettel-workspace--fatal "ws-1" "broken n={n}" :n 1))))
        ;; Assert
        (should (equal (cadr err) "broken n=1"))))
    (should (equal records '("broken n=1")))))

(ert-deftest zettel-workspace-test-helpers-remapped-backgrounds-reads-newest-first ()
  "The reader returns each :background FACE is remapped to, newest first, stacked
ones included."
  (with-temp-buffer
    ;; Arrange
    (face-remap-add-relative 'default :background "#111111")
    (face-remap-add-relative 'default :background "#222222")
    (face-remap-add-relative 'fringe :foreground "#333333")
    ;; Act + Assert
    (should (equal (list (zettel-workspace-test--remapped-backgrounds 'default)
                         (zettel-workspace-test--remapped-backgrounds 'fringe)
                         (zettel-workspace-test--remapped-backgrounds 'header-line))
                   '(("#222222" "#111111") nil nil)))))

(ert-deftest zettel-workspace-test-helpers-with-clock-answers-its-start ()
  "Inside the settable clock `zettel-workspace--now' answers the START it was
given."
  ;; Act / Assert
  (zettel-workspace-test--with-clock 100.0
    (should (= (zettel-workspace--now) 100.0))))

(ert-deftest zettel-workspace-test-helpers-with-clock-follows-a-step ()
  "Setting `zettel-workspace-test--clock' moves what `zettel-workspace--now'
answers."
  (zettel-workspace-test--with-clock 100.0
    ;; Act
    (setq zettel-workspace-test--clock (+ zettel-workspace-test--clock 2.5))
    ;; Assert
    (should (= (zettel-workspace--now) 102.5))))

(ert-deftest zettel-workspace-test-helpers-with-clock-restores-the-real-clock ()
  "Leaving the settable clock leaves `zettel-workspace--now' and the clock as they
were."
  ;; Arrange
  (let ((before (symbol-function 'zettel-workspace--now)))
    ;; Act
    (zettel-workspace-test--with-clock 100.0
      (setq zettel-workspace-test--clock 200.0))
    ;; Assert
    (should (eq (symbol-function 'zettel-workspace--now) before))
    (should (= zettel-workspace-test--clock 0.0))))

(ert-deftest zettel-workspace-test-helpers-record-leveled-into-records-level-and-text-newest-first ()
  "A rung stubbed with the leveled recorder keeps each record as (LEVEL . TEXT),
newest first."
  ;; Arrange
  (let ((records nil))
    (cl-letf (((symbol-function 'zettel-workspace--emit-info) (zettel-workspace-test--record-leveled-into records 'info))
              ((symbol-function 'zettel-workspace--emit-error) (zettel-workspace-test--record-leveled-into records 'error)))
      ;; Act
      (zettel-workspace--info "ws-1" "first n={n}" :n 1)
      (zettel-workspace--error nil "second s={s}" :s "x"))
    ;; Assert
    (should (equal records '((error . "second s=x") (info . "first n=1"))))))

;;;; ---- The page-unloading reporter ----

(defun zettel-workspace-test-helpers--report-through (answer)
  "Report ws1 through a reporter answering ANSWER; answer what it did.
A list: the reporter's return, the reports seen, the outcome, the held."
  (let (seen outcome held)
    (let ((sent (funcall (zettel-workspace-test--page-unloading-reporter
                          (lambda () answer)
                          (lambda (ws) (push ws seen))
                          (lambda (h) (setq held h)))
                         "ws1"
                         (lambda () (setq outcome 'reported))
                         (lambda () (setq outcome 'not-reported)))))
      (list sent seen outcome (car held)))))

(ert-deftest zettel-workspace-test-helpers-page-unloading-reporter-answers-success ()
  "A `reported' answer calls the success continuation, and says it was sent."
  ;; Act / Assert
  (should (equal (zettel-workspace-test-helpers--report-through 'reported) '(t ("ws1") reported nil))))

(ert-deftest zettel-workspace-test-helpers-page-unloading-reporter-answers-failure ()
  "A `refused' answer calls the failure continuation."
  ;; Act / Assert
  (should (equal (zettel-workspace-test-helpers--report-through 'refused) '(t ("ws1") not-reported nil))))

(ert-deftest zettel-workspace-test-helpers-page-unloading-reporter-holds-a-pending-answer ()
  "A `pending' answer calls neither continuation and hands the report over."
  ;; Act / Assert
  (should (equal (zettel-workspace-test-helpers--report-through 'pending) '(t ("ws1") nil "ws1"))))

(ert-deftest zettel-workspace-test-helpers-page-unloading-reporter-refuses-an-unknown-answer ()
  "An answer the reporter does not know is an error, never a silent default."
  ;; Act / Assert
  (should-error (zettel-workspace-test-helpers--report-through 'maybe)))
