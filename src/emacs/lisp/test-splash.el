;;; test-splash.el --- ERT tests for Zettel splash.el -*- lexical-binding: t; -*-

;;; Commentary:

;; What the splash shows, how it is drawn for a window, and when it is drawn
;; again.  Doom's dashboard, which shows the same things, is the adapter's
;; (test-doom-adapter.el).

;;; Code:

(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

(defmacro zettel-workspace-test-splash--with-splash (&rest body)
  "Run BODY with no splash buffer open and no release pushed; kill it after."
  (declare (indent 0))
  `(let ((zettel-workspace-splash-buffer-name "*test-splash*")
         (zettel-workspace-roster-view nil))
     (unwind-protect (progn ,@body)
       (when (get-buffer "*test-splash*") (kill-buffer "*test-splash*")))))

(defun zettel-workspace-test-splash--text ()
  "Return the splash buffer's text."
  (with-current-buffer (zettel-workspace-splash-buffer) (buffer-string)))

(defun zettel-workspace-test-splash--draw (width height)
  "Draw the splash for a window of WIDTH by HEIGHT and return its text."
  (with-current-buffer (zettel-workspace-splash-buffer)
    (zettel-workspace-splash--draw width height)
    (buffer-string)))

(defun zettel-workspace-test-splash--button-at-point ()
  "Return the label of the button at the splash's point, or nil."
  (with-current-buffer (zettel-workspace-splash-buffer)
    (let ((button (button-at (point)))) (and button (button-label button)))))

;;;; ---- What it shows ----

(ert-deftest zettel-workspace-test-splash-banner-width-is-its-longest-line ()
  "The banner's width is the length of its longest line."
  (should (= (zettel-workspace-splash-banner-width)
             (apply #'max (mapcar #'length zettel-workspace-splash-banner)))))

(ert-deftest zettel-workspace-test-splash-banner-names-emacs-beneath ()
  "The banner has an E M A C S line under the letters."
  (should (seq-some (lambda (line) (string-search "E M A C S" line)) zettel-workspace-splash-banner)))

(ert-deftest zettel-workspace-test-splash-banner-letters-stand-on-its-center ()
  "Every row's ink is within three columns of the banner's center.
Centering the block then centers the letters, not only their widest row."
  (let ((width (zettel-workspace-splash-banner-width)))
    (dolist (line zettel-workspace-splash-banner)
      (let ((left (string-match "[^ ]" line))
            (right (- width (length (string-trim-right line)))))
        (ert-info (line :prefix "row: ")
          (should (<= (abs (- left right)) 6)))))))

(ert-deftest zettel-workspace-test-splash-banner-lines-are-one-width ()
  "Every line is padded to the banner's width, so they center as one block."
  (let ((lines (zettel-workspace-splash-banner-lines)))
    (should (cl-every (lambda (line) (= (length line) (zettel-workspace-splash-banner-width))) lines))
    (should (equal (mapcar #'string-trim-right lines)
                   (mapcar #'string-trim-right zettel-workspace-splash-banner)))))

(ert-deftest zettel-workspace-test-splash-menu-in-order ()
  "The shortcuts are the five Zettel ones, Add a project first."
  (should (equal (mapcar #'car zettel-workspace-splash-menu)
                 '("Add a project" "New project workspace" "Open workspace"
                   "Re-open a finished workspace" "Help"))))

(ert-deftest zettel-workspace-test-splash-menu-runs-commands ()
  "Every shortcut runs an interactive command, the one its label names."
  (should (equal (mapcar #'caddr zettel-workspace-splash-menu)
                 '(zettel-workspace-add-project-workspace zettel-workspace-create-workspace-in-repository
                   zettel-workspace-switch-to-project zettel-workspace-open-workspace zettel-workspace-input-help)))
  (dolist (entry zettel-workspace-splash-menu)
    (should (commandp (caddr entry)))))

(ert-deftest zettel-workspace-test-splash-title-with-a-release ()
  "With a release pushed, the title carries it."
  (let ((zettel-workspace-roster-view '(:version (:text "0.230.1"))))
    (should (equal (zettel-workspace-splash-title) "LEARN v0.230.1"))))

(ert-deftest zettel-workspace-test-splash-title-before-a-release ()
  "Before the roster brings a release, the title is the name alone."
  (let ((zettel-workspace-roster-view nil))
    (should (equal (zettel-workspace-splash-title) "LEARN"))))

(ert-deftest zettel-workspace-test-splash-settings-button-opens-settings ()
  "Pushing the Settings button opens the Settings page."
  (let (opened)
    (cl-letf (((symbol-function 'zettel-workspace-settings) (lambda () (push t opened))))
      (with-temp-buffer
        (insert (zettel-workspace-splash-settings-button))
        (push-button (point-min))))
    (should opened)))

;;;; ---- Drawing it ----

(ert-deftest zettel-workspace-test-splash-draws-the-banner-the-buttons-and-the-version ()
  "A wide splash shows the banner, Settings, every shortcut and the version."
  (zettel-workspace-test-splash--with-splash
    (let ((text (zettel-workspace-test-splash--draw 200 50)))
      (dolist (part (append (zettel-workspace-splash-banner-lines) '("Settings")
                            (mapcar #'car zettel-workspace-splash-menu) '("LEARN\n")))
        (should (string-search part text))))))

(ert-deftest zettel-workspace-test-splash-too-narrow-for-the-banner-shows-the-name ()
  "A window narrower than the banner gets the name, never a cut banner."
  (zettel-workspace-test-splash--with-splash
    (let ((text (zettel-workspace-test-splash--draw (1- (zettel-workspace-splash-banner-width)) 50)))
      (should (string-search "L E A R N" text))
      (should-not (string-search "E M A C S" text)))))

(ert-deftest zettel-workspace-test-splash-centers-each-block-in-any-window ()
  "A block's lines are aligned to the window's center, half its width before."
  (zettel-workspace-test-splash--with-splash
    (let ((text (zettel-workspace-test-splash--draw 200 1)))
      (should (equal (get-text-property 0 'line-prefix text)
                     `(space :align-to (- center ,(/ (zettel-workspace-splash-banner-width) 2.0))))))))

(ert-deftest zettel-workspace-test-splash-centers-down-the-window ()
  "The splash stands in the middle of the window's height."
  (zettel-workspace-test-splash--with-splash
    (let* ((lines (length (split-string (zettel-workspace-test-splash--draw 200 1) "\n" nil)))
           (text (zettel-workspace-test-splash--draw 200 (+ (1- lines) 10))))
      (should (= (string-match "[^\n]" text) 5)))))

(ert-deftest zettel-workspace-test-splash-row-runs-its-command ()
  "Pushing a shortcut runs its command."
  (zettel-workspace-test-splash--with-splash
    (let (ran)
      (cl-letf (((symbol-function 'zettel-workspace-input-help)
                 (lambda () (interactive) (push t ran))))
        (with-current-buffer (zettel-workspace-splash-buffer)
          (goto-char (point-min))
          (search-forward "Help")
          (push-button (1- (point)))))
      (should ran))))

(ert-deftest zettel-workspace-test-splash-row-names-the-command-s-key ()
  "A shortcut shows the key that runs it."
  (let ((map (make-sparse-keymap)))
    (define-key map (kbd "C-c 9") #'zettel-workspace-input-help)
    (with-temp-buffer
      (use-local-map map)
      (should (string-suffix-p " C-c 9" (zettel-workspace-splash--menu-row
                                         "Help" "nf-oct-question" 'zettel-workspace-input-help))))))

(ert-deftest zettel-workspace-test-splash-row-without-a-key-names-the-command ()
  "A shortcut whose command has no key shows how to run it by name."
  (with-temp-buffer
    (should (string-suffix-p " M-x zettel-workspace-test-splash--unbound"
                             (zettel-workspace-splash--menu-row
                              "Help" "nf-oct-question" 'zettel-workspace-test-splash--unbound)))))

(ert-deftest zettel-workspace-test-splash-row-without-nerd-icons-has-no-icon ()
  "Without nerd-icons a shortcut begins with its label."
  (cl-letf (((symbol-function 'zettel-workspace-splash--icon) #'ignore))
    (should (string-prefix-p "Help" (zettel-workspace-splash--menu-row
                                     "Help" "nf-oct-question" 'zettel-workspace-input-help)))))

(ert-deftest zettel-workspace-test-splash-row-shows-its-icon-before-its-label ()
  "With an icon to show, a shortcut begins with it."
  (cl-letf (((symbol-function 'zettel-workspace-splash--icon) (lambda (_name) "@")))
    (should (string-prefix-p "@  Help" (zettel-workspace-splash--menu-row
                                        "Help" "nf-oct-question" 'zettel-workspace-input-help)))))

(ert-deftest zettel-workspace-test-splash-icon-is-nil-without-the-package ()
  "There is no icon where nerd-icons is not installed."
  (cl-letf (((symbol-function 'require) #'ignore))
    (should-not (zettel-workspace-splash--icon "nf-oct-plus"))))

(ert-deftest zettel-workspace-test-splash-icon-is-nil-without-its-font ()
  "There is no icon where no font can show it."
  (cl-letf (((symbol-function 'require) (lambda (&rest _) t))
            ((symbol-function 'nerd-icons-octicon) (lambda (&rest _) "@"))
            ((symbol-function 'char-displayable-p) #'ignore))
    (should-not (zettel-workspace-splash--icon "nf-oct-plus"))))

(ert-deftest zettel-workspace-test-splash-point-starts-on-the-first-shortcut ()
  "A new splash puts point on its first shortcut."
  (zettel-workspace-test-splash--with-splash
    (should (equal (zettel-workspace-test-splash--button-at-point) "Add a project"))))

(ert-deftest zettel-workspace-test-splash-redraw-keeps-point-on-its-button ()
  "Drawing the splash again leaves point on the button it was on."
  (zettel-workspace-test-splash--with-splash
    (with-current-buffer (zettel-workspace-splash-buffer)
      (forward-button 2))
    (zettel-workspace-test-splash--draw 200 50)
    (should (equal (zettel-workspace-test-splash--button-at-point) "Open workspace"))))

;;;; ---- When it is drawn ----

(defmacro zettel-workspace-test-splash--counting-draws (&rest body)
  "Run BODY and return each (WIDTH HEIGHT) the splash was drawn for, oldest first."
  (declare (indent 0))
  `(let ((draw (symbol-function 'zettel-workspace-splash--draw))
         (draws nil))
     (cl-letf (((symbol-function 'zettel-workspace-splash--draw)
                (lambda (width height) (push (list width height) draws) (funcall draw width height))))
       ,@body)
     (nreverse draws)))

(ert-deftest zettel-workspace-test-splash-fit-draws-for-the-window-once ()
  "A window is drawn for at its own size, and not again while that stands."
  (zettel-workspace-test-splash--with-splash
    (save-window-excursion
      (switch-to-buffer (zettel-workspace-splash-buffer))
      (setq zettel-workspace-splash--drawn nil)
      (should (equal (zettel-workspace-test-splash--counting-draws
                       (zettel-workspace-splash--fit (selected-window))
                       (zettel-workspace-splash--fit (selected-window)))
                     (list (list (window-body-width) (window-body-height))))))))

(ert-deftest zettel-workspace-test-splash-follows-its-window-s-size ()
  "The splash is fitted whenever a window showing it changes size."
  (zettel-workspace-test-splash--with-splash
    (with-current-buffer (zettel-workspace-splash-buffer)
      (should (memq #'zettel-workspace-splash--fit window-size-change-functions))
      (should (local-variable-p 'window-size-change-functions)))))

(ert-deftest zettel-workspace-test-splash-roster-update-shows-a-new-release ()
  "A roster push with a new release puts it on an open splash."
  (zettel-workspace-test-splash--with-splash
    (zettel-workspace-splash-buffer)
    (let ((zettel-workspace-roster-view '(:version (:text "1.0.0"))))
      (zettel-workspace-splash--roster-updated nil)
      (should (string-search "LEARN v1.0.0" (zettel-workspace-test-splash--text))))))

(ert-deftest zettel-workspace-test-splash-roster-update-with-the-same-release-draws-nothing ()
  "A roster push whose release is already shown leaves the splash alone."
  (zettel-workspace-test-splash--with-splash
    (zettel-workspace-splash-buffer)
    (should-not (zettel-workspace-test-splash--counting-draws
                  (zettel-workspace-splash--roster-updated nil)))))

(ert-deftest zettel-workspace-test-splash-roster-update-without-a-splash-makes-none ()
  "A roster push with no splash open makes none."
  (zettel-workspace-test-splash--with-splash
    (zettel-workspace-splash--roster-updated nil)
    (should-not (get-buffer zettel-workspace-splash-buffer-name))))

(ert-deftest zettel-workspace-test-splash-roster-update-leaves-another-splash-alone ()
  "A buffer of the splash's name that is not Zettel's is never drawn in."
  (zettel-workspace-test-splash--with-splash
    (with-current-buffer (get-buffer-create "*test-splash*") (insert "theirs"))
    (zettel-workspace-splash--roster-updated nil)
    (should (equal (with-current-buffer "*test-splash*" (buffer-string)) "theirs"))))

;;;; ---- The buffer ----

(ert-deftest zettel-workspace-test-splash-buffer-is-made-once ()
  "Asking for the splash twice answers one buffer, drawn once."
  (zettel-workspace-test-splash--with-splash
    (should (= (length (zettel-workspace-test-splash--counting-draws
                         (should (eq (zettel-workspace-splash-buffer) (zettel-workspace-splash-buffer)))))
               1))))

(ert-deftest zettel-workspace-test-splash-keys-walk-the-buttons ()
  "The splash's keys move between its buttons."
  (dolist (case '(("n" . forward-button) ("<down>" . forward-button) ("TAB" . forward-button)
                  ("p" . backward-button) ("<up>" . backward-button) ("<backtab>" . backward-button)))
    (should (eq (lookup-key zettel-workspace-splash-mode-map (kbd (car case))) (cdr case)))))

;;;; ---- Installing ----

(ert-deftest zettel-workspace-test-splash-install-takes-the-default-fallback ()
  "Where nothing chose the fallback buffer, it becomes the splash."
  (zettel-workspace-test-splash--with-splash
    (let ((zettel-perspectives-fallback-buffer-function #'zettel-perspectives-scratch-buffer))
      (zettel-workspace-splash-install)
      (should (eq zettel-perspectives-fallback-buffer-function #'zettel-workspace-splash-buffer)))))

(ert-deftest zettel-workspace-test-splash-install-keeps-a-chosen-fallback ()
  "A configuration's own fallback buffer is left in place."
  (zettel-workspace-test-splash--with-splash
    (let ((zettel-perspectives-fallback-buffer-function #'current-buffer))
      (zettel-workspace-splash-install)
      (should (eq zettel-perspectives-fallback-buffer-function #'current-buffer)))))

(ert-deftest zettel-workspace-test-splash-install-redraws-an-open-splash ()
  "A load draws an open splash again, and logs that one was open."
  (zettel-workspace-test-splash--with-splash
    (zettel-workspace-splash-buffer)
    (let (logged)
      (cl-letf (((symbol-function 'zettel-workspace--emit-log)
                 (zettel-workspace-test--record-into logged)))
        (should (= (length (zettel-workspace-test-splash--counting-draws
                             (zettel-workspace-splash-install)))
                   1)))
      (should (string-match-p "elisp.splash.own: fallback=.* open=t" (car logged))))))

(provide 'test-splash)

;;; test-splash.el ends here
