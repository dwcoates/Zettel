;;; test-deferred-quit.el --- ERT tests for deferred-quit.el -*- lexical-binding: t; -*-

;;; Commentary:

;; Run through `zettel test run -ert src/emacs/lisp/test-deferred-quit.el'.
;;
;; What the guard does around its body.  Where a deferred quit goes from there
;; is core.el's (test-core.el), and that every module using the macro requires
;; it is a rule (test-rules-modules.el).

;;; Code:

(require 'ert)
(require 'cl-lib)
(require 'seq)

(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

(ert-deftest zettel-workspace-test-deferred-quit-inhibits-quitting-inside-the-body ()
  "The guarded body observes `inhibit-quit' bound, so a C-g cannot land in it."
  ;; Arrange
  (let ((observed 'unset))
    ;; Act
    (zettel-workspace--with-deferred-quit "test"
      (setq observed inhibit-quit))
    ;; Assert
    (should (eq observed t))))

(ert-deftest zettel-workspace-test-deferred-quit-returns-the-body-value ()
  "The guard is transparent to the body's value."
  ;; Act
  (let ((value (zettel-workspace--with-deferred-quit "test" 41 (1+ 41))))
    ;; Assert
    (should (equal value 42))))

(ert-deftest zettel-workspace-test-deferred-quit-re-arms-a-quit-for-the-command-loop ()
  "A C-g raised inside the body survives in `quit-flag' after the guard exits."
  ;; Act / Assert -- the helper makes the observation the command loop would.
  (should (zettel-workspace-test--quit-deferred-p
            (zettel-workspace--with-deferred-quit "test"
              ;; What Emacs itself does when C-g arrives under `inhibit-quit'.
              (setq quit-flag t)))))

(ert-deftest zettel-workspace-test-deferred-quit-records-the-deferral ()
  "A deferred quit is explainable from the canonical log alone."
  ;; Arrange
  (let ((logged nil))
    (cl-letf (((symbol-function 'zettel-workspace--emit-log)
               (zettel-workspace-test--record-into logged)))
      ;; Act
      (zettel-workspace-test--quit-deferred-p
        (zettel-workspace--with-deferred-quit "uds-filter"
          (setq quit-flag t))))
    ;; Assert
    (should (seq-find (lambda (line)
                        (and (string-match-p "deferred-quit" line)
                             (string-match-p "uds-filter" line)))
                      logged))))

(ert-deftest zettel-workspace-test-deferred-quit-stays-silent-without-a-quit ()
  "No quit means no deferral record — the guard is quiet on the ordinary path."
  ;; Arrange
  (let ((quit-flag nil)
        (logged nil))
    (cl-letf (((symbol-function 'zettel-workspace--emit-log)
               (zettel-workspace-test--record-into logged)))
      ;; Act
      (zettel-workspace--with-deferred-quit "uds-filter" t))
    ;; Assert
    (should-not (seq-find (lambda (line) (string-match-p "deferred-quit" line))
                          logged))))

(ert-deftest zettel-workspace-test-deferred-quit-propagates-an-error-from-the-body ()
  "The guard defers quits only; a signalled error still reaches the caller."
  ;; Act / Assert
  (should-error (zettel-workspace--with-deferred-quit "test"
                  (error "boom"))
                :type 'error))

(ert-deftest zettel-workspace-test-deferred-quit-arms-an-audit-for-the-command-loop ()
  "A quit deferred out of a guarded section arms an audit naming it."
  ;; Arrange
  (let ((armed nil))
    (cl-letf (((symbol-function 'zettel-workspace--deferred-quit-arm-audit)
               (lambda (context) (push context armed))))
      ;; Act
      (zettel-workspace-test--quit-deferred-p
        (zettel-workspace--with-deferred-quit "uds-filter"
          (setq quit-flag t))))
    ;; Assert
    (should (equal armed '("uds-filter")))))

(ert-deftest zettel-workspace-test-deferred-quit-arms-no-audit-without-a-quit ()
  "No quit means no audit -- the guard is inert on the ordinary path."
  ;; Arrange
  (let ((quit-flag nil)
        (armed nil))
    (cl-letf (((symbol-function 'zettel-workspace--deferred-quit-arm-audit)
               (lambda (context) (push context armed))))
      ;; Act
      (zettel-workspace--with-deferred-quit "uds-filter" t))
    ;; Assert
    (should-not armed)))

(provide 'test-deferred-quit)

;;; test-deferred-quit.el ends here
