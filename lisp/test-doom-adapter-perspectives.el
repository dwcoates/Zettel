;;; test-doom-adapter-perspectives.el --- Tests for doom/app/zettel, what joins Zettel to Doom -*- lexical-binding: t; -*-

;;; Commentary:

;; Doom's names exist here only as the stand-ins below: no other test file may
;; name them, as no file of Zettel's Lisp does.

;;; Code:

(require 'ert)
(require 'cl-lib)

(load (expand-file-name "test-helpers.el" (file-name-directory
                                            (or load-file-name buffer-file-name)))
      nil t)

(defvar doom-leader-map (make-sparse-keymap))
(defvar doom-leader-key "SPC")
(defvar +workspaces-main "main")
(defvar +workspace--last nil)
(defvar +workspaces-switch-project-function nil)
(defvar +workspaces-on-switch-project-behavior 'non-empty)
(defvar +popup--inhibit-transient nil)

(load (expand-file-name "../doom/app/zettel/adapter.el" zettel-workspace-test--module-dir) nil t t)

(defvar zettel-supported-p)

(defmacro zettel-doom-adapter-test--with-seams (&rest body)
  "Run BODY, then put back every variable the adapter sets."
  (declare (indent 0))
  `(let ((zettel-perspectives-external zettel-perspectives-external)
         (zettel-perspectives-main-name zettel-perspectives-main-name)
         (zettel-perspectives-project-parameter zettel-perspectives-project-parameter)
         (zettel-perspectives-fallback-buffer-function zettel-perspectives-fallback-buffer-function)
         (zettel-perspectives-real-buffers-function zettel-perspectives-real-buffers-function)
         (zettel-perspectives-remember-project-function zettel-perspectives-remember-project-function)
         (zettel-perspectives-switch-project-function zettel-perspectives-switch-project-function)
         (zettel-perspectives-tab-face zettel-perspectives-tab-face)
         (zettel-perspectives-tab-selected-face zettel-perspectives-tab-selected-face)
         (zettel-workspace-switch-remapped-commands zettel-workspace-switch-remapped-commands)
         (zettel-workspace-magit-quit-function zettel-workspace-magit-quit-function)
         (zettel-keys-leader-map-variable zettel-keys-leader-map-variable)
         (zettel-keys-leader-key zettel-keys-leader-key)
         (doom-leader-map (make-sparse-keymap)))
     ,@body))

(ert-deftest zettel-doom-adapter-test-load/sets-the-seams-before-zettel-and-joins-after ()
  "Doom's versions are in place when Zettel loads, and Doom's commands join after."
  (pcase-dolist (`(,supported ,want)
                 '((t (keys perspectives "adapter-ui" zettel composer workspaces))
                   (nil (keys perspectives "adapter-ui" zettel))))
    (ert-info ((format "Zettel's build: %s" supported))
      (let ((order nil) (load-path load-path) (zettel-supported-p supported))
        (cl-letf (((symbol-function '+zettel-set-keys) (lambda () (push 'keys order)))
                  ((symbol-function '+zettel-set-perspectives) (lambda () (push 'perspectives order)))
                  ((symbol-function 'load)
                   (lambda (file &rest _) (push (file-name-nondirectory file) order)))
                  ((symbol-function 'require) (lambda (feature &rest _) (push feature order)))
                  ((symbol-function '+zettel-set-composer-keys) (lambda () (push 'composer order)))
                  ((symbol-function '+zettel-set-doom-workspaces) (lambda () (push 'workspaces order))))
          (+zettel-load))
        (should (equal (reverse order) want))
        (should (file-exists-p (expand-file-name "zettel.el" (car (last load-path)))))))))

(ert-deftest zettel-doom-adapter-test-keys/zettels-leader-keys-go-under-dooms ()
  "Zettel's leader commands are bound in Doom's leader map and named by its key."
  (zettel-doom-adapter-test--with-seams
    (define-key doom-leader-map (kbd "o x") #'forward-char)
    ;; Act
    (+zettel-set-keys)
    (zettel-keys-leader '(("o c" "Open" ignore)))
    ;; Assert
    (should (eq (lookup-key doom-leader-map (kbd "o c")) 'ignore))
    (should (eq (lookup-key doom-leader-map (kbd "o x")) 'forward-char))
    (should (equal (zettel-keys-leader-keys) "SPC"))
    (should (eq zettel-workspace-magit-quit-function '+magit/quit-all))))

(ert-deftest zettel-doom-adapter-test-keys/dooms-newlines-send-in-the-composer ()
  "Doom's newline commands do the composer's work inside it."
  (let ((zettel-workspace-input-mode-map (make-sparse-keymap)))
    (+zettel-set-composer-keys)
    (should (eq (lookup-key zettel-workspace-input-mode-map [remap +default/newline-below])
                'zettel-workspace-input-control-return))
    (should (eq (lookup-key zettel-workspace-input-mode-map [remap +default/newline-above])
                'zettel-workspace-send-with-prefix))))

(ert-deftest zettel-doom-adapter-test-perspectives/dooms-versions-answer ()
  "Each thing Zettel asks of a configuration is answered by Doom's own."
  (zettel-doom-adapter-test--with-seams
    (+zettel-set-perspectives)
    (should zettel-perspectives-external)
    (should (equal zettel-perspectives-main-name +workspaces-main))
    (should (eq zettel-perspectives-project-parameter '+workspace-project))
    (should (eq zettel-perspectives-fallback-buffer-function 'doom-fallback-buffer))
    (should (eq zettel-perspectives-real-buffers-function 'doom-real-buffer-list))
    (should (eq zettel-perspectives-switch-project-function 'projectile-switch-project-by-name))
    (should (eq zettel-perspectives-tab-face '+workspace-tab-face))
    (should (eq zettel-perspectives-tab-selected-face '+workspace-tab-selected-face))))

(ert-deftest zettel-doom-adapter-test-perspectives/dooms-switches-run-zettels ()
  "Doom's own workspace switches run Zettel's, its numbers one lower."
  (zettel-doom-adapter-test--with-seams
    (+zettel-set-perspectives)
    (let ((map (make-sparse-keymap)))
      (zettel-workspace--fill-workspace-numerals-map map)
      (pcase-dolist (`(,theirs . ,ours)
                     '((+workspace/switch-left . zettel-workspace-switch-left)
                       (+workspace/switch-right . zettel-workspace-switch-right)
                       (+workspace/switch-to-final . zettel-workspace-switch-to-last-workspace)
                       (+workspace/other . zettel-workspace-switch-to-previous-workspace)
                       (+workspace/switch-to-0 . zettel-workspace-switch-to-workspace-1)
                       (+workspace/switch-to-8 . zettel-workspace-switch-to-workspace-9)))
        (should (eq (lookup-key map (vector 'remap theirs)) ours))
        (should (commandp ours))))))

(ert-deftest zettel-doom-adapter-test-project-name ()
  "A directory holding a workspace is named for it, and any other as before."
  (pcase-dolist (`(,ws ,want) '(("main (repo)" "main (repo)") (nil "repo")))
    (cl-letf (((symbol-function 'doom-project-root) (lambda (&optional _) "/tmp/repo/"))
              ((symbol-function 'zettel-workspace--ws-name-for-dir) (lambda (_) ws)))
      (should (equal (+zettel-project-name (lambda (&optional _) "repo") "/tmp/repo/") want)))))

(ert-deftest zettel-doom-adapter-test-message-body ()
  "A workspace message is its own text, faced for its kind, with no tabs."
  (pcase-dolist (`(,type . ,face) '((error . error) (warn . warning) (success . success)
                                    (info . font-lock-comment-face)))
    (let ((body (+zettel-message-body "Deleted 'foo' workspace" type)))
      (should (equal (substring-no-properties body) "Deleted 'foo' workspace"))
      (should (eq (get-text-property 0 'face body) face)))))

(ert-deftest zettel-doom-adapter-test-note-departure ()
  "The workspace left is Doom's last one; the nil perspective stands for main."
  (pcase-dolist (`(,from ,to ,want) '(("a" "b" "a") ("a" "a" nil) ("none" "b" "main")))
    (ert-info ((format "%s to %s" from to))
      (let ((+workspace--last nil) (persp-nil-name "none"))
        (cl-letf (((symbol-function 'zettel-perspectives-current-name) (lambda () from)))
          (should (eq (+zettel-note-departure (lambda (&rest _) 'switched) to) 'switched)))
        (should (equal +workspace--last want))))))

(ert-deftest zettel-doom-adapter-test-doom-workspaces ()
  "Doom's commands are advised, and a project switch never takes a workspace over."
  (let ((+workspaces-on-switch-project-behavior 'non-empty)
        (+workspaces-switch-project-function nil)
        (advised nil))
    (cl-letf (((symbol-function 'advice-add)
               (lambda (symbol how function &rest _) (push (list symbol how function) advised))))
      (+zettel-set-doom-workspaces))
    (should (eq +workspaces-on-switch-project-behavior t))
    (should (member '(+workspace--tabline :override zettel-workspace--tabline) advised))
    (should (member '(+workspace/display :override ignore) advised))
    (should (member '(+workspace--message-body :override +zettel-message-body) advised))
    (should (member '(doom-project-name :around +zettel-project-name) advised))
    (let ((shown nil))
      (let ((zettel-perspectives-show-project-function (lambda (dir) (setq shown dir))))
        (funcall +workspaces-switch-project-function "/tmp/p/"))
      (should (equal shown "/tmp/p/")))))

(provide 'test-doom-adapter-perspectives)

;;; test-doom-adapter-perspectives.el ends here
