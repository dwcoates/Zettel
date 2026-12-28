;;; test-doom-adapter.el --- ERT tests for the Doom adapter -*- lexical-binding: t; -*-

;;; Commentary:

;; The adapter (src/emacs/doom/app/zettel/) is the one place Doom's names are allowed,
;; and this is the one test file that stands in for them.  Every name of
;; Doom's is bound inside a test, never for the rest of the run.

;;; Code:

(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

(defconst zettel-doom-test--directory
  (expand-file-name "../doom/app/zettel/" (file-name-directory (or load-file-name buffer-file-name)))
  "The adapter's directory, captured at load time.")

(defvar +doom-dashboard-ascii-banner-fn)
(defvar +doom-dashboard-functions)
(defvar +doom-dashboard-menu-sections)
(defvar +doom-dashboard-mode-hook)
(defvar +doom-dashboard-name)
(defvar +doom-dashboard--width)
(defvar doom-env-file)
(defvar doom-version)

(defvar zettel-doom-test--modules nil "The Doom modules the stubbed `modulep!' has.")

(defconst zettel-doom-test--widgets
  '(doom-dashboard-widget-banner doom-dashboard-widget-shortmenu
    doom-dashboard-widget-loaded doom-dashboard-widget-footer)
  "Doom's own dashboard widgets, in its order.")

(defmacro zettel-doom-test--with-doom (modules &rest body)
  "Run BODY with Doom's MODULES on, and the adapter's settings put back after.
The dashboard's name is no buffer's; its redraws are recorded in `reloads'
and centering pads to the width as Doom's does."
  (declare (indent 1))
  `(let ((zettel-doom-test--modules ,modules)
         (reloads nil)
         (+doom-dashboard-name "zettel-doom-test-no-such-buffer")
         (+doom-dashboard--width 80)
         (+doom-dashboard-ascii-banner-fn nil)
         (+doom-dashboard-menu-sections nil)
         (+doom-dashboard-functions zettel-doom-test--widgets)
         (+doom-dashboard-mode-hook nil)
         (doom-env-file "/doom/env")
         (doom-version "2.1.0")
         (after-load-alist nil)
         (zettel-startup-idle-hook nil)
         (zettel-workspace-daemon-editor-env-names nil)
         (zettel-workspace-env-file zettel-workspace-env-file)
         (zettel-workspace-escape-function zettel-workspace-escape-function)
         (zettel-workspace-roster-update-functions nil)
         (zettel-workspace-roster-view nil)
         (zettel-workspace-sibling-popup-side-function zettel-workspace-sibling-popup-side-function)
         (zettel-workspace-splash-buffer-name zettel-workspace-splash-buffer-name)
         (zettel-workspace-terminal-toggle-function zettel-workspace-terminal-toggle-function)
         (zettel-workspace-terminal-toggle-keys zettel-workspace-terminal-toggle-keys))
     (cl-letf (((symbol-function 'modulep!)
                (cons 'macro (lambda (_group module) (list 'memq (list 'quote module)
                                                           'zettel-doom-test--modules))))
               ((symbol-function '+doom-dashboard--center)
                (lambda (len s) (concat (make-string (ceiling (max 0 (- len (length s))) 2) ?\s) s)))
               ((symbol-function '+doom-dashboard-reload)
                (lambda (&optional force) (push force reloads))))
       ,@body)))

(defun zettel-doom-test--load ()
  "Load the adapter's screens and popups, as adapter.el does."
  (load (expand-file-name "adapter-ui.el" zettel-doom-test--directory) nil t t))

;;;; ---- What the adapter sets ----

(ert-deftest zettel-doom-test-adapter-points-the-seams-at-doom ()
  "With every module on, each seam names Doom's own version."
  (zettel-doom-test--with-doom '(popup vterm doom-dashboard)
    (zettel-doom-test--load)
    (should (equal zettel-workspace-env-file "/doom/env"))
    (should (member "DOOMDIR" zettel-workspace-daemon-editor-env-names))
    (should (eq zettel-workspace-escape-function 'doom/escape))
    (should (eq zettel-workspace-sibling-popup-side-function
                '+popup-display-buffer-stacked-side-window-fn))
    (should (eq zettel-workspace-terminal-toggle-function '+vterm/toggle))
    (should (equal zettel-workspace-terminal-toggle-keys "SPC o t"))
    (should (equal zettel-workspace-splash-buffer-name +doom-dashboard-name))
    (should (equal zettel-startup-idle-hook '(+zettel-first-hooks-run)))))

(ert-deftest zettel-doom-test-adapter-keeps-zettel-s-own-where-a-module-is-off ()
  "A module that is off leaves its seam at Zettel's own."
  (zettel-doom-test--with-doom nil
    (zettel-doom-test--load)
    (should (eq zettel-workspace-sibling-popup-side-function
                'zettel-workspace-sibling-popup-side-window))
    (should (eq zettel-workspace-terminal-toggle-function 'zettel-workspace-terminal-toggle))
    (should-not zettel-workspace-terminal-toggle-keys)
    (should-not (equal zettel-workspace-splash-buffer-name +doom-dashboard-name))))

;;;; ---- The dashboard ----

(ert-deftest zettel-doom-test-dashboard-is-dressed-when-splash-loads ()
  "The dashboard is dressed at splash.el's load, and never before Zettel's."
  (zettel-doom-test--with-doom '(doom-dashboard)
    (cl-letf (((symbol-value 'features) (remq 'splash features)))
      (zettel-doom-test--load)
      (should-not +doom-dashboard-ascii-banner-fn)
      (provide 'splash)
      (should (eq +doom-dashboard-ascii-banner-fn #'+zettel-dashboard-draw-banner)))))

(ert-deftest zettel-doom-test-dashboard-without-its-module-is-skipped ()
  "Without `:ui doom-dashboard' nothing is set or hooked, and the skip is logged."
  (let (logged)
    (zettel-doom-test--with-doom nil
      (cl-letf (((symbol-function 'zettel-workspace--emit-log)
                 (zettel-workspace-test--record-into logged)))
        (zettel-doom-test--load))
      (should-not +doom-dashboard-ascii-banner-fn)
      (should-not +doom-dashboard-mode-hook)
      (should-not zettel-workspace-roster-update-functions)
      (should-not reloads))
    (should (equal logged '("elisp.splash.install: skipped, :ui doom-dashboard is not enabled")))))

(ert-deftest zettel-doom-test-dashboard-install-sets-the-dashboard-variables ()
  "Installing sets Doom's banner function, shortcuts, width and widgets."
  (zettel-doom-test--with-doom '(doom-dashboard)
    (zettel-doom-test--load)
    (should (eq +doom-dashboard-ascii-banner-fn #'+zettel-dashboard-draw-banner))
    (should (equal +doom-dashboard-menu-sections (+zettel-dashboard-menu-sections)))
    (should (= +doom-dashboard--width (zettel-workspace-splash-banner-width)))
    (should (memq #'+zettel-dashboard-widget-settings +doom-dashboard-functions))
    (should (memq #'+zettel-dashboard-install-mode-name +doom-dashboard-mode-hook))
    (should (memq #'+zettel-dashboard--roster-updated zettel-workspace-roster-update-functions))))

(ert-deftest zettel-doom-test-dashboard-menu-takes-doom-s-shape ()
  "Each shortcut carries an icon form and its command, as Doom reads them."
  (zettel-doom-test--with-doom '(doom-dashboard)
    (zettel-doom-test--load)
    (should (equal (car +doom-dashboard-menu-sections)
                   '("Add a project"
                     :icon (nerd-icons-octicon "nf-oct-file_directory" :face 'doom-dashboard-menu-title)
                     :action zettel-workspace-add-project-workspace)))
    (should (= (length +doom-dashboard-menu-sections) (length zettel-workspace-splash-menu)))))

(ert-deftest zettel-doom-test-dashboard-banner-is-one-centered-block-in-doom-s-face ()
  "The banner's lines are centered on the dashboard's width, in Doom's face."
  (zettel-doom-test--with-doom '(doom-dashboard)
    (zettel-doom-test--load)
    (let* ((width (zettel-workspace-splash-banner-width))
           (+doom-dashboard--width (+ 10 width)))
      (with-temp-buffer
        (+zettel-dashboard-draw-banner)
        (let ((lines (split-string (buffer-string) "\n" t)))
          (should (= (length lines) (length zettel-workspace-splash-banner)))
          (should (cl-every (lambda (line) (= (length line) (+ 5 width))) lines)))
        (should (eq (get-text-property 1 'face) 'doom-dashboard-banner))))))

(ert-deftest zettel-doom-test-dashboard-settings-is-a-centered-button ()
  "The Settings widget is one button, centered on the dashboard's width."
  (zettel-doom-test--with-doom '(doom-dashboard)
    (zettel-doom-test--load)
    (let ((+doom-dashboard--width 80))
      (with-temp-buffer
        (+zettel-dashboard-widget-settings)
        (should (equal (buffer-string)
                       (concat (make-string (ceiling (- 80 (length "  Settings  ")) 2) ?\s)
                               "  Settings  \n")))
        (should (button-at (- (point-max) 4)))))))

(ert-deftest zettel-doom-test-dashboard-settings-goes-right-after-the-banner-once ()
  "The Settings widget follows Doom's banner, and a second install adds none."
  (zettel-doom-test--with-doom '(doom-dashboard)
    (zettel-doom-test--load)
    (let ((once (+zettel-dashboard--with-settings zettel-doom-test--widgets)))
      (should (equal once '(doom-dashboard-widget-banner +zettel-dashboard-widget-settings
                            doom-dashboard-widget-shortmenu doom-dashboard-widget-loaded
                            doom-dashboard-widget-footer)))
      (should (equal (+zettel-dashboard--with-settings once) once)))))

(ert-deftest zettel-doom-test-dashboard-install-draws-the-menu-through-zettel-s-widget ()
  "Installing puts Zettel's menu widget in Doom's place, once, keeping the order."
  (zettel-doom-test--with-doom '(doom-dashboard)
    (zettel-doom-test--load)
    (let ((widgets '(doom-dashboard-widget-banner +zettel-dashboard-widget-settings
                     +zettel-dashboard-widget-menu
                     doom-dashboard-widget-loaded doom-dashboard-widget-footer)))
      (should (equal +doom-dashboard-functions widgets))
      (should (equal (+zettel-dashboard--widgets widgets) widgets)))))

(ert-deftest zettel-doom-test-dashboard-menu-leaves-out-the-blank-before-its-icons ()
  "Doom's menu is drawn two columns narrower, and the width is put back after."
  (zettel-doom-test--with-doom '(doom-dashboard)
    (zettel-doom-test--load)
    (let ((+doom-dashboard--width 80) widths)
      (cl-letf (((symbol-function 'doom-dashboard-widget-shortmenu)
                 (lambda () (push +doom-dashboard--width widths))))
        (+zettel-dashboard-widget-menu))
      (should (equal widths '(78)))
      (should (= +doom-dashboard--width 80)))))

(ert-deftest zettel-doom-test-dashboard-widgets-without-a-banner-are-fatal ()
  "Doom's widgets with no banner to follow signal, naming the list."
  (let (fatals)
    (zettel-doom-test--with-doom '(doom-dashboard)
      (zettel-doom-test--load)
      (cl-letf (((symbol-function 'zettel-workspace--emit-fatal)
                 (zettel-workspace-test--fatal-into fatals)))
        (should-error (+zettel-dashboard--with-settings '(doom-dashboard-widget-footer)))))
    (should (equal fatals '("elisp.splash.widgets: no banner widget functions=(doom-dashboard-widget-footer)")))))

(ert-deftest zettel-doom-test-dashboard-mode-name-carries-both-versions ()
  "The mode name is Doom's version, then LEARN's once a release is pushed."
  (zettel-doom-test--with-doom '(doom-dashboard)
    (zettel-doom-test--load)
    (should (equal (+zettel-dashboard-mode-name) "DOOM v2.1.0 LEARN"))
    (let ((zettel-workspace-roster-view '(:version (:text "0.230.1"))))
      (should (equal (+zettel-dashboard-mode-name) "DOOM v2.1.0 LEARN v0.230.1")))))

(ert-deftest zettel-doom-test-dashboard-open-is-redrawn-and-renamed ()
  "An open dashboard is redrawn, forced, and takes the LEARN mode name."
  (zettel-doom-test--with-doom '(doom-dashboard)
    (zettel-workspace-test--with-temp-buffer "zettel-doom-test-dashboard"
      (let ((+doom-dashboard-name "zettel-doom-test-dashboard"))
        (zettel-doom-test--load)
        (should (equal reloads '(force)))
        (should (equal mode-name '(:eval (+zettel-dashboard-mode-name))))))))

(ert-deftest zettel-doom-test-dashboard-closed-is-not-redrawn ()
  "With no dashboard open, installing redraws nothing, and logs that."
  (let (logged)
    (zettel-doom-test--with-doom '(doom-dashboard)
      (cl-letf (((symbol-function 'zettel-workspace--emit-log)
                 (zettel-workspace-test--record-into logged)))
        (zettel-doom-test--load))
      (should-not reloads))
    (should (string-match-p "elisp.splash.install: width=[0-9]+ dashboard=nil" (car logged)))))

(ert-deftest zettel-doom-test-dashboard-roster-update-redraws-its-mode-line ()
  "A roster push redraws an open dashboard's mode line, and touches no other."
  (dolist (case '(("zettel-doom-test-dashboard" . ("zettel-doom-test-dashboard"))
                  ("zettel-doom-test-no-such-buffer" . nil)))
    (let (updated)
      (zettel-doom-test--with-doom '(doom-dashboard)
        (zettel-doom-test--load)
        (zettel-workspace-test--with-temp-buffer "zettel-doom-test-dashboard"
          (let ((+doom-dashboard-name (car case)))
            (cl-letf (((symbol-function 'force-mode-line-update)
                       (lambda (&optional _all) (push (buffer-name) updated))))
              (+zettel-dashboard--roster-updated nil)))))
      (should (equal updated (cdr case))))))

;;;; ---- Doom's setup for the first file and buffer ----

(defvar zettel-doom-test--file-hook nil "Stands in for `doom-first-file-hook'.")
(defvar zettel-doom-test--buffer-hook nil "Stands in for `doom-first-buffer-hook'.")
(defvar zettel-doom-test--ran nil "Every function the stubbed `doom-run-hook' ran, in order.")
(defvar zettel-doom-test--next nil "Every function given the idle run's next turn.")

(defun zettel-doom-test--one () "Stand in for a first-use function.")
(defun zettel-doom-test--two () "Stand in for a first-use function.")
(defun zettel-doom-test--three () "Stand in for a first-use function.")

(defmacro zettel-doom-test--with-first-hooks (&rest body)
  "Run BODY with stand-in first hooks, empty at first, and a stubbed Doom runner."
  (declare (indent 0))
  `(zettel-doom-test--with-doom nil
     (zettel-doom-test--load)
     (let ((+zettel-first-hooks '(zettel-doom-test--file-hook zettel-doom-test--buffer-hook))
           (zettel-doom-test--file-hook nil)
           (zettel-doom-test--buffer-hook nil)
           (zettel-doom-test--next nil)
           (zettel-doom-test--ran nil))
       (cl-letf (((symbol-function 'doom-run-hook)
                  (lambda (function)
                    (setq zettel-doom-test--ran (append zettel-doom-test--ran (list function)))
                    (funcall function)))
                 ((symbol-function 'zettel-workspace-startup-idle-next)
                  (lambda (function) (push function zettel-doom-test--next))))
         ,@body))))

(ert-deftest zettel-doom-test-first-hooks-are-doom-s-file-then-buffer ()
  "The hooks taken are Doom's own two, file first."
  (zettel-doom-test--with-doom nil
    (zettel-doom-test--load)
    (should (equal +zettel-first-hooks '(doom-first-file-hook doom-first-buffer-hook)))))

(ert-deftest zettel-doom-test-first-hooks-run-one-function-a-turn ()
  "Each run runs one function, file hook first, and leaves the rest on the hooks."
  (zettel-doom-test--with-first-hooks
    (setq zettel-doom-test--file-hook '(zettel-doom-test--one zettel-doom-test--two)
          zettel-doom-test--buffer-hook '(zettel-doom-test--three))
    (+zettel-first-hooks-run)
    (should (equal zettel-doom-test--ran '(zettel-doom-test--one)))
    (should (equal zettel-doom-test--file-hook '(zettel-doom-test--two)))
    (+zettel-first-hooks-run)
    (should-not zettel-doom-test--file-hook)
    (+zettel-first-hooks-run)
    (should (equal zettel-doom-test--ran
                   '(zettel-doom-test--one zettel-doom-test--two zettel-doom-test--three)))
    (should-not zettel-doom-test--buffer-hook)))

(ert-deftest zettel-doom-test-first-hooks-ask-for-a-turn-only-while-any-is-owed ()
  "A run asks for the next turn while a function is still owed, and not after the last."
  (zettel-doom-test--with-first-hooks
    (setq zettel-doom-test--file-hook '(zettel-doom-test--one)
          zettel-doom-test--buffer-hook '(zettel-doom-test--two))
    (+zettel-first-hooks-run)
    (should (equal zettel-doom-test--next '(+zettel-first-hooks-run)))
    (+zettel-first-hooks-run)
    (should (equal zettel-doom-test--next '(+zettel-first-hooks-run)))))

(ert-deftest zettel-doom-test-first-hooks-take-every-form-a-hook-can-have ()
  "A bare function is one function, and t, the global value's mark, is none."
  (dolist (case '((zettel-doom-test--one . (zettel-doom-test--one))
                  ((lambda () nil) . ((lambda () nil)))
                  ((t zettel-doom-test--one) . (zettel-doom-test--one))
                  ((t) . nil)))
    (zettel-doom-test--with-first-hooks
      (setq zettel-doom-test--file-hook (car case))
      (+zettel-first-hooks-run)
      (should (equal zettel-doom-test--ran (cdr case)))
      (should-not zettel-doom-test--file-hook))))

(ert-deftest zettel-doom-test-first-hooks-never-run-a-function-twice ()
  "A function that sets Doom's own path off finds itself off the hook already."
  (zettel-doom-test--with-first-hooks
    (let* ((seen 'unset)
           (function (lambda () (setq seen zettel-doom-test--file-hook))))
      (setq zettel-doom-test--file-hook (list function 'zettel-doom-test--one))
      (+zettel-first-hooks-run)
      (should (equal seen '(zettel-doom-test--one))))))

(ert-deftest zettel-doom-test-first-hooks-failure-is-recorded-and-the-rest-are-owed ()
  "A function that signals is off its hook, recorded by name and signalled on.
The function after it still has its turn."
  (zettel-doom-test--with-first-hooks
    (setq zettel-doom-test--file-hook '(zettel-doom-test--boom zettel-doom-test--one))
    (let ((errors nil))
      (cl-letf (((symbol-function 'zettel-doom-test--boom) (lambda () (error "Boom")))
                ((symbol-function 'zettel-workspace--emit-error)
                 (zettel-workspace-test--record-into errors)))
        (should-error (+zettel-first-hooks-run)))
      (should (equal zettel-doom-test--file-hook '(zettel-doom-test--one)))
      (should (equal zettel-doom-test--next '(+zettel-first-hooks-run)))
      (should (string-match-p
               "hook=zettel-doom-test--file-hook function=zettel-doom-test--boom failed"
               (car errors))))))

(ert-deftest zettel-doom-test-first-hooks-log-one-info-record ()
  "A run records one INFO line: the hook, the function and the milliseconds."
  (zettel-doom-test--with-first-hooks
    (setq zettel-doom-test--buffer-hook '(zettel-doom-test--one))
    (let ((infos nil))
      (cl-letf (((symbol-function 'zettel-workspace--emit-info)
                 (zettel-workspace-test--record-into infos)))
        (+zettel-first-hooks-run))
      (should (= (length infos) 1))
      (should (string-match-p
               "\\`elisp.startup.first-hooks-idle hook=zettel-doom-test--buffer-hook ran=zettel-doom-test--one ms=[0-9]+\\'"
               (car infos))))))

(ert-deftest zettel-doom-test-first-hooks-log-when-there-is-nothing-to-run ()
  "A run that finds every hook already run says so, and asks for no further turn."
  (zettel-doom-test--with-first-hooks
    (let ((logged nil))
      (cl-letf (((symbol-function 'zettel-workspace--emit-log)
                 (zettel-workspace-test--record-into logged)))
        (+zettel-first-hooks-run))
      (should-not zettel-doom-test--next)
      (should (string-prefix-p "elisp.startup.first-hooks-idle ran=none" (car logged))))))

;;;; ---- `doom doctor' ----

(defun zettel-doom-test--doctor (issues)
  "Load the adapter's doctor with the checks finding ISSUES.
Return what it reported, as (REPORTER . TEXT) pairs, oldest first."
  (let ((load-path load-path)
        (reported nil))
    (cl-letf (((symbol-function 'warn!)
               (lambda (&rest args) (push (cons 'warn! (apply #'format args)) reported)))
              ((symbol-function 'error!)
               (lambda (&rest args) (push (cons 'error! (apply #'format args)) reported)))
              ((symbol-function 'zettel-workspace--doctor-emit) #'ignore)
              ((symbol-function 'zettel-workspace-doctor-issues) (lambda () issues)))
      (load (expand-file-name "doctor.el" zettel-doom-test--directory) nil t t))
    (nreverse reported)))

(ert-deftest zettel-doom-test-doctor-reports-each-finding-through-doom ()
  "An error goes to Doom's `error!' and a warning to its `warn!'."
  (should (equal (zettel-doom-test--doctor '((error . "100% broken") (warn . "odd")))
                 '((error! . "100% broken") (warn! . "odd")))))

(ert-deftest zettel-doom-test-doctor-without-findings-reports-nothing ()
  "A Zettel with nothing wrong reports nothing."
  (should-not (zettel-doom-test--doctor nil)))

(ert-deftest zettel-doom-test-doctor-loads-a-source-and-records-what-came-of-it ()
  "Each source's load is recorded: loaded, missing, or failed and signalled."
  (zettel-doom-test--doctor nil)
  (dolist (case '(("core.el" ignore "outcome=loaded")
                  ("no-such-source.el" ignore "outcome=skipped reason=missing")
                  ("core.el" error "outcome=failed")))
    (let ((records nil))
      (cl-letf (((symbol-function 'load) (lambda (&rest _) (funcall (nth 1 case) "Boom")))
                ((symbol-function 'zettel-workspace--doctor-emit)
                 (lambda (message)
                   (push (zettel-workspace-log-site-render (car message) (cdr message)) records))))
        (if (eq (nth 1 case) 'error)
            (should-error (+zettel-doctor-load-source (car case)))
          (+zettel-doctor-load-source (car case))))
      (should (string-search (nth 2 case) (car records))))))

(provide 'test-doom-adapter)

;;; test-doom-adapter.el ends here
