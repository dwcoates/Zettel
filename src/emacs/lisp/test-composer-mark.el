;;; test-composer-mark.el --- ERT tests for composer-mark.el -*- lexical-binding: t; -*-

;;; Commentary:

;; WHAT THIS GUARDS: that `zettel-workspace-composer-mark-words' widens to whole
;; words, unmarks only its own tag before marking, marks every word its
;; finder answers in the one canonical face, and that every kind of mark in
;; the composer goes through it.

;;; Code:

(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

(require 'cl-lib)

(defun zettel-workspace-test-composer-mark--find-word (word)
  "Return a finder answering each occurrence of WORD before its limit."
  (lambda (limit)
    (when (search-forward word limit t)
      (cons (match-beginning 0) (match-end 0)))))

(defun zettel-workspace-test-composer-mark--marked (tag)
  "Return the (START . END) of every overlay carrying TAG, in buffer order."
  (sort (mapcar (lambda (ov) (cons (overlay-start ov) (overlay-end ov)))
                (cl-remove-if-not (lambda (ov) (overlay-get ov tag))
                                  (overlays-in (point-min) (point-max))))
        (lambda (a b) (< (car a) (car b)))))

(ert-deftest zettel-workspace-test-composer-mark-marks-every-found-word ()
  "Every word the finder answers is marked with the tag."
  (with-temp-buffer
    ;; Arrange
    (insert "foo bar foo")
    ;; Act
    (zettel-workspace-composer-mark-words (point-min) (point-max) 'tag-a (zettel-workspace-test-composer-mark--find-word "foo"))
    ;; Assert
    (should (equal (zettel-workspace-test-composer-mark--marked 'tag-a) '((1 . 4) (9 . 12))))))

(ert-deftest zettel-workspace-test-composer-mark-uses-the-canonical-face ()
  "A marked word wears `zettel-workspace-composer-known'."
  (with-temp-buffer
    ;; Arrange
    (insert "foo")
    ;; Act
    (zettel-workspace-composer-mark-words 1 1 'tag-a (zettel-workspace-test-composer-mark--find-word "foo"))
    ;; Assert
    (should (eq (get-char-property 2 'face) 'zettel-workspace-composer-known))))

(ert-deftest zettel-workspace-test-composer-mark-widens-to-the-whole-word ()
  "A region inside one word marks that whole word, and no other on its line."
  (with-temp-buffer
    ;; Arrange
    (insert "foo\nfoo xfoo foo\nfoo")
    ;; Act
    (zettel-workspace-composer-mark-words 11 11 'tag-a (zettel-workspace-test-composer-mark--find-word "foo"))
    ;; Assert
    (should (equal (zettel-workspace-test-composer-mark--marked 'tag-a) '((10 . 13))))))

(ert-deftest zettel-workspace-test-composer-mark-covers-the-words-on-both-sides ()
  "A region of whitespace alone marks the word before it and the word after.
A space typed inside a word leaves two words, and both are re-marked."
  (with-temp-buffer
    ;; Arrange
    (insert "foo foo foo foo")
    ;; Act: the whitespace between the second word and the third.
    (zettel-workspace-composer-mark-words 8 9 'tag-a (zettel-workspace-test-composer-mark--find-word "foo"))
    ;; Assert
    (should (equal (zettel-workspace-test-composer-mark--marked 'tag-a) '((5 . 8) (9 . 12))))))

(ert-deftest zettel-workspace-test-composer-mark-leaves-the-lines-other-marks ()
  "Re-marking one word leaves the same tag's marks elsewhere on its line."
  (with-temp-buffer
    ;; Arrange
    (insert "foo foo")
    (zettel-workspace-composer-mark-words (point-min) (point-max) 'tag-a (zettel-workspace-test-composer-mark--find-word "foo"))
    ;; Act
    (zettel-workspace-composer-mark-words 6 6 'tag-a (lambda (_limit) nil))
    ;; Assert
    (should (equal (zettel-workspace-test-composer-mark--marked 'tag-a) '((1 . 4))))))

(ert-deftest zettel-workspace-test-composer-mark-unmarks-a-word-no-longer-found ()
  "Re-marking removes the tag's marks the finder no longer answers."
  (with-temp-buffer
    ;; Arrange
    (insert "foo")
    (zettel-workspace-composer-mark-words 1 1 'tag-a (zettel-workspace-test-composer-mark--find-word "foo"))
    ;; Act
    (zettel-workspace-composer-mark-words 1 1 'tag-a (lambda (_limit) nil))
    ;; Assert
    (should-not (zettel-workspace-test-composer-mark--marked 'tag-a))))

(ert-deftest zettel-workspace-test-composer-mark-leaves-another-tags-marks ()
  "Re-marking one tag never removes another tag's marks."
  (with-temp-buffer
    ;; Arrange
    (insert "foo bar")
    (zettel-workspace-composer-mark-words 5 5 'tag-b (zettel-workspace-test-composer-mark--find-word "bar"))
    ;; Act
    (zettel-workspace-composer-mark-words 5 5 'tag-a (lambda (_limit) nil))
    ;; Assert
    (should (equal (zettel-workspace-test-composer-mark--marked 'tag-b) '((5 . 8))))))

(ert-deftest zettel-workspace-test-composer-mark-is-not-duplicated ()
  "Re-marking the same word leaves exactly one mark per word."
  (with-temp-buffer
    ;; Arrange
    (insert "foo")
    (zettel-workspace-composer-mark-words 1 1 'tag-a (zettel-workspace-test-composer-mark--find-word "foo"))
    ;; Act
    (zettel-workspace-composer-mark-words 1 1 'tag-a (zettel-workspace-test-composer-mark--find-word "foo"))
    ;; Assert
    (should (equal (zettel-workspace-test-composer-mark--marked 'tag-a) '((1 . 4))))))

(ert-deftest zettel-workspace-test-composer-mark-goes-with-its-word ()
  "Deleting a marked word leaves no empty mark behind."
  (with-temp-buffer
    ;; Arrange
    (insert "foo bar")
    (zettel-workspace-composer-mark-words 1 1 'tag-a (zettel-workspace-test-composer-mark--find-word "foo"))
    (should (equal (zettel-workspace-test-composer-mark--marked 'tag-a) '((1 . 4))))
    ;; Act
    (delete-region 1 4)
    ;; Assert
    (should-not (zettel-workspace-test-composer-mark--marked 'tag-a))))

(ert-deftest zettel-workspace-test-composer-mark-the-old-face-name-aliases-the-canonical-one ()
  "The command completion's old face name resolves to the canonical face."
  (should (eq (get 'zettel-workspace-command-completion-known 'face-alias)
              'zettel-workspace-composer-known)))

(provide 'test-composer-mark)
;;; test-composer-mark.el ends here
