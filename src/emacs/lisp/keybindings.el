;;; keybindings.el --- keybindings -*- lexical-binding: t; -*-

;;; Commentary:

;; The leader-map bindings for every surviving Zettel command, plus the
;; two small helpers that only exist to serve a binding.
;;
;; Composer-local keys (RET and its send variants, history motion, the
;; discard chord) are NOT here: they live in `input.el' beside the commands
;; they run, in `zettel-workspace-input-mode-map'.

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'checkout-layout)
(require 'log-site)

(defvar zettel-workspace-chesscom-features)

;; `zettel-workspace--config-file' is defined by loader.el,
;; which is the loader rather than a src/emacs/lisp/ source.
(defvar zettel-workspace--config-file)

;; `commands.el' owns `zettel-workspace-switch-numeral-count', and `loader.el'
;; loads that file before this one; the declaration exists so this file
;; byte-compiles on its own.
(defvar zettel-workspace-switch-numeral-count)

;; Cross-file forward declarations.  These sources load in the dependency
;; order loader.el establishes and resolve each other's calls at call time,
;; so the declarations below exist for the byte-compiler alone.
;; `zettel-workspace--checkout-root' is defined by loader.el, which loads this file.
(defvar zettel-workspace--checkout-root)
(declare-function zettel-workspace--elisp-loader-file "elisp-cache" (root))
(declare-function zettel-workspace--live-ws-names "workspace")
(declare-function zettel-workspace-refill-keymap "core" (map fill))
(declare-function zettel-keys-leader "keys" (table))
(declare-function zettel-keys-open-leader "keys" ())
(declare-function zettel-workspace-switch-aunt-next "commands" ())
(declare-function zettel-workspace-switch-aunt-previous "commands" ())
(declare-function zettel-workspace-switch-left "commands" ())
(declare-function zettel-workspace-switch-newer "commands" ())
(declare-function zettel-workspace-switch-older "commands" ())
(declare-function zettel-workspace-switch-right "commands" ())
(declare-function zettel-workspace-switch-working-left "commands" ())
(declare-function zettel-workspace-switch-working-right "commands" ())
(declare-function zettel-workspace--ws-current-log-name "workspace")
(declare-function zettel-workspace--ws-current-name "workspace")
(declare-function zettel-workspace--ws-get "workspace")

;;;; ---- Helpers a binding needs -----------------------------------------

(defun zettel-workspace--read-known-workspace (prompt)
  "Prompt for a registered workspace with PROMPT.
Defaults to the current workspace when it is registered, so RET picks the
obvious target.  Filters out tombstoned entries via
`zettel-workspace--live-ws-names': a killed workspace's identity record
survives in the hash for `--ws-dir' callers, but must not surface in an
interactive picker."
  (let* ((known (zettel-workspace--live-ws-names))
         (current (zettel-workspace--ws-current-name))
         (default (and current (member current known) current)))
    (unless known
      (zettel-workspace--log current "elisp.keybindings.read-workspace-none prompt={prompt}" :prompt (prin1-to-string prompt))
      (user-error "No Zettel workspaces registered"))
    (let ((selected (completing-read prompt known nil t nil nil default)))
      (zettel-workspace--log selected "elisp.keybindings.read-workspace selected={selected} known={known}"
                       :selected (prin1-to-string selected) :known (length known))
      selected)))

;; SPC b R -- revert the buffer from disk then eval it as Elisp (fast
;; config reload).
(defun zettel-workspace-revert-and-eval-buffer ()
  "Revert the current buffer from disk, then evaluate it as Elisp."
  (interactive)
  (zettel-workspace--log (zettel-workspace--ws-current-log-name)
                   "elisp.keybindings.revert-and-eval buffer={buffer}" :buffer (buffer-name))
  (revert-buffer :ignore-auto :noconfirm)
  (eval-buffer))

(defun zettel-workspace--reload-config-file ()
  "Return the loader.el path to reload for the current workspace.
Prefers the project's own loader.el when it is a checkout of Zettel, so a
reload inside a worktree of Zettel picks up THAT worktree rather than the
checkout Zettel was loaded from.  Any other workspace reloads the latter."
  (let* ((ws (zettel-workspace--ws-current-name))
         (proj (and ws (zettel-workspace--ws-get ws :project-dir)))
         (candidate (and proj (zettel-checkout-holds proj)
                         (zettel-workspace--elisp-loader-file proj))))
    (if (and candidate (file-exists-p candidate))
        candidate
      (zettel-workspace--elisp-loader-file zettel-workspace--checkout-root))))

(defun zettel-workspace-reload-config ()
  "Reload Zettel for the current workspace."
  (interactive)
  (let ((file (zettel-workspace--reload-config-file)))
    (zettel-workspace--log (zettel-workspace--ws-current-log-name)
                     "elisp.keybindings.reload-config file={file}" :file file)
    (load-file file)
    (message "[zettel] Reloaded %s" file)))

;;;; ---- Window and panel ------------------------------------------------

(zettel-keys-leader
 '(("w f" "Fullscreen the agent and focus it" zettel-workspace-fullscreen-and-focus)))

;;;; ---- SPC o : session control -----------------------------------------

(zettel-keys-leader
 '(("o c" "Zettel (simple)" zettel-workspace-simple)
   ("o C" "Zettel (deprio)" zettel-workspace)
   ;; SPC o C-c is RestartWorkspace and nothing else: the DAEMON owns
   ;; everything the restart entails.  It is always immediate -- there is
   ;; no graceful mode and no prefix argument -- and bounces the
   ;; workspace's shim (session resumed) and webapp page.
   ("o C-c" "Restart workspace (shim + page)" zettel-workspace-restart-workspace)
   ("o f" "Toggle fullscreen mode (no sidebar, tab bar shown)" zettel-workspace-toggle-fullscreen-mode)
   ("o v" "Claude input" zettel-workspace-focus-input)
   ("o r" "Copy file reference" zettel-workspace-copy-reference)
   ("o l" "Reload webview (rebuilt bundle)" zettel-workspace-frontend-reload-webview)
   ;; SPC o L sits on the shifted twin of the reload because the two are
   ;; the same act with different reasons: `o l' remounts a page that is
   ;; where it should be but running an old bundle, `o L' remounts one
   ;; that navigated somewhere else entirely and has no way back.
   ("o L" "Rescue webview (navigated away)" zettel-workspace-frontend-rescue-webview)))

;;;; ---- SPC p : projects -------------------------------------------------

(zettel-keys-leader
 '(("p p" "Switch to workspace" zettel-workspace-switch-to-project)
   ("p P" "Switch to any workspace" zettel-workspace-switch-to-any-workspace)))

;;;; ---- SPC SPC : the other sidebar app -----------------------------------

;; From Workspaces to the chat thread viewed last, from Chat to the workspace selected last.
(zettel-keys-leader
 '(("SPC" "Switch to the other sidebar app (Workspaces / Chat)" zettel-workspace-switch-sidebar-app)
   ("C-SPC" "Ask the last thread a question, staying here" zettel-workspace-thread-send-background)))

;;;; ---- SPC TAB : workspaces ---------------------------------------------

;; THE FAVORITE REPOSITORY KEYS: `SPC TAB N' and `SPC TAB O' create in the favorite repository.
(zettel-keys-leader
 '(("TAB N" "New workspace in your favorite repository (prompt)" zettel-workspace-create-workspace-in-favorite-repository)
   ("TAB O" "New one-shot in your favorite repository" zettel-workspace-create-favorite-repository-oneshot)))

;; THE EXPLANATION-ENGINE KEY is the Chess.com features': bound only while
;; they are on (`zettel-workspace-chesscom-features', daemon.el, loaded first), so
;; a machine without them has no key that can only refuse.
(when zettel-workspace-chesscom-features
  (zettel-keys-leader
   '(("TAB C-S-o" "New one-shot in explanation-engine (pick model)" zettel-workspace-create-explanation-engine-oneshot-with-model))))

(zettel-keys-leader
 '(("TAB C-n" "New workspace on Zettel (pick model)" zettel-workspace-create-workspace-with-model)
   ("TAB M-n" "New workspace in a picked repository (prompt and model)" zettel-workspace-create-workspace-in-repository)
   ("TAB n" "New workspace on Zettel (prompt)" zettel-workspace-create-workspace)
   ("TAB c" "Child fork (merges back here)" zettel-workspace-fork-workspace)
   ("TAB C" "Child fork, named (no prompt)" zettel-workspace-fork-workspace-static)
   ("TAB f" "Fork into primary branch" zettel-workspace-fork-workspace-into-primary)
   ("TAB F" "Fork into primary branch, named (no prompt)" zettel-workspace-fork-workspace-into-primary-static)
   ("TAB o" "New one-shot workspace" zettel-workspace-create-oneshot)
   ("TAB C-o" "New one-shot workspace (pick model)" zettel-workspace-create-oneshot-with-model)
   ("TAB M-o" "New one-shot fixing the current workspace" zettel-workspace-create-oneshot-for-current-workspace)
   ("TAB C-r" "Re-open a finished workspace" zettel-workspace-open-workspace)
   ;; The twins of `SPC j d' and `SPC j x'.
   ("TAB x" "Kill workspace session (forced; workspace stays open)" zettel-workspace-kill-workspace)
   ("TAB h" "Hide current workspace (off the tab bar)" zettel-workspace-hide-workspace)
   ("TAB H" "Show a backlogged workspace and switch to it" zettel-workspace-show-backlogged-workspace)
   ("TAB M" "Land workspace (deploys, finishes once deployed)" zettel-workspace-land-workspace)
   ("TAB R" "Open most recent workspace" zettel-workspace-open-most-recent-workspace)
   ("TAB TAB" "Switch to the previously selected workspace or thread" zettel-workspace-switch-to-previous-workspace)
   ("TAB g" "Switch to the workspace that most recently finished" zettel-workspace-switch-to-last-finished-workspace)
   ("TAB l" "Switch to this repository's lead workspace" zettel-workspace-switch-to-repository-lead)
   ("TAB d" "Finish workspace, or stop tracking the repository on its lead" zettel-workspace-finish-workspace)
   ("TAB p" "Add project from directory" zettel-workspace-add-project-workspace)
   ("TAB P" "Move workspace onto tab (digit, 0 = 10)" zettel-workspace-workspace-move)
   ;; Chat threads (threads.el): never on the tab bar, so reached here.
   ("TAB t" "New chat thread" zettel-workspace-thread-new)
   ("TAB T" "Open the most recent chat thread" zettel-workspace-thread-recent)
   ("TAB ." "Open a chat thread by name" zettel-workspace-thread-pick)))

;; Tabs follow ROSTER ORDER strictly (the resolver orders them, priority
;; included), so these two are navigation over a given order and never a
;; reordering of it.  The push/pull-tab chords are gone with client-authored
;; ordering; the numerals below are not, because a numeral names a SLOT OF
;; THE DRAWN BAR.
(keymap-global-set "s-{" #'zettel-workspace-switch-left)
(keymap-global-set "s-}" #'zettel-workspace-switch-right)

;; The same steps narrowed to the WORKING tabs (those a turn is running in).
(keymap-global-set "M-s-[" #'zettel-workspace-switch-working-left)
(keymap-global-set "M-s-]" #'zettel-workspace-switch-working-right)

;; The sidebar's family: the previous / next aunt, else sibling.
(keymap-global-set "M-s-{" #'zettel-workspace-switch-aunt-previous)
(keymap-global-set "M-s-}" #'zettel-workspace-switch-aunt-next)

;; The same steps over the SELECTION HISTORY rather than the bar: `s-[' goes
;; to the workspace viewed before, and again to the one before that; `s-]'
;; walks back toward the most recent.  A step records no view, so the
;; history holds still under the walk.
(keymap-global-set "s-[" #'zettel-workspace-switch-older)
(keymap-global-set "s-]" #'zettel-workspace-switch-newer)

;;;; ---- M-1 .. M-9 : the tab-bar numerals --------------------------------

;; ONE SOURCE OF TRUTH FOR NAVIGATION: THE DRAWN TAB ORDER.  Every chord
;; here names the tab the DAEMON numbers N (`zettel-workspace--numbered-tab'),
;; the number the bar and the sidebar both paint, so the numerals, the picture
;; and the sidebar cannot disagree.  A configuration may bind the same chords
;; over persp-mode's own list, which holds perspectives that are no tab and
;; puts them in another order.  `s-0' and `M-s-)' run
;; `zettel-workspace-switch-to-last-workspace', the tab at the END of the drawn
;; bar.  `M-0' jumps to the workspace that most recently STARTED a turn,
;; `M-s-0' to the one of the shown workspace's repository that did, and
;; `M-)' to the one that most recently ENDED one.
;;
;; WHY A KEYMAP OF OUR OWN, and not `global-map'.  A `global-map' entry is
;; whoever's wrote it last, so a configuration that binds the same chord wins
;; or loses by load order.  A minor-mode keymap is consulted BEFORE
;; `global-map' whatever order the two were installed in.
;;
;; BOTH MODIFIERS, AND AN EVIL INTERCEPT MAP.  An evil state map outranks every
;; minor-mode map, so a configuration's Command-digit chord in evil's normal
;; state would still win in a normal-state buffer (the webview).  The map
;; therefore carries both modifiers and is marked an evil INTERCEPT map for
;; every state, which evil consults before any state map.  The mark is keymap
;; DATA (the `[intercept-state]' entry `evil-make-intercept-map' writes), set
;; when the map is built, so it holds whether evil loads before this module or
;; after.

(defconst zettel-workspace-switch-numeral-modifiers '("M" "s")
  "The modifiers the tab-bar slot chords ride: Meta (Option) and Super (Command).")

(defvar zettel-workspace-switch-remapped-commands nil
  "The configuration's own workspace switches, each (COMMAND . ZETTEL-COMMAND).
Pressing a key bound to COMMAND runs ZETTEL-COMMAND.  Set before Zettel
loads.")

(defun zettel-workspace--fill-workspace-numerals-map (map)
  "Bind the tab-bar chords and the remapped workspace switches into MAP."
  (dolist (modifier zettel-workspace-switch-numeral-modifiers)
    (dotimes (i zettel-workspace-switch-numeral-count)
      (let ((n (1+ i)))
        (define-key map (kbd (format "%s-%d" modifier n))
                    (intern (format "zettel-workspace-switch-to-workspace-%d" n)))))
    (define-key map (kbd (format "%s-0" modifier)) 'zettel-workspace-switch-to-last-workspace))
  ;; `M-0' and `M-)' are the turn-recency jumps; the end of the bar is
  ;; `M-s-)'.  Command-0 keeps the end of the bar.
  (define-key map (kbd "M-0") 'zettel-workspace-switch-to-last-started-workspace)
  (define-key map (kbd "M-)") 'zettel-workspace-switch-to-last-finished-workspace)
  ;; `M-s-0' is `M-0' within the shown workspace's repository.
  (define-key map (kbd "M-s-0") 'zettel-workspace-switch-to-last-started-repository-workspace)
  (define-key map (kbd "M-s-)") 'zettel-workspace-switch-to-last-workspace)
  ;; A CONFIGURATION'S OWN WORKSPACE NAVIGATION IS REMAPPED, wherever it is
  ;; bound: such commands switch the frame locally over persp-mode's list, and
  ;; every switch trigger must instead REQUEST the switch of the daemon and
  ;; walk the drawn bar.
  (pcase-dolist (`(,theirs . ,ours) zettel-workspace-switch-remapped-commands)
    (define-key map (vector 'remap theirs) ours))
  ;; `evil-make-intercept-map' with no STATE, written as the data it writes.
  (define-key map [intercept-state] 'all))

;; Refilled on EVERY load (`zettel-workspace-refill-keymap'), so a hot reload
;; rebuilds the live map: built inside the `defvar', the `M-0' chord added
;; after Emacs started never reached it.
(defvar zettel-workspace-workspace-numerals-mode-map (make-sparse-keymap)
  "Keymap carrying `M-0\=' .. `M-9\=' and `s-0\=' .. `s-9\=', the bar chords.
`M-1\=' .. `M-9\=' are slots, `M-0\=', `M-s-0\=' and `M-)\=' the turn-recency jumps,
`M-s-)\=' the last tab on the bar.
Built from `zettel-workspace-switch-numeral-count', the modifiers in
`zettel-workspace-switch-numeral-modifiers' and the commands `commands.el\='
generates from the same number, so a chord with no command behind it --
or a command with no chord -- cannot be spelled.  An evil intercept map
for every state; see the commentary above.")

(zettel-workspace-refill-keymap zettel-workspace-workspace-numerals-mode-map
                          #'zettel-workspace--fill-workspace-numerals-map)

(define-minor-mode zettel-workspace-workspace-numerals-mode
  "Make `M-0\=' .. `M-9\=' and `s-0\=' .. `s-9\=' switch to a DRAWN TAB.
The slot is one of the tab bar as drawn.  Global, and enabled by this
module\='s own load, because the chords are about the tab bar rather than
about any one buffer.  Its keymap shadows any `global-map\=' numerals;
see the commentary above."
  :global t
  :lighter nil
  :group 'zettel-workspace
  :keymap zettel-workspace-workspace-numerals-mode-map)

(zettel-workspace-workspace-numerals-mode 1)

;;;; ---- SPC j : tell the agent to do a predefined thing -------------------

(zettel-keys-leader
 '(("j" "claude")
   ("j RET" "Enqueue input as deferred prompt" zettel-workspace-queue-deferred-prompt)
   ("j d" "Finish workspace (delivered or abandoned)" zettel-workspace-finish-workspace)
   ("j r" "Update GitHub PR description" zettel-workspace-update-pr)
   ("j b" "Rebase branch onto origin/master" zettel-workspace-rebase-onto-origin-master)
   ("j C-<return>" "Push master as a release" zettel-workspace-push-release)
   ("j D" "Toggle debug logging" zettel-workspace-toggle-debug)
   ("j L" "Set durable log level" zettel-workspace-set-log-file-level)
   ("j V" "Toggle verbose to disk" zettel-workspace-toggle-verbose-to-disk)
   ("j x" "Kill workspace session (forced; workspace stays open)" zettel-workspace-kill-workspace)
   ("j p" "Set/clear workspace priority" zettel-workspace-set-priority)
   ("j n" "Workspace notes" zettel-workspace-notes-open)
   ("j R" "Keep-alive to every backlogged workspace" zettel-workspace-send-backlogged-keepalives)
   ("j C-r" "Reload Zettel" zettel-workspace-reload-config)
   ("j ." "Register repository from file" zettel-workspace-register-repository)
   ("j c" "Bind workspace to a conversation" zettel-workspace-bind-conversation)
   ("j w" "Toggle persistent wifi mode" zettel-workspace-persistent-wifi-mode-toggle)
   ("j C" "Toggle remote control (claude.ai)" zettel-workspace-remote-control-toggle)
   ("j h" "help")
   ("j h y" "Copy workspace name" zettel-workspace-copy-workspace-name)
   ("j e" "explain")
   ("j e e" "line/region/hunk (prompt)" zettel-workspace-explain-prompt)
   ("j e E" "line/region/hunk (canned)" zettel-workspace-explain)
   ("j e d" "diff")
   ("j e d w" "worktree" zettel-workspace-explain-diff-worktree)
   ("j e d s" "staged" zettel-workspace-explain-diff-staged)
   ("j e d u" "uncommitted" zettel-workspace-explain-diff-uncommitted)
   ("j e d h" "HEAD" zettel-workspace-explain-diff-head)
   ("j e d b" "branch" zettel-workspace-explain-diff-branch)
   ("j s" "Send predefined input to Claude")
   ("j s p" "create PR (no --self-certified)" zettel-workspace-create-or-update-pr-no-self-certified)
   ("j s P" "create PR" zettel-workspace-create-or-update-pr)
   ("j s C-p" "paste: create PR (no --self-certified)" zettel-workspace-create-or-update-pr-no-self-certified-paste)
   ("j s C-S-p" "paste: create PR" zettel-workspace-create-or-update-pr-paste)
   ;; DAEMON ADMIN.  Not host-natured at all -- Emacs is merely today's
   ;; caller for the daemon's own drain and merge-queue controls.
   ("j a" "daemon admin")
   ("j a h" "Daemon health" zettel-workspace-daemon-health)
   ("j a H" "Session health" zettel-workspace-session-health)
   ("j a s" "Schedule drain + exit" zettel-workspace-daemon-shutdown-schedule)
   ("j a c" "Cancel scheduled drain" zettel-workspace-daemon-shutdown-cancel)
   ("j a !" "Shut down now" zettel-workspace-daemon-shutdown-now)
   ("j a q" "merge queue")
   ("j a q p" "Pause" zettel-workspace-merge-queue-pause)
   ("j a q r" "Resume" zettel-workspace-merge-queue-resume)
   ("j a q e" "Evict this workspace" zettel-workspace-merge-queue-evict)
   ("j t" "tests")
   ("j t r" "run")
   ("j t r t" "tests")
   ("j t r t w" "worktree" zettel-workspace-run-tests-worktree)
   ("j t r t s" "staged" zettel-workspace-run-tests-staged)
   ("j t r t u" "uncommitted" zettel-workspace-run-tests-uncommitted)
   ("j t r t h" "HEAD" zettel-workspace-run-tests-head)
   ("j t r t b" "branch" zettel-workspace-run-tests-branch)
   ("j t r l" "lint")
   ("j t r l w" "worktree" zettel-workspace-run-lint-worktree)
   ("j t r l s" "staged" zettel-workspace-run-lint-staged)
   ("j t r l u" "uncommitted" zettel-workspace-run-lint-uncommitted)
   ("j t r l h" "HEAD" zettel-workspace-run-lint-head)
   ("j t r l b" "branch" zettel-workspace-run-lint-branch)
   ("j t r a" "all")
   ("j t r a w" "worktree" zettel-workspace-run-all-worktree)
   ("j t r a s" "staged" zettel-workspace-run-all-staged)
   ("j t r a u" "uncommitted" zettel-workspace-run-all-uncommitted)
   ("j t r a h" "HEAD" zettel-workspace-run-all-head)
   ("j t r a b" "branch" zettel-workspace-run-all-branch)
   ("j t a" "analyze")
   ("j t a q" "quality")
   ("j t a q w" "worktree" zettel-workspace-test-quality-worktree)
   ("j t a q s" "staged" zettel-workspace-test-quality-staged)
   ("j t a q u" "uncommitted" zettel-workspace-test-quality-uncommitted)
   ("j t a q h" "HEAD" zettel-workspace-test-quality-head)
   ("j t a q b" "branch" zettel-workspace-test-quality-branch)
   ("j t a c" "coverage")
   ("j t a c w" "worktree" zettel-workspace-test-coverage-worktree)
   ("j t a c s" "staged" zettel-workspace-test-coverage-staged)
   ("j t a c u" "uncommitted" zettel-workspace-test-coverage-uncommitted)
   ("j t a c h" "HEAD" zettel-workspace-test-coverage-head)
   ("j t a c b" "branch" zettel-workspace-test-coverage-branch)))

(zettel-keys-leader
 '(("b R" "Revert and evaluate the buffer" zettel-workspace-revert-and-eval-buffer)
   ("m e B" "Revert and evaluate the buffer" zettel-workspace-revert-and-eval-buffer)))

;; NO ADVICE ON KILLING A PERSPECTIVE.  It used to tear an agent session down
;; before the perspective went away, because Emacs owned the session.  It
;; does not: FinishWorkspace ends a workspace, KillWorkspace is the forced
;; death of its session alone, and both are the daemon's.  An advice
;; that killed a session behind the user's persp-kill would now be Emacs
;; inventing a lifecycle decision the contract gives it no say in.

(zettel-keys-open-leader)

(provide 'keybindings)

;;; keybindings.el ends here
