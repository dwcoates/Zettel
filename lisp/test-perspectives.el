;;; test-perspectives.el --- Tests for perspectives.el -*- lexical-binding: t; -*-

;;; Commentary:

;; persp-mode is replaced by a list of names and a current one.

;;; Code:

(require 'ert)
(require 'cl-lib)

(load (expand-file-name "test-helpers.el" (file-name-directory
                                            (or load-file-name buffer-file-name)))
      nil t)

(defmacro zettel-perspectives-test--with (names current &rest body)
  "Run BODY with perspectives NAMES, standing on CURRENT.
A perspective is a cons of its name and its parameters; `made' lists the
ones BODY makes and `switched' the ones it stands on, last first."
  (declare (indent 2))
  `(let* ((persp-nil-name "none")
          (persp-names-cache (cons persp-nil-name (copy-sequence ,names)))
          (persps (mapcar #'list persp-names-cache))
          (current ,current) (made nil) (switched nil))
     (ignore made switched)
     (cl-letf (((symbol-function 'zettel-perspectives-switch)
                (symbol-function 'zettel-workspace-test--real-perspectives-switch))
               ((symbol-function 'get-current-persp) (lambda (&rest _) (assoc current persps)))
               ((symbol-function 'safe-persp-name) #'car)
               ((symbol-function 'persp-get-by-name) (lambda (name &rest _) (assoc name persps)))
               ((symbol-function 'persp-parameter)
                (lambda (param persp) (alist-get param (cdr persp))))
               ((symbol-function 'set-persp-parameter)
                (lambda (param value persp) (setf (alist-get param (cdr persp)) value)))
               ((symbol-function 'persp-add-new)
                (lambda (name)
                  (push name made)
                  (setq persp-names-cache (append persp-names-cache (list name))
                        persps (append persps (list (list name))))
                  (assoc name persps)))
               ((symbol-function 'persp-delete-other-windows) #'ignore)
               ((symbol-function 'zettel-perspectives--save-window-conf) #'ignore)
               ((symbol-function 'zettel-workspace--ws-name-for-dir) #'ignore)
               ((symbol-function 'persp-frame-switch)
                (lambda (name &rest _) (push name switched) (setq current name))))
       ,@body)))

(ert-deftest zettel-perspectives-test-names/leaves-out-the-nil-perspective ()
  "The names are persp-mode's, in order, without its nil perspective's."
  (zettel-perspectives-test--with '("main" "a") "a"
    (should (equal (zettel-perspectives-names) '("main" "a")))
    (should (equal (zettel-perspectives-current-name) "a"))
    (should (eq (zettel-perspectives-exists-p "a") t))
    (should-not (zettel-perspectives-exists-p "none"))
    (should (zettel-perspectives-protected-p "none"))
    (should-not (zettel-perspectives-protected-p "main"))))

(ert-deftest zettel-perspectives-test-switch ()
  "A switch stands on a perspective, making it only when asked."
  (pcase-dolist (`(,case ,name ,create ,made-want ,switched-want)
                 '(("another perspective" "b" nil nil ("b"))
                   ("the current one" "a" nil nil nil)
                   ("a missing one, made" "new" t ("new") ("new"))))
    (ert-info (case)
      (zettel-perspectives-test--with '("a" "b") "a"
        ;; Act
        (should (zettel-perspectives-switch name create))
        ;; Assert
        (should (equal made made-want))
        (should (equal switched switched-want))))))

(ert-deftest zettel-perspectives-test-switch/a-missing-one-signals ()
  "Standing on a perspective that does not exist signals and moves nothing."
  (zettel-perspectives-test--with '("a") "a"
    (should-error (zettel-perspectives-switch "gone"))
    (should-not switched)))

(ert-deftest zettel-perspectives-test-new/refuses-a-taken-or-protected-name ()
  "A perspective is never made over another one, or over the nil one."
  (zettel-perspectives-test--with '("a") "a"
    (should-error (zettel-perspectives-new "a"))
    (should-error (zettel-perspectives-new "none"))
    (should-not made)))

(ert-deftest zettel-perspectives-test-project ()
  "A project's perspective is found by its directory and named for it."
  (let ((root (file-name-as-directory (file-truename (make-temp-file "persp" t)))))
    (unwind-protect
        (let ((one (expand-file-name "one/api/" root)) (two (expand-file-name "two/api/" root)))
          (make-directory one t)
          (make-directory two t)
          (zettel-perspectives-test--with '("main") "main"
            (let* ((shown nil)
                   (zettel-perspectives-show-project-function (lambda (dir) (push dir shown))))
              ;; Act: a new project, another of the same name, then the first again.
              (zettel-perspectives-switch-to-project one)
              (zettel-perspectives-switch-to-project two)
              (zettel-perspectives-switch-to-project one)
              ;; Assert
              (should (equal (reverse made) '("api" "two/api")))
              (should (equal current "api"))
              (should (equal (reverse shown) (list one two one))))))
      (delete-directory root t))))

(ert-deftest zettel-perspectives-test-project/a-workspaces-directory-takes-its-name ()
  "The perspective of a workspace's directory is the workspace's."
  (zettel-perspectives-test--with '("main" "my workspace") "main"
    (cl-letf (((symbol-function 'zettel-workspace--ws-name-for-dir) (lambda (_) "my workspace")))
      (zettel-perspectives-switch-to-project temporary-file-directory)
      (should (equal current "my workspace"))
      (should-not made))))

(ert-deftest zettel-perspectives-test-leave-nil ()
  "A frame in persp-mode's nil perspective moves to the first real one."
  (zettel-perspectives-test--with '("main" "a") "none"
    (let ((persp-mode t))
      (zettel-perspectives--leave-nil)
      (should (equal current "main")))))

(ert-deftest zettel-perspectives-test-file-buffers ()
  "The buffers worth showing visit a file or a directory."
  (let ((file (generate-new-buffer "f")) (plain (generate-new-buffer "p")))
    (unwind-protect
        (progn
          (with-current-buffer file (setq buffer-file-name "/tmp/zettel-persp-test"))
          (zettel-perspectives-test--with '("a") "a"
            (cl-letf (((symbol-function 'persp-buffers) (lambda (_) (list file plain))))
              (should (equal (zettel-perspectives-real-buffers) (list file))))))
      (with-current-buffer file (setq buffer-file-name nil))
      (mapc #'kill-buffer (list file plain)))))

(provide 'test-perspectives)

;;; test-perspectives.el ends here
