;;; app/zettel/adapter-ui.el --- Zettel's screens and popups in Doom -*- lexical-binding: t; -*-

;;; Commentary:

;; Loaded by adapter.el before Zettel.  It points what Zettel shows at Doom's
;; own version of it: the dashboard, the popups, the terminal, escape, the
;; environment file, and the setup Doom keeps for the first file and buffer.

;;; Code:

(require 'log-site)

(require 'cl-lib)
(require 'seq)

(declare-function +doom-dashboard--center "ext:doom-dashboard" (len s))
(declare-function +doom-dashboard-reload "ext:doom-dashboard" (&optional force))
(declare-function doom-dashboard-widget-shortmenu "ext:doom-dashboard" ())
(declare-function doom-run-hook "ext:doom-lib" (hook))
(declare-function zettel-workspace-splash-banner-lines "splash" ())
(declare-function zettel-workspace-splash-banner-width "splash" ())
(declare-function zettel-workspace-splash-settings-button "splash" ())
(declare-function zettel-workspace-splash-title "splash" ())
(declare-function zettel-workspace-startup-idle-next "startup" (function))
(defvar +doom-dashboard-ascii-banner-fn)
(defvar +doom-dashboard-menu-sections)
(defvar +doom-dashboard-functions)
(defvar +doom-dashboard--width)
(defvar +doom-dashboard-name)
(defvar +doom-dashboard-mode-hook)
(defvar doom-env-file)
(defvar doom-version)
(defvar zettel-workspace-daemon-editor-env-names)
(defvar zettel-workspace-env-file)
(defvar zettel-workspace-escape-function)
(defvar zettel-workspace-sibling-popup-side-function)
(defvar zettel-workspace-splash--log-scope)
(defvar zettel-workspace-splash-buffer-name)
(defvar zettel-workspace-splash-menu)
(defvar zettel-workspace-startup--central)
(defvar zettel-workspace-terminal-toggle-function)
(defvar zettel-workspace-terminal-toggle-keys)

;; The daemon's own list is userenv.EditorNames, held equal to this one.
(setq zettel-workspace-daemon-editor-env-names
      '("DOOMDIR" "DOOMLOCALDIR" "DOOMPROFILE" "DOOMPROFILELOADFILE" "EMACSDIR"))

(setq zettel-workspace-env-file doom-env-file
      zettel-workspace-escape-function #'doom/escape)

(when (modulep! :ui popup)
  (setq zettel-workspace-sibling-popup-side-function #'+popup-display-buffer-stacked-side-window-fn))

(when (modulep! :term vterm)
  (setq zettel-workspace-terminal-toggle-function #'+vterm/toggle
        zettel-workspace-terminal-toggle-keys "SPC o t"))

;;;; ---- Doom's dashboard, dressed as LEARN --------------------------------

;; Doom's dashboard module draws the splash from a few variables, and
;; `+zettel-dashboard-install' sets each of them rather than forking the
;; module:
;;
;;   - `+doom-dashboard-ascii-banner-fn' draws Zettel's banner.
;;   - `+doom-dashboard-menu-sections' holds Zettel's shortcuts; Doom reads
;;     each one's key off the live keymaps.
;;   - `+doom-dashboard--width' is the banner's width, so Doom centers the
;;     banner and the menu on one column.
;;   - `+doom-dashboard-functions' gains `+zettel-dashboard-widget-settings'
;;     right under the banner: one Settings button, centered over the menu,
;;     since it opens a page rather than running a key's command.  There
;;     `+zettel-dashboard-widget-menu' also stands in for Doom's own menu
;;     widget, which it calls, to center what a row shows.
;;
;; THE MODE LINE READS "DOOM vX LEARN vY".  The dashboard's `mode-name' is
;; Doom's "DOOM vX"; `+zettel-dashboard-install-mode-name' makes it an
;; `:eval' that adds the release the daemon last pushed.
;;
;; IT IS DRESSED EACH TIME splash.el IS LOADED, so a deploy's reload shows the
;; splash without a restart.  A profile without `:ui doom-dashboard' has
;; nothing to dress, and the load logs that it skipped.

(defun +zettel-dashboard-draw-banner ()
  "Insert Zettel's banner centered, in Doom's banner face."
  (let ((start (point)))
    (dolist (line (zettel-workspace-splash-banner-lines))
      (insert (+doom-dashboard--center +doom-dashboard--width line) "\n"))
    (put-text-property start (point) 'face 'doom-dashboard-banner)))

(defun +zettel-dashboard-menu-sections ()
  "Return Zettel's shortcuts in `+doom-dashboard-menu-sections''s shape."
  (mapcar (pcase-lambda (`(,label ,icon ,command))
            (list label
                  :icon `(nerd-icons-octicon ,icon :face 'doom-dashboard-menu-title)
                  :action command))
          zettel-workspace-splash-menu))

(defun +zettel-dashboard-widget-settings ()
  "Insert the Settings button, centered under the banner."
  (insert (+doom-dashboard--center +doom-dashboard--width
                                   (zettel-workspace-splash-settings-button))
          "\n"))

(defun +zettel-dashboard-widget-menu ()
  "Insert Doom's menu, centered by what its rows show.
Doom centers each row with the two blank columns it puts before the icon,
which leaves the menu right of center, so they come off the width."
  (let ((+doom-dashboard--width (- +doom-dashboard--width 2)))
    (doom-dashboard-widget-shortmenu)))

(defun +zettel-dashboard--widgets (functions)
  "Return Doom's dashboard widget FUNCTIONS as Zettel draws them.
Settings follows the banner, and Zettel's menu widget replaces Doom's."
  (+zettel-dashboard--with-settings
   (mapcar (lambda (function)
             (if (eq function 'doom-dashboard-widget-shortmenu)
                 #'+zettel-dashboard-widget-menu
               function))
           functions)))

(defun +zettel-dashboard--with-settings (functions)
  "Return Doom's dashboard widget FUNCTIONS with Settings after the banner."
  (if (memq #'+zettel-dashboard-widget-settings functions)
      functions
    (let ((banner (memq 'doom-dashboard-widget-banner functions)))
      (unless banner
        (zettel-workspace--fatal zettel-workspace-splash--log-scope
                           "elisp.splash.widgets: no banner widget functions={functions}" :functions (prin1-to-string functions)))
      (append (seq-take functions (1+ (- (length functions) (length banner))))
              (list #'+zettel-dashboard-widget-settings)
              (cdr banner)))))

(defun +zettel-dashboard-mode-name ()
  "Return the dashboard's mode name: Doom's version, then LEARN's."
  (format "DOOM v%s %s" doom-version (zettel-workspace-splash-title)))

(defun +zettel-dashboard-install-mode-name ()
  "Make the current buffer's `mode-name' `+zettel-dashboard-mode-name'.
An `:eval', so the release appears once the roster brings it."
  (setq mode-name '(:eval (+zettel-dashboard-mode-name)))
  (force-mode-line-update))

(defun +zettel-dashboard--buffer ()
  "Return Doom's live dashboard buffer, or nil when there is none."
  (get-buffer +doom-dashboard-name))

(defun +zettel-dashboard--roster-updated (_roster)
  "Redraw the dashboard's mode line, which shows the roster's release."
  (when-let* ((dashboard (+zettel-dashboard--buffer)))
    (with-current-buffer dashboard
      (force-mode-line-update))))

(defun +zettel-dashboard-install ()
  "Dress Doom's dashboard as LEARN, and redraw it when one is open."
  (setq +doom-dashboard-ascii-banner-fn #'+zettel-dashboard-draw-banner
        +doom-dashboard-menu-sections (+zettel-dashboard-menu-sections)
        +doom-dashboard--width (zettel-workspace-splash-banner-width)
        +doom-dashboard-functions (+zettel-dashboard--widgets +doom-dashboard-functions))
  (add-hook '+doom-dashboard-mode-hook #'+zettel-dashboard-install-mode-name)
  (add-hook 'zettel-workspace-roster-update-functions #'+zettel-dashboard--roster-updated)
  (let ((dashboard (+zettel-dashboard--buffer)))
    (zettel-workspace--log zettel-workspace-splash--log-scope "elisp.splash.install: width={width} dashboard={dashboard}"
                     :width +doom-dashboard--width :dashboard (and dashboard t))
    (when dashboard
      (with-current-buffer dashboard
        (+zettel-dashboard-install-mode-name))
      (+doom-dashboard-reload 'force))))

(defun +zettel-dashboard--skipped ()
  "Record that there is no dashboard to dress."
  (zettel-workspace--log zettel-workspace-splash--log-scope
                   "elisp.splash.install: skipped, :ui doom-dashboard is not enabled"))

(if (modulep! :ui doom-dashboard)
    (progn
      (setq zettel-workspace-splash-buffer-name +doom-dashboard-name)
      (with-eval-after-load 'splash (+zettel-dashboard-install)))
  (with-eval-after-load 'splash (+zettel-dashboard--skipped)))

;;;; ---- Doom's setup for the first file and buffer ------------------------

;; DOOM'S ONE-TIME SETUP RUNS WHILE EMACS SITS IDLE AFTER THE STARTUP, so no
;; tab switch pays for it (owner ruling 2026-10-06).  Doom chains
;; `doom-first-buffer-hook' to the first buffer switch it counts and
;; `doom-first-file-hook' to the first file visit, runs each once and sets it
;; to nil (doom.el `doom-run-hook-on').  The editor's first open (open-tabs.el)
;; never makes a switch Doom counts, so the user's first tab switch ran ~450 ms
;; of global modes (flycheck, its popup tip, ...) inside its redisplay.  Both
;; hooks run here, a function a turn, file first, in the order Doom's own
;; `doom-run-first-hooks-if-files-open-h' runs them when Emacs starts with
;; files open.  A switch or visit that comes first runs its hook through Doom's
;; own path, and finds nil here.

(defvar +zettel-first-hooks '(doom-first-file-hook doom-first-buffer-hook)
  "Doom's one-time hooks the idle run takes, in the order it runs them.")

(defun +zettel-first-hooks-pending ()
  "Return Doom's one-time hooks that have not run yet, in run order."
  (cl-remove-if-not (lambda (hook) (and (boundp hook) (symbol-value hook)))
                    +zettel-first-hooks))

(defun +zettel-first-hooks--take (hook)
  "Take the first function off HOOK and return it, or nil when it holds none.
HOOK is left holding the functions still owed, so Doom's own path, should a
switch or a visit come between two turns, runs exactly those."
  (let* ((value (symbol-value hook))
         ;; A hook may hold one bare function; t stands for the global value,
         ;; which this already is.
         (functions (remq t (if (or (functionp value) (nlistp value)) (list value) value))))
    (set hook (cdr functions))
    (car functions)))

(defun +zettel-first-hooks-run ()
  "Run ONE function of Doom's one-time hooks still pending, exactly as Doom would.
The rest have a turn of the idle run each (`zettel-workspace-startup-idle-next'):
all of them in one went to 1.8 s without an answer to a key.  A function is off
its hook before it runs, so neither Doom's path nor this one runs it twice,
also when it signals or visits a file itself.  A failure is recorded and
re-signalled, and does not stop the functions after it."
  (let* ((hook (car (+zettel-first-hooks-pending)))
         (function (and hook (+zettel-first-hooks--take hook))))
    (when (+zettel-first-hooks-pending)
      (zettel-workspace-startup-idle-next #'+zettel-first-hooks-run))
    (if (null function)
        (zettel-workspace--log zettel-workspace-startup--central
                         "elisp.startup.first-hooks-idle ran=none (Doom's own path ran them first)")
      (let ((start (float-time))
            ;; As Doom's switch path binds it around the same hooks.
            (gc-cons-threshold most-positive-fixnum))
        (condition-case err
            (doom-run-hook function)
          (error
           (zettel-workspace--error zettel-workspace-startup--central
                              "elisp.startup.first-hooks-idle hook={hook} function={function} failed: {failed}"
                              :hook hook :function (prin1-to-string function)
                              :failed (prin1-to-string err))
           (signal (car err) (cdr err))))
        (zettel-workspace--info zettel-workspace-startup--central
                          "elisp.startup.first-hooks-idle hook={hook} ran={ran} ms={ms}"
                          :hook hook :ran (prin1-to-string function)
                          :ms (round (* 1000 (- (float-time) start))))))))

(add-hook 'zettel-startup-idle-hook #'+zettel-first-hooks-run)

;;; adapter-ui.el ends here
