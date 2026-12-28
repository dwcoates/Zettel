;;; splash.el --- LEARN's splash screen -*- lexical-binding: t; -*-

;;; Commentary:

;; LEARN is Zettel's coming name, and the splash is the buffer a window shows
;; when it has nothing else: the banner, a Settings button, the shortcuts a
;; new session starts from, and the release.  It is the default of
;; `zettel-perspectives-fallback-buffer-function'.  To start Emacs on it, set
;; `initial-buffer-choice' to `zettel-workspace-splash-buffer'.
;;
;; THE SPLASH CENTERS ITSELF.  Across, each line's prefix aligns it to its
;; window's center, whatever that window's width.  Down, the splash is drawn
;; again for a window that shows it at a new size.  A window too narrow for
;; the banner gets the name alone.
;;
;; A CONFIGURATION WITH A SPLASH SCREEN OF ITS OWN can draw the same thing
;; there: `zettel-workspace-splash-banner-lines', `zettel-workspace-splash-menu',
;; `zettel-workspace-splash-settings-button' and `zettel-workspace-splash-title'
;; hold what the splash shows, apart from how it is laid out.
;;
;; A LOAD REDRAWS AN OPEN SPLASH, so a deploy's reload shows the new one
;; without a restart.

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'log-site)

(require 'button)
(require 'cl-lib)
(require 'subr-x)

(declare-function nerd-icons-octicon "ext:nerd-icons" (name &rest args))
(declare-function zettel-keys-in-states "keys" (map states keys command))
(declare-function zettel-perspectives-scratch-buffer "perspectives" ())
(declare-function zettel-workspace-refill-keymap "core" (map fill))
(declare-function zettel-workspace-settings "settings" ())
(defvar zettel-perspectives-fallback-buffer-function)
(defvar zettel-workspace-roster-view)
(defvar zettel-workspace-roster-update-functions)

(defvar zettel-workspace-splash-buffer-name "*zettel*"
  "The name of the splash buffer.
A configuration that shows a splash screen of its own in place of Zettel's
names that one's buffer here, before Zettel loads.")

(defface zettel-workspace-splash-banner '((t (:inherit shadow)))
  "The splash's banner."
  :group 'zettel-workspace)

(defface zettel-workspace-splash-menu '((t (:inherit font-lock-keyword-face)))
  "A shortcut on the splash."
  :group 'zettel-workspace)

(defface zettel-workspace-splash-key '((t (:inherit font-lock-constant-face)))
  "The key beside a shortcut on the splash."
  :group 'zettel-workspace)

(defface zettel-workspace-splash-version '((t (:inherit shadow)))
  "The splash's version line."
  :group 'zettel-workspace)

(defconst zettel-workspace-splash--log-scope
  '(:zettel-workspace-central "the splash screen is one per Emacs, not per workspace")
  "The log scope every splash record is filed under.")

;;;; ---- What the splash shows --------------------------------------------

(defconst zettel-workspace-splash-banner
  '(
    "=================   =================   =================   =================   =================   ======="
    "\\\\ . . . . . . //   // . . . . . . .\\\\  // . . . . . . .\\\\  // . . . . . . .\\\\  // . . . . . . .\\\\  // . .\\\\"
    " `======= . ._-//   ||. . .=========='  `=====. . ._====='  `=====. . ._====='  ||. . .=========='  ||. . ||"
    "        // . _//    || . .||                 ||. . ||            ||. . ||       || . .||            || . .||"
    "       // . _//     ||. . `=======.          || . .||            || . .||       ||. . `=======.     ||. . ||"
    "      // . -//      || . . . . . .||         ||. ._||            ||. ._||       || . . . . . .||    || . .||"
    "     // ._-'//      ||. . .========'         || ._-||            || ._-||       ||. . .========'    ||. ._||"
    "    // .-' //       || ._-||                 ||.-' ||            ||.-' ||       || ._-||            || ._-||"
    " .=// -'  //=====.  ||.-' `=========.        ||-'  ||            ||-'  ||       ||.-' `=========.   ||.-' `===."
    "|| -'           ||  ||-'            ||       ||    ||            ||    ||       ||-'            ||  ||-'      ||"
    "||-'            ||  ||              ||       ||    ||            ||    ||       ||              ||  ||        ||"
    "||         .=='        `==.    .=='        `==.    .=='        `==.    .=='        `==.    .=='        `=.    ||"
    "||      .=='              `==.='              `==.='              `==.='              `==.='             `=.  ||"
    "||   .=='                  `='                 `='                 `='                 `='                 `=.||"
    "||.=='                                                                                                        ||"
    "||                                                                                                            ||"
    "=='                                                 E M A C S                                                `=="
    "\\   _-'                                                                                                  `-_   /"
    " `''                                                                                                        ``'")
  "LEARN as standing letters over a receding floor, one string per line.
The last letter's foot is narrow on purpose: nothing stands above it, so a
wide one centers the block while the letters themselves lean left.")

(defun zettel-workspace-splash-banner-width ()
  "Return the banner's width: its longest line."
  (apply #'max (mapcar #'length zettel-workspace-splash-banner)))

(defun zettel-workspace-splash-banner-lines ()
  "Return the banner's lines, each padded to its width.
Lines of one width center as one block."
  (let ((width (zettel-workspace-splash-banner-width)))
    (mapcar (lambda (line) (string-pad line width)) zettel-workspace-splash-banner)))

(defconst zettel-workspace-splash-menu
  '(("Add a project" "nf-oct-file_directory" zettel-workspace-add-project-workspace)
    ("New project workspace" "nf-oct-plus" zettel-workspace-create-workspace-in-repository)
    ("Open workspace" "nf-oct-briefcase" zettel-workspace-switch-to-project)
    ("Re-open a finished workspace" "nf-oct-history" zettel-workspace-open-workspace)
    ("Help" "nf-oct-question" zettel-workspace-input-help))
  "The splash's shortcuts, each (LABEL ICON COMMAND).
ICON names one of nerd-icons' octicons.")

(defun zettel-workspace-splash-settings-button ()
  "Return the splash's Settings button, as text."
  (make-text-button "  Settings  " nil
                    'face 'zettel-workspace-input-help-button
                    'mouse-face 'highlight
                    'help-echo "Change any key binding"
                    'follow-link t
                    'action (lambda (_) (zettel-workspace-settings))))

(defun zettel-workspace-splash-title ()
  "Return the name and, once the daemon has pushed it, the running release."
  (let ((release (plist-get (plist-get zettel-workspace-roster-view :version) :text)))
    (if release (concat "LEARN v" release) "LEARN")))

;;;; ---- Drawing it -------------------------------------------------------

(defun zettel-workspace-splash--icon (name)
  "Return nerd-icons' octicon NAME, or nil without the package or its font."
  (when (require 'nerd-icons nil t)
    (let ((icon (nerd-icons-octicon name :face 'zettel-workspace-splash-menu)))
      (and (char-displayable-p (aref icon 0)) icon))))

(defun zettel-workspace-splash--menu-row (label icon command)
  "Return the row of the shortcut LABEL: its ICON, a button, and COMMAND's key."
  (let ((icon (zettel-workspace-splash--icon icon)))
    (concat (and icon (concat icon "  "))
            (make-text-button (copy-sequence label) nil
                              'face 'zettel-workspace-splash-menu
                              'help-echo (format "%s (%s)" label command)
                              'follow-link t
                              'action (lambda (_) (call-interactively command)))
            (make-string (- 37 (length label)) ?\s)
            (propertize (substring-no-properties
                         (substitute-command-keys (format "\\[%s]" command)))
                        'face 'zettel-workspace-splash-key))))

(defun zettel-workspace-splash--insert-centered (lines)
  "Insert LINES as one block, centered across the window that shows it."
  (let ((start (point))
        (width (apply #'max (mapcar #'string-width lines))))
    (dolist (line lines)
      (insert line "\n"))
    (put-text-property start (point) 'line-prefix
                       `(space :align-to (- center ,(/ width 2.0))))))

(defun zettel-workspace-splash--insert (width)
  "Insert the splash at point, for a window WIDTH columns wide."
  (zettel-workspace-splash--insert-centered
   (mapcar (lambda (line) (propertize line 'face 'zettel-workspace-splash-banner))
           (if (<= (zettel-workspace-splash-banner-width) width)
               (zettel-workspace-splash-banner-lines)
             '("L E A R N"))))
  (insert "\n")
  (zettel-workspace-splash--insert-centered (list (zettel-workspace-splash-settings-button)))
  (insert "\n")
  (zettel-workspace-splash--insert-centered
   (mapcar (lambda (entry) (apply #'zettel-workspace-splash--menu-row entry))
           zettel-workspace-splash-menu))
  (insert "\n")
  (zettel-workspace-splash--insert-centered
   (list (propertize (zettel-workspace-splash-title) 'face 'zettel-workspace-splash-version))))

(defvar-local zettel-workspace-splash--drawn nil
  "What the splash is drawn for: (WIDTH HEIGHT TITLE), or nil before it is drawn.")

(defun zettel-workspace-splash--point-to-button (label)
  "Put point on the button reading LABEL, or on the first shortcut without one."
  (goto-char (point-min))
  (unless (and label (search-forward label nil t))
    (search-forward (caar zettel-workspace-splash-menu)))
  (goto-char (button-start (button-at (1- (point))))))

(defun zettel-workspace-splash--draw (width height)
  "Draw the current buffer's splash for a window of WIDTH by HEIGHT.
Point stays on the button it was on."
  (let* ((inhibit-read-only t)
         (button (button-at (point)))
         (label (and button (button-label button))))
    (erase-buffer)
    (zettel-workspace-splash--insert width)
    (goto-char (point-min))
    (insert (make-string (max 0 (/ (- height (count-lines (point-min) (point-max))) 2)) ?\n))
    (zettel-workspace-splash--point-to-button label)
    (set-buffer-modified-p nil)
    (setq zettel-workspace-splash--drawn (list width height (zettel-workspace-splash-title)))))

(defun zettel-workspace-splash--fit (window)
  "Draw the splash WINDOW shows for its size, unless it stands drawn for it."
  (with-current-buffer (window-buffer window)
    (let ((width (window-body-width window))
          (height (window-body-height window)))
      (unless (equal zettel-workspace-splash--drawn
                     (list width height (zettel-workspace-splash-title)))
        (zettel-workspace-splash--draw width height)
        (set-window-start window (point-min))
        (set-window-point window (point))))))

(defun zettel-workspace-splash--redraw (&rest _)
  "Draw the current buffer's splash again, whatever it is drawn for."
  (setq zettel-workspace-splash--drawn nil)
  (if-let* ((window (get-buffer-window nil t)))
      (zettel-workspace-splash--fit window)
    (zettel-workspace-splash--draw (window-body-width) (window-body-height))))

;;;; ---- The buffer -------------------------------------------------------

(defvar zettel-workspace-splash-mode-map (make-sparse-keymap)
  "Keymap of `zettel-workspace-splash-mode'.")

(zettel-workspace-refill-keymap
 zettel-workspace-splash-mode-map
 (lambda (map)
   (dolist (key '("n" "<down>" "TAB"))
     (define-key map (kbd key) #'forward-button))
   (dolist (key '("p" "<up>" "<backtab>"))
     (define-key map (kbd key) #'backward-button))
   (dolist (key '("j" "<down>" "TAB"))
     (zettel-keys-in-states map '(normal motion) key #'forward-button))
   (dolist (key '("k" "<up>" "<backtab>"))
     (zettel-keys-in-states map '(normal motion) key #'backward-button))))

(define-derived-mode zettel-workspace-splash-mode special-mode
  '(:eval (zettel-workspace-splash-title))
  "Major mode of Zettel's splash screen."
  :syntax-table nil
  :abbrev-table nil
  (buffer-disable-undo)
  (setq truncate-lines t)
  (setq-local show-trailing-whitespace nil)
  (setq-local display-line-numbers nil)
  (setq-local revert-buffer-function #'zettel-workspace-splash--redraw)
  (add-hook 'window-size-change-functions #'zettel-workspace-splash--fit nil t))

(defun zettel-workspace-splash-buffer ()
  "Return Zettel's splash buffer, made and drawn when there is none."
  (let ((buffer (get-buffer-create zettel-workspace-splash-buffer-name)))
    (with-current-buffer buffer
      (unless (derived-mode-p 'zettel-workspace-splash-mode)
        (zettel-workspace-splash-mode)
        (zettel-workspace-splash--redraw)))
    buffer))

(defun zettel-workspace-splash--live ()
  "Return Zettel's own splash buffer, or nil when there is none."
  (when-let* ((buffer (get-buffer zettel-workspace-splash-buffer-name)))
    (and (with-current-buffer buffer (derived-mode-p 'zettel-workspace-splash-mode))
         buffer)))

(defun zettel-workspace-splash--roster-updated (_roster)
  "Show the roster's release on an open splash, when it is a new one."
  (when-let* ((buffer (zettel-workspace-splash--live)))
    (with-current-buffer buffer
      (unless (equal (nth 2 zettel-workspace-splash--drawn) (zettel-workspace-splash-title))
        (zettel-workspace-splash--redraw)))))

(defun zettel-workspace-splash-install ()
  "Make the splash what a window with nothing else shows, and redraw an open one.
A configuration that chose another buffer for such a window keeps it."
  (when (eq zettel-perspectives-fallback-buffer-function #'zettel-perspectives-scratch-buffer)
    (setq zettel-perspectives-fallback-buffer-function #'zettel-workspace-splash-buffer))
  (add-hook 'zettel-workspace-roster-update-functions #'zettel-workspace-splash--roster-updated)
  (let ((buffer (zettel-workspace-splash--live)))
    (zettel-workspace--log zettel-workspace-splash--log-scope
                           "elisp.splash.own: fallback={fallback} open={open}"
                           :fallback (prin1-to-string zettel-perspectives-fallback-buffer-function)
                           :open (and buffer t))
    (when buffer
      (with-current-buffer buffer
        (zettel-workspace-splash--redraw)))))

(zettel-workspace-splash-install)

(provide 'splash)

;;; splash.el ends here
