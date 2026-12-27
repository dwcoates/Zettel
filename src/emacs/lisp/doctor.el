;;; doctor.el --- what is wrong with this Zettel, and how to fix it -*- lexical-binding: t; -*-

;;; Commentary:

;; `zettel-doctor' runs every check and shows what it finds.  Each check is a
;; PROVIDER that answers a list of (LEVEL . MESSAGE) pairs, LEVEL `error' or
;; `warn', and `zettel-workspace-doctor-issues' answers all of them together,
;; for a configuration's own doctor to report in its own way.  Loading this
;; file runs no check.
;;
;; A provider that is not bound is SKIPPED rather than treated as a failure:
;; this file can be loaded without the rest of Zettel, so a provider's absence
;; usually means its source did not load, which is not itself the finding to
;; report.
;;
;; The REQUIREMENTS check asks tools/install/requirements.sh, the one reader of the
;; requirement manifests, for its report (`check --json'): every unmet
;; required entry is an error and every unmet optional one a warning, each
;; carrying the fix the runner names.  The doctor checks no requirement itself.
;;
;; The DAEMON PROBE asks the running daemon for its own verdict, over a
;; FRESH connection built for that one question.  Three outcomes, and the
;; distinction between the last two is the whole point:
;;
;;   no address        `daemon.addr' is absent -- no daemon has been started.
;;   no answer         the address is there but the transport failed.  That
;;                     is a STALE FILE, reported as "no daemon answering",
;;                     never as an unhealthy daemon: a daemon that is not
;;                     there cannot be unhealthy, and conflating the two
;;                     sends the reader hunting for faults in a process that
;;                     does not exist.
;;   an answer         healthy or unhealthy, both are ANSWERS.  Unhealthy
;;                     arrives inside success carrying its typed faults, and
;;                     each fault's detail is printed verbatim.

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'checkout-layout)
(require 'log-site)

(require 'cl-lib)
(require 'subr-x)
(declare-function zettel-workspace--emit-log "core" (ws site &rest values))
(declare-function zettel-workspace-connect-read-daemon-addr "connect" ())
(declare-function zettel-workspace-connect-open "connect" (address))
(declare-function zettel-workspace-connect-close "connect" (conn))
(declare-function zettel-workspace-popup-show "popup" (buffer))
(declare-function zettel-workspace-rpc-daemon-health-sync "rpc"
                  (conn request &optional timeout))

(defvar zettel-workspace-doctor-daemon-probe-timeout-seconds 3.0
  "Seconds the doctor waits for the daemon's health answer.
Short on purpose: the doctor is a diagnostic, and a daemon that cannot
answer this quickly is a finding rather than something to wait on.")

(defun zettel-workspace--doctor-emit (message)
  "Record the doctor's MESSAGE, (SITE . VALUES), at debug, centrally.
A configuration's own doctor can load this file without the rest of Zettel,
so the core logger is not guaranteed to be there; when it is, every event
goes through it, centrally: the doctor is host-wide, owned by no workspace."
  (when (fboundp 'zettel-workspace--emit-log-record)
    (apply #'zettel-workspace--emit-log
           '(:zettel-workspace-central "the doctor is host-wide, owned by no workspace")
           message)))

(defmacro zettel-workspace--doctor-log (template &rest named)
  "Record a doctor lifecycle event: TEMPLATE, a literal, with NAMED values.
A log site like every other (`zettel-workspace--log-msg'), recorded through
`zettel-workspace--doctor-emit'."
  `(zettel-workspace--doctor-emit (zettel-workspace--log-msg ,template ,@named)))

;;;; ---- The daemon probe ----

(defun zettel-workspace--doctor-daemon-issues ()
  "Return the daemon's health as a list of (LEVEL . MESSAGE) doctor issues.
Nil when a daemon answered healthy: the doctor reports findings, and a
healthy daemon is not one."
  (if (not (fboundp 'zettel-workspace-rpc-daemon-health-sync))
      (progn
        (zettel-workspace--doctor-log "doctor: daemon-probe skipped reason=rpc-unavailable")
        nil)
    (let ((address (condition-case err
                       (zettel-workspace-connect-read-daemon-addr)
                     (error
                      (zettel-workspace--doctor-log
                       "doctor: daemon-probe addr-unreadable error={error}" :error (prin1-to-string err))
                      :unreadable))))
      (cond
       ((eq address :unreadable)
        (list (cons 'warn "zettel: daemon.addr exists but is malformed")))
       ((null address)
        (zettel-workspace--doctor-log "doctor: daemon-probe no-address")
        (list (cons 'warn "zettel: no daemon.addr — no daemon has been started")))
       (t
        (let ((conn nil))
          (condition-case err
              (progn
                (setq conn (zettel-workspace-connect-open address))
                (let* ((response (zettel-workspace-rpc-daemon-health-sync
                                  conn nil
                                  zettel-workspace-doctor-daemon-probe-timeout-seconds))
                       (verdict (plist-get response :value)))
                  (zettel-workspace-connect-close conn)
                  (setq conn nil)
                  (pcase (plist-get response :arm)
                    (:error
                     ;; The daemon REFUSED the question, which still proves
                     ;; something is serving on that address.
                     (list (cons 'warn (format "zettel: daemon at %s refused the health question"
                                               address))))
                    (:success
                     (pcase (plist-get verdict :arm)
                       (:healthy
                        (zettel-workspace--doctor-log "doctor: daemon-probe healthy address={address}" :address address)
                        nil)
                       (:unhealthy
                        (let ((faults (plist-get (plist-get verdict :value) :faults)))
                          (cons (cons 'warn
                                      (format "zettel: daemon at %s is UNHEALTHY (%d fault(s))"
                                              address (length faults)))
                                (mapcar (lambda (fault)
                                          (cons 'warn (format "zettel:   - %s"
                                                              (plist-get fault :detail))))
                                        faults))))
                       (arm
                        (list (cons 'warn (format "zettel: daemon at %s answered an unknown health arm (%S)"
                                                  address arm))))))
                    (arm
                     (list (cons 'warn (format "zettel: daemon at %s answered an unknown response arm (%S)"
                                               address arm)))))))
            (error
             ;; A TRANSPORT failure, which is evidence about the FILE and not
             ;; about a daemon's health: nobody is listening on the recorded
             ;; address.
             (when conn (ignore-errors (zettel-workspace-connect-close conn)))
             (zettel-workspace--doctor-log
              "doctor: daemon-probe no-answer address={address} error={error}"
              :address address :error (prin1-to-string err))
             (list (cons 'warn (format "zettel: no daemon answering at %s (stale daemon.addr)"
                                       address)))))))))))

;;;; ---- Spotlight and the agent worktrees ----

(defcustom zettel-workspace-spotlight-excluded-roots nil
  "Worktree roots you have added to Spotlight's Search Privacy list.
macOS keeps that list where only root can read it, so the doctor cannot see
it: name each root here once you have added it, and its warning stops."
  :type '(repeat directory)
  :group 'zettel-workspace)

(defun zettel-workspace--doctor-run-workspace-list ()
  "Run `zettel workspace list' and answer (EXIT . OUTPUT).
THE ONE PROCESS SEAM the Spotlight check's tests stub."
  (with-temp-buffer
    (let ((exit (call-process "zettel" nil t nil "workspace" "list")))
      (cons exit (buffer-string)))))

(defun zettel-workspace--doctor-worktree-roots (output)
  "The worktree roots named by `zettel workspace list' OUTPUT, sorted.
A root is the parent directory of every workspace that is not its
repository's own checkout.  A line that is no row signals a `json-error'
holding the line."
  (let ((roots nil))
    (dolist (line (split-string output "\n" t))
      (let* ((row (condition-case nil
                      (json-parse-string line :object-type 'plist)
                    (json-error (signal 'json-error (list line)))))
             (dir (plist-get (plist-get row :workspace) :dir))
             (repo (plist-get (plist-get row :repository) :dir)))
        (when (and dir repo (not (equal (directory-file-name dir) (directory-file-name repo))))
          (cl-pushnew (directory-file-name (file-name-directory (directory-file-name dir)))
                      roots :test #'equal))))
    (sort roots #'string<)))

(defun zettel-workspace--doctor-spotlight-skips-p (root)
  "Non-nil when Spotlight never indexes ROOT by its path alone.
Spotlight skips every folder whose name starts with a dot or ends in
`.noindex'; macOS no longer honors a `.metadata_never_index' file."
  (cl-some (lambda (part) (or (string-prefix-p "." part) (string-suffix-p ".noindex" part)))
           (split-string (expand-file-name root) "/" t)))

(defun zettel-workspace--doctor-spotlight-issues ()
  "Warn of every agent worktree root Spotlight indexes, naming the one step.
Agent work rewrites thousands of files in the worktrees, and Spotlight
re-indexes each one, which is CPU and battery taken from agent work.  No
mechanism excludes a folder without sudo save its path and the Search
Privacy list, so a root whose path Spotlight indexes is reported until it
is named in `zettel-workspace-spotlight-excluded-roots'."
  (let* ((result (zettel-workspace--doctor-run-workspace-list))
         (exit (car result))
         (output (cdr result))
         ;; What the command says on its standard error is in OUTPUT too, so a
         ;; line that is no row can stand in a list that succeeded.
         (roots (if (eql exit 0)
                    (condition-case err
                        (zettel-workspace--doctor-worktree-roots output)
                      (json-error (setq output (cadr err)) 'unlisted))
                  'unlisted)))
    (if (eq roots 'unlisted)
        (progn
          (zettel-workspace--doctor-log "doctor: spotlight workspace-list exit={exit} output={output}"
                                  :exit (prin1-to-string exit) :output (prin1-to-string output))
          (list (cons 'warn (format "zettel: the Spotlight check could not list the workspaces (exit %S): %s"
                                    exit (string-trim output)))))
      (let ((indexed (cl-remove-if
                      (lambda (root)
                        (or (zettel-workspace--doctor-spotlight-skips-p root)
                            (member root (mapcar (lambda (r) (directory-file-name (expand-file-name r)))
                                                 zettel-workspace-spotlight-excluded-roots))))
                      roots)))
        (zettel-workspace--doctor-log "doctor: spotlight indexed-roots={indexed}" :indexed (prin1-to-string indexed))
        (mapcar (lambda (root)
                  (cons 'warn (format "zettel: Spotlight indexes the agent worktrees in %s. Add that folder in System Settings > Spotlight > Search Privacy, then add it to `zettel-workspace-spotlight-excluded-roots'."
                                      root)))
                indexed)))))

;;;; ---- The requirements ----

(defun zettel-workspace--doctor-requirements-script ()
  "Return the requirements runner the doctor asks, in this checkout."
  (zettel-checkout-source "requirements_script"))

(defun zettel-workspace--doctor-run-requirements ()
  "Run the requirements check and answer (EXIT . OUTPUT).
OUTPUT is the runner's standard output and standard error together: the
JSON report, or the reason it could not make one.  THE ONE PROCESS SEAM
the tests stub."
  (with-temp-buffer
    (let ((exit (call-process (zettel-workspace--doctor-requirements-script) nil t nil "check" "--json")))
      (cons exit (buffer-string)))))

(defun zettel-workspace--doctor-requirement-issue (entry)
  "The doctor issue for one unmet requirement ENTRY of the runner's report.
A required entry is an error and an optional one a warning; each names the
fix the runner gave."
  (let ((optional (eq (gethash "optional" entry) t)))
    (cons (if optional 'warn 'error)
          (format "zettel: requirement %s is %s%s: %s. %s Fix: %s"
                  (gethash "id" entry) (gethash "status" entry)
                  (if optional " (optional)" "")
                  (gethash "detail" entry) (gethash "why" entry) (gethash "fix" entry)))))

(defun zettel-workspace--doctor-requirements-issues ()
  "Return every unmet requirement as a (LEVEL . MESSAGE) doctor issue.
The manifests are the one record of what Zettel needs, and
tools/install/requirements.sh the one reader of them, so the doctor asks it
rather than checking anything itself.  A runner that refuses the manifests (exit
2) or answers something that is not its report is itself an error."
  (let* ((result (zettel-workspace--doctor-run-requirements))
         (exit (car result))
         (output (cdr result)))
    (zettel-workspace--doctor-log "doctor: requirements exit={exit} output-bytes={output_bytes}"
                            :exit (prin1-to-string exit) :output_bytes (length output))
    (if (not (memq exit '(0 1)))
        (progn
          (zettel-workspace--doctor-log "doctor: requirements refused exit={exit} output={output}"
                                  :exit (prin1-to-string exit) :output (prin1-to-string output))
          (list (cons 'error (format "zettel: tools/install/requirements.sh check could not run (exit %S): %s"
                                     exit (string-trim output)))))
      (let ((report (condition-case err
                        (json-parse-string output)
                      (json-error
                       (zettel-workspace--doctor-log "doctor: requirements unparseable error={error} output={output}"
                                               :error (prin1-to-string err) :output (prin1-to-string output))
                       :unparseable))))
        (if (eq report :unparseable)
            (list (cons 'error (format "zettel: tools/install/requirements.sh check answered no report (exit %S): %s"
                                       exit (string-trim output))))
          (let ((issues (delq nil (mapcar (lambda (entry)
                                            (unless (equal (gethash "status" entry) "ok")
                                              (zettel-workspace--doctor-requirement-issue entry)))
                                          report))))
            (zettel-workspace--doctor-log "doctor: requirements entries={entries} unmet={unmet}"
                                    :entries (length report) :unmet (length issues))
            issues))))))

;;;; ---- The page view primitives ----

(defun zettel-workspace--doctor-page-views-issues ()
  "Return an error issue when this Emacs lacks zettel-emacs's page primitives.
Every workspace page is a web view of its own, kept live while hidden by
`xwidget-webkit-attach-hidden' (src/emacs/lisp/webhost.el); the build that
has the primitives provides `xwidget-zettel-pages'.  Nil when it does."
  (if (featurep 'xwidget-zettel-pages)
      (progn
        (zettel-workspace--doctor-log "doctor: page-views present")
        nil)
    (zettel-workspace--doctor-log "doctor: page-views missing feature=xwidget-zettel-pages")
    (list (cons 'error
                (concat "This Emacs lacks zettel-emacs's page view primitives "
                        "(feature `xwidget-zettel-pages'), which every zettel "
                        "workspace page needs. Rebuild Emacs from zettel-emacs at the "
                        "commit requirements.json pins, then restart Emacs.")))))

;;;; ---- Every check together ----

(defconst zettel-workspace--doctor-providers
  '(zettel-workspace--widget-doctor-issues
    zettel-workspace--doctor-page-views-issues
    zettel-workspace--doctor-requirements-issues
    zettel-workspace--doctor-spotlight-issues
    zettel-workspace--doctor-daemon-issues)
  "Every check, in the order its findings are shown.")

(defun zettel-workspace--doctor-provider-issues (provider)
  "Return what PROVIDER finds, or nil when it is not bound.
A provider that signals is recorded, and signals on."
  (if (fboundp provider)
      (condition-case err
          (let ((result (funcall provider)))
            (zettel-workspace--doctor-log
             "doctor: provider={provider} outcome=called issue-count={issue_count} issues={issues}"
             :provider provider :issue_count (length result) :issues (prin1-to-string result))
            result)
        (error
         (zettel-workspace--doctor-log
          "doctor: provider={provider} outcome=failed error={error}"
          :provider provider :error (prin1-to-string err))
         (signal (car err) (cdr err))))
    (zettel-workspace--doctor-log
     "doctor: provider={provider} outcome=skipped reason=unbound" :provider provider)
    nil))

(defun zettel-workspace-doctor-issues ()
  "Run every check and return what they find, as (LEVEL . MESSAGE) pairs.
LEVEL is `error' for what keeps Zettel from working, else `warn'."
  (let ((issues (cl-mapcan (lambda (provider)
                             (copy-sequence (zettel-workspace--doctor-provider-issues provider)))
                           zettel-workspace--doctor-providers)))
    (zettel-workspace--doctor-log
     "doctor: aggregation issue-count={issue_count} issues={issues}"
     :issue_count (length issues) :issues (prin1-to-string issues))
    issues))

;;;; ---- Showing them ----

(defconst zettel-workspace-doctor-buffer "*zettel doctor*"
  "The buffer `zettel-doctor' shows its findings in.")

(defun zettel-workspace--doctor-insert (issues)
  "Insert ISSUES, one paragraph each, or that there are none."
  (if (null issues)
      (insert "Zettel found nothing wrong.\n")
    (pcase-dolist (`(,level . ,message) issues)
      (insert (if (eq level 'error)
                  (propertize "Error" 'face 'error)
                (propertize "Warning" 'face 'warning))
              "  " message "\n\n"))))

;;;###autoload
(defun zettel-doctor ()
  "Check this Zettel, and show what is wrong and how to fix it.
Return what was found, as `zettel-workspace-doctor-issues' does."
  (interactive)
  (let ((issues (zettel-workspace-doctor-issues))
        (buffer (get-buffer-create zettel-workspace-doctor-buffer)))
    (with-current-buffer buffer
      (special-mode)
      (setq-local truncate-lines nil)
      (let ((inhibit-read-only t))
        (erase-buffer)
        (zettel-workspace--doctor-insert issues))
      (goto-char (point-min)))
    (zettel-workspace-popup-show buffer)
    issues))

(provide 'zettel-workspace-doctor)

;;; doctor.el ends here
