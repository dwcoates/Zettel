;;; elisp-cache.el --- the compiled modules, kept by the hash of what made them -*- lexical-binding: t; -*-

;;; Commentary:

;; THE LIVE EDITOR NEVER COMPILES.  A child Emacs compiles the modules
;; (`zettel-elisp-cache-batch'), and the editor only reads what it made: at
;; startup (loader.el) and on a deploy's reload (elisp-build.el).  The child
;; is the editor's own, not a step of the deploy's build, because compiled
;; code belongs to one build of Emacs and only the editor knows which Emacs
;; it is.
;;
;; A STALE COMPILED FILE CANNOT BE LOADED, by construction:
;;
;;   artifacts/HASH  the compiled bytes, under the SHA-256 of those bytes.
;;                   Reading one checks it, so a damaged file is an error.
;;   keys/KEY        the hash of the artifact KEY makes.  KEY is the hash of
;;                   everything the compile can read: this Emacs's build, this
;;                   file, the module's source, the source of every Zettel
;;                   file it requires, directly or not, and the macros of other
;;                   files that those sources name.
;;   builds/ID       one build's manifest, ID the hash of this Emacs's build,
;;                   this file and the elisp build (the hash of all the
;;                   sources): each module's source hash and its artifact.
;;                   It names the Emacs it is for, and another refuses it.
;;
;; THE KEY MISSES NOTHING, because each module is compiled in a process of its
;; own that can see nothing else: `emacs -Q', and a directory holding only the
;; files the key covers, written from the very bytes that were hashed.  A
;; module that needs a file it does not require does not find it there, so its
;; compile never depends on a file its key leaves out.
;;
;; A MACRO THE COMPILE CANNOT SEE FAILS IT.  The compiler takes a macro it does
;; not know for a function, and says nothing when a `declare-function' names it.
;; Five modules called core.el's quit guard that way: compiled, the call ran
;; its body unguarded and then signaled `invalid-function' (2026-12-24).  So
;; each worker is told every macro of the checkout that its sources name and no
;; file it sees defines (`zettel-elisp-cache--foreign-macros'), and expanding
;; one is an error.  The module is then loaded from source, where the macro
;; stands, and `tools/lint/byte-compile.sh' fails.  A package's macro is known to no
;; list: no module may need one to compile (magit.el says what it does
;; instead).
;;
;; COMPILED CODE IS APPLIED UNDER ITS SOURCE'S NAME.  `zettel-elisp-cache-apply'
;; evaluates the forms with `load-file-name' the `.el' file and records them in
;; `load-history' under it, so `symbol-file', a module that finds a file beside
;; itself, and a later load of the source all see what a load from source
;; leaves.  Reading the forms changes nothing in the editor, so it can be done
;; ahead and in slices; applying them is the short part.
;;
;; THIS FILE LOGS NOTHING: loader.el uses it before there is a log, and the
;; child has none.  It answers data and signals errors, and the callers in the
;; editor record both.

;;; Code:

(require 'cl-lib)
(require 'home)
;; BY ITS SIBLING'S PATH: the compile child loads this file alone, with no load
;; path, whichever build of Emacs started it.
(eval-and-compile
  (unless (featurep 'checkout-layout)
    (load (expand-file-name "checkout-layout.el"
                            (file-name-directory (or load-file-name buffer-file-name
                                                     (bound-and-true-p byte-compile-current-file))))
          nil 'nomessage t)))

(defvar zettel-workspace--elisp-loaded-artifacts nil
  "The compiled modules this Emacs runs, as ((MODULE . ARTIFACT) ...).
In load order.  A module loaded from source, at first or since, is not in
it.  loader.el writes it at startup, and elisp-build.el on a reload.")

(defvar byte-compile-dest-file-function)
(defvar byte-compile-dynamic-docstrings)
(defvar inhibit-automatic-native-compilation)
(defvar comp-abi-hash)
(declare-function byte-compile-file "bytecomp" (filename &optional load))

;;;; ---- The build of a set of sources ----

(defun zettel-workspace-elisp-build-of (entries)
  "Return the elisp build of ENTRIES, a list of (MODULE . SHA256) in load order.
The lowercase hex SHA-256 of the concatenated lines `MODULE\\tSHA256\\n'.
PURE: no file is read here, so the one algorithm is testable against the
cross-language vector on its own."
  (secure-hash
   'sha256
   (encode-coding-string
    (mapconcat (lambda (entry) (format "%s\t%s\n" (car entry) (cdr entry)))
               entries "")
    'utf-8)))

(defun zettel-workspace--elisp-module-file (root module)
  "Return the absolute path of MODULE's source, MODULE.el in ROOT's Lisp directory.
Always the `.el' source, even where a `.elc' exists: the build is the
content hash of the source, which is what the daemon hashes too."
  (expand-file-name (concat module ".el") (zettel-checkout-source "elisp" root)))

(defun zettel-elisp-cache--file-bytes (file)
  "Return FILE's bytes as a unibyte string, read with no decoding."
  (with-temp-buffer
    (set-buffer-multibyte nil)
    (insert-file-contents-literally file)
    (buffer-string)))

(defun zettel-workspace--elisp-file-sha256 (file)
  "Return the lowercase hex SHA-256 of FILE's bytes, or nil when FILE is absent.
The file is read LITERALLY, so the digest is of the bytes on disk, which is
what the daemon's Go side hashes from the checkout."
  (when (file-exists-p file)
    (secure-hash 'sha256 (zettel-elisp-cache--file-bytes file))))

(defun zettel-workspace-elisp-build-entries (root modules)
  "Return the (MODULE . SHA256) entries of MODULES' sources under ROOT, in order.
A module whose source is absent contributes no entry, as the
contract says."
  (delq nil
        (mapcar (lambda (module)
                  (let ((sha (zettel-workspace--elisp-file-sha256
                              (zettel-workspace--elisp-module-file root module))))
                    (and sha (cons module sha))))
                modules)))

(defconst zettel-workspace--elisp-config-module-regexp
  "^(zettel-workspace--load-module \"\\([^\"]*\\)\")"
  "A TOP-LEVEL `zettel-workspace--load-module' form in loader.el, capturing its
name.
Anchored at the line start, so the macro's own definition and any commented
or nested mention is not a module.  The daemon reads the same lines.")

(defun zettel-workspace--elisp-loader-file (root)
  "Return the file under ROOT that lists the modules, in load order.
That is loader.el in ROOT's Lisp directory."
  (zettel-workspace--elisp-module-file root "loader"))

(defun zettel-workspace--elisp-config-modules (config-file)
  "Return the modules CONFIG-FILE loads, in its `zettel-workspace--load-module'
order."
  (with-temp-buffer
    (insert-file-contents config-file)
    (goto-char (point-min))
    (let (modules)
      (while (re-search-forward zettel-workspace--elisp-config-module-regexp nil t)
        (push (match-string-no-properties 1) modules))
      (nreverse modules))))

;;;; ---- Where the cache stands ----

(defconst zettel-elisp-cache--retention-seconds
  (let ((day (* 24 60 60)))
    `((builds . ,(* 14 day)) (keys . ,(* 14 day)) (artifacts . ,(* 15 day)) (stages . ,day)))
  "Seconds each kind of file is kept after it was last written or used.
A manifest goes a day before the artifacts it names, which are always marked
used before it is, so no manifest outlives its artifacts.  A stage is one
compile's own directory, which that compile deletes unless it is killed.")

(defun zettel-elisp-cache-file (kind name)
  "Return the path of NAME among the cache's KIND files.
KIND is `artifacts', `keys', `builds' or `stages'."
  (zettel-home (format "elisp-cache/%s/%s" kind name)))

(defun zettel-elisp-cache--write (file bytes)
  "Write the unibyte string BYTES to FILE, whole or not at all.
The bytes go to a name of this process's own beside FILE and are renamed
over it, so no reader ever sees part of a file."
  (make-directory (file-name-directory file) t)
  (let ((temp (make-temp-file (concat file ".writing-")))
        (coding-system-for-write 'no-conversion))
    (unwind-protect
        (progn
          (write-region bytes nil temp nil 'silent)
          (rename-file temp file t))
      (when (file-exists-p temp) (delete-file temp)))))

(defun zettel-elisp-cache-emacs ()
  "Return a string that names this very build of Emacs, and no other.
Its version, configuration, revision and build time, and the size and time
of the image it starts from.  A child of a newer build compares its answer
with the running editor's, so what the string holds only changes for a
reason: a difference costs one load from source."
  (let* ((dump (cdr (assq 'dump-file-name (pdumper-stats))))
         (image (file-truename (or dump (expand-file-name invocation-name invocation-directory))))
         (attributes (or (file-attributes image)
                         (error "Zettel elisp cache: Emacs's own image %s cannot be read" image))))
    (prin1-to-string
     (list emacs-version system-configuration system-configuration-options
           emacs-repository-version (and emacs-build-time (format-time-string "%s.%N" emacs-build-time))
           (bound-and-true-p comp-abi-hash)
           (file-attribute-size attributes)
           (format-time-string "%s.%N" (file-attribute-modification-time attributes))))))

(defun zettel-elisp-cache-environment (root)
  "Return the hash of what a compile depends on besides Zettel's modules.
That is this build of Emacs and ROOT's own elisp-cache.el, which holds how a
module is compiled.  Signals when ROOT has none."
  (secure-hash
   'sha256
   (concat (zettel-elisp-cache-emacs) "\n"
           (or (zettel-workspace--elisp-file-sha256
                (zettel-workspace--elisp-module-file root "elisp-cache"))
               (error "Zettel elisp cache: %s has no elisp-cache.el, so nothing there says how to compile it"
                      root)))))

;;;; ---- What a module's compile can see ----

(defconst zettel-elisp-cache--require-regexp
  "(require[ \t\n]+'\\([^][ \t\n()'\";]+\\)"
  "A `require' form anywhere in a source, capturing the feature it names.")

(defun zettel-elisp-cache--sources (root)
  "Return a table of ROOT's Lisp sources, NAME to (BYTES . SHA256).
Every `NAME.el' of its Lisp directory but the test files.  Each is read
ONCE: what is hashed here is what is compiled, whatever is written to the
checkout meanwhile."
  (let ((sources (make-hash-table :test #'equal)))
    (dolist (file (directory-files (zettel-checkout-source "elisp" root) t "\\`[^.].*\\.el\\'"))
      (let ((name (file-name-base file)))
        (unless (string-prefix-p "test-" name)
          (let ((bytes (zettel-elisp-cache--file-bytes file)))
            (puthash name (cons bytes (secure-hash 'sha256 bytes)) sources)))))
    sources))

(defun zettel-elisp-cache--closure (name sources)
  "Return NAME and every file of SOURCES it requires, directly or not, sorted.
A `require' counts wherever it stands in the source, so the answer may hold
a file the compile never reads, never the reverse."
  (let ((pending (list name)) (closure nil))
    (while pending
      (let ((next (pop pending)))
        (unless (member next closure)
          (push next closure)
          (let ((bytes (car (gethash next sources))) (start 0))
            (while (string-match zettel-elisp-cache--require-regexp bytes start)
              (setq start (match-end 0))
              (let ((feature (match-string 1 bytes)))
                (when (gethash feature sources) (push feature pending))))))))
    (sort closure #'string<)))

(defconst zettel-elisp-cache--macro-regexp
  "([ \t\n]*\\(?:\\(?:cl-\\)?defmacro\\|zettel-workspace-log-site--define-rung\\)[ \t\n]+\\([^][ \t\n()'\";`,]+\\)"
  "A form that defines a macro, wherever it stands, capturing the macro's name.
It names every way a source of Zettel's defines one: a rule test holds each
macro the loaded modules define to it.")

(defun zettel-elisp-cache--macros (sources)
  "Return every macro SOURCES define, as sorted (MACRO . FILE) pairs of names."
  (let ((case-fold-search nil) (macros nil))
    (maphash (lambda (file source)
               (let ((start 0))
                 (while (string-match zettel-elisp-cache--macro-regexp (car source) start)
                   (setq start (match-end 0))
                   (cl-pushnew (cons (match-string 1 (car source)) file) macros :test #'equal))))
             sources)
    (sort macros (lambda (a b) (string< (concat (car a) "\t" (cdr a)) (concat (car b) "\t" (cdr b)))))))

(defun zettel-elisp-cache--names-p (bytes name)
  "Return non-nil when the source BYTES hold NAME as a whole symbol's name.
In a comment or a docstring too, so this may be true of a name the source
never uses, never false of one it does."
  (let ((inside "[^][ \t\n()'\"`,;#.]") (start 0) (found nil))
    (while (and (not found) (setq start (string-search name bytes start)))
      (let ((end (+ start (length name))))
        (setq found (not (or (and (> start 0) (string-match-p inside (substring bytes (1- start) start)))
                             (and (< end (length bytes)) (string-match-p inside (substring bytes end (1+ end))))))
              start (1+ start))))
    found))

(defun zettel-elisp-cache--mentions (macros sources)
  "Return a table of each file of SOURCES to the names of MACROS it holds."
  (let ((names (delete-dups (mapcar #'car macros)))
        (mentions (make-hash-table :test #'equal)))
    (maphash (lambda (file source)
               (puthash file (cl-remove-if-not (lambda (name) (zettel-elisp-cache--names-p (car source) name)) names)
                        mentions))
             sources)
    mentions))

(defun zettel-elisp-cache--foreign-macros (closure macros mentions)
  "Return the MACROS that CLOSURE's files name and none of them defines.
MENTIONS is `zettel-elisp-cache--mentions'' table.  A closure's file counts as
well as the module: its macro may expand to one of these."
  (cl-remove-if (lambda (macro)
                  (or (cl-notany (lambda (file) (member (car macro) (gethash file mentions))) closure)
                      (cl-some (lambda (file) (member (cons (car macro) file) macros)) closure)))
                macros))

(defun zettel-elisp-cache--key (environment name closure foreign sources)
  "Return the key of NAME compiled in ENVIRONMENT, able to see CLOSURE.
FOREIGN is the macros its compile refuses, and SOURCES holds each file's
hash."
  (secure-hash
   'sha256
   (encode-coding-string
    (mapconcat #'identity
               (cons environment
                     (cons name
                           (append
                            (mapcar (lambda (file) (concat file "\t" (cdr (gethash file sources))))
                                    closure)
                            (mapcar (lambda (macro) (format "refused %s\t%s" (car macro) (cdr macro)))
                                    foreign))))
               "\n")
    'utf-8)))

;;;; ---- Reading what was compiled ----

(defun zettel-elisp-cache--artifact-bytes (artifact)
  "Return the bytes of ARTIFACT, or signal when they are not the ones it names."
  (let* ((file (zettel-elisp-cache-file 'artifacts artifact))
         (bytes (zettel-elisp-cache--file-bytes file)))
    (unless (string= artifact (secure-hash 'sha256 bytes))
      (error "Zettel elisp cache: %s does not hold the bytes it is named for" file))
    bytes))

(defun zettel-elisp-cache-forms (artifact)
  "Return ARTIFACT's compiled top-level forms, in order, evaluating none.
Signals when the file is missing or damaged."
  (let ((bytes (zettel-elisp-cache--artifact-bytes artifact))
        (read-symbol-shorthands nil)
        (forms nil))
    (with-temp-buffer
      ;; What makes a `;' begin a comment.
      (set-syntax-table emacs-lisp-mode-syntax-table)
      (insert (decode-coding-string bytes 'utf-8-emacs-unix t))
      (goto-char (point-min))
      ;; Only comments may stand between forms, so nothing but blank space
      ;; and comments before the end is the end.
      (while (progn (forward-comment (point-max)) (not (eobp)))
        (push (read (current-buffer)) forms)))
    (nreverse forms)))

(defun zettel-elisp-cache-apply (file forms &optional truename)
  "Evaluate FORMS, the compiled forms of the source FILE, as a load of FILE.
TRUENAME is `file-truename' of FILE, for a caller that resolved it beforehand.
CALLS NOTHING OF ZETTEL'S BY NAME: a reload runs it between the loads of a
new build, any of which may redefine any Zettel symbol (elisp-build.el).
As `load' does, it binds the loaded file's name, records the definitions in
`load-history' under FILE in place of the ones an earlier load left, and runs
what waits for FILE.  An error leaves `load-history' as it was."
  (let ((load-in-progress t)
        (load-file-name file)
        (load-true-file-name (or truename (file-truename file)))
        (current-load-list (list file)))
    (dolist (form forms) (eval form t))
    (setq load-history (cons (nreverse current-load-list)
                             (assoc-delete-all file load-history)))
    (do-after-load-evaluation file)))

;;;; ---- Manifests ----

(defun zettel-elisp-cache--manifest-file (environment build)
  "Return the manifest's path for the elisp BUILD compiled in ENVIRONMENT."
  (zettel-elisp-cache-file 'builds (secure-hash 'sha256 (concat environment "\n" build))))

(defun zettel-elisp-cache-read-manifest (file build)
  "Return the modules of the manifest FILE, which is the elisp BUILD's.
A list of plists in load order, one per module loader.el names: `:module',
and `:sha' (its source's SHA-256) with `:artifact' and `:key', the
key that names it, or with `:error', why it did not compile.  A module with
no source has only `:absent', t.
Signals when FILE is another build's, or another Emacs's: a child is started
from the Emacs on disk, which may have been replaced under this one.

A NEWER BUILD'S CHILD WRITES WHAT THIS READS, so a manifest's keys are only
ever added."
  (let* ((manifest (with-temp-buffer
                     (insert (decode-coding-string (zettel-elisp-cache--file-bytes file) 'utf-8-unix))
                     (goto-char (point-min))
                     (read (current-buffer))))
         (modules (plist-get manifest :modules)))
    (unless (equal (zettel-elisp-cache-emacs) (plist-get manifest :emacs))
      (error "Zettel elisp cache: %s was compiled by another build of Emacs" file))
    (unless (equal build (zettel-workspace-elisp-build-of
                          (cl-loop for module in modules
                                   when (plist-get module :sha)
                                   collect (cons (plist-get module :module) (plist-get module :sha)))))
      (error "Zettel elisp cache: %s is not the manifest of build %s" file build))
    modules))

(defun zettel-elisp-cache--mark-used (manifest modules)
  "Mark MODULES' artifacts and keys, then the file MANIFEST, as used now.
One that is gone is left to whoever reads it to report."
  (dolist (module modules)
    (pcase-dolist (`(,kind . ,name) `((artifacts . ,(plist-get module :artifact))
                                      (keys . ,(plist-get module :key))))
      (when name
        (condition-case nil
            (set-file-times (zettel-elisp-cache-file kind name))
          (file-missing nil)))))
  (set-file-times manifest))

(defun zettel-elisp-cache-manifest (environment build)
  "Return the manifest of the elisp BUILD in ENVIRONMENT, nil when there is none.
It is `zettel-elisp-cache-read-manifest''s answer, and what it names is kept
for another retention: a build an editor runs is asked for at every start."
  (let ((file (zettel-elisp-cache--manifest-file environment build)))
    (when (file-exists-p file)
      (let ((modules (zettel-elisp-cache-read-manifest file build)))
        (zettel-elisp-cache--mark-used file modules)
        modules))))

(defun zettel-elisp-cache-complete-p (manifest)
  "Return non-nil when every module of MANIFEST was compiled."
  (and manifest (cl-every (lambda (module) (plist-get module :artifact)) manifest)))

;;;; ---- The child: compiling a checkout ----

(defconst zettel-elisp-cache--worker-seconds 30
  "The longest one module's compile may run, in seconds.
A compile, its Emacs's start included, took up to 1.4 s alone and up to 11 s
with six at once on a host at load 52, which the bound allows for
\(2026-12-23).")

(defun zettel-elisp-cache--jobs ()
  "Return how many modules to compile at once: half the host's cores."
  (max 1 (/ (num-processors) 2)))

(defun zettel-elisp-cache--refuse-macro (macro)
  "Make expanding MACRO, a (NAME . FILE) pair, an error in this Emacs."
  (pcase-let ((`(,name . ,file) macro))
    (defalias (intern name)
      (cons 'macro
            (lambda (&rest _)
              (error "`%s' is a macro of src/emacs/lisp/%s.el, which this module does not require" name file))))))

(defun zettel-elisp-cache-worker ()
  "Compile one module, in a batch Emacs of its own.
The command line gives DIRECTORY, which holds the module and all it may see,
the MODULE, the file to write, and the macros to refuse, printed
\(`zettel-elisp-cache--foreign-macros').  Exits non-zero when it does not
compile; what the compiler said is printed."
  (let ((directory (pop command-line-args-left))
        (module (pop command-line-args-left))
        (output (pop command-line-args-left))
        (foreign (car (read-from-string (pop command-line-args-left)))))
    (require 'bytecomp)
    (mapc #'zettel-elisp-cache--refuse-macro foreign)
    (setq load-path (append load-path (list directory))
          load-prefer-newer nil
          ;; A .dir-locals.el above the stage is no input any key covers.
          enable-dir-local-variables nil
          inhibit-automatic-native-compilation t
          byte-compile-dest-file-function (lambda (_file) output)
          ;; A docstring stands in the code, not at a place in a file the
          ;; editor would have to find again.
          byte-compile-dynamic-docstrings nil)
    (kill-emacs (if (eq t (byte-compile-file (expand-file-name (concat module ".el") directory))) 0 3))))

(defun zettel-elisp-cache--spawn-worker (directory module output foreign)
  "Start the compile of MODULE from DIRECTORY into OUTPUT; return its process.
FOREIGN is the macros the compile refuses.
This IS the external-boundary wrapper for the cache's compiles (core.el's
`zettel-workspace--external-boundary-functions')."
  ;; A Lisp directory the user's environment adds is out of the compile's
  ;; reach: no key covers it.
  (let ((process-environment (cons "EMACSLOADPATH" process-environment))
        (compiler (expand-file-name "../compiler" directory)))
    (make-process ;; ALLOW-EXTERNAL-BOUNDARY
     :name (concat "zettel-elisp-compile-" module)
     :buffer (generate-new-buffer (format " *zettel-elisp-compile-%s*" module))
     :command (list (expand-file-name invocation-name invocation-directory) "-Q" "--batch"
                    "-l" (expand-file-name "home.el" compiler)
                    "-l" (expand-file-name "elisp-cache.el" compiler)
                    "-f" "zettel-elisp-cache-worker" directory module output
                    (let ((print-length nil) (print-level nil)) (prin1-to-string foreign)))
     :connection-type 'pipe
     :noquery t
     ;; Without one, Emacs writes the process's end into its output.
     :sentinel #'ignore)))

(defun zettel-elisp-cache--write-sources (directory names sources)
  "Write the files NAMES of SOURCES into DIRECTORY."
  (make-directory directory t)
  (let ((coding-system-for-write 'no-conversion))
    (dolist (name names)
      (write-region (car (gethash name sources)) nil
                    (expand-file-name (concat name ".el") directory) nil 'silent))))

(defun zettel-elisp-cache--compile (pending sources jobs)
  "Compile PENDING's modules from SOURCES, at most JOBS at once.
PENDING is a list of plists with `:module', `:closure' and `:foreign'.
Returns a table of each module to (ARTIFACT . SAID): ARTIFACT its hash in the
cache, or nil when it did not compile, and SAID what the compiler printed.
However this ends, a TERM or a HUP included, its workers and its stage end
with it."
  (let* ((stage (progn (make-directory (zettel-elisp-cache-file 'stages "") t)
                       (make-temp-file (zettel-elisp-cache-file 'stages "stage-") t)))
         (results (make-hash-table :test #'equal))
         (running nil)
         (clean-up (lambda ()
                     (dolist (worker running) (delete-process (plist-get worker :process)))
                     (when (file-directory-p stage) (delete-directory stage t)))))
    (unwind-protect
        (progn
          ;; A signal that ends an Emacs runs this hook and unwinds nothing.
          (add-hook 'kill-emacs-hook clean-up)
          (zettel-elisp-cache--write-sources (expand-file-name "compiler" stage)
                                             '("home" "checkout-layout" "elisp-cache") sources)
          (while (or pending running)
            (while (and pending (< (length running) jobs))
              (let* ((item (pop pending))
                     (module (plist-get item :module))
                     (directory (expand-file-name (concat "see-" module) stage))
                     (output (expand-file-name (concat module ".compiled") stage)))
                (zettel-elisp-cache--write-sources directory (plist-get item :closure) sources)
                (push (list :module module :output output :started (float-time)
                            :process (zettel-elisp-cache--spawn-worker
                                      directory module output (plist-get item :foreign)))
                      running)))
            ;; Returns at the first output or exit; the bound only paces the
            ;; check of each worker's own limit.
            (accept-process-output nil 0.05)
            (dolist (worker running)
              (let ((process (plist-get worker :process)))
                (cond
                 ((not (process-live-p process))
                  (setq running (delq worker running))
                  (puthash (plist-get worker :module)
                           (zettel-elisp-cache--collect worker) results))
                 ((> (- (float-time) (plist-get worker :started)) zettel-elisp-cache--worker-seconds)
                  (process-put process 'zettel-timed-out t)
                  (kill-process process))))))
          results)
      (funcall clean-up)
      (remove-hook 'kill-emacs-hook clean-up))))

(defun zettel-elisp-cache--collect (worker)
  "Keep what the finished WORKER compiled; return (ARTIFACT . SAID)."
  (let* ((process (plist-get worker :process))
         (output (plist-get worker :output))
         (buffer (process-buffer process))
         (said (progn
                 ;; The last of what it printed may still be in the pipe.
                 (while (accept-process-output process 0))
                 (prog1 (with-current-buffer buffer (string-trim (buffer-string)))
                   (kill-buffer buffer)))))
    (cond
     ((process-get process 'zettel-timed-out)
      (cons nil (format "the compile ran past %s s and was stopped\n%s" zettel-elisp-cache--worker-seconds said)))
     ((not (and (eq 'exit (process-status process)) (zerop (process-exit-status process))
                (file-exists-p output)))
      (cons nil (format "the compile ended with status %s\n%s" (process-exit-status process) said)))
     (t
      (let* ((bytes (zettel-elisp-cache--file-bytes output))
             (artifact (secure-hash 'sha256 bytes)))
        (zettel-elisp-cache--write (zettel-elisp-cache-file 'artifacts artifact) bytes)
        (cons artifact said))))))

(defun zettel-elisp-cache--kept (key)
  "Return the artifact KEY made, or nil when the cache does not hold it whole."
  (let ((file (zettel-elisp-cache-file 'keys key)))
    (when (file-exists-p file)
      (let ((artifact (zettel-elisp-cache--file-bytes file)))
        (and (string-match-p "\\`[0-9a-f]\\{64\\}\\'" artifact)
             (file-exists-p (zettel-elisp-cache-file 'artifacts artifact))
             ;; A damaged artifact is compiled again and written over.
             (string= artifact (zettel-workspace--elisp-file-sha256
                                (zettel-elisp-cache-file 'artifacts artifact)))
             artifact)))))

(defun zettel-elisp-cache-compile (root jobs)
  "Compile every module of ROOT the cache does not hold, JOBS at once.
Writes the build's manifest and returns a plist: `:build', the elisp build
of the sources read, `:manifest', the manifest's file, `:compiled', `:reused'
and `:failed', how many modules each, and `:said', (MODULE . TEXT) for each
compile that printed anything.

THE BUILD BEFORE THIS ONE READS THE ANSWER, so its keys are only ever added."
  (let* ((environment (zettel-elisp-cache-environment root))
         (sources (zettel-elisp-cache--sources root))
         (loader (zettel-workspace--elisp-loader-file root))
         (named (or (zettel-workspace--elisp-config-modules loader)
                    (error "Zettel elisp cache: %s names no module" loader)))
         (names (cl-remove-if-not (lambda (name) (gethash name sources)) named))
         (build (zettel-workspace-elisp-build-of
                 (mapcar (lambda (name) (cons name (cdr (gethash name sources)))) names)))
         (manifest (zettel-elisp-cache--manifest-file environment build))
         (macros (zettel-elisp-cache--macros sources))
         (mentions (zettel-elisp-cache--mentions macros sources))
         (items (mapcar (lambda (name)
                          (let* ((closure (zettel-elisp-cache--closure name sources))
                                 (foreign (zettel-elisp-cache--foreign-macros closure macros mentions))
                                 (key (zettel-elisp-cache--key environment name closure foreign sources)))
                            (list :module name :closure closure :foreign foreign :key key
                                  :kept (zettel-elisp-cache--kept key))))
                        names))
         (pending (cl-remove-if (lambda (item) (plist-get item :kept)) items))
         (results (zettel-elisp-cache--compile pending sources jobs))
         (failed 0)
         (compiled nil))
    (dolist (item items)
      (let* ((name (plist-get item :module))
             (result (gethash name results))
             (artifact (or (plist-get item :kept) (car result))))
        (push (append (list :module name :sha (cdr (gethash name sources)))
                      (if artifact (list :artifact artifact :key (plist-get item :key)) (list :error (cdr result))))
              compiled)
        (if (null artifact)
            (setq failed (1+ failed))
          (set-file-times (zettel-elisp-cache-file 'artifacts artifact))
          (zettel-elisp-cache--write (zettel-elisp-cache-file 'keys (plist-get item :key)) artifact))))
    (zettel-elisp-cache--write
     manifest
     (encode-coding-string
      (let ((print-length nil) (print-level nil))
        (prin1-to-string
         (list :emacs (zettel-elisp-cache-emacs)
               :modules (mapcar (lambda (name)
                                  (or (cl-find name compiled :test #'equal
                                               :key (lambda (module) (plist-get module :module)))
                                      (list :module name :absent t)))
                                named))))
      'utf-8-unix))
    (zettel-elisp-cache--prune)
    (list :build build :manifest manifest :compiled (- (length pending) failed)
          :reused (- (length items) (length pending)) :failed failed
          :said (cl-loop for item in pending
                         for name = (plist-get item :module)
                         for said = (cdr (gethash name results))
                         unless (string-empty-p said) collect (cons name said)))))

(defun zettel-elisp-cache--prune ()
  "Delete what is past `zettel-elisp-cache--retention-seconds'."
  (pcase-dolist (`(,kind . ,seconds) zettel-elisp-cache--retention-seconds)
    (let ((oldest (- (float-time) seconds))
          (directory (zettel-elisp-cache-file kind "")))
      (when (file-directory-p directory)
        (dolist (file (directory-files directory t "\\`[^.]" t))
          ;; Another Emacs's child may have deleted it since it was listed.
          (let ((attributes (file-attributes file)))
            (when (and attributes
                       (< (float-time (file-attribute-modification-time attributes)) oldest))
              (if (eq t (file-attribute-type attributes))
                  (delete-directory file t)
                (delete-file file)))))))))

(defun zettel-elisp-cache-command (root &optional jobs)
  "Return the command that compiles ROOT in a child of this very Emacs.
It runs ROOT's own elisp-cache.el, JOBS compiles at once, by default
`zettel-elisp-cache--jobs'."
  (list (expand-file-name invocation-name invocation-directory) "-Q" "--batch"
        "-l" (zettel-workspace--elisp-module-file root "home")
        "-l" (zettel-workspace--elisp-module-file root "elisp-cache")
        "-f" "zettel-elisp-cache-batch" root (number-to-string (or jobs (zettel-elisp-cache--jobs)))))

(defun zettel-elisp-cache-batch ()
  "Compile the checkout the command line names, with as many jobs as it says.
Prints what each compile said, then `zettel-elisp-cache-compile''s answer
without it, on the last line."
  (let* ((root (pop command-line-args-left))
         (jobs (string-to-number (pop command-line-args-left)))
         (answer (zettel-elisp-cache-compile root jobs)))
    ;; A MARKER, NOT A PATH: the editor that reads it may run the build before
    ;; this one (`zettel-elisp-cache-said'), so its spelling stays.
    (dolist (said (plist-get answer :said))
      (princ (format "=== lisp/%s.el\n%s\n" (car said) (cdr said))))
    (princ (format "%S\n" (cl-loop for (key value) on answer by #'cddr
                                   unless (eq key :said) append (list key value))))))

(defun zettel-elisp-cache-said (output)
  "Return what the compiles said in OUTPUT, a child's whole output.
A list of (MODULE . TEXT), as `zettel-elisp-cache-batch' prints them before
its last line, the answer.  MODULE is nil for what the child itself printed."
  (let ((said nil))
    (dolist (line (butlast (split-string output "\n" t)))
      (cond
       ((string-match "\\`=== lisp/\\(.+\\)\\.el\\'" line) (push (list (match-string 1 line)) said))
       (t (unless said (push (list nil) said))
          (push line (cdar said)))))
    (nreverse (mapcar (lambda (each) (cons (car each) (string-join (reverse (cdr each)) "\n"))) said))))

(defun zettel-elisp-cache-answer (output)
  "Return the answer on the last line of OUTPUT, a child's whole output.
Signals when the line is not one."
  (let ((answer (car (read-from-string
                      (or (car (last (split-string output "\n" t))) "")))))
    (unless (stringp (plist-get answer :build))
      (error "Zettel elisp cache: the compile's last line is not its answer"))
    answer))

(provide 'elisp-cache)

;;; elisp-cache.el ends here
