;;; test-loader.el --- Tests for Zettel loader.el -*- lexical-binding: t; -*-

;;; Commentary:

;; Tests for the pre-`core.el' surface defined in `loader.el': the
;; loaded-version SHA and the early-boundary wrapper
;; `zettel-workspace--early-git-string' it reads through.  That code runs at the
;; top of loader.el (before any module file is `require'd) and must
;; therefore not depend on any other Zettel module having loaded.
;;
;; The orphan-cherry-pick recovery that used to live here is GONE with the
;; rest of Emacs's merge ownership: the daemon runs merges, so there is no
;; Emacs-side cherry-pick left for a hard kill to orphan.

;;; Code:

(require 'ert)
(require 'cl-lib)

;; Load shared stubs first so `loader.el' can be loaded in -Q.
(let ((dir (file-name-directory (or load-file-name buffer-file-name))))
  (load (expand-file-name "test-helpers.el" dir) nil t))

(defvar zettel-workspace-config-test--harness-load-errors nil
  "`zettel-workspace--load-errors' as the harness='s REAL load of loader.el left
it.
test-helpers.el, loaded just above, loads loader.el and with it every
module loader.el names, for real.  Captured here, before this file='s own
stubbed reload of loader.el (below) resets the accumulator.")
(setq zettel-workspace-config-test--harness-load-errors zettel-workspace--load-errors)

;; `loader.el' calls `zettel-workspace--load-module' for every sub-file; stub it
;; to a no-op so we get the early defuns without re-loading the full module.
;;
;; This was previously spelled `(unless (fboundp 'load!) (defmacro load! ...))',
;; which NEVER fired: test-helpers.el (loaded above) already defines `load!'
;; as a real loader.  So this load re-loaded every production sub-module and
;; re-`defun'-ed their external-boundary wrappers, DISARMING the guards
;; test-helpers.el had installed — for the rest of the batch session, and
;; therefore for every test file the aggregate loads after this one.  That is
;; how `zettel-workspace-test-daemon-stop-deletes-and-clears' came to HTTP-GET the
;; developer's real `zettel'.  The guards are re-armed below regardless,
;; since `loader.el' itself defines the `--early-git-string' wrapper.
;;
;; The elisp build record is BOUND around the load: loader.el resets it (as
;; it must on every real load) and re-records whatever this load reaches, so
;; the binding keeps the harness's record exactly what the harness itself
;; loaded, whatever this reload does or does not get to.
(cl-letf (((symbol-function 'message) #'ignore)
          ((symbol-function 'zettel-workspace--load-module) (lambda (&rest _args) nil)))
  (let ((dir (file-name-directory (or load-file-name buffer-file-name)))
        (zettel-workspace--elisp-module-builds zettel-workspace--elisp-module-builds))
    (load (expand-file-name "loader.el" dir) nil t)))

;; Re-arm the boundary guards over the wrappers this load re-`defun'-ed.
(when noninteractive
  (zettel-workspace-test--reinstall-external-guards))

;;;; ---- Tests: the `zettel' feature ----

(defun zettel-workspace-config-test--load-feature (has)
  "Load zettel.el in an Emacs whose features are HAS.
Return the files it loads and the warnings it shows, as (LOADED . WARNINGS)."
  (let ((file (expand-file-name "zettel.el" zettel-workspace-test--module-dir))
        (load-file (symbol-function 'load))
        (loaded nil) (warnings nil) (supported (bound-and-true-p zettel-supported-p)))
    (unwind-protect
        ;; Emacs keeps `features' lexical under `let', so its value cell is set.
        (cl-letf (((symbol-value 'features) has)
                  ((symbol-function 'load)
                   (lambda (name &rest _) (push (file-name-nondirectory name) loaded)))
                  ((symbol-function 'display-warning)
                   (lambda (_type message &rest _) (push message warnings))))
          (funcall load-file file nil t t))
      (setq zettel-supported-p supported))
    (cons loaded warnings)))

(ert-deftest zettel-workspace-config-test-feature/loads-only-in-zettels-build ()
  "`(require \='zettel)' loads the modules in Zettel's build, and elsewhere warns alone."
  (pcase-dolist (`(,name ,has ,loaded ,warned)
                 '(("Zettel's build" (xwidget-zettel-pages) ("loader.el") nil)
                   ("another Emacs" (xwidget-internal) nil t)))
    (ert-info (name)
      ;; Act
      (let ((result (zettel-workspace-config-test--load-feature has)))
        ;; Assert
        (should (equal (car result) loaded))
        (should (eq (and (cdr result) t) warned))))))

(ert-deftest zettel-workspace-config-test-feature/stands-last-on-the-load-path ()
  "However a configuration adds Zettel's directory, packages are found before it."
  (let ((dir (directory-file-name zettel-workspace-test--module-dir)))
    (dolist (added (list dir (file-name-as-directory dir)))
      (ert-info (added)
        (let* ((others (cons "/packages/magit" (remove dir (mapcar #'directory-file-name (remq nil load-path)))))
               (load-path (cons added others)))
          ;; Act
          (zettel-workspace-config-test--load-feature '(xwidget-zettel-pages))
          ;; Assert
          (should (equal load-path (append others (list dir)))))))))

;;;; ---- Tests: loaded-version SHA ----

(ert-deftest zettel-workspace-config-test-version/defvar-defaults-nil ()
  "`zettel-workspace--version' is declared (the batch load leaves it nil since
the refresh `setq' is gated behind `noninteractive')."
  (should (boundp 'zettel-workspace--version)))

(ert-deftest zettel-workspace-config-test-compute-version/returns-trimmed-sha ()
  "`--compute-version' returns the SHA produced by the early-git wrapper."
  (let ((zettel-workspace--config-file "/tmp/doom/loader.el"))
    (cl-letf (((symbol-function 'zettel-workspace--early-git-string)
               (lambda (&rest _args) "deadbeefcafef00d")))
      (should (equal (zettel-workspace--compute-version) "deadbeefcafef00d")))))

(ert-deftest zettel-workspace-config-test-compute-version/passes-config-dir-to-git ()
  "`--compute-version' runs `rev-parse HEAD' in the config file's directory
so a linked worktree reports its own SHA."
  (let ((zettel-workspace--config-file "/tmp/doom/loader.el")
        (captured nil))
    (cl-letf (((symbol-function 'zettel-workspace--early-git-string)
               (lambda (&rest args) (setq captured args) "abc123")))
      (zettel-workspace--compute-version)
      (should (equal captured
                     '("-C" "/tmp/doom/"
                       "rev-parse" "HEAD"))))))

(ert-deftest zettel-workspace-config-test-compute-version/empty-sha-is-nil ()
  "An empty string from git (not a repo, etc.) maps to nil, not \"\"."
  (let ((zettel-workspace--config-file "/tmp/doom/loader.el"))
    (cl-letf (((symbol-function 'zettel-workspace--early-git-string)
               (lambda (&rest _args) "")))
      (should (null (zettel-workspace--compute-version))))))

(ert-deftest zettel-workspace-config-test-compute-version/nil-config-file-is-nil ()
  "When the config-file path is unknown, `--compute-version' returns nil
without shelling out to git."
  (let ((zettel-workspace--config-file nil)
        (git-called nil))
    (cl-letf (((symbol-function 'zettel-workspace--early-git-string)
               (lambda (&rest _args) (setq git-called t) "abc")))
      (should (null (zettel-workspace--compute-version)))
      (should-not git-called))))

(ert-deftest zettel-workspace-config-test-version/load-computes-nothing ()
  "LOADING the module must not shell out to git: the load happens before the
first frame is painted, and `git rev-parse' is a synchronous subprocess."
  (should-not zettel-workspace--version-computed))

(ert-deftest zettel-workspace-config-test-version-string/computes-on-first-use ()
  "The SHA is computed when it is first asked for, not when the file loads."
  (let ((zettel-workspace--version nil)
        (zettel-workspace--version-computed nil))
    (cl-letf (((symbol-function 'zettel-workspace--compute-version)
               (lambda () "cafebabe0001")))
      (should (equal (zettel-workspace--version-string) "cafebabe0001")))))

(ert-deftest zettel-workspace-config-test-version-string/computes-only-once ()
  "A repo that cannot answer is not re-probed on every call."
  (let ((zettel-workspace--version nil)
        (zettel-workspace--version-computed nil)
        (calls 0))
    (cl-letf (((symbol-function 'zettel-workspace--compute-version)
               (lambda () (setq calls (1+ calls)) nil)))
      (zettel-workspace--version-string)
      (zettel-workspace--version-string)
      (should (= calls 1)))))

(ert-deftest zettel-workspace-config-test-version-command/messages-and-returns-sha ()
  "`zettel-workspace-version' messages and returns the cached SHA."
  (let ((zettel-workspace--version "feedface1234")
        (zettel-workspace--version-computed t)
        (messaged nil))
    (cl-letf (((symbol-function 'message)
               (lambda (fmt &rest args) (setq messaged (apply #'format fmt args)))))
      (should (equal (zettel-workspace-version) "feedface1234"))
      (should (equal messaged "Zettel version: feedface1234")))))

(ert-deftest zettel-workspace-config-test-version-command/unknown-when-nil ()
  "`zettel-workspace-version' reports the \"unknown\" sentinel when the cached
SHA is nil."
  (let ((zettel-workspace--version nil)
        (zettel-workspace--version-computed t)
        (messaged nil))
    (cl-letf (((symbol-function 'message)
               (lambda (fmt &rest args) (setq messaged (apply #'format fmt args)))))
      (should (equal (zettel-workspace-version) "unknown"))
      (should (equal messaged "Zettel version: unknown")))))

(ert-deftest zettel-workspace-config-test-version-command/uses-central-log-scope ()
  "The process-wide version command never borrows an ambient workspace."
  ;; Arrange
  (let ((zettel-workspace--version "feedface1234")
        (zettel-workspace--version-computed t)
        logged-scope)
    (cl-letf (((symbol-function 'zettel-workspace--emit-log)
               (lambda (scope &rest _args) (setq logged-scope scope)))
              ((symbol-function 'message) #'ignore))
      ;; Act
      (zettel-workspace-version)
      ;; Assert
      (should
       (equal logged-scope
              '(:zettel-workspace-central
                "the loaded module version is process-wide"))))))

;;;; ---- Tests: bootstrap-phase emission ----
;;
;; loader.el runs before core.el defines the log-severity ladder, and is also
;; the code that reports core.el failing to load.  `--boot-info' / `--boot-warn'
;; must therefore hold the quiet/loud bifurcation on BOTH sides of that
;; boundary: delegating to the ladder once it exists, and degrading to a
;; correctly-pitched bare `message' when it does not.
;;
;; Note this file loads loader.el with `load!' stubbed out, so core.el is
;; genuinely absent here — the fallback branch is the default state, and the
;; delegating branch is the one that must be simulated.

(defun zettel-workspace-test-config--capture-emission (thunk)
  "Run THUNK with `message' stubbed; return a plist (:text T :echoed BOOL).
:echoed is non-nil only when `inhibit-message' was nil at `message' time,
i.e. only when the line actually reached the echo area / modeline."
  (let ((text nil) (echoed nil))
    (cl-letf (((symbol-function 'message)
               (lambda (fmt &rest args)
                 (setq text (apply #'format fmt args)
                       echoed (not inhibit-message)))))
      (funcall thunk))
    (list :text text :echoed echoed)))

(ert-deftest zettel-workspace-config-test-boot-info/fallback-never-echoes ()
  "Pre-core, `--boot-info' still emits but must NOT reach the echo area."
  (let ((res (zettel-workspace-test-config--capture-emission
              (lambda () (zettel-workspace--boot-info "starting up")))))
    (should (string-match-p "\\[zettel\\] starting up" (plist-get res :text)))
    (should-not (plist-get res :echoed))))

(ert-deftest zettel-workspace-config-test-boot-info/fallback-expands-format-args ()
  "Pre-core, `--boot-info' expands its &rest ARGS into FMT."
  (let ((res (zettel-workspace-test-config--capture-emission
              (lambda () (zettel-workspace--boot-info "loaded {value} of {value_2}" :value 3 :value_2 7)))))
    (should (string-match-p "loaded 3 of 7" (plist-get res :text)))))

(ert-deftest zettel-workspace-config-test-boot-info/delegates-once-core-loaded ()
  "Once core.el defines the ladder, `--boot-info' routes centrally through it."
  ;; Arrange.
  (let ((delegated nil)
        (zettel-workspace--global-log-scope :test-central-scope))
    (cl-letf (((symbol-function 'zettel-workspace--emit-info)
               (lambda (ws fmt &rest args)
                 (setq delegated (list ws (zettel-workspace-log-site-render fmt args))))))
      ;; Act.
      (zettel-workspace--boot-info "hello {value}" :value "world")
      ;; Assert.
      (should (equal delegated '(:test-central-scope "hello world"))))))

(ert-deftest zettel-workspace-config-test-boot-warn/fallback-reaches-echo-area ()
  "Pre-core (ladder undefined), `--boot-warn' MUST still reach the echo area —
core.el failing to load breaks the whole logging system, which is exactly the
genuine fatal condition the user has to see.  The harness loads core.el, so
`zettel-workspace--emit-log-record', the ladder's record builder whose presence
`zettel-workspace--boot-emit' asks, is unbound here to force the true fallback
branch."
  (let ((orig (symbol-function 'zettel-workspace--emit-log-record)))
    (unwind-protect
        (progn
          (fmakunbound 'zettel-workspace--emit-log-record)
          (let ((res (zettel-workspace-test-config--capture-emission
                      (lambda () (zettel-workspace--boot-warn "core.el exploded")))))
            (should (plist-get res :echoed))
            (should (string-match-p "WARNING: core.el exploded" (plist-get res :text)))))
      (fset 'zettel-workspace--emit-log-record orig))))

(ert-deftest zettel-workspace-config-test-boot-warn/delegated-is-quiet ()
  "Post-core, `--boot-warn' delegates to the now-quiet `zettel-workspace--warn', so
a
delegated boot-warning is recorded but must NOT reach the echo area / modeline."
  (let ((res (zettel-workspace-test-config--capture-emission
              (lambda () (zettel-workspace--boot-warn "recoverable {value}" :value "hiccup")))))
    (should-not (plist-get res :echoed))
    (should (string-match-p "WARNING: recoverable hiccup" (plist-get res :text)))))

(ert-deftest zettel-workspace-config-test-boot-warn/delegates-once-core-loaded ()
  "Once core.el defines the ladder, `--boot-warn' routes centrally through it."
  ;; Arrange.
  (let ((delegated nil)
        (zettel-workspace--global-log-scope :test-central-scope))
    (cl-letf (((symbol-function 'zettel-workspace--emit-warn)
               (lambda (ws fmt &rest args)
                 (setq delegated (list ws (zettel-workspace-log-site-render fmt args))))))
      ;; Act.
      (zettel-workspace--boot-warn "bad {value}" :value "thing")
      ;; Assert.
      (should (equal delegated '(:test-central-scope "bad thing"))))))

(ert-deftest zettel-workspace-config-test-boundary-guards-survive-the-config-reload ()
  "This file's `loader.el' load leaves the external-boundary guards armed.
Regression guard: the load used to re-`defun' the production wrappers and
disarm every guard for the rest of the batch session, so tests in files
loaded after this one silently reached the real `git' / `gh' / daemon."
  ;; Arrange / Act / Assert
  (should-error (zettel-workspace--early-git-string "rev-parse" "HEAD")
                :type 'error)
  (should-error (zettel-workspace--frontend-artifact-exists-p "list")
                :type 'error))


;;;; ---- The elisp build record ----

(defun zettel-workspace-config-test--write-bytes (file content)
  "Write CONTENT to FILE as its UTF-8 bytes, creating its directory."
  (make-directory (file-name-directory file) t)
  (with-temp-buffer
    (set-buffer-multibyte nil)
    (insert (encode-coding-string content 'utf-8))
    (let ((coding-system-for-write 'no-conversion))
      (write-region (point-min) (point-max) file nil 'silent))))

(defmacro zettel-workspace-config-test--with-root (var &rest body)
  "Bind VAR to a fresh temp module root for BODY, deleted afterwards."
  (declare (indent 1))
  `(zettel-workspace-test--with-temp-dir ,var "zettel-workspace-config-root" ,@body))

(ert-deftest zettel-workspace-config-test-file-sha256-hashes-the-bytes ()
  "A source's digest is the SHA-256 of its bytes on disk, non-ASCII included."
  (zettel-workspace-config-test--with-root root
    ;; Arrange
    (let ((file (expand-file-name "lisp/glyphs.el" root))
          (content ";; ⟢ — tree glyphs ├── └──\n"))
      (zettel-workspace-config-test--write-bytes file content)
      ;; Act / Assert
      (should (equal (zettel-workspace--elisp-file-sha256 file)
                     (secure-hash 'sha256 (encode-coding-string content 'utf-8)))))))

(ert-deftest zettel-workspace-config-test-file-sha256-of-an-absent-file-is-nil ()
  "An absent source has no digest."
  (zettel-workspace-config-test--with-root root
    ;; Arrange / Act / Assert
    (should (null (zettel-workspace--elisp-file-sha256 (expand-file-name "lisp/ghost.el" root))))))

(ert-deftest zettel-workspace-config-test-module-file-is-the-el-source ()
  "A module's source is `lisp/NAME.el' under the root, never a `.elc'."
  ;; Arrange / Act / Assert
  (should (equal (zettel-workspace--elisp-module-file "/root/" "core") "/root/lisp/core.el")))

(ert-deftest zettel-workspace-config-test-record-appends-in-load-order ()
  "Recording appends, so the record stays in load order."
  (zettel-workspace-config-test--with-root root
    ;; Arrange
    (zettel-workspace-config-test--write-bytes (expand-file-name "lisp/a.el" root) "a")
    (zettel-workspace-config-test--write-bytes (expand-file-name "lisp/b.el" root) "b")
    (let ((zettel-workspace--elisp-module-builds nil))
      ;; Act
      (zettel-workspace--elisp-record-module-build root "a")
      (zettel-workspace--elisp-record-module-build root "b")
      ;; Assert
      (should (equal (mapcar #'car zettel-workspace--elisp-module-builds) '("a" "b"))))))

(ert-deftest zettel-workspace-config-test-record-of-an-absent-module-is-nothing ()
  "A module whose file is absent records nothing."
  (zettel-workspace-config-test--with-root root
    ;; Arrange
    (let ((zettel-workspace--elisp-module-builds nil))
      ;; Act
      (cl-letf (((symbol-function 'zettel-workspace--boot-emit) #'ignore))
        (zettel-workspace--elisp-record-module-build root "ghost"))
      ;; Assert
      (should (null zettel-workspace--elisp-module-builds)))))

(ert-deftest zettel-workspace-config-test-loader-records-the-module-it-loads ()
  "`zettel-workspace--load-module' records the name and digest of the file it
loads."
  (zettel-workspace-config-test--with-root root
    ;; Arrange
    (let ((file (expand-file-name "lisp/probe.el" root)))
      (zettel-workspace-config-test--write-bytes file ";;; probe.el\n")
      (let ((zettel-workspace--elisp-module-builds nil)
            (zettel-workspace--load-errors nil)
            (load-file-name (expand-file-name "lisp/loader.el" root)))
        ;; Act
        (cl-letf (((symbol-function 'zettel-workspace--boot-emit) #'ignore))
          (eval '(zettel-workspace--load-module "probe") t))
        ;; Assert
        (should (equal zettel-workspace--elisp-module-builds
                       (list (cons "probe" (zettel-workspace--elisp-file-sha256 file)))))))))

(ert-deftest zettel-workspace-config-test-loader-loads-the-source-beside-a-compiled-file ()
  "`zettel-workspace--load-module' loads `lisp/FILE.el' even where a
`lisp/FILE.elc' sits beside it.
A compiled file beside the source would otherwise be preferred by `load',
and its log sites, expanded at compile time, would be missing from the
load's expansions (the ert log-site scan, 2026-12-05)."
  (zettel-workspace-config-test--with-root root
    ;; Arrange: the source and a file named as its compiled form disagree.
    (zettel-workspace-config-test--write-bytes (expand-file-name "lisp/probe.el" root)
                                         "(setq zettel-workspace-config-test--probe-loaded 'source)\n")
    (zettel-workspace-config-test--write-bytes (expand-file-name "lisp/probe.elc" root)
                                         "(setq zettel-workspace-config-test--probe-loaded 'compiled)\n")
    (defvar zettel-workspace-config-test--probe-loaded nil)
    (let ((zettel-workspace-config-test--probe-loaded nil)
          (zettel-workspace--elisp-module-builds nil)
          (zettel-workspace--load-errors nil)
          (load-file-name (expand-file-name "lisp/loader.el" root)))
      ;; Act
      (cl-letf (((symbol-function 'zettel-workspace--boot-emit) #'ignore))
        (eval '(zettel-workspace--load-module "probe") t))
      ;; Assert
      (should (eq zettel-workspace-config-test--probe-loaded 'source))
      (should (null zettel-workspace--load-errors)))))

(ert-deftest zettel-workspace-config-test-loader-reports-a-module-whose-load-signals ()
  "A module whose load signals is recorded and reported loudly, never as loaded."
  (zettel-workspace-config-test--with-root root
    ;; Arrange
    (zettel-workspace-config-test--write-bytes (expand-file-name "lisp/probe.el" root)
                                         "(error \"probe boom\")\n")
    (let ((zettel-workspace--elisp-module-builds nil)
          (zettel-workspace--load-errors nil)
          (load-file-name (expand-file-name "lisp/loader.el" root))
          (infos nil)
          (warns nil))
      ;; Act
      (cl-letf (((symbol-function 'zettel-workspace--boot-emit)
                 (lambda (warn message)
                   (let ((text (zettel-workspace-log-site-render (car message) (cdr message))))
                     (if warn (push text warns) (push text infos))))))
        (eval '(zettel-workspace--load-module "probe") t))
      ;; Assert
      (should (equal zettel-workspace--load-errors '(("probe" error "probe boom"))))
      (should (equal warns '("FAILED to load probe.el: (error \"probe boom\")")))
      (should-not (member "probe.el loaded." infos)))))

(ert-deftest zettel-workspace-config-test-loader-does-not-go-through-doom-load ()
  "A load error reaches the loader even where `doom-load' would swallow it.
`doom-load' answers nil for a file outside Doom's directories (a symlinked
module); stubbed so here, the failing module is still recorded."
  (zettel-workspace-config-test--with-root root
    ;; Arrange
    (zettel-workspace-config-test--write-bytes (expand-file-name "lisp/probe.el" root)
                                         "(error \"probe boom\")\n")
    (let ((zettel-workspace--elisp-module-builds nil)
          (zettel-workspace--load-errors nil)
          (load-file-name (expand-file-name "lisp/loader.el" root)))
      ;; Act
      (cl-letf (((symbol-function 'doom-load) #'ignore)
                ((symbol-function 'zettel-workspace--boot-emit) #'ignore))
        (eval '(zettel-workspace--load-module "probe") t))
      ;; Assert
      (should (equal (mapcar #'car zettel-workspace--load-errors) '("probe"))))))

;;;; ---- Every module loads ----

(ert-deftest zettel-workspace-config-test-every-module-loads-in-batch ()
  "The harness\='s real load of every module loader.el names failed none.
A module whose load fails is reported only at boot, so without this a
broken module surfaced only as whatever downstream symptom it caused
\(2026-11-02: a bytecode `module-not-loaded' record)."
  (should (null zettel-workspace-config-test--harness-load-errors)))

;;;; ---- What runs once every module had its turn ----

(defmacro zettel-workspace-config-test--with-lifecycle (&rest body)
  "Run BODY with the lifecycle hooks empty and the boot reporters recorded.
Binds `infos' and `warns', the formatted boot records, newest first."
  (declare (indent 0))
  `(let ((emacs-startup-hook nil)
         (kill-emacs-hook nil)
         (zettel-workspace-frontend-auto-start t)
         (infos nil)
         (warns nil))
     (cl-letf (((symbol-function 'zettel-workspace--boot-emit)
                (lambda (warn message)
                  (let ((text (zettel-workspace-log-site-render (car message) (cdr message))))
                    (if warn (push text warns) (push text infos))))))
       ,@body)))

(ert-deftest zettel-workspace-config-test-lifecycle-registers-the-daemon-ensure ()
  "An interactive load registers the daemon ensure on the startup hook."
  (zettel-workspace-config-test--with-lifecycle
    ;; Act
    (zettel-workspace--register-lifecycle-hooks nil)
    ;; Assert
    (should (memq #'zettel-workspace-daemon-schedule-ensure emacs-startup-hook))))

(ert-deftest zettel-workspace-config-test-lifecycle-registers-the-composer-save ()
  "An interactive load registers the composer save on the shutdown hook."
  (zettel-workspace-config-test--with-lifecycle
    ;; Act
    (zettel-workspace--register-lifecycle-hooks nil)
    ;; Assert
    (should (memq #'zettel-workspace-input-save-all-on-shutdown kill-emacs-hook))))

(ert-deftest zettel-workspace-config-test-lifecycle-registers-the-log-retention-sweep ()
  "An interactive load registers the log retention sweep on the startup hook."
  (zettel-workspace-config-test--with-lifecycle
    ;; Act
    (zettel-workspace--register-lifecycle-hooks nil)
    ;; Assert
    (should (memq #'zettel-workspace-schedule-log-retention-sweep emacs-startup-hook))))

(ert-deftest zettel-workspace-config-test-lifecycle-registers-the-heap-census ()
  "An interactive load registers the heap census on the startup hook."
  (zettel-workspace-config-test--with-lifecycle
    ;; Act
    (zettel-workspace--register-lifecycle-hooks nil)
    ;; Assert
    (should (memq #'zettel-workspace-heap-census-schedule emacs-startup-hook))))

(ert-deftest zettel-workspace-config-test-lifecycle-auto-start-off-registers-no-ensure ()
  "With auto-start off the daemon ensure is not registered."
  (zettel-workspace-config-test--with-lifecycle
    ;; Arrange
    (setq zettel-workspace-frontend-auto-start nil)
    ;; Act
    (zettel-workspace--register-lifecycle-hooks nil)
    ;; Assert
    (should-not (memq #'zettel-workspace-daemon-schedule-ensure emacs-startup-hook))))

(ert-deftest zettel-workspace-config-test-lifecycle-batch-registers-nothing ()
  "A batch load registers no lifecycle hook."
  (zettel-workspace-config-test--with-lifecycle
    ;; Act
    (zettel-workspace--register-lifecycle-hooks t)
    ;; Assert
    (should (and (null emacs-startup-hook) (null kill-emacs-hook)))))

(ert-deftest zettel-workspace-config-test-lifecycle-hook-of-a-failed-module-is-reported ()
  "A hook whose module failed to load is reported loudly, never registered."
  (zettel-workspace-config-test--with-lifecycle
    ;; Act
    (zettel-workspace--register-lifecycle-hook
     'emacs-startup-hook 'zettel-workspace-config-test--never-defined nil "probe")
    ;; Assert
    (should (null emacs-startup-hook))
    (should (equal warns
                   '("lifecycle: probe NOT registered on emacs-startup-hook: `zettel-workspace-config-test--never-defined' is undefined, its module failed to load")))))

(ert-deftest zettel-workspace-config-test-load-errors-report-each-module-loudly ()
  "Each failed module is reported through the boot warn path, oldest first."
  (zettel-workspace-config-test--with-lifecycle
    ;; Act
    (ignore-error error
      (zettel-workspace--report-load-errors '(("splash" error "b") ("core" error "a"))))
    ;; Assert
    (should (equal (reverse warns)
                   '("Loaded with 2 ERROR(S):"
                     "  core.el: (error \"a\")"
                     "  splash.el: (error \"b\")")))))

(ert-deftest zettel-workspace-config-test-load-errors-signal-after-the-report ()
  "A failed load still ends in the FATAL error once it is reported."
  (zettel-workspace-config-test--with-lifecycle
    ;; Act
    (let ((err (should-error (zettel-workspace--report-load-errors '(("splash" error "b"))))))
      ;; Assert
      (should (string-search "FATAL: 1 module(s) failed to load" (cadr err))))))

;;;; ---- Tests: the composer shutdown save ----

(ert-deftest zettel-workspace-config-test-batch-load-registers-no-composer-shutdown-save ()
  "A batch load leaves `kill-emacs-hook' without the composer shutdown save.
A batch run must never write a workspace's history as it exits."
  (should-not (memq #'zettel-workspace-input-save-all-on-shutdown kill-emacs-hook)))

(provide 'test-loader)

;;; test-loader.el ends here
