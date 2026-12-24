;;; push-cost.el --- what each kind of daemon push costs the editor -*- lexical-binding: t; -*-

;;; Commentary:

;; A PUSH IS READ ON THE COMMAND LOOP, and stall-culprit.el says only which
;; stream's filter held it.  Which KIND of push it was, how large, and
;; whether its reading or its applying took the time was read off
;; timestamps by hand (2026-12-23).  So every push of every stream is
;; measured here and named by its kind:
;;
;;   WatchWorkspaceRoster   `whole'; a change's `tree' (it carries the
;;                          workspaces' placement), `rows' (row contents
;;                          alone), `merged' (the merged section alone), or
;;                          `empty' (it moves the revision alone)
;;   every other stream     its oneof arm, such as `host'
;;   any stream             `undecoded' for a push its codec refused, and
;;                          `failed' for one whose handler signalled
;;
;; DECODING is everything from the envelope's payload to the decoded plist
;; (the JSON parse and the codec), APPLYING is the handler with every hook
;; it runs.  Both are wall-clock time, a garbage collection inside them
;; included, and bytes allocated.
;;
;; TWO RECORDS.  Once a minute, one line sums the minute by kind
;; (`elisp.push.minute'); a push slower than
;; `zettel-workspace-push-cost-slow-ms' is also recorded by itself, the moment
;; it is done (`elisp.push.slow').

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'log-site)

(require 'cl-lib)

(declare-function zettel-workspace--register-timer "core" (key timer))
(declare-function zettel-workspace-stall-culprit-cost "stall-culprit" (fn &rest args))

(defconst zettel-workspace-push-cost--central
  '(:zettel-workspace-central "a daemon's pushes span every workspace")
  "The log scope of every push cost record.")

(defconst zettel-workspace-push-cost-slow-ms 50
  "A push that takes longer than this many milliseconds is recorded by itself.
Half of the 0.1 s a user notices, and the most any one filter run may take.")

(defconst zettel-workspace-push-cost-report-interval 60
  "Seconds between two `elisp.push.minute' records.")

(defvar zettel-workspace-push-cost--tally nil
  "What the pushes since the last record cost, by kind.
An alist of (NAME . PLIST), NAME `METHOD/KIND' and PLIST the sums
`(:count :bytes :decode-ms :decode-kb :apply-ms :apply-kb :max-ms)'.")

(defvar zettel-workspace-push-cost--applied nil
  "What the push being measured came to: nil, or (KIND . COST).
Nil until it decoded; COST is nil until its handler returned.  Bound for one
push by `zettel-workspace-push-cost-measure'.")

(defun zettel-workspace-push-cost--kind (decoded)
  "Return the name of push DECODED's kind, a `(:arm ARM :value VALUE)' plist.
The roster's streams are told apart by what they carry; any other push is its
arm."
  (let ((arm (plist-get decoded :arm))
        (value (plist-get decoded :value)))
    (cond
     ((not (eq arm :streams)) (substring (symbol-name arm) 1))
     ((eq (plist-get (plist-get value :basis) :arm) :whole) "whole")
     ((plist-get value :workspaces) "tree")
     ((plist-get value :rows) "rows")
     ((plist-get value :recently-merged) "merged")
     (t "empty"))))

(defun zettel-workspace-push-cost-apply (decoded handler)
  "Call HANDLER on the push DECODED, noting what the call cost.
Outside `zettel-workspace-push-cost-measure' the note goes nowhere."
  (let ((applied (list (zettel-workspace-push-cost--kind decoded))))
    (setq zettel-workspace-push-cost--applied applied)
    (setcdr applied (cdr (zettel-workspace-stall-culprit-cost handler decoded)))))

(defun zettel-workspace-push-cost-measure (method bytes fn)
  "Call FN, which reads one push of METHOD, BYTES long, and tally its cost.
FN contains its own errors: one that signals is not tallied."
  (let* ((zettel-workspace-push-cost--applied nil)
         (whole (cdr (zettel-workspace-stall-culprit-cost fn)))
         (cost (cdr zettel-workspace-push-cost--applied))
         (kind (cond (cost (car zettel-workspace-push-cost--applied))
                     (zettel-workspace-push-cost--applied "failed")
                     (t "undecoded")))
         (ms (plist-get whole :elapsed-ms))
         (apply-ms (or (plist-get cost :elapsed-ms) 0))
         (apply-kb (or (plist-get cost :allocated-kb) 0)))
    (zettel-workspace-push-cost--add
     (concat method "/" kind)
     (list :count 1 :bytes bytes
           :decode-ms (- ms apply-ms) :decode-kb (- (plist-get whole :allocated-kb) apply-kb)
           :apply-ms apply-ms :apply-kb apply-kb :max-ms ms))
    (when (> ms zettel-workspace-push-cost-slow-ms)
      (zettel-workspace--info zettel-workspace-push-cost--central
                        "elisp.push.slow method={method} kind={kind} bytes={bytes} elapsed-ms={elapsed_ms} apply-ms={apply_ms} allocated-kb={allocated_kb}"
                        :method method :kind kind :bytes bytes :elapsed_ms ms
                        :apply_ms apply-ms :allocated_kb (plist-get whole :allocated-kb)))))

(defun zettel-workspace-push-cost--add (name cost)
  "Add COST, one push's plist, to the tally of NAME."
  (let ((sums (assoc name zettel-workspace-push-cost--tally)))
    (if (null sums)
        (push (cons name cost) zettel-workspace-push-cost--tally)
      (let ((total (cdr sums)))
        (while cost
          (let ((key (pop cost))
                (value (pop cost)))
            (plist-put total key (funcall (if (eq key :max-ms) #'max #'+)
                                          (plist-get total key) value))))))))

(defun zettel-workspace-push-cost--sum-text (sums)
  "Return the text of SUMS, one (NAME . PLIST) of the tally."
  (let ((cost (cdr sums)))
    (format "%s count=%d kb=%.1f decode-ms=%.1f decode-kb=%d apply-ms=%.1f apply-kb=%d max-ms=%.1f"
            (car sums) (plist-get cost :count) (/ (plist-get cost :bytes) 1024.0)
            (plist-get cost :decode-ms) (plist-get cost :decode-kb)
            (plist-get cost :apply-ms) (plist-get cost :apply-kb) (plist-get cost :max-ms))))

(defun zettel-workspace-push-cost-report ()
  "Record what the pushes since the last record cost, by kind, and start afresh.
The costliest kind first, by time.  Nothing is recorded when none came."
  (when zettel-workspace-push-cost--tally
    (let ((tally (sort zettel-workspace-push-cost--tally
                       (lambda (a b)
                         (cl-flet ((ms (sums) (+ (plist-get (cdr sums) :decode-ms)
                                                 (plist-get (cdr sums) :apply-ms))))
                           (> (ms a) (ms b)))))))
      (setq zettel-workspace-push-cost--tally nil)
      (zettel-workspace--info zettel-workspace-push-cost--central
                        "elisp.push.minute pushes={pushes} kinds={kinds}"
                        :pushes (apply #'+ (mapcar (lambda (sums) (plist-get (cdr sums) :count)) tally))
                        :kinds (mapconcat #'zettel-workspace-push-cost--sum-text tally "; ")))))

(zettel-workspace--register-timer
 'zettel-workspace-push-cost-report
 (run-at-time zettel-workspace-push-cost-report-interval zettel-workspace-push-cost-report-interval
              #'zettel-workspace-push-cost-report))

(provide 'push-cost)
;;; push-cost.el ends here
