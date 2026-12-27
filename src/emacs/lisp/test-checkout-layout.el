;;; test-checkout-layout.el --- ERT tests for src/emacs/lisp/checkout-layout.el -*- lexical-binding: t; -*-

;;; Code:

(require 'ert)
(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

(defconst zettel-test-layout--contract
  (with-temp-buffer
    (insert-file-contents (expand-file-name "src/proto/vocab/layout.json" zettel-workspace-test--module-root))
    (json-parse-buffer :object-type 'alist :array-type 'list :null-object nil :false-object nil))
  "The cross-runtime contract of the layout file.")

(defun zettel-test-layout--write (root name text)
  "Write TEXT to NAME beneath ROOT."
  (let ((file (expand-file-name name root)))
    (make-directory (file-name-directory file) t)
    (write-region text nil file nil 'quiet)))

(ert-deftest zettel-test-layout-files-are-where-the-contract-says ()
  "The resolver reads the two files the contract names."
  (should (equal zettel-checkout-layout-file (alist-get 'file zettel-test-layout--contract)))
  (should (equal zettel-checkout-installed-file (alist-get 'installed_file zettel-test-layout--contract))))

(ert-deftest zettel-test-layout-answers-every-contract-case ()
  "A path is read from the file, and a malformed or missing one is refused."
  (let ((cases (alist-get 'cases zettel-test-layout--contract)))
    (should cases)
    (dolist (case cases)
      (let-alist case
        (ert-info (.name)
          (zettel-workspace-test--with-temp-dir root "zettel-layout"
            (zettel-test-layout--write root zettel-checkout-layout-file .layout)
            (if .refused
                (should (string-match-p (regexp-quote zettel-checkout-layout-file)
                                        (error-message-string
                                         (should-error (zettel-checkout-path root .group .entry)))))
              (should (equal (zettel-checkout-path root .group .entry) (concat root .path))))))))))

(ert-deftest zettel-test-layout-answers-every-installed-case ()
  "The installed record overrides the layout's artifacts, and only when present."
  (let ((cases (alist-get 'installed_cases zettel-test-layout--contract)))
    (should cases)
    (dolist (case cases)
      (let-alist case
        (ert-info (.name)
          (zettel-workspace-test--with-temp-dir root "zettel-layout"
            (zettel-test-layout--write root zettel-checkout-layout-file
                                       "{\"artifacts\": {\"daemon\": \"d/zettel\"}}")
            (when .record
              (zettel-test-layout--write root zettel-checkout-installed-file .record))
            (if .refused
                (should-error (zettel-checkout-installed "daemon" root))
              (should (equal (zettel-checkout-installed "daemon" root) (concat root .daemon))))))))))

(ert-deftest zettel-test-layout-of-this-checkout-names-every-entry ()
  "Each entry of the contract resolves in the checkout's own file."
  (let-alist (alist-get 'entries zettel-test-layout--contract)
    (dolist (group (list (cons "sources" .sources) (cons "artifacts" .artifacts)))
      (should (cdr group))
      (dolist (name (cdr group))
        (ert-info ((format "%s %s" (car group) name))
          (should (stringp (zettel-checkout-path zettel-workspace-test--module-root (car group) name))))))))

(ert-deftest zettel-test-layout-source-is-read-anew-at-each-use ()
  "A landing that rewrites the file under a running Emacs is followed."
  (zettel-workspace-test--with-temp-dir root "zettel-layout"
    (zettel-workspace-test--write-layout root)
    (should (equal (zettel-checkout-source "elisp" root) (concat root "src/emacs/lisp")))
    (zettel-workspace-test--write-layout root '(("elisp" . "src/elisp")))
    (should (equal (zettel-checkout-source "elisp" root) (concat root "src/elisp")))))

(ert-deftest zettel-test-layout-a-missing-file-is-an-error-naming-it ()
  "There is no default: a checkout with no layout file answers nothing."
  (zettel-workspace-test--with-temp-dir root "zettel-layout"
    (should (string-match-p (regexp-quote (concat root zettel-checkout-layout-file))
                            (error-message-string (should-error (zettel-checkout-source "vocab" root)))))))

(ert-deftest zettel-test-layout-find-climbs-to-the-marker-from-a-directory-gone ()
  "The root is the nearest directory holding the file, whatever stands below."
  (zettel-workspace-test--with-temp-dir root "zettel-layout"
    (zettel-workspace-test--write-layout root)
    (dolist (from '("" "src/emacs/lisp/" "gone/further/"))
      (ert-info (from)
        (should (equal (zettel-checkout-find (concat root from)) root))))))

(ert-deftest zettel-test-layout-find-refuses-a-place-in-no-checkout ()
  "No directory count stands in for the marker."
  (zettel-workspace-test--with-temp-dir root "zettel-layout"
    (should-not (zettel-checkout-holds root))
    (should (string-match-p "stands in no checkout"
                            (error-message-string (should-error (zettel-checkout-find root)))))))

(ert-deftest zettel-test-layout-root-is-the-checkout-this-was-loaded-from ()
  "The loaded Zettel's root is this checkout."
  (should (file-equal-p (zettel-checkout-root) zettel-workspace-test--module-root)))

;;; test-checkout-layout.el ends here
