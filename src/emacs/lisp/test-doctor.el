;;; test-doctor.el --- ERT tests for Zettel doctor.el -*- lexical-binding: t; -*-

;;; Code:

(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

;;;; ---- The doctor's daemon probe ----
;;
;; THREE OUTCOMES, and the distinction between the last two is the point: a
;; daemon that is not there cannot be unhealthy, and conflating the two sends
;; the reader hunting for faults in a process that does not exist.

(defconst zettel-workspace-test-doctor--checkout
  (expand-file-name "../../.." (file-name-directory (or load-file-name buffer-file-name)))
  "The checkout, captured at load time, when `load-file-name' is bound.")

(defmacro zettel-workspace-test-doctor--with-doctor (&rest body)
  "Run BODY with the daemon probe's connection stubbed."
  (declare (indent 0))
  `(cl-letf (((symbol-function 'zettel-workspace-connect-open) (lambda (_a) 'conn))
             ((symbol-function 'zettel-workspace-connect-close) (lambda (_c) nil)))
     ,@body))

;;;; ---- The doctor's requirements check ----

(defun zettel-workspace-test-doctor--requirements-report (&rest entries)
  "A runner report of ENTRIES, each a plist of the report's fields."
  (json-serialize
   (vconcat (mapcar (lambda (e)
                      (list :id (plist-get e :id) :status (plist-get e :status)
                            :optional (if (plist-get e :optional) t :false)
                            :detail "d" :why "w." :fix "f"))
                    entries))))

(defvar zettel-workspace-test-doctor--doctor-records nil
  "Every doctor log record the current test made, rendered, oldest first.")

(defmacro zettel-workspace-test-doctor--with-requirements (exit output &rest body)
  "Run BODY with the doctor's runner answering EXIT and OUTPUT.
Every doctor log record lands in `zettel-workspace-test-doctor--doctor-records'."
  (declare (indent 2))
  `(zettel-workspace-test-doctor--with-doctor
     (setq zettel-workspace-test-doctor--doctor-records nil)
     (cl-letf (((symbol-function 'zettel-workspace--doctor-run-requirements)
                (lambda () (cons ,exit ,output)))
               ((symbol-function 'zettel-workspace--doctor-emit)
                (lambda (message)
                  (setq zettel-workspace-test-doctor--doctor-records
                        (append zettel-workspace-test-doctor--doctor-records
                                (list (zettel-workspace-log-site-render (car message) (cdr message))))))))
       ,@body)))

(ert-deftest zettel-workspace-test-doctor-requirements-all-met-is-no-finding ()
  "Every requirement met is no finding."
  (zettel-workspace-test-doctor--with-requirements 0
      (zettel-workspace-test-doctor--requirements-report '(:id "go" :status "ok"))
    (should-not (zettel-workspace--doctor-requirements-issues))))

(ert-deftest zettel-workspace-test-doctor-unmet-required-requirement-is-an-error ()
  "An unmet required entry is an error naming its status and fix."
  (zettel-workspace-test-doctor--with-requirements 1
      (zettel-workspace-test-doctor--requirements-report '(:id "go" :status "ok")
                                                   '(:id "terminal-notifier" :status "outdated"))
    (should (equal (zettel-workspace--doctor-requirements-issues)
                   '((error . "zettel: requirement terminal-notifier is outdated: d. w. Fix: f"))))))

(ert-deftest zettel-workspace-test-doctor-unmet-optional-requirement-is-a-warning ()
  "An unmet optional entry is a warning, marked optional."
  (zettel-workspace-test-doctor--with-requirements 0
      (zettel-workspace-test-doctor--requirements-report '(:id "prefix" :status "needs-user" :optional t))
    (should (equal (zettel-workspace--doctor-requirements-issues)
                   '((warn . "zettel: requirement prefix is needs-user (optional): d. w. Fix: f"))))))

(ert-deftest zettel-workspace-test-doctor-refused-manifests-are-an-error ()
  "A runner that refuses the manifests (exit 2) is an error carrying its reason."
  (zettel-workspace-test-doctor--with-requirements 2 "[requirements] ERROR: manifest: x: unknown kind magic\n"
    (should (equal (zettel-workspace--doctor-requirements-issues)
                   '((error . "zettel: tools/install/requirements.sh check could not run (exit 2): [requirements] ERROR: manifest: x: unknown kind magic"))))
    (should (member "doctor: requirements refused exit=2 output=\"[requirements] ERROR: manifest: x: unknown kind magic\n\""
                    zettel-workspace-test-doctor--doctor-records))))

(ert-deftest zettel-workspace-test-doctor-unparseable-requirements-report-is-an-error ()
  "A runner answer that is not its report is an error, never silence."
  (zettel-workspace-test-doctor--with-requirements 1 "not json"
    (should (equal (zettel-workspace--doctor-requirements-issues)
                   '((error . "zettel: tools/install/requirements.sh check answered no report (exit 1): not json"))))
    (should (seq-some (lambda (r) (string-prefix-p "doctor: requirements unparseable error=" r))
                      zettel-workspace-test-doctor--doctor-records))))

(ert-deftest zettel-workspace-test-doctor-cut-off-requirements-report-is-an-error ()
  "A runner that answered nothing, or only the start of its report, is an error
too, and never signals out of the doctor."
  (dolist (output '("" "[{\"id\":"))
    (zettel-workspace-test-doctor--with-requirements 0 output
      (should (equal (zettel-workspace--doctor-requirements-issues)
                     `((error . ,(concat "zettel: tools/install/requirements.sh check answered no report (exit 0): "
                                         output))))))))

(ert-deftest zettel-workspace-test-doctor-runs-the-module-runner-check-json ()
  "The doctor runs the module's own runner with check --json."
  (zettel-workspace-test-doctor--with-doctor
    (let (called)
      (cl-letf (((symbol-function 'call-process)
                 (lambda (program _in _out _display &rest args)
                   (setq called (cons program args))
                   (insert "[]")
                   0)))
        (should (equal (zettel-workspace--doctor-run-requirements) '(0 . "[]")))
        (should (equal called (list (expand-file-name "tools/install/requirements.sh" zettel-workspace-test-doctor--checkout)
                                    "check" "--json")))))))

;;;; ---- Spotlight and the agent worktrees ----

(defconst zettel-workspace-test-doctor--workspace-list
  (concat "{\"workspace\":{\"dir\":\"/Users/u/.config/app-worktrees/a\"},\"repository\":{\"dir\":\"/Users/u/.config/app\"}}\n"
          "{\"workspace\":{\"dir\":\"/Users/u/.config/app\"},\"repository\":{\"dir\":\"/Users/u/.config/app\"}}\n"
          "{\"workspace\":{\"dir\":\"/Users/u/work/ee-worktrees/b\"},\"repository\":{\"dir\":\"/Users/u/work/ee\"}}\n"
          "{\"workspace\":{\"dir\":\"/Users/u/work/ee-worktrees/c\"},\"repository\":{\"dir\":\"/Users/u/work/ee\"}}\n"
          "{\"workspace\":{\"dir\":\"/Users/u/work/gns.noindex/d\"},\"repository\":{\"dir\":\"/Users/u/work/gns\"}}\n")
  "A workspace list: one root under a dot folder, one indexed, one `.noindex'.")

(defmacro zettel-workspace-test-doctor--with-workspace-list (exit output &rest body)
  "Run BODY with the Spotlight check's workspace list answering EXIT and OUTPUT."
  (declare (indent 2))
  `(zettel-workspace-test-doctor--with-doctor
     (cl-letf (((symbol-function 'zettel-workspace--doctor-run-workspace-list) (lambda () (cons ,exit ,output)))
               ((symbol-function 'zettel-workspace--doctor-emit) #'ignore))
       ,@body)))

(ert-deftest zettel-workspace-test-doctor-spotlight-reads-each-worktree-root-once ()
  "Each root is a non-checkout workspace's parent, named once."
  (zettel-workspace-test-doctor--with-doctor
    (should (equal (zettel-workspace--doctor-worktree-roots zettel-workspace-test-doctor--workspace-list)
                   '("/Users/u/.config/app-worktrees" "/Users/u/work/ee-worktrees" "/Users/u/work/gns.noindex")))))

(ert-deftest zettel-workspace-test-doctor-spotlight-skips-dot-and-noindex-paths ()
  "Spotlight never indexes a path with a dot folder or a `.noindex' folder."
  (zettel-workspace-test-doctor--with-doctor
    (should (equal (mapcar #'zettel-workspace--doctor-spotlight-skips-p
                           '("/Users/u/.config/app-worktrees" "/Users/u/work/gns.noindex" "/Users/u/work/ee-worktrees"))
                   '(t t nil)))))

(ert-deftest zettel-workspace-test-doctor-spotlight-warns-of-an-indexed-root ()
  "An indexed root is a warning naming the one step."
  (zettel-workspace-test-doctor--with-workspace-list 0 zettel-workspace-test-doctor--workspace-list
    (let ((zettel-workspace-spotlight-excluded-roots nil))
      (should (equal (zettel-workspace--doctor-spotlight-issues)
                     '((warn . "zettel: Spotlight indexes the agent worktrees in /Users/u/work/ee-worktrees. Add that folder in System Settings > Spotlight > Search Privacy, then add it to `zettel-workspace-spotlight-excluded-roots'.")))))))

(ert-deftest zettel-workspace-test-doctor-spotlight-trusts-a-named-exclusion ()
  "A root named in `zettel-workspace-spotlight-excluded-roots' is no finding."
  (zettel-workspace-test-doctor--with-workspace-list 0 zettel-workspace-test-doctor--workspace-list
    (let ((zettel-workspace-spotlight-excluded-roots '("/Users/u/work/ee-worktrees/")))
      (should-not (zettel-workspace--doctor-spotlight-issues)))))

(ert-deftest zettel-workspace-test-doctor-spotlight-reports-an-unlistable-registry ()
  "A workspace list that fails is a warning carrying its output."
  (zettel-workspace-test-doctor--with-workspace-list 1 "no daemon\n"
    (should (equal (zettel-workspace--doctor-spotlight-issues)
                   '((warn . "zettel: the Spotlight check could not list the workspaces (exit 1): no daemon"))))))

(ert-deftest zettel-workspace-test-doctor-spotlight-reports-a-list-holding-a-line-that-is-no-row ()
  "A list with a line that is no row is a warning naming the line."
  (dolist (line '("a notice" "{\"workspace\":"))
    (zettel-workspace-test-doctor--with-workspace-list 0 (concat zettel-workspace-test-doctor--workspace-list line)
      (should (equal (zettel-workspace--doctor-spotlight-issues)
                     `((warn . ,(concat "zettel: the Spotlight check could not list the workspaces (exit 0): "
                                        line))))))))

(ert-deftest zettel-workspace-test-doctor-loading-it-runs-no-check ()
  "Loading doctor.el starts no process."
  (let ((processes 0))
    (cl-letf (((symbol-function 'call-process) (lambda (&rest _) (cl-incf processes) 0)))
      (load (expand-file-name "src/emacs/lisp/doctor.el" zettel-workspace-test-doctor--checkout) nil t))
    (should (= processes 0))))

(ert-deftest zettel-workspace-test-doctor-reports-no-daemon-addr ()
  "An absent daemon.addr means no daemon has been started."
  (zettel-workspace-test-doctor--with-doctor
    (cl-letf (((symbol-function 'zettel-workspace-connect-read-daemon-addr) (lambda () nil))
              ((symbol-function 'zettel-workspace-rpc-daemon-health-sync) (lambda (&rest _) nil)))
      (let ((issues (zettel-workspace--doctor-daemon-issues)))
        (should (equal (length issues) 1))
        (should (string-match-p "no daemon.addr" (cdr (car issues))))))))

(ert-deftest zettel-workspace-test-doctor-reports-a-stale-addr ()
  "A transport failure is evidence about the FILE, never about health."
  (zettel-workspace-test-doctor--with-doctor
    (cl-letf (((symbol-function 'zettel-workspace-connect-read-daemon-addr)
               (lambda () "127.0.0.1:1234"))
              ((symbol-function 'zettel-workspace-rpc-daemon-health-sync)
               (lambda (&rest _) (error "connection refused"))))
      (let ((issues (zettel-workspace--doctor-daemon-issues)))
        (should (equal (length issues) 1))
        (should (string-match-p "no daemon answering" (cdr (car issues))))
        (should (string-match-p "stale daemon.addr" (cdr (car issues))))))))

(ert-deftest zettel-workspace-test-doctor-stale-addr-is-not-unhealthy ()
  "A daemon that is not there is never REPORTED as an unhealthy one."
  (zettel-workspace-test-doctor--with-doctor
    (cl-letf (((symbol-function 'zettel-workspace-connect-read-daemon-addr)
               (lambda () "127.0.0.1:1234"))
              ((symbol-function 'zettel-workspace-rpc-daemon-health-sync)
               (lambda (&rest _) (error "connection refused"))))
      (should-not (string-match-p "UNHEALTHY"
                                  (cdr (car (zettel-workspace--doctor-daemon-issues))))))))

(ert-deftest zettel-workspace-test-doctor-healthy-daemon-is-no-finding ()
  "The doctor reports findings, and a healthy daemon is not one."
  (zettel-workspace-test-doctor--with-doctor
    (cl-letf (((symbol-function 'zettel-workspace-connect-read-daemon-addr)
               (lambda () "127.0.0.1:1234"))
              ((symbol-function 'zettel-workspace-rpc-daemon-health-sync)
               (lambda (&rest _) '(:arm :success :value (:arm :healthy :value nil)))))
      (should-not (zettel-workspace--doctor-daemon-issues)))))

(ert-deftest zettel-workspace-test-doctor-unhealthy-prints-each-fault ()
  "UNHEALTHY IS AN ANSWER: one issue for the verdict, one per fault."
  (zettel-workspace-test-doctor--with-doctor
    (cl-letf (((symbol-function 'zettel-workspace-connect-read-daemon-addr)
               (lambda () "127.0.0.1:1234"))
              ((symbol-function 'zettel-workspace-rpc-daemon-health-sync)
               (lambda (&rest _)
                 '(:arm :success
                   :value (:arm :unhealthy
                           :value (:faults ((:detail "shim adoption stalled"))))))))
      (let ((issues (zettel-workspace--doctor-daemon-issues)))
        (should (equal (length issues) 2))
        (should (string-match-p "UNHEALTHY (1 fault" (cdr (nth 0 issues))))
        (should (string-match-p "shim adoption stalled" (cdr (nth 1 issues))))))))

(ert-deftest zettel-workspace-test-doctor-refused-question-still-proves-a-daemon ()
  "A daemon that REFUSES the health question is still a daemon that answered."
  (zettel-workspace-test-doctor--with-doctor
    (cl-letf (((symbol-function 'zettel-workspace-connect-read-daemon-addr)
               (lambda () "127.0.0.1:1234"))
              ((symbol-function 'zettel-workspace-rpc-daemon-health-sync)
               (lambda (&rest _) '(:arm :error :value nil))))
      (let ((issues (zettel-workspace--doctor-daemon-issues)))
        (should (equal (length issues) 1))
        (should (string-match-p "refused the health question" (cdr (car issues))))))))

;;;; ---- The doctor's page view primitives check ----

(ert-deftest zettel-workspace-test-doctor-page-views-present-is-no-finding ()
  "An Emacs with zettel-emacs's page primitives is no finding."
  (cl-letf (((symbol-function 'featurep) (lambda (feature &rest _) (eq feature 'xwidget-zettel-pages)))
            ((symbol-function 'zettel-workspace--doctor-emit) #'ignore))
    (should-not (zettel-workspace--doctor-page-views-issues))))

(ert-deftest zettel-workspace-test-doctor-page-views-missing-is-an-error ()
  "An Emacs without the page primitives is an error naming the feature and the fix."
  (cl-letf (((symbol-function 'featurep) (lambda (_feature &rest _) nil))
            ((symbol-function 'zettel-workspace--doctor-emit) #'ignore))
    (let ((issues (zettel-workspace--doctor-page-views-issues)))
      (should (eq (caar issues) 'error))
      (should (string-match-p "xwidget-zettel-pages" (cdar issues)))
      (should (string-match-p "requirements.json" (cdar issues))))))

;;;; ---- Every check together ----

(defvar zettel-workspace-test-doctor--ran nil "The stand-in providers that ran, newest first.")

(defun zettel-workspace-test-doctor--finds-an-error ()
  "A provider that finds one error."
  (push 'error zettel-workspace-test-doctor--ran)
  (list '(error . "broken")))

(defun zettel-workspace-test-doctor--finds-a-warning ()
  "A provider that finds one warning."
  (push 'warning zettel-workspace-test-doctor--ran)
  (list '(warn . "odd")))

(defun zettel-workspace-test-doctor--signals ()
  "A provider that cannot check."
  (error "No answer"))

(defmacro zettel-workspace-test-doctor--with-providers (providers &rest body)
  "Run BODY with PROVIDERS as every check, and the records made in `records'."
  (declare (indent 1))
  `(let ((zettel-workspace--doctor-providers ,providers)
         (zettel-workspace-test-doctor--ran nil)
         (records nil))
     (cl-letf (((symbol-function 'zettel-workspace--doctor-emit)
                (lambda (message)
                  (push (zettel-workspace-log-site-render (car message) (cdr message)) records))))
       ,@body)))

(ert-deftest zettel-workspace-test-doctor-issues-joins-the-findings-in-order ()
  "Every provider's findings are answered, in the providers' order."
  (zettel-workspace-test-doctor--with-providers '(zettel-workspace-test-doctor--finds-an-error
                                                  zettel-workspace-test-doctor--finds-a-warning)
    (should (equal (zettel-workspace-doctor-issues) '((error . "broken") (warn . "odd"))))
    (should (string-prefix-p "doctor: aggregation issue-count=2" (car records)))))

(ert-deftest zettel-workspace-test-doctor-issues-skips-an-unbound-provider ()
  "A provider whose source did not load is skipped, and recorded as skipped."
  (zettel-workspace-test-doctor--with-providers '(zettel-workspace-test-doctor--no-such-provider)
    (should-not (zettel-workspace-doctor-issues))
    (should (member "doctor: provider=zettel-workspace-test-doctor--no-such-provider outcome=skipped reason=unbound"
                    records))))

(ert-deftest zettel-workspace-test-doctor-issues-signals-what-a-provider-signals ()
  "A provider that signals is recorded, and never read as finding nothing."
  (zettel-workspace-test-doctor--with-providers '(zettel-workspace-test-doctor--signals)
    (should-error (zettel-workspace-doctor-issues))
    (should (string-prefix-p "doctor: provider=zettel-workspace-test-doctor--signals outcome=failed"
                             (car records)))))

;;;; ---- Showing them ----

(defun zettel-workspace-test-doctor--shown ()
  "Run `zettel-doctor' and return its buffer's text."
  (zettel-workspace-test--recording-popups
    (zettel-doctor))
  (unwind-protect
      (with-current-buffer zettel-workspace-doctor-buffer (buffer-string))
    (kill-buffer zettel-workspace-doctor-buffer)))

(ert-deftest zettel-workspace-test-doctor-command-shows-each-finding-with-its-level ()
  "`zettel-doctor' shows every finding, each with its level."
  (zettel-workspace-test-doctor--with-providers '(zettel-workspace-test-doctor--finds-an-error
                                                  zettel-workspace-test-doctor--finds-a-warning)
    (should (equal (substring-no-properties (zettel-workspace-test-doctor--shown))
                   "Error  broken\n\nWarning  odd\n\n"))))

(ert-deftest zettel-workspace-test-doctor-command-says-when-nothing-is-wrong ()
  "`zettel-doctor' says so when it finds nothing."
  (zettel-workspace-test-doctor--with-providers nil
    (should (equal (zettel-workspace-test-doctor--shown) "Zettel found nothing wrong.\n"))))

(ert-deftest zettel-workspace-test-doctor-command-shows-its-buffer-in-the-popup ()
  "`zettel-doctor' opens its buffer in Zettel's own popup."
  (let (shown)
    (zettel-workspace-test-doctor--with-providers nil
      (zettel-workspace-test--recording-popups
        (zettel-doctor)
        (setq shown (mapcar #'buffer-name zettel-workspace-test--popups-shown))))
    (kill-buffer zettel-workspace-doctor-buffer)
    (should (equal shown (list zettel-workspace-doctor-buffer)))))

(provide 'test-doctor)

;;; test-doctor.el ends here
