;;; log-repeats.el --- count a repeated log record instead of writing it again -*- lexical-binding: t; -*-

;;; Commentary:

;; A record that says what one written less than a minute ago said tells a
;; reader nothing but that it happened again (docs/developer/logging-contract.md "Repeated
;; records").  core.el's log writer asks this file whether a record repeats one
;; it wrote, before it builds the record at all, and is handed each COUNT to
;; write when one is due.  `src/proto/vocab/log-repeats.json' holds this writer and
;; every other to one behavior.
;;
;; THE KEY IS WHAT THE RECORD SAYS (`zettel-workspace-log-repeats-key'): its
;; site, its identity and every named value, as the record would hold them.
;; Two records repeat each other when their keys are `equal', never by a hash
;; alone.  Strings can be changed by whoever holds them, so the key holds none
;; of the call's own: all their characters are copied into one string, and the
;; key keeps each one's length.  Identity and session ids are the registry's own
;; strings, which are replaced and never changed in place.
;;
;; WHAT IS HELD.  One FILE per log file written to, each with the records
;; written to it in the last minute, in the order they were written.  A record
;; costs its key and nothing else until it repeats; the first repeat adds its
;; tally.  The bounds are `zettel-workspace-log-repeats-max-records' records and
;; `zettel-workspace-log-repeats-max-chars' characters a file, and
;; `zettel-workspace-log-repeats-max-files' files.  Whatever is full lets go of
;; its oldest, that one's count written first.
;;
;; A FILE KEEPS ITS TABLE while it is quiet, so the first record after an hour
;; costs what any other does.  A table starts small and grows to what its file
;; has needed, and an empty one holds no text.
;;
;; ONE TIMER, FOR THE COUNT DUE FIRST, and only while a repeat waits.  A record
;; that never repeated has nothing to be written, so it arms none: it goes when
;; its file is next written to or when the timer next ends for another, and the
;; bounds hold it until then.
;;
;; NO COUNT IS LOST BUT TO A KILL.  A file's counts are written before it rolls,
;; when its workspace departs or its log moves, and as Emacs exits.  A count
;; leaves the table only on its way to the writer
;; (`zettel-workspace-log-repeats-write-function'), with quitting held off, and
;; a table leaves `zettel-workspace-log-repeats--files' only once it is empty.
;; The writer never comes back here: a count is not a record that can repeat,
;; and writing one never rolls a file.
;;
;; ONE LOG'S FAILURE IS NOT ANOTHER'S.  A record that is written has its call
;; succeed, whatever became of a count some other file was owed: that count was
;; said on the terminal.
;;
;; This file never logs: it runs inside the log writer.

;;; Code:

(require 'cl-lib)
(require 'log-site)

;; WHAT THE LAST LOAD OF THIS FILE HOLDS IS WRITTEN BY THE CODE THAT HOLDS IT.
;; A reload may change the shape of what is held, so nothing of it outlives the
;; functions that made it.
(when (fboundp 'zettel-workspace-log-repeats-flush-all)
  (zettel-workspace-log-repeats-flush-all))

(defconst zettel-workspace-log-repeats-window (* 60 1000000)
  "Microseconds after a record is written during which its repeats are counted.
`src/proto/vocab/log-repeats.json' holds every runtime to it.")

(defconst zettel-workspace-log-repeats-max-records 256
  "Most records one file holds open, a power of two.
Emacs's logs of 2026-12-24 held at most 108 different records a minute in
999 of 1,000 file minutes, and more than 256 in one of 7,548.")

(defconst zettel-workspace-log-repeats--first-room 4
  "How many records a file's table has room for at first, a power of two.")

(defconst zettel-workspace-log-repeats-max-chars (* 256 1024)
  "Most characters of text one file's open records hold together.
The same logs' records held 39 characters each at the median and 2,343 at
most.  One that alone holds more is never held.")

(defconst zettel-workspace-log-repeats-max-files 128
  "Most files with a table.
The same logs were written to at most 71 at a time in any minute.")

(defconst zettel-workspace-log-repeats-count-fields '("repeats" "first_repeat" "last_repeat")
  "The context fields of a count record (`src/proto/vocab/log-repeats.json').
A record whose call names one of them is written in full, never counted.")

(define-error 'zettel-workspace-log-repeats-unwritten
              "Zettel could not write a count of repeated log records")

(defvar zettel-workspace-log-repeats-write-function nil
  "Function that writes one count.
`zettel-workspace-log-repeats--end' says what it is given, and core.el's log
writer sets it.  One it cannot write it says on the terminal, as
it does any failure of a log file, and then signals
`zettel-workspace-log-repeats-unwritten'.")

(defvar zettel-workspace-log-repeats-clock #'zettel-workspace-log-repeats--now
  "Function answering the current time in microseconds since the epoch.
Tests bind it to move time instead of waiting for it.")

(defvar zettel-workspace-log-repeats-start-timer #'zettel-workspace-log-repeats--start-timer
  "Function starting a one-shot timer: SECONDS and the function it calls.
Answers what `zettel-workspace-log-repeats-stop-timer' stops.")

(defvar zettel-workspace-log-repeats-stop-timer #'cancel-timer
  "Function stopping a timer `zettel-workspace-log-repeats-start-timer' started.")

(defvar zettel-workspace-log-repeats--files (make-hash-table :test #'equal)
  "SINK -> the `zettel-workspace-log-repeats--file' of the log written there.
SINK is the string the log writer names the log by: a workspace's directory,
or the central log's name.")

(defvar zettel-workspace-log-repeats--timer nil
  "The timer armed for the count due first, or nil.  Non-nil only while one waits.")

(defvar zettel-workspace-log-repeats--due nil
  "When the timer armed ends, in the clock's microseconds, or nil.")

(defvar zettel-workspace-log-repeats--waiting 0
  "How many open records have repeated, over every file.")

(defvar zettel-workspace-log-repeats--closed nil
  "Non-nil once nothing is counted any more, so every record is written in full.
Emacs's exit closes it, before the last counts are written; the batch
harness runs with it closed, and the tests of counting open it.")

(cl-defstruct (zettel-workspace-log-repeats--file
               (:constructor zettel-workspace-log-repeats--file-make (sink path))
               (:copier nil))
  "The open records of the log SINK names, whose file is PATH.
WS is the workspace whose record was written last, nil for the central log, and
USED when that was.
The records are numbered in the order they were written: the oldest that is
open is FIRST, and OPEN of them are.  KEYS, TIMES and TALLIES are rings of one
length, a power of two: the record in slot I says KEYS[I], was written at
TIMES[I], and has the tally TALLIES[I], nil until it repeats.  NUMBERS is KEY ->
its record's number, which stays when the rings grow, and CHARS how many
characters the keys hold."
  sink path ws (used 0)
  (keys (make-vector zettel-workspace-log-repeats--first-room nil))
  (times (make-vector zettel-workspace-log-repeats--first-room nil))
  (tallies (make-vector zettel-workspace-log-repeats--first-room nil))
  (numbers (make-hash-table :test #'equal))
  (first 0) (open 0) (chars 0))

(defun zettel-workspace-log-repeats--now ()
  "Return the current time in microseconds since the epoch."
  (car (time-convert nil 1000000)))

(defun zettel-workspace-log-repeats--start-timer (seconds function)
  "Call FUNCTION once, SECONDS from now, and return the timer."
  (run-at-time seconds nil function))

;;;; ---- What a record says ----

;; A KEY is one vector:
;; [TEXT MIX KINDS VALUE... SITE-KEY REQUEST-ID IDENTITY SESSIONS ORIGIN SITE]
;; TEXT holds the characters of every value that is text, one after another.
;; Each named value has a VALUE slot and two bits of KINDS above the first:
;;   0  the value itself: a number, or a symbol its site prints
;;   1  text: VALUE is its length in TEXT
;;   2  a string its site prints: VALUE is its length in TEXT, unprinted
;;   3  a field that only measures, which need not match: VALUE is nil
;; The first bit of KINDS says the record is a verbose one.  MIX is made of the
;; numbers alone: a hash of a vector looks at its first seven elements only, and
;; records often differ in one number far along.  SITE-KEY stands before what
;; seldom differs, for the same reason, and SITE, which is long to hash, last.
;; ORIGIN is the names a central
;; record carries, or nil.

(defconst zettel-workspace-log-repeats--key-before 3
  "How many elements of a key come before its values.")

(defconst zettel-workspace-log-repeats--key-after 6
  "How many elements of a key come after its values.")

(defsubst zettel-workspace-log-repeats--key-end (key back)
  "Return the element of KEY that is BACK from its end, 1 being the last."
  (aref key (- (length key) back)))

(defsubst zettel-workspace-log-repeats-key-site (key)
  "Return the site of the record that says KEY."
  (zettel-workspace-log-repeats--key-end key 1))
(defsubst zettel-workspace-log-repeats-key-request-id (key)
  "Return the request id of the record that says KEY, or nil."
  (zettel-workspace-log-repeats--key-end key 5))
(defsubst zettel-workspace-log-repeats-key-identity (key)
  "Return the workspace identity of the record that says KEY, or nil."
  (zettel-workspace-log-repeats--key-end key 4))
(defsubst zettel-workspace-log-repeats-key-sessions (key)
  "Return the session ids of the record that says KEY, as (FIELD . ID) pairs."
  (zettel-workspace-log-repeats--key-end key 3))
(defsubst zettel-workspace-log-repeats-key-origin (key)
  "Return the (PSEUDO . UNROUTABLE) names of the record that says KEY, or nil."
  (zettel-workspace-log-repeats--key-end key 2))
(defsubst zettel-workspace-log-repeats-key-verbosity (key)
  "Return the verbosity of the record that says KEY."
  (if (= 1 (logand (aref key 2) 1)) "verbose" "normal"))

(defun zettel-workspace-log-repeats-foldable-p (level site)
  "Whether a record of SITE at LEVEL may be counted instead of written.
Only an info record is: a warning or an error is each news, and a debug
record is written only where someone asked to see every step."
  (and (not zettel-workspace-log-repeats--closed)
       (equal level "info")
       (let ((names (zettel-workspace-log-site-names site)) (i 0) (free t))
         (while (and free (< i (length names)))
           (setq free (not (member (aref names i) zettel-workspace-log-repeats-count-fields))
                 i (1+ i)))
         free)))

(defun zettel-workspace-log-repeats-key (site values verbosity request-id identity sessions origin)
  "Return what the record of SITE and VALUES says, as a key.
VALUES are what `zettel-workspace-log-site-render-values' answers.  VERBOSITY,
REQUEST-ID, IDENTITY, SESSIONS and ORIGIN are the record's, and are not
changed by anyone once a record holds them."
  (let* ((printed (zettel-workspace-log-site-printed site))
         (measuring (zettel-workspace-log-site-measuring site))
         (n (length printed))
         (key (make-vector (+ zettel-workspace-log-repeats--key-before n
                              zettel-workspace-log-repeats--key-after)
                           nil))
         (kinds (if (equal verbosity "verbose") 1 0))
         (mix 0) (first nil) (second nil) (others nil) (i 0))
    (while (< i n)
      (let* ((value (car values)) (kind 0) (held value) text)
        (cond ((and measuring (aref measuring i))
               (setq kind 3 held nil))
              ((numberp value)
               (setq mix (logand (logxor (* 31 mix) (sxhash-eql value)) #xffffffffffff)))
              ((stringp value)
               (setq kind (if (aref printed i) 2 1) text value))
              ((setq text (zettel-workspace-log-site-rendered-text value))
               (setq kind 1))
              ((not (aref printed i))
               (setq kind 1 text (symbol-name value))))
        (when text
          ;; Most records have two texts at most, which need no list.
          (cond ((null first) (setq first text))
                ((null second) (setq second text))
                (t (push text others)))
          (setq held (length text)))
        (aset key (+ zettel-workspace-log-repeats--key-before i) held)
        (setq kinds (logior kinds (ash kind (1+ (* 2 i))))
              values (cdr values)
              i (1+ i))))
    (let ((text (cond ((null first) "")
                      ((null second) (concat first))
                      ((null others) (concat first second))
                      (t (apply #'concat first second (nreverse others)))))
          (after (+ zettel-workspace-log-repeats--key-before n)))
      ;; What a record shows of a string is its characters.
      (when (object-intervals text)
        (set-text-properties 0 (length text) nil text))
      (aset key 0 text)
      (aset key 1 mix)
      (aset key 2 kinds)
      (aset key after (zettel-workspace-log-site-key-of site))
      (aset key (+ after 1) request-id)
      (aset key (+ after 2) identity)
      (aset key (+ after 3) sessions)
      (aset key (+ after 4) origin)
      (aset key (+ after 5) site))
    key))

(defun zettel-workspace-log-repeats--key-values (key ranges)
  "Return the values of the record that says KEY, as its site takes them.
A field that only measures is the range RANGES holds for it, a (LEAST .
GREATEST) for each such field in order."
  (let ((text (aref key 0))
        (kinds (ash (aref key 2) -1))
        (start 0) (values nil))
    (dotimes (i (- (length key) zettel-workspace-log-repeats--key-before
                   zettel-workspace-log-repeats--key-after))
      (let ((held (aref key (+ zettel-workspace-log-repeats--key-before i))))
        (push (pcase (logand kinds 3)
                (0 held)
                (3 (let ((range (pop ranges)))
                     (zettel-workspace-log-site-range (car range) (cdr range))))
                (kind
                 (let ((said (substring text start (setq start (+ start held)))))
                   (if (= kind 2) said (zettel-workspace-log-site-rendered said)))))
              values)
        (setq kinds (ash kinds -2))))
    (nreverse values)))

(defun zettel-workspace-log-repeats--measured (site values)
  "Return the numbers of VALUES in SITE's fields that only measure, in order."
  (when-let* ((measuring (zettel-workspace-log-site-measuring site)))
    (cl-loop for value in values for only across measuring when only collect value)))

;;;; ---- The records held ----

;; A TALLY is the vector [REPEATS FIRST LAST RANGES]: how many records were not
;; written, when the first and the last of them were said, and the (LEAST .
;; GREATEST) of each field that only measures.

(defsubst zettel-workspace-log-repeats--left (at now)
  "Return how much of the window of a record written AT is left at NOW.
It is 0 or less when the window is over.  NOW may be a little before AT, when
the clock was set back by less than a window; by a whole one, the record is of
another time."
  (let ((since (- now at)))
    (if (<= since (- zettel-workspace-log-repeats-window))
        0
      (- zettel-workspace-log-repeats-window since))))

(defsubst zettel-workspace-log-repeats--slot (file number)
  "Return the slot of FILE's record NUMBER."
  (logand number (1- (length (zettel-workspace-log-repeats--file-keys file)))))

(defsubst zettel-workspace-log-repeats--first-slot (file)
  "Return the slot of FILE's oldest open record."
  (zettel-workspace-log-repeats--slot file (zettel-workspace-log-repeats--file-first file)))

(defun zettel-workspace-log-repeats--end (file)
  "Let go of FILE's oldest open record, and write its count when it repeated.
The count is a property list: `:key', what the record says; `:values', its
values as its site takes them; `:repeats', `:first' and `:last', the tally, the
two times in the clock's microseconds; and `:path' and `:ws', FILE's."
  (let* ((inhibit-quit t)
         (slot (zettel-workspace-log-repeats--first-slot file))
         (keys (zettel-workspace-log-repeats--file-keys file))
         (tallies (zettel-workspace-log-repeats--file-tallies file))
         (key (aref keys slot))
         (tally (aref tallies slot)))
    (aset keys slot nil)
    (aset tallies slot nil)
    (remhash key (zettel-workspace-log-repeats--file-numbers file))
    (cl-incf (zettel-workspace-log-repeats--file-first file))
    (cl-decf (zettel-workspace-log-repeats--file-open file))
    (cl-decf (zettel-workspace-log-repeats--file-chars file) (length (aref key 0)))
    (when tally
      (cl-decf zettel-workspace-log-repeats--waiting)
      (when (= 0 zettel-workspace-log-repeats--waiting)
        (zettel-workspace-log-repeats--disarm))
      (funcall zettel-workspace-log-repeats-write-function
               (list :key key
                     :values (zettel-workspace-log-repeats--key-values key (aref tally 3))
                     :repeats (aref tally 0) :first (aref tally 1) :last (aref tally 2)
                     :path (zettel-workspace-log-repeats--file-path file)
                     :ws (zettel-workspace-log-repeats--file-ws file))))))

(defun zettel-workspace-log-repeats--graver (one other)
  "Return which of the signals ONE, met first and maybe nil, and OTHER to pass on.
Only one can be, and a count that could not be written is the one a caller may
pass over, having been said on the terminal.  So any other error goes before
it, and a quit, which is the user's, before both.  Of two alike the first does."
  (cl-flet ((weight (signal)
              (pcase (car signal)
                ('nil 0) ('zettel-workspace-log-repeats-unwritten 1) ('quit 3) (_ 2))))
    (if (> (weight other) (weight one)) other one)))

(defmacro zettel-workspace-log-repeats--end-while (file more)
  "End FILE's oldest record as long as one is open and the form MORE holds.
Every one of them is ended, whatever became of the count before it, and the
gravest failure (`zettel-workspace-log-repeats--graver') is signalled after the
last.  A macro, so that the record a full table takes in for every one it lets
go of costs no closure."
  (cl-assert (symbolp file))
  `(let ((failure nil))
     (while (and (> (zettel-workspace-log-repeats--file-open ,file) 0) ,more)
       (condition-case err
           (zettel-workspace-log-repeats--end ,file)
         ((error quit) (setq failure (zettel-workspace-log-repeats--graver failure err)))))
     (when failure
       (signal (car failure) (cdr failure)))))

(defun zettel-workspace-log-repeats--end-all (file)
  "End every open record of FILE."
  (zettel-workspace-log-repeats--end-while file t))

(defsubst zettel-workspace-log-repeats--oldest-over-p (file now)
  "Whether FILE, which holds a record, holds one whose window is over at NOW."
  (<= (zettel-workspace-log-repeats--left
       (aref (zettel-workspace-log-repeats--file-times file)
             (zettel-workspace-log-repeats--first-slot file))
       now)
      0))

(defun zettel-workspace-log-repeats--end-over (file now)
  "End FILE's records whose window is over at NOW."
  (zettel-workspace-log-repeats--end-while
   file (zettel-workspace-log-repeats--oldest-over-p file now)))

(defsubst zettel-workspace-log-repeats--full-p (file chars)
  "Whether FILE has no room for one more record of CHARS characters."
  (or (>= (zettel-workspace-log-repeats--file-open file)
          zettel-workspace-log-repeats-max-records)
      (> (+ (zettel-workspace-log-repeats--file-chars file) chars)
         zettel-workspace-log-repeats-max-chars)))

(defun zettel-workspace-log-repeats--make-room (file chars)
  "End FILE's oldest records until one more of CHARS characters fits."
  (zettel-workspace-log-repeats--end-while
   file (zettel-workspace-log-repeats--full-p file chars)))

(defun zettel-workspace-log-repeats-repeat-p (sink key values now)
  "Whether the record that says KEY repeats one written to SINK, at NOW.
One that does is counted, and is not to be written.  VALUES are the record's,
whose fields that only measure widen the count's ranges.  For one that does
not, room is made for it, so what it displaces is written before it."
  (when-let* ((file (gethash sink zettel-workspace-log-repeats--files)))
    (zettel-workspace-log-repeats--end-over file now)
    (let* ((number (gethash key (zettel-workspace-log-repeats--file-numbers file)))
           (slot (and number (zettel-workspace-log-repeats--slot file number))))
      (cond
       ((null slot)
        (zettel-workspace-log-repeats--make-room file (length (aref key 0)))
        nil)
       ((<= (zettel-workspace-log-repeats--left
             (aref (zettel-workspace-log-repeats--file-times file) slot) now)
            0)
        ;; Its window is over, though the oldest record's is not: the clock was
        ;; set back since.  Nothing held says when it was said any more.
        (zettel-workspace-log-repeats--end-all file)
        nil)
       (t (zettel-workspace-log-repeats--count file slot key values now)
          t)))))

(defun zettel-workspace-log-repeats--count (file slot key values now)
  "Count one repeat at NOW, with VALUES, of the record in FILE's SLOT, KEY."
  (let* ((inhibit-quit t)
         (tallies (zettel-workspace-log-repeats--file-tallies file))
         (tally (aref tallies slot))
         (measured (zettel-workspace-log-repeats--measured
                    (zettel-workspace-log-repeats-key-site key) values)))
    (if (null tally)
        (progn
          (aset tallies slot (vector 1 now now (mapcar (lambda (n) (cons n n)) measured)))
          (cl-incf zettel-workspace-log-repeats--waiting)
          (zettel-workspace-log-repeats--arm
           (aref (zettel-workspace-log-repeats--file-times file) slot) now))
      (aset tally 0 (1+ (aref tally 0)))
      (when (< now (aref tally 1)) (aset tally 1 now))
      (when (> now (aref tally 2)) (aset tally 2 now))
      (cl-loop for n in measured for range in (aref tally 3)
               do (when (< n (car range)) (setcar range n))
               (when (> n (cdr range)) (setcdr range n))))))

(defmacro zettel-workspace-log-repeats--regardless (&rest body)
  "Do BODY, for a caller no count that cannot be written may stop.
Such a count has been said on the terminal by its writer.  Any other failure is
signalled."
  (declare (indent 0) (debug t))
  `(condition-case nil
       ,(macroexp-progn body)
     (zettel-workspace-log-repeats-unwritten nil)))

(defun zettel-workspace-log-repeats-hold (sink path ws key now)
  "Hold the record that says KEY, written at NOW to PATH, the log SINK names.
WS is the workspace whose log it is, nil for the central log.  Called once the
record is written, so nothing is counted against one that never was, and no
count that another file was owed and refused is this record's failure."
  (unless (or zettel-workspace-log-repeats--closed
              (> (length (aref key 0)) zettel-workspace-log-repeats-max-chars))
    (let ((file (or (gethash sink zettel-workspace-log-repeats--files)
                    (zettel-workspace-log-repeats--open sink path))))
      ;; The log moved: what the old file is owed goes there.
      (unless (equal path (zettel-workspace-log-repeats--file-path file))
        (zettel-workspace-log-repeats--regardless
          (zettel-workspace-log-repeats--end-all file))
        (setf (zettel-workspace-log-repeats--file-path file) path))
      (zettel-workspace-log-repeats--make-room file (length (aref key 0)))
      (let ((inhibit-quit t))
        (when (= (zettel-workspace-log-repeats--file-open file)
                 (length (zettel-workspace-log-repeats--file-keys file)))
          (zettel-workspace-log-repeats--grow file))
        (let* ((number (+ (zettel-workspace-log-repeats--file-first file)
                          (zettel-workspace-log-repeats--file-open file)))
               (slot (zettel-workspace-log-repeats--slot file number)))
          (setf (zettel-workspace-log-repeats--file-ws file) ws
                (zettel-workspace-log-repeats--file-used file) now)
          (aset (zettel-workspace-log-repeats--file-keys file) slot key)
          (aset (zettel-workspace-log-repeats--file-times file) slot now)
          (puthash key number (zettel-workspace-log-repeats--file-numbers file))
          (cl-incf (zettel-workspace-log-repeats--file-open file))
          (cl-incf (zettel-workspace-log-repeats--file-chars file) (length (aref key 0))))))))

(defun zettel-workspace-log-repeats--grow (file)
  "Double the room of FILE, whose rings are full.
Every record keeps its number, which its slot follows from."
  (let* ((room (length (zettel-workspace-log-repeats--file-keys file)))
         (first (zettel-workspace-log-repeats--file-first file)))
    (cl-flet ((grown (ring)
                (let ((new (make-vector (* 2 room) nil)))
                  (dotimes (nth room)
                    (let ((number (+ first nth)))
                      (aset new (logand number (1- (* 2 room)))
                            (aref ring (logand number (1- room))))))
                  new)))
      (let ((keys (grown (zettel-workspace-log-repeats--file-keys file)))
            (times (grown (zettel-workspace-log-repeats--file-times file)))
            (tallies (grown (zettel-workspace-log-repeats--file-tallies file))))
        (setf (zettel-workspace-log-repeats--file-keys file) keys
              (zettel-workspace-log-repeats--file-times file) times
              (zettel-workspace-log-repeats--file-tallies file) tallies)))))

(defun zettel-workspace-log-repeats--all-files ()
  "Return every file with a table, in no order."
  (let ((files nil))
    (maphash (lambda (_sink file) (push file files)) zettel-workspace-log-repeats--files)
    (nreverse files)))

(defun zettel-workspace-log-repeats--drop (file)
  "Write every count of FILE and drop its table.
Quitting is held off, and the table goes last and only when nothing is left in
it, so no count is ever owed by a table nothing holds."
  (let ((inhibit-quit t))
    (unwind-protect
        (zettel-workspace-log-repeats--end-all file)
      (when (= 0 (zettel-workspace-log-repeats--file-open file))
        (remhash (zettel-workspace-log-repeats--file-sink file)
                 zettel-workspace-log-repeats--files)))))

(defun zettel-workspace-log-repeats--open (sink path)
  "Open a table for the log SINK names, whose file is PATH, and return it.
When there is no room for one more, the table written to longest ago goes."
  (when (>= (hash-table-count zettel-workspace-log-repeats--files) zettel-workspace-log-repeats-max-files)
    (let ((stalest nil))
      (dolist (file (zettel-workspace-log-repeats--all-files))
        (when (or (null stalest)
                  (< (zettel-workspace-log-repeats--file-used file)
                     (zettel-workspace-log-repeats--file-used stalest)))
          (setq stalest file)))
      (zettel-workspace-log-repeats--regardless
        (zettel-workspace-log-repeats--drop stalest))))
  (puthash sink (zettel-workspace-log-repeats--file-make sink path)
           zettel-workspace-log-repeats--files))

(defun zettel-workspace-log-repeats--each (files function)
  "Call FUNCTION with each of FILES, whatever became of the one before.
The gravest failure (`zettel-workspace-log-repeats--graver') is signalled after
the last."
  (let ((failure nil))
    (dolist (file files)
      (condition-case err
          (funcall function file)
        ((error quit) (setq failure (zettel-workspace-log-repeats--graver failure err)))))
    (when failure
      (signal (car failure) (cdr failure)))))

;;;; ---- The one timer ----

(defun zettel-workspace-log-repeats--disarm ()
  "Stop the timer, when one is armed."
  (when zettel-workspace-log-repeats--timer
    (funcall zettel-workspace-log-repeats-stop-timer zettel-workspace-log-repeats--timer)
    (setq zettel-workspace-log-repeats--timer nil
          zettel-workspace-log-repeats--due nil)))

(defun zettel-workspace-log-repeats--arm (at now)
  "Have the timer end by when the count of the record written AT is due.
One armed for earlier stands.  It is never set for longer than a window from
NOW, whatever the clock reads."
  (let* ((left (min (max 0 (zettel-workspace-log-repeats--left at now))
                    zettel-workspace-log-repeats-window))
         (due (+ now left)))
    (unless (and zettel-workspace-log-repeats--timer (<= zettel-workspace-log-repeats--due due))
      (zettel-workspace-log-repeats--disarm)
      (setq zettel-workspace-log-repeats--timer
            (funcall zettel-workspace-log-repeats-start-timer (/ left 1e6)
                     #'zettel-workspace-log-repeats--expire)
            zettel-workspace-log-repeats--due due))))

(defun zettel-workspace-log-repeats--first-due (file)
  "Return when FILE's first counted record that is still open was written, or nil."
  (let ((first nil))
    (dotimes (nth (zettel-workspace-log-repeats--file-open file))
      (let ((slot (zettel-workspace-log-repeats--slot
                   file (+ nth (zettel-workspace-log-repeats--file-first file)))))
        (when (aref (zettel-workspace-log-repeats--file-tallies file) slot)
          (let ((at (aref (zettel-workspace-log-repeats--file-times file) slot)))
            (when (or (null first) (< at first)) (setq first at))))))
    first))

(defun zettel-workspace-log-repeats--expire ()
  "Write every count that is due, let go of what is over, and arm the next.
This is what the timer calls.  Every file is seen to and the timer armed
again before a failure to write a count is signalled."
  (setq zettel-workspace-log-repeats--timer nil
        zettel-workspace-log-repeats--due nil)
  (let ((now (funcall zettel-workspace-log-repeats-clock)))
    (unwind-protect
        (zettel-workspace-log-repeats--each
         (zettel-workspace-log-repeats--all-files)
         (lambda (file)
           (zettel-workspace-log-repeats--end-over file now)
           (when-let* ((at (zettel-workspace-log-repeats--first-due file)))
             ;; Over, though the oldest is not: the clock was set back.
             (when (<= (zettel-workspace-log-repeats--left at now) 0)
               (zettel-workspace-log-repeats--end-all file)))))
      (dolist (file (zettel-workspace-log-repeats--all-files))
        (when-let* ((at (zettel-workspace-log-repeats--first-due file)))
          (zettel-workspace-log-repeats--arm at now))))))

;;;; ---- Writing what is owed early ----

(defun zettel-workspace-log-repeats--flush (files)
  "Write every count of FILES and drop their tables.
A quit waits for the last count.  Signals the gravest failure after it."
  (let ((inhibit-quit t))
    (zettel-workspace-log-repeats--each files #'zettel-workspace-log-repeats--drop)))

(defun zettel-workspace-log-repeats-flush-path (path)
  "Write every count owed to the file PATH, which is about to roll."
  (zettel-workspace-log-repeats--flush
   (cl-remove-if-not (lambda (file) (equal path (zettel-workspace-log-repeats--file-path file)))
                     (zettel-workspace-log-repeats--all-files))))

(defun zettel-workspace-log-repeats-flush-workspace (ws)
  "Write every count owed to WS's log, which WS is leaving."
  (zettel-workspace-log-repeats--regardless
    (zettel-workspace-log-repeats--flush
     (cl-remove-if-not (lambda (file) (and ws (equal ws (zettel-workspace-log-repeats--file-ws file))))
                       (zettel-workspace-log-repeats--all-files)))))

(defun zettel-workspace-log-repeats-flush-all ()
  "Write every count owed to any file: Emacs is exiting, or loading this anew."
  (zettel-workspace-log-repeats--regardless
    (zettel-workspace-log-repeats--flush (zettel-workspace-log-repeats--all-files))))

(defun zettel-workspace-log-repeats-close ()
  "Write every count and count nothing more: Emacs is exiting.
A record logged after this, by a hook that runs later, is written in full, so
no count is left behind.  An exit that is called off leaves it so."
  (setq zettel-workspace-log-repeats--closed t)
  (zettel-workspace-log-repeats-flush-all))

;; Registered here and not with loader.el's lifecycle hooks: a deploy reloads
;; the modules of a running Emacs and never loader.el, and an Emacs that counts
;; must write its counts at its exit.  Last, after the hooks that log.
(unless noninteractive
  (add-hook 'kill-emacs-hook #'zettel-workspace-log-repeats-close 100))

(provide 'log-repeats)

;;; log-repeats.el ends here
