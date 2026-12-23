;;; test-keys.el --- Tests for keys.el -*- lexical-binding: t; -*-

;;; Code:

(require 'ert)
(require 'cl-lib)

(load (expand-file-name "test-helpers.el" (file-name-directory
                                            (or load-file-name buffer-file-name)))
      nil t)

(defmacro zettel-keys-test--with-leader (map &rest body)
  "Run BODY with the leader keys bound in a fresh keymap, called MAP."
  (declare (indent 1))
  `(progn
     (defvar zettel-keys-test--map)
     (let* ((zettel-keys-test--map (make-sparse-keymap))
            (zettel-keys-leader-map-variable 'zettel-keys-test--map)
            (,map zettel-keys-test--map))
       ,@body)))

(ert-deftest zettel-keys-test-leader/binds-the-command-with-its-description ()
  "A leader entry runs its command, and the keymap holds its description."
  (zettel-keys-test--with-leader map
    ;; Act
    (zettel-keys-leader '(("o c" "Do nothing" ignore)))
    ;; Assert
    (should (eq (lookup-key map (kbd "o c")) 'ignore))
    (should (equal (cdr (assq ?c (cdr (lookup-key map (kbd "o"))))) '("Do nothing" . ignore)))))

(ert-deftest zettel-keys-test-leader/names-a-prefix-and-keeps-what-it-opens ()
  "Naming a prefix leaves the keys another configuration bound under it."
  (zettel-keys-test--with-leader map
    ;; Arrange
    (define-key map (kbd "j x") #'forward-char)
    ;; Act
    (zettel-keys-leader '(("j" "zettel") ("j d" "Do nothing" ignore)))
    ;; Assert
    (should (eq (lookup-key map (kbd "j x")) 'forward-char))
    (should (eq (lookup-key map (kbd "j d")) 'ignore))
    (should (equal (car (cdr (assq ?j (cdr map)))) "zettel"))))

(ert-deftest zettel-keys-test-leader/refuses-an-entry-that-runs-nothing ()
  "An entry whose command does not exist, or that is misshapen, signals."
  (zettel-keys-test--with-leader _map
    (should-error (zettel-keys-leader '(("x" "Nothing" zettel-keys-test--no-such-command))))
    (should-error (zettel-keys-leader '(("x" "Too long" ignore extra))))))

(ert-deftest zettel-keys-test-in-states/binds-each-state-and-plainly-for-both ()
  "A key is bound in each state named, and plainly when it holds in both."
  (pcase-dolist (`(,states ,plain)
                 '(((normal insert) ignore) ((normal) nil) ((insert) nil)))
    (ert-info ((format "%s" states))
      ;; Arrange
      (let ((map (make-sparse-keymap)) (bound nil)
            (after-load-alist nil))
        (cl-letf (((symbol-value 'features) (cons 'evil features))
                  ((symbol-function 'evil-define-key*)
                   (lambda (in _map key command) (push (list in key command) bound))))
          ;; Act
          (zettel-keys-in-states map states "C-c C-z" #'ignore))
        ;; Assert
        (should (equal bound (list (list states (kbd "C-c C-z") #'ignore))))
        (should (eq (let ((key (lookup-key map (kbd "C-c C-z")))) (and (symbolp key) key)) plain))))))

(ert-deftest zettel-keys-test-open-leader/opens-only-zettels-own ()
  "The leader's key is bound when the leader is Zettel's, and left alone otherwise."
  (dolist (own '(t nil))
    (ert-info ((format "Zettel's own leader: %s" own))
      ;; Arrange
      (let ((zettel-keys-leader-mode-map (make-sparse-keymap))
            (zettel-keys-leader-map-variable (if own 'zettel-leader-map 'global-map))
            (zettel-keys-leader-key "C-c z")
            (was zettel-keys-leader-mode))
        (unwind-protect
            (progn
              ;; Act
              (zettel-keys-leader-mode -1)
              (zettel-keys-open-leader)
              ;; Assert
              (should (eq (and zettel-keys-leader-mode t) own))
              (should (eq (keymapp (lookup-key zettel-keys-leader-mode-map (kbd "C-c z"))) own)))
          (zettel-keys-leader-mode (if was 1 -1)))))))

(provide 'test-keys)

;;; test-keys.el ends here
