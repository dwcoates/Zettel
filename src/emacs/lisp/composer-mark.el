;;; composer-mark.el --- the composer's purple marks on known words -*- lexical-binding: t; -*-

;;; Commentary:

;; A WORD THE COMPOSER KNOWS IS PURPLE.  A slash word naming a known command
;; (command-completion.el) and a word naming an open workspace
;; (workspace-completion.el) are both drawn in ONE face,
;; `zettel-workspace-composer-known', so the two kinds can never drift apart in
;; color.
;;
;; THE MARKING IS ONE SHAPE, shared by every kind: an edit re-marks the words
;; it touched (`zettel-workspace-composer-mark-words').  Each kind tags its
;; overlays with its own property, so re-marking one kind never removes
;; another kind's marks, and FINDS its own words through a function; this
;; file owns the rest -- the widening to whole words, the unmarking, and the
;; overlay with the face.
;;
;; THE WORDS AN EDIT TOUCHED, NEVER ITS LINE.  Every kind's word lies inside
;; one run of non-whitespace, so an edit can change only the words of the runs
;; it touches.  A prompt's line is a paragraph: re-marking the line read each
;; of its words again on every key, and a key on a 10,000-character line then
;; took 2.5 ms and 167 KB in all (2026-12-24).

;;; Code:

(defface zettel-workspace-composer-known
  '((t :foreground "#7d4bcf"))
  "Face of a word in the composer that names something known.
A slash word naming a known command, or a word naming an open workspace."
  :group 'zettel-workspace)

(define-obsolete-face-alias 'zettel-workspace-command-completion-known
  'zettel-workspace-composer-known "2026-11-08")

(defun zettel-workspace-composer-mark-words (beg end tag find)
  "Mark the words FIND finds from BEG to END with TAG, and unmark the rest.
The region is widened to the whole runs of non-whitespace it touches, a
run it only borders included.  FIND's words must each lie inside one such
run.  Every overlay carrying the property TAG in it is removed first;
then FIND is called with point at the region's start and the region's end
as its one argument, again and again, each call answering the next word to
mark as (START . END), with point left at or past END, or nil when no word
is left.  Each word gets an overlay with TAG set and the face
`zettel-workspace-composer-known', which goes when its word is deleted."
  (save-excursion
    (let ((beg (progn (goto-char beg) (skip-chars-backward "^[:space:]") (point)))
          (end (progn (goto-char end) (skip-chars-forward "^[:space:]") (point))))
      (remove-overlays beg end tag t)
      (goto-char beg)
      (let (bounds)
        (while (setq bounds (funcall find end))
          (let ((ov (make-overlay (car bounds) (cdr bounds))))
            (overlay-put ov tag t)
            (overlay-put ov 'evaporate t)
            (overlay-put ov 'face 'zettel-workspace-composer-known)))))))

(provide 'composer-mark)
;;; composer-mark.el ends here
