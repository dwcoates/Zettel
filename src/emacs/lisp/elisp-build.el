;;; elisp-build.el --- the elisp build Emacs reports, and the deploy's reload -*- lexical-binding: t; -*-

;;; Commentary:

;; THE DAEMON OWNS DEPLOYS, and every process reports its build when it
;; connects.  Emacs's build is the content hash of the elisp it LOADED, sent
;; as `WatchDaemonEmacs.elisp_build' on every WatchDaemon it opens.  A deploy
;; that finds that build older than the checkout's pushes `reload_elisp' on
;; the same stream, and Emacs hot-loads the new build.
;;
;; THE ALGORITHM IS THE CONTRACT (endpoint_watch_daemon.proto): the lowercase
;; hex SHA-256 of the concatenated lines `<module>\t<sha256>\n', one per
;; module loader.el loads through `zettel-workspace--load-module', in that load
;; order, where <sha256> is the SHA-256 of `src/emacs/lisp/<module>.el''s bytes.  A
;; module whose file is absent contributes no line.  The daemon computes the
;; same answer from the checkout, and `src/proto/vocab/elisp-build.json' holds
;; both implementations to it.  The build is of the SOURCES, also where what
;; runs is their compiled code: elisp-cache.el ties each compiled module to
;; the hash of its source.
;;
;; THE EDITOR IS HELD FOR ONE SHORT PIECE.  A reload goes through these steps,
;; each a timer of its own, so input is read between them:
;;
;;   1. a child Emacs compiles the modules the cache lacks (elisp-cache.el),
;;      and nothing here waits for it but its sentinel;
;;   2. the compiled forms are read, a few milliseconds at a time, which
;;      defines nothing;
;;   3. the forms are evaluated, all in one piece
;;      (`zettel-workspace--elisp-reload-run'), and the reload is finished.
;;
;; No input is taken on a half-loaded build, because step 3 is one piece.  A
;; module that did not compile is an ERROR and loads from source in step 3.
;;
;; STEP 3 EVALUATES EVERY MODULE, NOT ONLY THE CHANGED ONES, though only the
;; changed are compiled.  Loading a module is more than defining it: 41 of the
;; 89 modules read or write another's state as they load (2026-12-23;
;; titlebar.el takes status.el's color, clipboard-image.el binds a key in the
;; map input.el fills), so evaluating the changed ones alone could leave the
;; rest on what the old build gave them.  Only a module whose top level does
;; nothing but define could be left out safely: 24 of 97, and the cheapest
;; ones.  Evaluating all 97 took 5 ms, and 20 with the files and hooks of a
;; full editor beside them (2026-12-26), so there is little to save.  A push of
;; the very build this Emacs runs compiled loads nothing.  Nor is step 3 cut
;; into turns: a timer, a process filter or a key between two of them would run
;; on half of each build.
;;
;; WHAT STEP 3 COSTS BESIDE THE LOADS is kept out of it: `reload-complete' says
;; how long the loads took (`loads-ms') of the whole piece (`held-ms') and names
;; the slowest modules.  Three walks of every symbol in Lisp and three variable
;; watchers added again were half of the piece until 2026-12-26.
;;
;; Everything runs OUT of the process filter that delivered the push: loading
;; from inside a filter runs arbitrary top-level code (and the event loop) in
;; the middle of the WatchDaemon stream's own read.
;;
;; A LOAD NEVER UNDEFINES, so the reload retires what the new build dropped.
;; Loading a file replaces its `load-history' entry and defines what the new
;; source defines, but a function the new source no longer defines stays
;; callable, still on every hook and timer that named it.  On 2026-11-22 a
;; retired `zettel-workspace-page-unload-on-reattached' stayed on
;; `zettel-workspace-host-reattached-functions' after a deploy and failed every
;; reattach with the old signature's arity, inside RegisterWorkspace's
;; answer.  After a clean load, a Zettel function no loaded file
;; defines (`symbol-file' answers nil) is exactly such a leftover: it is
;; taken off every hook, timer and watched variable and unbound
;; \=(`zettel-workspace--elisp-retire-undefined').

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'log-site)
(require 'checkout-layout)
(require 'elisp-cache)

(require 'cl-lib)
(require 'subr-x)

(declare-function zettel-workspace--now "core" ())
(declare-function zettel-workspace--assert-heartbeat-armed "core" ())
(declare-function zettel-workspace--cancel-timer-key "core" (key))
(declare-function zettel-workspace--async-command "core" (label dir command callback &optional input))
(declare-function zettel-workspace--signal-process "core" (pid sig))
(declare-function zettel-workspace-latency-report-editor-since "latency-report" (kind started))
(declare-function zettel-workspace--ws-redraw-tab-bar "workspace" ())

(defvar zettel-workspace--elisp-module-builds)
(defvar zettel-workspace--frontend-root)
(defvar zettel-workspace--keyed-timers)

(defconst zettel-workspace--elisp-build-log-scope
  '(:zettel-workspace-central "the loaded elisp is process-wide")
  "Log scope of every record this file writes.
The elisp an Emacs has loaded, and a reload of it, belong to the process,
never to one workspace.")

;;;; ---- The build ----

(defun zettel-workspace-elisp-build ()
  "Return the elisp build this Emacs has loaded.
Computed from `zettel-workspace--elisp-module-builds', which loader.el records
as it loads and a pushed reload recomputes.  An EMPTY record is a loud
failure, never an empty build: WatchDaemon's elisp_build is REQUIRED, and a
daemon told nothing could not tell whether this Emacs runs its elisp."
  (unless zettel-workspace--elisp-module-builds
    (zettel-workspace--fatal zettel-workspace--elisp-build-log-scope
                       "elisp.elisp-build.no-modules-recorded reason={reason}"
                       :reason "loader.el recorded no loaded module, so this Emacs has no elisp build to report"))
  (let ((build (zettel-workspace-elisp-build-of zettel-workspace--elisp-module-builds)))
    (zettel-workspace--log zettel-workspace--elisp-build-log-scope
                     "elisp.elisp-build.current modules={modules} build={build}"
                     :modules (length zettel-workspace--elisp-module-builds) :build build)
    build))

;;;; ---- A reload's changed defaults ----
;;
;; RE-EVALUATING A DEFCUSTOM NEVER RESETS A BOUND VARIABLE: the load
;; records the new default (its `standard-value') and leaves the value as
;; it was, so a landed default never reached a running editor until a
;; restart (the composer's ground, 2026-11-02).  So every reload snapshots
;; each Zettel option's declared default before it loads and, after,
;; gives each option whose default changed the new one through Custom
;; \=(`custom-reevaluate-setting', which runs the option's `:set').
;;
;; AN OPTION SOMEONE SET KEEPS ITS VALUE.  One Custom recorded a value for
;; (saved, customized or set by a theme) is customized.  One whose value is
;; no longer the default the previous load declared was set outside Custom
;; (a `setq' or `add-to-list' in an init file, a hook's functions, a minor
;; mode turned on), and is just as much the user's.  Only an option still
;; holding the old default takes the new one.

(defun zettel-workspace--elisp-option-p (symbol)
  "Return non-nil when SYMBOL is a bound Zettel user option."
  (and (custom-variable-p symbol)
       (boundp symbol)
       (string-prefix-p "zettel" (symbol-name symbol))
       (get symbol 'standard-value)))

(defun zettel-workspace--elisp-option-default (symbol)
  "Return (t . VALUE), SYMBOL's declared default evaluated, or nil on an error.
A default that does not evaluate is an ERROR, and the option is left out
of the comparison, since no change of it can be told."
  (condition-case err
      (cons t (eval (car (get symbol 'standard-value)) t))
    (error
     (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                        "elisp.elisp-build.default-unevaluable symbol={symbol} form={form} error={error}"
                        :symbol symbol :form (prin1-to-string (car (get symbol 'standard-value))) :error (prin1-to-string err))
     nil)))

(defun zettel-workspace--elisp-symbols ()
  "Return every interned symbol whose name begins with `zettel'.
The names are compared in C.  A reload asks this while it holds the editor,
which has 180,000 symbols: `mapatoms' with a comparison in Lisp took 28 ms
where this took 8 (a batch Emacs with as many, 2026-12-26)."
  (let ((completion-regexp-list nil)
        (completion-ignore-case nil)
        (symbols nil))
    ;; The predicate is called with each symbol whose name matched, and
    ;; keeps none, so no list of names is built.
    (all-completions "zettel" obarray (lambda (symbol) (push symbol symbols) nil))
    symbols))

(defun zettel-workspace--elisp-defaults-snapshot (symbols)
  "Return (SYMBOL . DEFAULT) for every option of SYMBOLS, DEFAULT its value now.
SYMBOLS is `zettel-workspace--elisp-symbols''s answer."
  (let (snapshot)
    (dolist (symbol symbols)
      (when (zettel-workspace--elisp-option-p symbol)
        (when-let ((default (zettel-workspace--elisp-option-default symbol)))
          (push (cons symbol (cdr default)) snapshot))))
    snapshot))

(defun zettel-workspace--elisp-defaults-apply (snapshot)
  "Give every option of SNAPSHOT whose default changed the new default.
SNAPSHOT is `zettel-workspace--elisp-defaults-snapshot''s answer from before
the load.  An option customized, or set outside Custom, keeps its value,
and the kept change is recorded.  Returns the options given the new
default, in SNAPSHOT order."
  (let (applied)
    (dolist (entry snapshot)
      (let* ((symbol (car entry))
             (old (cdr entry))
             (new (zettel-workspace--elisp-option-default symbol)))
        (when (and new (not (equal (cdr new) old)))
          (cond
           ((or (get symbol 'saved-value) (get symbol 'customized-value) (get symbol 'theme-value))
            (zettel-workspace--log zettel-workspace--elisp-build-log-scope
                             "elisp.elisp-build.default-kept symbol={symbol} reason=customized default={default}"
                             :symbol symbol :default (prin1-to-string (cdr new))))
           ((not (equal (default-value symbol) old))
            (zettel-workspace--log zettel-workspace--elisp-build-log-scope
                             "elisp.elisp-build.default-kept symbol={symbol} reason=set-outside-custom value={value} default={default}"
                             :symbol symbol :value (prin1-to-string (default-value symbol)) :default (prin1-to-string (cdr new))))
           (t
            (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                              "elisp.elisp-build.default-applied symbol={symbol} from={from} to={to}"
                              :symbol symbol :from (prin1-to-string old) :to (prin1-to-string (cdr new)))
            (custom-reevaluate-setting symbol)
            (push symbol applied))))))
    (nreverse applied)))

;;;; ---- Loading a build's files ----
;;
;; FROM THE FIRST LOAD TO THE LAST, NOTHING OF ZETTEL'S IS CALLED BY
;; NAME.  The code loading the files is the build being replaced, and any
;; load may redefine any Zettel symbol, changing its kind or its
;; signature.  On 2026-11-22 the first module of a deploy's reload
;; \(log-site.el) turned `zettel-workspace--log' from a function into a macro; the
;; replaced loop's next log call signalled `invalid-function', and the reload
;; died after one module, leaving the editor half-reloaded with its logging
;; dead.  So everything the loop needs is computed before the first load
;; \(each file, its hash, its compiled forms, the function objects that load
;; and evaluate), the loop runs only Emacs primitives and those captured
;; objects and answers each file's
;; outcome as plain data, and everything after the last load is reached by a
;; call by name, so it is the code of the build just loaded: ONE call, to
;; `zettel-workspace--elisp-reload-finish' (a hot load's
;; `zettel-workspace--elisp-hot-load-finish'), with ONE plist whose keys are only
;; ever added, since the build calling it is always the one before.
;;
;; A CLOSURE MADE BEFORE THE LOAD STILL CALLS BY THE OLD KIND.  A timer, a
;; process filter or a hook closure that calls a symbol the load turned from
;; a function into a macro (or back) fails until it is made again, so the
;; finish names every such symbol at ERROR
;; \(`zettel-workspace--elisp-report-kind-changes'); it repairs nothing.

(defun zettel-workspace--elisp-normalize-root (root)
  "Return ROOT as an absolute directory name, for comparing module roots."
  (file-name-as-directory (expand-file-name root)))

(defun zettel-workspace--elisp-reload-load-file (file)
  "External-boundary wrapper: `load' the elisp source FILE into this Emacs.
The exact FILE, never a `.elc' beside it (NOSUFFIX), quietly."
  (load file nil t t))

(defun zettel-workspace--elisp-load-files (plan)
  "Load PLAN's files in order, calling nothing of Zettel's by name.
PLAN is a list of plists (:module MODULE :file FILE :truename TRUENAME
:sha SHA256 :skip OUTCOME :artifact ARTIFACT :forms FORMS), of which only
:file is required.  An item whose :skip is non-nil is not loaded and has
that outcome, and one with :forms has those, its compiled code, evaluated
in place of its source
\(`zettel-elisp-cache-apply').  THE ONE LOOP both a deploy's reload and the
runtime's hot load run.

The load wrapper `zettel-workspace--elisp-reload-load-file' and
`zettel-elisp-cache-apply' are captured as function objects once, before the
first load, so a load that redefines them cannot change what the loop calls;
past that, the loop uses Emacs primitives alone (see the section's
commentary).  A file that signals is
a `failed' outcome and the rest still load: stopping at the first failure
would strand every later module's timers.

Returns one plist per item, in PLAN's order: (:module :file :sha :artifact
:seconds :outcome OUTCOME :message MESSAGE :error ERROR), :seconds what the
load took, nil when it was skipped, :artifact the compiled code loaded, nil
when the source was, OUTCOME `loaded', `failed' or the
item's :skip, and for `failed' MESSAGE the error's message and ERROR its
`prin1' text."
  (let ((load (symbol-function 'zettel-workspace--elisp-reload-load-file))
        (apply-forms (symbol-function 'zettel-elisp-cache-apply))
        (outcomes nil))
    (dolist (item plan)
      (let ((file (plist-get item :file))
            (outcome (plist-get item :skip))
            (began nil)
            (seconds nil)
            (message nil)
            (printed nil))
        (unless outcome
          (setq began (float-time))
          (condition-case err
              (progn (if (plist-get item :forms)
                         (funcall apply-forms file (plist-get item :forms) (plist-get item :truename))
                       (funcall load file))
                     (setq outcome 'loaded))
            (error
             (setq outcome 'failed
                   message (error-message-string err)
                   printed (prin1-to-string err))))
          (setq seconds (- (float-time) began)))
        (setq outcomes (cons (list :module (plist-get item :module) :file file
                                   :sha (plist-get item :sha) :seconds seconds
                                   :artifact (and (plist-get item :forms) (plist-get item :artifact))
                                   :outcome outcome
                                   :message message :error printed)
                             outcomes))))
    (nreverse outcomes)))

(defun zettel-workspace--elisp-function-kind (symbol)
  "Return SYMBOL's kind as a caller sees it: `macro' or `function'."
  (if (macrop symbol) 'macro 'function))

(defun zettel-workspace--elisp-function-kinds (symbols)
  "Return (SYMBOL . KIND) for every fbound symbol of SYMBOLS.
SYMBOLS is `zettel-workspace--elisp-symbols''s answer.  KIND is
`zettel-workspace--elisp-function-kind''s answer.  Taken before a load,
so the build loaded after it can be compared with
`zettel-workspace--elisp-report-kind-changes'."
  (let (kinds)
    (dolist (symbol symbols)
      (when (fboundp symbol)
        (push (cons symbol (zettel-workspace--elisp-function-kind symbol)) kinds)))
    kinds))

(defun zettel-workspace--elisp-report-kind-changes (kinds)
  "Name at ERROR every symbol of KINDS whose kind the load changed.
KINDS is `zettel-workspace--elisp-function-kinds''s answer from before the load.
A symbol that went from function to macro or from macro to function is
called wrongly by every closure, timer and process filter made before the
load that calls it, until that caller is made again, so the change is
loud.  Nothing is repaired.  Returns the changed symbols, in name order."
  (let (changed)
    (dolist (entry kinds)
      (let ((symbol (car entry)))
        (when (and (fboundp symbol)
                   (not (eq (cdr entry) (zettel-workspace--elisp-function-kind symbol))))
          (push symbol changed))))
    (setq changed (sort changed #'string<))
    (when changed
      (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                         "elisp.elisp-build.reload-kind-changed count={count} symbols={symbols}"
                         :count (length changed) :symbols (prin1-to-string changed)))
    changed))

(defun zettel-workspace-elisp-hot-load (files)
  "Load the elisp sources FILES in order, applying the defaults they changed.
The runtime\='s `hot-reload' verb asks this, as a deploy\='s reload loads
the whole set, through the same loop (`zettel-workspace--elisp-load-files'), and
everything after the last load is `zettel-workspace--elisp-hot-load-finish', the
loaded build's: a default one of FILES changed reaches the running editor.
A file that fails to load signals, so the verb fails loudly.  Returns t."
  (let* ((plan (mapcar (lambda (file) (list :file file)) files))
         (symbols (zettel-workspace--elisp-symbols))
         (snapshot (zettel-workspace--elisp-defaults-snapshot symbols))
         (kinds (zettel-workspace--elisp-function-kinds symbols))
         (outcomes (zettel-workspace--elisp-load-files plan)))
    ;; Called BY NAME after the last load, so the definition that runs is
    ;; the one just loaded.
    (zettel-workspace--elisp-hot-load-finish
     (list :outcomes outcomes :defaults-snapshot snapshot :kinds kinds))))

(defun zettel-workspace--elisp-hot-load-finish (result)
  "Finish a hot load whose files are loaded, from RESULT; return t or signal.
A REPLACED BUILD CALLS THIS IN THE NEW ONE, as it calls
`zettel-workspace--elisp-reload-finish': RESULT is ONE plist, and its keys are
only ever added, never removed or renamed, since the caller is the build
before this one:

  :outcomes           `zettel-workspace--elisp-load-files''s answer;
  :defaults-snapshot  `zettel-workspace--elisp-defaults-snapshot' from before
                      the first load;
  :kinds              `zettel-workspace--elisp-function-kinds' from before the
                      first load.

Each file is recorded at INFO, a file that failed at ERROR as well; a
symbol whose kind changed is named at ERROR; the changed defaults are
applied; then a failed file signals, naming each that failed.  None of the
files runs the compiled code of the build any more, so the next push loads."
  (let ((failed nil))
    (dolist (outcome (plist-get result :outcomes))
      (setq zettel-workspace--elisp-loaded-artifacts
            (assoc-delete-all (file-name-base (plist-get outcome :file))
                              zettel-workspace--elisp-loaded-artifacts))
      (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                        "elisp.elisp-build.hot-load file={file}" :file (prin1-to-string (plist-get outcome :file)))
      (pcase-exhaustive (plist-get outcome :outcome)
        ('loaded nil)
        ('failed
         (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                            "elisp.elisp-build.hot-load-failed file={file} error={error}"
                            :file (prin1-to-string (plist-get outcome :file)) :error (plist-get outcome :error))
         (push outcome failed))))
    (zettel-workspace--elisp-report-kind-changes (plist-get result :kinds))
    (zettel-workspace--elisp-defaults-apply (plist-get result :defaults-snapshot))
    (when failed
      (error "zettel: hot load: %d file(s) failed to load: %s"
             (length failed)
             (mapconcat (lambda (outcome)
                          (format "%s: %s" (plist-get outcome :file) (plist-get outcome :message)))
                        (nreverse failed) "; ")))
    t))

;;;; ---- The pushed reload ----

(defvar zettel-workspace--elisp-reload nil
  "The reload under way, a plist, or nil when there is none.
Its keys: `:root' and `:build', what the daemon pushed, `:on-done' the
function to call with its success, and `:own', non-nil when it is of the
build this Emacs already runs, whose compiled code it is after.")

(defvar zettel-workspace--elisp-reloads-waiting nil
  "The pushes that arrived during a reload, oldest first, each (RELOAD . ON-DONE).
They are `zettel-workspace-elisp-reload-handle''s arguments, and are handed to
it again once the reload under way has ended.")

(defconst zettel-workspace--elisp-compile-seconds 120
  "The longest the child may take to compile the modules, in seconds.
A compile of all 89, which only a change to log-site.el, home.el or
elisp-cache.el or another Emacs asks for, took 5 s on a host at load 30, and
up to 42 s on one at load 50 to 120, which the bound allows for (2026-12-23).
One of a changed module took 0.5 s.")

(defconst zettel-workspace--elisp-compile-end-seconds 0.5
  "The longest a child told to end may take to stop its workers and clean up.
It took 20 ms with four workers on a host at load 30 (2026-12-23), and a
compile runs up to eight times slower on a loaded one.")

(defconst zettel-workspace--elisp-read-slice-seconds 0.01
  "How long one slice reads compiled forms before it yields, in seconds.
It ends with the module that crosses it: a slice took 10 to 16 ms, and 34 ms
with a collection in it (2026-12-23).")

(defconst zettel-workspace--elisp-reload-interval 0.02
  "Seconds between the steps of a reload, in which the editor reads input.")

(defun zettel-workspace-elisp-reload-handle (reload &optional on-done)
  "Handle a pushed `DaemonReloadElisp' RELOAD, a plist (:module-root :build).
The daemon may only reload THIS Emacs's checkout: a root naming any other
is REFUSED loudly and nothing is loaded, because it would leave the editor
on one checkout's elisp and the daemon on another's.  Otherwise the reload
is SCHEDULED out of the process filter that delivered the push, and
ON-DONE, when given, is called once it has ended with whether it succeeded,
also when it signalled, so a caller waiting on it (a link awaiting its
redial) is never left waiting.  ONE RELOAD RUNS AT A TIME: a push that
arrives during one waits for its end.  Returns non-nil when the reload was
scheduled or waits.

A REPLACED BUILD CALLS THIS IN THE NEW ONE, for the pushes that waited
\(`zettel-workspace--elisp-reload-end'), so its arguments stay."
  (let* ((pushed (plist-get reload :module-root))
         (build (plist-get reload :build))
         (theirs (zettel-workspace--elisp-normalize-root pushed))
         (ours (zettel-workspace--elisp-normalize-root zettel-workspace--frontend-root)))
    (cond
     ((not (string= theirs ours))
      (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                         "elisp.elisp-build.reload-refused reason=root-mismatch pushed-root={pushed_root} running-root={running_root} build={build}"
                         :pushed_root (prin1-to-string theirs) :running_root (prin1-to-string ours) :build (prin1-to-string build))
      (message "zettel: elisp reload REFUSED -- the deploy is for %s, this Emacs runs %s"
               theirs ours)
      nil)
     (zettel-workspace--elisp-reload
      (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                        "elisp.elisp-build.reload-waits build={build} under-way={under_way}"
                        :build (prin1-to-string build)
                        :under_way (prin1-to-string (plist-get zettel-workspace--elisp-reload :build)))
      (setq zettel-workspace--elisp-reloads-waiting
            (append zettel-workspace--elisp-reloads-waiting (list (cons reload on-done))))
      t)
     (t
      (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                        "elisp.elisp-build.reload-scheduled root={root} build={build}"
                        :root (prin1-to-string ours) :build (prin1-to-string build))
      (zettel-workspace--elisp-reload-start (list :root ours :build build :on-done on-done))
      t))))

(defun zettel-workspace--elisp-reload-start (reload)
  "Make RELOAD the one under way and schedule its first step."
  (setq zettel-workspace--elisp-reload reload)
  (run-at-time 0 nil #'zettel-workspace--elisp-reload-step
               reload #'zettel-workspace--elisp-reload-prepare))

(defun zettel-workspace--elisp-reload-end (reload loaded)
  "End RELOAD, tell its asker it LOADED, and hand on the push that waited.
A reload that is no longer the one under way has ended already.

THE REPLACED BUILD'S CODE RUNS THIS after its last load, so it calls only
what every build has (see \"Loading a build's files\"): the asker's own
function and `zettel-workspace-elisp-reload-handle'."
  (when (eq reload zettel-workspace--elisp-reload)
    (setq zettel-workspace--elisp-reload nil)
    (unwind-protect
        (when (plist-get reload :on-done)
          (funcall (plist-get reload :on-done) loaded))
      (when zettel-workspace--elisp-reloads-waiting
        (let ((next (car zettel-workspace--elisp-reloads-waiting)))
          (setq zettel-workspace--elisp-reloads-waiting (cdr zettel-workspace--elisp-reloads-waiting))
          (zettel-workspace-elisp-reload-handle (car next) (cdr next)))))))

(defun zettel-workspace--elisp-reload-step (reload step &rest args)
  "Call STEP with RELOAD and ARGS, unless RELOAD has ended.
A step that signals ends the reload as failed; the signal still propagates."
  (when (eq reload zettel-workspace--elisp-reload)
    ;; Taken before the step: the last one loads a build that may not have it.
    (let ((end (symbol-function 'zettel-workspace--elisp-reload-end))
          (done nil))
      (unwind-protect
          (progn (apply step reload args)
                 (setq done t))
        (unless done (funcall end reload nil))))))

(defun zettel-workspace--elisp-reload-later (reload step &rest args)
  "Schedule STEP of RELOAD with ARGS, once the editor has read its input."
  (apply #'run-at-time zettel-workspace--elisp-reload-interval nil
         #'zettel-workspace--elisp-reload-step reload step args))

;;;; ---- A reload's compiled modules ----

(defun zettel-workspace--elisp-cached-manifest (root build)
  "Return the cache's whole manifest of BUILD for ROOT, or nil without one.
A manifest that names a module that did not compile is no answer: the child
tries that one again.  A cache that cannot be read is an ERROR, and nil."
  (condition-case err
      (let ((manifest (zettel-elisp-cache-manifest (zettel-elisp-cache-environment root) build)))
        (and (zettel-elisp-cache-complete-p manifest) manifest))
    (error
     (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                        "elisp.elisp-build.cache-unreadable root={root} build={build} error={error}"
                        :root (prin1-to-string root) :build (prin1-to-string build) :error (prin1-to-string err))
     nil)))

(defun zettel-workspace--elisp-reload-prepare (reload)
  "Find RELOAD's compiled modules, or have a child compile them.
A reload of the build this Emacs runs always asks the child: the cache did
not give this Emacs all of it, and the child replaces a damaged file."
  (let ((manifest (and (not (plist-get reload :own))
                       (zettel-workspace--elisp-cached-manifest (plist-get reload :root) (plist-get reload :build)))))
    (if manifest
        (zettel-workspace--elisp-reload-read reload manifest)
      (zettel-workspace--elisp-reload-compile reload))))

(defun zettel-workspace--elisp-reload-compile (reload)
  "Have a child Emacs compile RELOAD's checkout, and go on once it has.
The editor runs meanwhile.  A child still at it after
`zettel-workspace--elisp-compile-seconds' is stopped, which is a failed
compile, as is one that does not start."
  (let* ((root (plist-get reload :root))
         (started (zettel-workspace--now))
         (limit nil)
         ;; A pipe: a terminal would add its own line ends to the answer.
         (process-connection-type nil)
         (process (condition-case err
                      (zettel-workspace--async-command
                       "elisp-compile" root (zettel-elisp-cache-command root)
                       (lambda (ok output)
                         (when limit (cancel-timer limit))
                         (zettel-workspace--elisp-reload-step
                          reload #'zettel-workspace--elisp-reload-compiled started ok output)))
                    ;; An Emacs moved or replaced on disk cannot start another.
                    (error
                     (zettel-workspace--elisp-reload-compiled
                      reload started nil (format "the compile did not start: %s" (error-message-string err)))
                     nil))))
    (when process
      (setq limit (run-at-time zettel-workspace--elisp-compile-seconds nil
                               #'zettel-workspace--elisp-compile-overran process)))))

(defun zettel-workspace--elisp-compile-overran (process)
  "Tell the compile PROCESS, which is past its time, to end; its end reports it.
A TERM, not a kill, so it stops its workers and deletes its files
\(`zettel-elisp-cache--compile').  One that does not end is killed."
  (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                     "elisp.elisp-build.compile-overran bound-seconds={bound_seconds} process={process}"
                     :bound_seconds zettel-workspace--elisp-compile-seconds :process (prin1-to-string process))
  (zettel-workspace--signal-process process 'SIGTERM)
  (run-at-time zettel-workspace--elisp-compile-end-seconds nil
               #'zettel-workspace--elisp-compile-kill process))

(defun zettel-workspace--elisp-compile-kill (process)
  "Kill the compile PROCESS if it is still there after it was told to end."
  (when (process-live-p process)
    (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                       "elisp.elisp-build.compile-killed bound-seconds={bound_seconds} process={process}"
                       :bound_seconds zettel-workspace--elisp-compile-end-seconds :process (prin1-to-string process))
    (delete-process process)))

(defun zettel-workspace--elisp-reload-compiled (reload started ok output)
  "Go on with RELOAD now that the child begun at STARTED has ended.
OK is whether it ended well, and OUTPUT what it printed.  A child that did
not compile the checkout is an ERROR, and the modules load from source,
unless this Emacs has loaded them so already.  What the compiler said is a
WARNING: the merge gate lands no module it says anything about."
  (let ((wall-ms (round (* 1000 (- (zettel-workspace--now) started))))
        (manifest nil))
    (condition-case err
        (progn
          (unless ok (error "The compile ended badly"))
          (let ((answer (zettel-elisp-cache-answer output)))
            (setq manifest (zettel-elisp-cache-read-manifest (plist-get answer :manifest)
                                                             (plist-get answer :build)))
            (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                              "elisp.elisp-build.compiled build={build} compiled={compiled} reused={reused} failed={failed} wall-ms={wall_ms}"
                              :build (prin1-to-string (plist-get answer :build))
                              :compiled (plist-get answer :compiled) :reused (plist-get answer :reused)
                              :failed (plist-get answer :failed) :wall_ms wall-ms))
          (pcase-dolist (`(,module . ,said) (zettel-elisp-cache-said output))
            ;; A module that did not compile is an ERROR of its own, which says why.
            (unless (cl-some (lambda (item) (and (equal module (plist-get item :module)) (plist-get item :error)))
                             manifest)
              (zettel-workspace--warn zettel-workspace--elisp-build-log-scope
                                "elisp.elisp-build.compile-said module={module} build={build} said={said}"
                                :module module :build (prin1-to-string (plist-get reload :build))
                                :said (prin1-to-string said)))))
      (error
       (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                          "elisp.elisp-build.compile-failed build={build} wall-ms={wall_ms} error={error} output={output}"
                          :build (prin1-to-string (plist-get reload :build)) :wall_ms wall-ms
                          :error (prin1-to-string err) :output (prin1-to-string output))
       (message "zettel: the elisp could not be compiled, so it runs from source: %s"
                (error-message-string err))))
    (cond
     (manifest (zettel-workspace--elisp-reload-read reload manifest))
     ((plist-get reload :own) (zettel-workspace--elisp-reload-end reload nil))
     (t (zettel-workspace--elisp-reload-later reload #'zettel-workspace--elisp-reload-commit nil)))))

(defun zettel-workspace--elisp-reload-items (root manifest)
  "Return an item for each module of MANIFEST, ROOT's modules in load order.
A compiled module's has its source hash and :artifact.  Any other has only
its file, and is planned from it as the reload loads
\(`zettel-workspace--elisp-commit-plan').  A module that did not compile is an
ERROR.  loader.el is not read again: it may have changed since the compile."
  (mapcar
   (lambda (compiled)
     (let ((module (plist-get compiled :module))
           (artifact (plist-get compiled :artifact)))
       (when (plist-get compiled :error)
         (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                            "elisp.elisp-build.module-compile-failed module={module} error={error}"
                            :module module :error (prin1-to-string (plist-get compiled :error)))
         (message "zettel: %s.el did not compile, so it runs from source" module))
       (append (list :module module :file (zettel-workspace--elisp-module-file root module))
               (and artifact (list :sha (plist-get compiled :sha) :artifact artifact)))))
   manifest))

(defun zettel-workspace--elisp-items-running-p (items)
  "Return non-nil when this Emacs already runs every module of ITEMS compiled.
The sources are compared too: a module with only a comment changed compiles
to the same code, but the push that brought it may have changed what the
modules read as they load."
  (and items
       (equal (mapcar (lambda (item) (cons (plist-get item :module) (plist-get item :sha))) items)
              zettel-workspace--elisp-module-builds)
       (equal (mapcar (lambda (item) (cons (plist-get item :module) (plist-get item :artifact))) items)
              zettel-workspace--elisp-loaded-artifacts)))

(defun zettel-workspace--elisp-reload-read (reload manifest)
  "Read the compiled modules of MANIFEST for RELOAD, or end it with none to load."
  (let ((items (zettel-workspace--elisp-reload-items (plist-get reload :root) manifest)))
    (if (zettel-workspace--elisp-items-running-p items)
        (progn
          (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                            "elisp.elisp-build.reload-unchanged modules={modules} build={build}"
                            :modules (length items) :build (prin1-to-string (plist-get reload :build)))
          (zettel-workspace--elisp-reload-end
           reload (zettel-workspace--elisp-build-loaded-p (plist-get reload :build)
                                                    (zettel-workspace-elisp-build))))
      (zettel-workspace--elisp-reload-later reload #'zettel-workspace--elisp-reload-read-slice items nil))))

(defun zettel-workspace--elisp-item-read (item)
  "Return ITEM with its compiled :forms and its file's :truename.
Both are read here, before the piece that holds the editor.  An item whose
forms cannot be read is an ERROR, and is returned with only its file, so it
loads from source."
  (if (not (plist-get item :artifact))
      item
    (condition-case err
        (append item (list :forms (zettel-elisp-cache-forms (plist-get item :artifact))
                           :truename (file-truename (plist-get item :file))))
      (error
       (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                          "elisp.elisp-build.artifact-unreadable module={module} artifact={artifact} error={error}"
                          :module (plist-get item :module) :artifact (plist-get item :artifact)
                          :error (prin1-to-string err))
       (list :module (plist-get item :module) :file (plist-get item :file))))))

(defun zettel-workspace--elisp-reload-read-slice (reload pending read)
  "Read the compiled forms of PENDING's items for a slice of RELOAD.
READ is the items read so far, newest first.  Nothing is defined yet."
  (let ((deadline (+ (zettel-workspace--now) zettel-workspace--elisp-read-slice-seconds)))
    (while (progn
             (push (zettel-workspace--elisp-item-read (pop pending)) read)
             (and pending (< (zettel-workspace--now) deadline))))
    (if pending
        (zettel-workspace--elisp-reload-later reload #'zettel-workspace--elisp-reload-read-slice pending read)
      (zettel-workspace--elisp-reload-later reload #'zettel-workspace--elisp-reload-commit (nreverse read)))))

(defun zettel-workspace--elisp-commit-plan (root items)
  "Return the load plan of ITEMS, ROOT's modules, as the loads are about to run.
An item with its compiled :forms stands.  Any other is planned from its
source, hashed here and loaded next, so the hash recorded is of what loads.
nil ITEMS plans every module from its source; nil when that cannot be told."
  (if items
      (mapcar (lambda (item)
                (if (plist-get item :forms)
                    item
                  (car (zettel-workspace--elisp-reload-plan root (list (plist-get item :module))))))
              items)
    (zettel-workspace--elisp-source-plan root)))

(defun zettel-workspace--elisp-plan-wanted-p (reload plan)
  "Return non-nil when PLAN is the very build RELOAD is of.
The checkout can move on while a child compiles it.  Another build than the
pushed one is an ERROR and never loads: its files may be half of one build
and half of the next.  The deploy that moved them pushes its own; files that
moved without a deploy load at the next one, or the next connect.  A reload for
this Emacs's own compiled code just finds nothing to do."
  (let ((wanted (plist-get reload :build))
        (found (zettel-workspace-elisp-build-of
                (cl-loop for item in plan
                         when (plist-get item :sha)
                         collect (cons (plist-get item :module) (plist-get item :sha))))))
    (cond
     ((string= wanted found) t)
     ((plist-get reload :own)
      (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                        "elisp.elisp-build.own-build-gone running={running} found={found}"
                        :running (prin1-to-string wanted) :found (prin1-to-string found))
      nil)
     (t
      (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                         "elisp.elisp-build.reload-moved-on pushed={pushed} found={found} reason={reason}"
                         :pushed (prin1-to-string wanted) :found (prin1-to-string found)
                         :reason "the checkout changed after the push, so nothing of it is loaded")
      nil))))

(defun zettel-workspace--elisp-reload-commit (reload items)
  "Load ITEMS for RELOAD in one piece, and end it.
nil ITEMS loads every module from its source."
  (let* ((end (symbol-function 'zettel-workspace--elisp-reload-end))
         (root (plist-get reload :root))
         (plan (zettel-workspace--elisp-commit-plan root items)))
    (funcall end reload (and plan
                             (zettel-workspace--elisp-plan-wanted-p reload plan)
                             (zettel-workspace--elisp-reload-run root (plist-get reload :build) plan)))))

(defun zettel-workspace-elisp-compile-loaded (root)
  "Have what this Emacs loaded from ROOT's sources compiled, and load that.
Does nothing when every module already runs compiled.  Otherwise it is a
reload of the very build that runs, begun once the editor is idle.  Returns
non-nil when one was scheduled."
  (let ((modules (mapcar #'car zettel-workspace--elisp-module-builds)))
    (if (equal modules (mapcar #'car zettel-workspace--elisp-loaded-artifacts))
        (progn
          (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                            "elisp.elisp-build.runs-compiled modules={modules}" :modules (length modules))
          nil)
      (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                        "elisp.elisp-build.compile-scheduled modules={modules} compiled={compiled}"
                        :modules (length modules) :compiled (length zettel-workspace--elisp-loaded-artifacts))
      (run-with-idle-timer 1 nil #'zettel-workspace--elisp-compile-loaded-begin root)
      t)))

(defun zettel-workspace--elisp-compile-loaded-begin (root)
  "Begin the reload of the build this Emacs runs, for its compiled code.
A reload already under way for ROOT compiles all this one would."
  (unless zettel-workspace--elisp-reload
    (zettel-workspace--elisp-reload-start
     (list :root (zettel-workspace--elisp-normalize-root root) :build (zettel-workspace-elisp-build) :own t))))

;;;; ---- Loading the reload's modules ----

(defun zettel-workspace--elisp-reload-plan (root modules)
  "Return the load plan of MODULES' sources under ROOT, for the shared loop.
One item per module, in order (`zettel-workspace--elisp-load-files'): its file,
its SHA-256, and a :skip of `refused-test' for a `test-' module and of
`absent' for a module whose file is absent.  Reads the files; loads
nothing."
  (mapcar (lambda (module)
            (let* ((file (zettel-workspace--elisp-module-file root module))
                   (test-p (string-prefix-p "test-" module))
                   (sha (and (not test-p) (zettel-workspace--elisp-file-sha256 file))))
              (list :module module :file file :sha sha
                    :skip (cond (test-p 'refused-test)
                                ((null sha) 'absent)))))
          modules))

(defun zettel-workspace--elisp-reload-record-outcomes (outcomes)
  "Record each module's load OUTCOMES, once every module has been tried.
OUTCOMES is `zettel-workspace--elisp-load-files''s answer for a reload's plan.
A loaded module is recorded at the debug rung; a refused, absent or failed
one at ERROR.  Returns (ENTRIES . FAILURES): ENTRIES the (MODULE . SHA256)
of every source found, in order, and FAILURES a list of (MODULE . REASON)."
  (let (entries failures)
    (dolist (outcome outcomes)
      (let ((module (plist-get outcome :module))
            (file (plist-get outcome :file))
            (sha (plist-get outcome :sha)))
        (pcase-exhaustive (plist-get outcome :outcome)
          ('refused-test
           ;; A test file is a batch-only harness; loading one into a live
           ;; Emacs once disarmed its external boundaries and redirected its
           ;; state.  loader.el never names one, so this is a broken loader.
           (push (cons module "a test file is never loaded into a running Emacs") failures)
           (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                              "elisp.elisp-build.reload-test-module-refused module={module} file={file}"
                              :module module :file (prin1-to-string file)))
          ('absent
           (push (cons module "the file is absent") failures)
           (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                              "elisp.elisp-build.reload-module-absent module={module} file={file}"
                              :module module :file (prin1-to-string file)))
          ('loaded
           (push (cons module sha) entries)
           (zettel-workspace--log zettel-workspace--elisp-build-log-scope
                            "elisp.elisp-build.reload-module-loaded module={module} sha256={sha256}"
                            :module module :sha256 sha))
          ('failed
           (push (cons module sha) entries)
           (push (cons module (plist-get outcome :message)) failures)
           (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                              "elisp.elisp-build.reload-module-failed module={module} file={file} error={error}"
                              :module module :file (prin1-to-string file) :error (plist-get outcome :error))))))
    (cons (nreverse entries) (nreverse failures))))

(defconst zettel-workspace--elisp-slowest-count 3
  "How many modules a reload's record names as the slowest to load.")

(defun zettel-workspace--elisp-load-times (outcomes)
  "Return (TOTAL-MS . SLOWEST) of OUTCOMES, what the modules' loads took.
SLOWEST is a text MODULE=MS,..., the slowest first.  An outcome of a build
from before loads were timed has no :seconds and counts as none."
  (let* ((timed (seq-filter (lambda (outcome) (plist-get outcome :seconds)) outcomes))
         (ms (lambda (outcome) (* 1000 (plist-get outcome :seconds))))
         (sorted (sort (copy-sequence timed) (lambda (a b) (> (funcall ms a) (funcall ms b))))))
    (cons (round (apply #'+ (mapcar ms timed)))
          (mapconcat (lambda (outcome) (format "%s=%.1f" (plist-get outcome :module) (funcall ms outcome)))
                     (seq-take sorted zettel-workspace--elisp-slowest-count) ","))))

(defun zettel-workspace--elisp-reload-report-heartbeat (result)
  "Log the heartbeat assertion RESULT of a reload; a failed timer is an ERROR."
  (let ((rearmed (plist-get result :rearmed))
        (failed (plist-get result :failed)))
    (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                      "elisp.elisp-build.reload-heartbeat armed={armed} rearmed={rearmed} failed={failed} unavailable={unavailable}"
                      :armed (length (plist-get result :armed)) :rearmed (length rearmed)
                      :failed (length failed) :unavailable (length (plist-get result :unavailable)))
    (when rearmed
      (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                        "elisp.elisp-build.reload-heartbeat-rearmed keys={keys}" :keys (prin1-to-string rearmed)))
    (when failed
      (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                         "elisp.elisp-build.reload-heartbeat-failed keys={keys}" :keys (prin1-to-string failed))
      (message "zettel: elisp reload left required timers unarmed: %s"
               (mapconcat (lambda (key) (format "%s" key)) failed ", ")))))

;;;; ---- A reload's retired definitions ----

(defun zettel-workspace--elisp-defined-functions ()
  "Return a table of every Zettel function a loaded file defines.
One pass of `load-history', by `symbol-file''s rule for a `defun': asking
`symbol-file' of each of 4,800 functions reads the whole history each time,
which took 0.29 s in a batch Emacs and 0.3 to 0.5 s in the editor
\(2026-12-23)."
  (let ((defined (make-hash-table :test #'eq :size 8192)))
    (dolist (entry load-history)
      (when (car entry)
        (dolist (item (cdr entry))
          (when (and (eq (car-safe item) 'defun) (symbolp (cdr item))
                     (string-prefix-p "zettel" (symbol-name (cdr item))))
            (puthash (cdr item) t defined)))))
    defined))

(defun zettel-workspace--elisp-undefined-functions ()
  "Return every Zettel function no loaded file defines, in name order.
An interned symbol named with the `zettel' prefix, `fboundp', whose
`symbol-file' as a `defun' is nil: the load that last read its file no
longer defined it.  An autoload answers its file, so it is never listed.
Reads only; nothing is changed."
  (let ((defined (zettel-workspace--elisp-defined-functions))
        (found nil))
    (dolist (symbol (zettel-workspace--elisp-symbols))
      (when (and (fboundp symbol)
                 (not (gethash symbol defined))
                 (not (autoloadp (symbol-function symbol))))
        (push symbol found)))
    (sort found #'string<)))

(defun zettel-workspace--elisp-retire-undefined ()
  "Retire every Zettel function no loaded file defines.
Each function `zettel-workspace--elisp-undefined-functions' answers is removed
from the GLOBAL value of every variable whose default value is a list
holding it (`remove-hook', run from a temporary buffer so no buffer-local
value is the one changed) and from the watchers of every variable
\(`remove-variable-watcher'), every timer of `timer-list' and
`timer-idle-list' whose function is the symbol itself is cancelled, and
the symbol is unbound (`fmakunbound').  Buffer-local hook values, and a
timer or hook whose function is a closure calling the symbol, are out of
scope: neither names the symbol where this can see it.

Returns (:functions SYMBOLS :hooks ((VARIABLE . SYMBOL) ...) :watchers
\((VARIABLE . SYMBOL) ...) :timers SYMBOLS): the functions retired, each hook
entry and each watcher cleared, and the function of each timer cancelled,
one per timer."
  (let ((retired (zettel-workspace--elisp-undefined-functions))
        (hooks nil)
        (watchers nil)
        (timers nil))
    (when retired
      (with-temp-buffer
        (mapatoms (lambda (variable)
                    (dolist (watcher (get-variable-watchers variable))
                      (when (memq watcher retired)
                        (remove-variable-watcher variable watcher)
                        (push (cons variable watcher) watchers)))
                    (when (default-boundp variable)
                      (let ((value (default-value variable)))
                        (when (proper-list-p value)
                          (dolist (symbol retired)
                            (when (memq symbol value)
                              (remove-hook variable symbol)
                              (push (cons variable symbol) hooks)))))))))
      (dolist (timer (append timer-list timer-idle-list))
        (when (memq (timer--function timer) retired)
          (push (timer--function timer) timers)
          (cancel-timer timer)))
      (mapc #'fmakunbound retired))
    (list :functions retired
          :hooks (sort hooks (lambda (a b) (string< (car a) (car b))))
          :watchers (sort watchers (lambda (a b) (string< (car a) (car b))))
          :timers (nreverse timers))))

(defun zettel-workspace--elisp-reload-report-retired (result)
  "Record the retirement RESULT of a reload: INFO when it retired anything.
A retirement that found nothing to retire is the quiet outcome, recorded
at the debug rung."
  (let ((functions (plist-get result :functions)))
    (if functions
        (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                          "elisp.elisp-build.retired count={count} functions={functions} hooks={hooks} watchers={watchers} timers={timers}"
                          :count (length functions) :functions (prin1-to-string functions) :hooks (prin1-to-string (plist-get result :hooks)) :watchers (prin1-to-string (plist-get result :watchers)) :timers (prin1-to-string (plist-get result :timers)))
      (zettel-workspace--log zettel-workspace--elisp-build-log-scope
                       "elisp.elisp-build.retired-none reason={reason}"
                       :reason "every Zettel function is defined by a loaded file"))))

(defvar zettel-workspace--elisp-dropped-modules nil
  "The modules this Emacs once loaded that its build does not have, by name.
They wait here for a reload in which every module loads, which forgets them
\(`zettel-workspace--elisp-forget-dropped-modules').")

(defun zettel-workspace--elisp-note-dropped-modules (before after)
  "Add each module of BEFORE to the dropped ones, less every module of AFTER.
Both are (MODULE . SHA256) lists, what ran before a reload and after it."
  (setq zettel-workspace--elisp-dropped-modules
        (seq-remove (lambda (module) (assoc module after))
                    (seq-uniq (append zettel-workspace--elisp-dropped-modules (mapcar #'car before))))))

(defun zettel-workspace--elisp-forget-dropped-modules (root)
  "Forget the loads of ROOT's dropped modules; return their names.
loader.el no longer names such a module, so nothing loads it again, and its
`load-history' entry would keep every function it defined from being
retired."
  (let ((dropped zettel-workspace--elisp-dropped-modules))
    (dolist (module dropped)
      (setq load-history (assoc-delete-all (zettel-workspace--elisp-module-file root module) load-history)))
    (setq zettel-workspace--elisp-dropped-modules nil)
    (when dropped
      (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                        "elisp.elisp-build.modules-dropped modules={modules}" :modules (prin1-to-string dropped)))
    dropped))

;;;; ---- A Lisp directory that moved ----

(defvar zettel-workspace--elisp-lisp-dir
  (file-name-directory (or load-file-name buffer-file-name
                           (bound-and-true-p byte-compile-current-file)
                           default-directory))
  "The directory the modules this Emacs runs were loaded from.
A landing may move it, and the layout names where.  A reload keeps the value,
so it can tell what stood there before.")

(defun zettel-workspace--elisp-same-dir-p (a b)
  "Return non-nil when A and B name one directory, either of them gone or not."
  (string= (file-name-as-directory (expand-file-name a))
           (file-name-as-directory (expand-file-name b))))

(defun zettel-workspace--elisp-path-lisp-dir (root)
  "Put ROOT's Lisp directory where the earlier one stood on `load-path'.
Done before a reload's loads, so a module they require is found where it is."
  (let ((dir (zettel-checkout-source "elisp" root))
        (previous zettel-workspace--elisp-lisp-dir))
    (unless (zettel-workspace--elisp-same-dir-p dir previous)
      (setq load-path
            (mapcar (lambda (entry)
                      (if (and entry (zettel-workspace--elisp-same-dir-p entry previous))
                          (file-name-as-directory dir)
                        entry))
                    load-path))
      (add-to-list 'load-path (file-name-as-directory dir))
      (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                        "elisp.elisp-build.lisp-dir-moved from={from} to={to}"
                        :from previous :to dir))))

(defun zettel-workspace--elisp-follow-lisp-dir (root)
  "Move `load-history' off the Lisp directory ROOT's layout no longer names.
Run after a reload in which every module loaded.  An entry of a file the
reload loaded from the new directory is dropped, as is one of a file that is
not there, so what only it defined is retired.  An entry of a file that
moved and was not loaded again (zettel.el) is renamed, so what it defined
stays."
  (let ((dir (file-name-as-directory (zettel-checkout-source "elisp" root)))
        (previous zettel-workspace--elisp-lisp-dir))
    (unless (zettel-workspace--elisp-same-dir-p dir previous)
      (setq load-history
            (delq nil
                  (mapcar
                   (lambda (entry)
                     (let ((file (car entry)))
                       (if (not (and file (zettel-workspace--elisp-same-dir-p (file-name-directory file) previous)))
                           entry
                         (let ((moved (concat dir (file-name-nondirectory file))))
                           (and (not (assoc moved load-history))
                                (file-exists-p moved)
                                (cons moved (cdr entry)))))))
                   load-history)))
      (zettel-workspace--elisp-follow-config-file previous dir)
      (setq zettel-workspace--elisp-lisp-dir dir))))

(defvar zettel-workspace--config-file)
(defvar zettel-workspace--version)
(defvar zettel-workspace--version-computed)

(defun zettel-workspace--elisp-follow-config-file (previous dir)
  "Point `zettel-workspace--config-file' into DIR when it stood in PREVIOUS.
A reload never loads loader.el again, so its path would stay in a
directory that is gone, and the version git reads beside it would be
unknown.  A version already asked for is asked again."
  (when (and zettel-workspace--config-file
             (zettel-workspace--elisp-same-dir-p
              (file-name-directory zettel-workspace--config-file) previous))
    (setq zettel-workspace--config-file
          (concat dir (file-name-nondirectory zettel-workspace--config-file))
          zettel-workspace--version nil
          zettel-workspace--version-computed nil)))

(defun zettel-workspace--elisp-cancel-unarmed-timers (before)
  "Cancel each repeating keyed timer of BEFORE that the loads did not arm again.
BEFORE is a copy of `zettel-workspace--keyed-timers' from before the first
load.  An owner arms its repeating timers as it loads, which replaces the
timer under the key, so one still held is a job the new build does not have,
or has under another key and would run twice.  A one-shot timer ends by
itself.  Returns the keys cancelled."
  (let ((stale (cl-loop for (key . timer) in before
                        when (and (timerp timer) (timer--repeat-delay timer)
                                  (eq timer (cdr (assq key zettel-workspace--keyed-timers))))
                        collect key)))
    (mapc #'zettel-workspace--cancel-timer-key stale)
    (when stale
      (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                        "elisp.elisp-build.timers-dropped keys={keys}" :keys (prin1-to-string stale)))
    stale))

(defun zettel-workspace--elisp-source-plan (root)
  "Return the plan that loads every module of ROOT from its source, or nil.
nil when loader.el cannot be read or names no module, which is an ERROR."
  (let ((config (zettel-workspace--elisp-loader-file root))
        (modules nil))
    (condition-case err
        (progn
          (setq modules (zettel-workspace--elisp-config-modules config))
          (unless modules
            (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                               "elisp.elisp-build.reload-config-names-no-module config={config}"
                               :config (prin1-to-string config))
            (message "zettel: elisp reload FAILED -- %s names no module" config)))
      (error
       (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                          "elisp.elisp-build.reload-config-unreadable config={config} error={error}"
                          :config (prin1-to-string config) :error (prin1-to-string err))
       (message "zettel: elisp reload FAILED -- %s could not be read: %s"
                config (error-message-string err))))
    (zettel-workspace--elisp-reload-plan root modules)))

(defun zettel-workspace--elisp-reload-run (root build &optional items uncompiled)
  "Load the modules of ROOT, which the daemon built as BUILD, in one piece.
THE ONE FUNCTION THAT HOLDS THE EDITOR for a reload.  ITEMS is the plan, the
compiled forms already read; without it every module loads from its source.
UNCOMPILED non-nil says no compile was tried, so what loads from source is
compiled afterwards.  Every module is loaded, then the heartbeat assertion
runs.  When every module loaded, the functions the new build no longer
defines are retired \=(`zettel-workspace--elisp-retire-undefined'); a failed
module skips that, at INFO.  The recorded module builds are those just
loaded, so the next WatchDaemon reports the new build; one that differs from
BUILD means the files moved between the deploy and the load, and is an
ERROR.  Returns non-nil when every module loaded and the loaded build is
BUILD, nil otherwise; every failure is already recorded at ERROR.

Everything after the last load is `zettel-workspace--elisp-reload-finish',
called by name, so it is the code of the build just loaded."
  (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                    "elisp.elisp-build.reload-begin root={root} build={build} compiled={compiled}"
                    :root (prin1-to-string root) :build (prin1-to-string build)
                    :compiled (seq-count (lambda (item) (plist-get item :forms)) items))
  (let* ((started (zettel-workspace--now))
         (plan (or items (zettel-workspace--elisp-source-plan root))))
    (when plan
      (zettel-workspace--elisp-path-lisp-dir root)
      ;; FROM HERE TO THE LAST LOAD NOTHING OF ZETTEL'S IS CALLED BY NAME
      ;; (see "Loading a build's files"): what the finish needs from before
      ;; the loads is taken now, and the finish is called by name after
      ;; them, so it is the build just loaded.
      (let* ((symbols (zettel-workspace--elisp-symbols))
             (snapshot (zettel-workspace--elisp-defaults-snapshot symbols))
             (kinds (zettel-workspace--elisp-function-kinds symbols))
             (timers (copy-alist zettel-workspace--keyed-timers))
             (outcomes (zettel-workspace--elisp-load-files plan)))
        (zettel-workspace--elisp-reload-finish
         (list :root root :build build :outcomes outcomes :keyed-timers timers
               :defaults-snapshot snapshot :started started :kinds kinds
               :compile-tried (not uncompiled)))))))

(defun zettel-workspace--elisp-build-loaded-p (build loaded)
  "Return non-nil when LOADED, the elisp build that runs, is the pushed BUILD.
Another is an ERROR."
  (or (string= loaded build)
      (progn
        (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                           "elisp.elisp-build.reload-build-mismatch pushed={pushed} loaded={loaded} reason={reason}"
                           :pushed (prin1-to-string build) :loaded (prin1-to-string loaded)
                           :reason "the files changed between the deploy and the load")
        nil)))

(defun zettel-workspace--elisp-reload-finish (result)
  "Finish a reload whose modules are loaded, from RESULT; return its success.
THE ONE FUNCTION A REPLACED BUILD CALLS IN THE NEW ONE.  The replaced
build's `zettel-workspace--elisp-reload-run' calls it by name after the last
load, so the definition that runs is the one just loaded, and it is
handed what was taken before the first load.  So RESULT is ONE plist,
and its keys are only ever ADDED, never removed or renamed: the caller is
always the build before this one.  Its keys:

  :root               the module root the modules were loaded from;
  :build              the build the daemon pushed;
  :outcomes           `zettel-workspace--elisp-load-files''s answer for the
                      reload's plan, one per module loader.el names;
  :defaults-snapshot  `zettel-workspace--elisp-defaults-snapshot' from before
                      the first load;
  :started            `zettel-workspace--now' as the piece that loads began;
  :kinds              `zettel-workspace--elisp-function-kinds' from before the
                      first load;
  :compile-tried      non-nil when the modules that loaded from source were
                      tried by the compile already;
  :keyed-timers       `zettel-workspace--keyed-timers' copied before the first
                      load.

Records each module's outcome, names every symbol whose kind changed,
applies the changed defaults, when every module loaded forgets the modules
and the timers the new build dropped, records the module builds and which run
compiled, runs the heartbeat assertion, reports the failures, retires what
the new build no longer defines (or records why not), compares the loaded
build with the pushed one, reports the reload's span, has the modules
that loaded from source compiled unless that was tried, and asks for the tab
bar to be drawn anew, since a module that changed may hold only a function
the bar is drawn with.
Returns non-nil when every module loaded and the loaded build is the
pushed one, nil otherwise; every failure is already recorded at ERROR."
  (let* ((root (plist-get result :root))
         (build (plist-get result :build))
         (outcomes (plist-get result :outcomes))
         (recorded (zettel-workspace--elisp-reload-record-outcomes outcomes))
         (entries (car recorded))
         (failures (cdr recorded)))
    (zettel-workspace--elisp-report-kind-changes (plist-get result :kinds))
    (zettel-workspace--elisp-defaults-apply (plist-get result :defaults-snapshot))
    (zettel-workspace--elisp-note-dropped-modules zettel-workspace--elisp-module-builds entries)
    (unless failures
      (zettel-workspace--elisp-follow-lisp-dir root)
      (zettel-workspace--elisp-forget-dropped-modules root)
      (zettel-workspace--elisp-cancel-unarmed-timers (plist-get result :keyed-timers)))
    (setq zettel-workspace--elisp-module-builds entries
          zettel-workspace--elisp-loaded-artifacts
          (cl-loop for outcome in outcomes
                   when (and (plist-get outcome :artifact) (eq 'loaded (plist-get outcome :outcome)))
                   collect (cons (plist-get outcome :module) (plist-get outcome :artifact))))
    (zettel-workspace--elisp-reload-report-heartbeat (zettel-workspace--assert-heartbeat-armed))
    (when failures
      (zettel-workspace--error zettel-workspace--elisp-build-log-scope
                         "elisp.elisp-build.reload-module-failures count={count} failures={failures}"
                         :count (length failures) :failures (prin1-to-string failures))
      (message "zettel: elisp reload: %d module(s) failed to load: %s"
               (length failures)
               (mapconcat #'car failures ", ")))
    ;; A module that failed to load still needs the functions its last
    ;; good load defined, which its new `load-history' entry may not name.
    (if failures
        (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                          "elisp.elisp-build.retire-skipped failed={failed} reason={reason}"
                          :failed (length failures) :reason "a module failed to load, so its functions may still be needed")
      (zettel-workspace--elisp-reload-report-retired (zettel-workspace--elisp-retire-undefined)))
    (let* ((loaded-build (zettel-workspace-elisp-build-of entries))
           (pushed-p (zettel-workspace--elisp-build-loaded-p build loaded-build))
           ;; THE EDITOR RAN NOTHING ELSE from the start to here, so this span
           ;; is how long the reload held the person up (`elisp_reload'); nil
           ;; when the clock was set back meanwhile.
           (held (zettel-workspace-latency-report-editor-since
                  :elisp-reload (plist-get result :started)))
           (loads (zettel-workspace--elisp-load-times outcomes)))
      (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                        "elisp.elisp-build.reload-complete modules={modules} recorded={recorded} compiled={compiled} failed={failed} build={build} held-ms={held_ms} loads-ms={loads_ms} slowest={slowest}"
                        :modules (length outcomes) :recorded (length entries)
                        :compiled (length zettel-workspace--elisp-loaded-artifacts) :failed (length failures)
                        :build (prin1-to-string loaded-build) :held_ms (and held (round (* 1000 held)))
                        :loads_ms (car loads) :slowest (cdr loads))
      (unless (plist-get result :compile-tried)
        (zettel-workspace-elisp-compile-loaded root))
      (zettel-workspace--ws-redraw-tab-bar)
      (and (null failures) pushed-p))))

(defun zettel-workspace-elisp-reload-if-stale (root)
  "Hot-load the module set from ROOT when this Emacs runs older elisp.
The hard bounce asks this BEFORE it stops anything: the outgoing Emacs
witnesses the stand-down with whatever elisp it had loaded, so an elisp fix
merged since its last load would otherwise not be in force for the very
stand-down it fixes.  The caller waits for the answer, so what the cache
lacks loads from source here, and a reload under way ends with this one's
success.  Returns a string the caller prints:

  \"current\"     the loaded elisp is ROOT='s already; nothing loaded;
  \"reloaded\"    the module set was hot-loaded
(`zettel-workspace--elisp-reload-run'),
                after a record that the loaded elisp was stale;
  \"failed\"      the hot load recorded a failure at ERROR;
  \"other-root\"  this Emacs runs another checkout='s elisp, which is not
                ROOT='s to replace; nothing loaded."
  (let ((theirs (zettel-workspace--elisp-normalize-root root))
        (ours (zettel-workspace--elisp-normalize-root zettel-workspace--frontend-root)))
    (if (not (string= theirs ours))
        (progn
          (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                            "elisp.elisp-build.reload-if-stale outcome=other-root asked-root={asked_root} running-root={running_root}"
                            :asked_root (prin1-to-string theirs) :running_root (prin1-to-string ours))
          "other-root")
      (let* ((modules (zettel-workspace--elisp-config-modules (zettel-workspace--elisp-loader-file ours)))
             (fresh (zettel-workspace-elisp-build-of (zettel-workspace-elisp-build-entries ours modules))))
        (cond
         ((string= fresh (zettel-workspace-elisp-build))
          (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                            "elisp.elisp-build.reload-if-stale outcome=current build={build}" :build (prin1-to-string fresh))
          "current")
         (t
          (zettel-workspace--info zettel-workspace--elisp-build-log-scope
                            "elisp.elisp-build.reload-if-stale outcome=stale running={running} fresh={fresh}"
                            :running (prin1-to-string (zettel-workspace-elisp-build)) :fresh (prin1-to-string fresh))
          ;; AFTER THE RELOAD NOTHING OF ZETTEL'S IS CALLED BY NAME HERE:
          ;; this is the replaced build's code (see "Loading a build's
          ;; files"), and the loaded build's finish already recorded how
          ;; the reload ended.
          (let* ((end (symbol-function 'zettel-workspace--elisp-reload-end))
                 (manifest (zettel-workspace--elisp-cached-manifest ours fresh))
                 (items (and manifest
                             (zettel-workspace--elisp-commit-plan
                              ours (mapcar #'zettel-workspace--elisp-item-read
                                           (zettel-workspace--elisp-reload-items ours manifest)))))
                 (loaded (zettel-workspace--elisp-reload-run ours fresh items t)))
            (when zettel-workspace--elisp-reload
              (funcall end zettel-workspace--elisp-reload loaded))
            (if loaded "reloaded" "failed"))))))))

(provide 'elisp-build)

;;; elisp-build.el ends here
