;;; spare-page.el --- one page loaded ahead for the first switch -*- lexical-binding: t; -*-

;;; Commentary:

;; THE SPARE PAGE (docs/optimization/SPARE-PAGE.md).  A first switch, one to a
;; workspace whose page is not loaded, had to make a web view, start its web
;; content process, and load and run the bundle before the page could ask for
;; its feed.  Emacs keeps ONE page that has done all of that and is tied to no
;; workspace; the switch takes it, and it boots as the workspace's.
;;
;; WHERE IT STANDS.  `zettel-workspace--webhost-spare', a page view in none of
;; webhost.el's tables, at `http://page-<n>.localhost:<port>/?spare=1'.  Taken,
;; it is an ordinary page view: it goes in the table under the workspace's id,
;; and its page gives itself the workspace's query (src/webapp/src/host/spare.ts).
;;
;; WHO MAY TAKE IT.  A page the user is looking at the place of
;; (`zettel-workspace--webhost-watched-reasons'), of a workspace the daemon
;; allows it (HostWorkspace.spare_page_allowed), on the daemon it was loaded
;; from.  Any other page loads at its own address as though no spare existed,
;; and so does every page while none is ready.
;;
;; WHEN ONE IS MADE.  Never during a switch: each occasion
;; (`zettel-workspace-spare-page-want') only arms an idle timer, and what stands
;; in the way is asked when it fires (`zettel-workspace-spare-page--blocker')
;; and again when the daemon has answered that the host has the memory for it.
;; Never more than one, and none that no workspace could take.
;;
;; IT IS NEVER MENDED.  A daemon change, a webapp reload, a page that lost its
;; stream or never became ready ends it, and the next occasion makes another.
;; A lost one is not remade at once, so a page that is lost as soon as it is
;; ready can never be made over and over.

;;; Code:

;; Every log call is a log-site macro (log-site.el), needed where this
;; file is expanded; loader.el loads it first.
(require 'log-site)

(require 'cl-lib)
(require 'url-parse)

;; The page view's record is webhost.el's: it is read here through its
;; accessors, and changed only by webhost.el's own functions.
(defvar zettel-workspace--webhost-central)
(defvar zettel-workspace--webhost-reload-timer)
(defvar zettel-workspace--webhost-shown)
(defvar zettel-workspace--webhost-spare)
(defvar zettel-workspace-webhost-first-draw-bound-seconds)
(declare-function zettel-workspace-webhost-daemon-conn "webhost" ())
(declare-function zettel-workspace-webhost-port "webhost" (conn))
(declare-function zettel-workspace--webhost-answer-ws "webhost" (answer))
(declare-function zettel-workspace--webhost-bound-view "webhost" (view seconds overdue &rest args))
(declare-function zettel-workspace--webhost-current-view "webhost" (id))
(declare-function zettel-workspace--webhost-end-bound "webhost" (view))
(declare-function zettel-workspace--webhost-give-view "webhost" (view id path))
(declare-function zettel-workspace--webhost-id "webhost" (ws))
(declare-function zettel-workspace--webhost-kill-view "webhost" (view why))
(declare-function zettel-workspace--webhost-make-view "webhost" (id url))
(declare-function zettel-workspace--webhost-message "webhost" (kind &rest fields))
(declare-function zettel-workspace--webhost-note-process "webhost" (view))
(declare-function zettel-workspace--webhost-place-view "webhost" (view pending))
(declare-function zettel-workspace--webhost-post "webhost" (view message))
(declare-function zettel-workspace--webhost-set-ready "webhost" (view))
(declare-function zettel-workspace--webhost-standing-views "webhost" ())
(declare-function zettel-workspace--webhost-ws-of "webhost" (id))
(declare-function zettel-workspace-webhost-view-hello "webhost" (view))
(declare-function zettel-workspace-webhost-view-id "webhost" (view))
(declare-function zettel-workspace-webhost-view-ready "webhost" (view))
(declare-function zettel-workspace-webhost-view-timer "webhost" (view))
(declare-function zettel-workspace-webhost-view-url "webhost" (view))
(declare-function zettel-workspace--register-timer "core" (key timer))
(declare-function zettel-workspace--live-ws-names "workspace" ())
(declare-function zettel-workspace-host-state "host" (ws))
(declare-function zettel-workspace-link-live "daemon-link" ())
(declare-function zettel-workspace-link-successor "daemon-link" ())
(declare-function zettel-workspace-persistent-wifi-quiet-p "persistent-wifi" ())
(declare-function zettel-workspace-rpc-admit-spare-page "zettel-workspace-rpc" (conn request &rest keys))

(defconst zettel-workspace-spare-page-id "spare"
  "The page id the spare's view and buffer carry until a workspace takes it.
No workspace has it: a workspace's id is lowercase hex.")

(defconst zettel-workspace-spare-page-idle-seconds 2
  "How long the user must have been idle before a spare page is made.
Making its web view holds the command loop for the tens of milliseconds a
switch is meant to take whole, so it waits until no key is on its way.")

(defvar zettel-workspace-spare-page--asking nil
  "Non-nil while the daemon is asked whether the host has the memory for one.")

(defvar zettel-workspace-spare-page-arm-function #'zettel-workspace-spare-page--arm-timer
  "The function called, with no arguments, when a spare page is wanted.
The timer boundary: a test runs what the timer would.")

(defun zettel-workspace-spare-page--arm-timer ()
  "Consider making a spare page once the user has been idle for a while.
One timer stands at a time."
  (zettel-workspace--register-timer
   'zettel-workspace-spare-page
   (run-with-idle-timer zettel-workspace-spare-page-idle-seconds nil
                        #'zettel-workspace-spare-page--consider)))

(defun zettel-workspace-spare-page-want ()
  "Say that a spare page may be wanted now: one is considered when idle.
Called where the answer may have changed: a page drew, was shown or was
dropped, the link moved, the quiet state changed, or this file was loaded."
  (unless zettel-workspace--webhost-spare
    (funcall zettel-workspace-spare-page-arm-function)))

(defun zettel-workspace-spare-page--allowed-p (ws)
  "Non-nil when the daemon says WS's page may be the spare one."
  (and (plist-get (zettel-workspace-host-state ws) :spare-page-allowed) t))

(defun zettel-workspace-spare-page--taker-p (ws)
  "Non-nil when WS's next show could take a spare page: it has no page view."
  (let ((id (zettel-workspace--webhost-id ws)))
    (and id
         (null (zettel-workspace--webhost-current-view id))
         (zettel-workspace-spare-page--allowed-p ws))))

(defun zettel-workspace-spare-page--loading-p (view)
  "Non-nil while VIEW's page has yet to speak, or to draw within its bound."
  (or (zettel-workspace-webhost-view-timer view)
      (not (zettel-workspace-webhost-view-hello view))))

(defun zettel-workspace-spare-page--blocker ()
  "What stands in the way of making a spare page now, a symbol, or nil."
  (cond
   (zettel-workspace--webhost-spare 'one-stands)
   (zettel-workspace-spare-page--asking 'asking)
   ((null zettel-workspace--webhost-shown) 'nothing-shown)
   ((zettel-workspace-persistent-wifi-quiet-p) 'quiet)
   ((null (zettel-workspace-link-live)) 'no-link)
   ((zettel-workspace-link-successor) 'handover)
   (zettel-workspace--webhost-reload-timer 'reloading)
   ((seq-some #'zettel-workspace-spare-page--loading-p (zettel-workspace--webhost-standing-views))
    'page-loading)
   ((not (seq-some #'zettel-workspace-spare-page--taker-p (zettel-workspace--live-ws-names)))
    'none-could-take-it)))

(defun zettel-workspace-spare-page--consider ()
  "Ask the daemon for leave to make a spare page, unless something is in the way.
What was in the way is recorded, and the occasion it passes on considers
again."
  (if-let ((why (zettel-workspace-spare-page--blocker)))
      (zettel-workspace--log zettel-workspace--webhost-central "elisp.spare-page.not-considered why={why}" :why why)
    (let ((conn (zettel-workspace-webhost-daemon-conn)))
      (setq zettel-workspace-spare-page--asking t)
      (zettel-workspace-rpc-admit-spare-page
       conn nil
       :on-response (lambda (answer)
                      (setq zettel-workspace-spare-page--asking nil)
                      (zettel-workspace-spare-page--answered conn answer))
       :on-failure (lambda (detail)
                     (setq zettel-workspace-spare-page--asking nil)
                     (zettel-workspace--warn zettel-workspace--webhost-central
                                       "elisp.spare-page.not-made why=ask-failed detail={detail}"
                                       :detail (prin1-to-string detail)))))))

(defun zettel-workspace-spare-page--answered (conn answer)
  "Act on CONN's daemon's ANSWER to whether a spare page may be made.
What stood in no way when it was asked is asked again, since a switch may
have begun since."
  (pcase (plist-get answer :arm)
    (:memory-short
     (zettel-workspace--info zettel-workspace--webhost-central
                       "elisp.spare-page.not-made why=memory-short pressure-level={pressure_level}"
                       :pressure_level (plist-get (plist-get answer :value) :pressure-level)))
    (:admitted
     (if-let ((why (or (zettel-workspace-spare-page--blocker)
                       (and (not (eq conn (zettel-workspace-webhost-daemon-conn))) 'daemon-changed)
                       (and (input-pending-p) 'input-pending))))
         (progn
           (zettel-workspace--info zettel-workspace--webhost-central "elisp.spare-page.not-made why={why}" :why why)
           (zettel-workspace-spare-page-want))
       (zettel-workspace-spare-page--make conn)))
    (arm
     (zettel-workspace--error zettel-workspace--webhost-central
                        "elisp.spare-page.answer-unknown arm={arm}" :arm (prin1-to-string arm)))))

(defun zettel-workspace-spare-page--url (conn)
  "The address a new spare page loads at on CONN's daemon.
  http://page-<n>.localhost:<daemon port>/?spare=1
A HOST NAME NO OTHER PAGE STANDS AT, since a host's pages share its six
connections (`zettel-workspace--frontend-page-origin'), a page that was the
spare keeps its own, and N is the lowest number free."
  (let ((hosts (mapcar (lambda (view)
                         (url-host (url-generic-parse-url (zettel-workspace-webhost-view-url view))))
                       (zettel-workspace--webhost-standing-views))))
    (format "http://%s:%s/?spare=1"
            (cl-loop for n from 1
                     for host = (format "page-%d.localhost" n)
                     unless (member host hosts) return host)
            (zettel-workspace-webhost-port conn))))

(defun zettel-workspace-spare-page--make (conn)
  "Make the spare page on CONN's daemon.
It must say it is ready within the bound every new page view's draw has
\(`zettel-workspace-webhost-first-draw-bound-seconds'): readiness is the first
part of such a draw, a process started and a bundle run."
  (let ((view (zettel-workspace--webhost-make-view zettel-workspace-spare-page-id (zettel-workspace-spare-page--url conn))))
    (zettel-workspace--webhost-bound-view view zettel-workspace-webhost-first-draw-bound-seconds
                                    #'zettel-workspace-spare-page--overdue view)
    (setq zettel-workspace--webhost-spare view)))

(defun zettel-workspace-spare-page--overdue (view)
  "End VIEW, the spare page, which did not say it was ready within its bound."
  (when (eq view zettel-workspace--webhost-spare)
    (zettel-workspace--warn zettel-workspace--webhost-central
                      "elisp.spare-page.overdue bound_s={bound}: the spare page did not say it was ready; it is ended"
                      :bound zettel-workspace-webhost-first-draw-bound-seconds)
    (zettel-workspace-spare-page-end "overdue")))

(defun zettel-workspace-spare-page-end (why)
  "End the spare page, when one stands, for WHY, a word the record names.
None is made in its place now: the next occasion does that."
  (when-let ((view zettel-workspace--webhost-spare))
    (zettel-workspace--webhost-kill-view view why)
    (setq zettel-workspace--webhost-spare nil)
    (zettel-workspace--info zettel-workspace--webhost-central "elisp.spare-page.ended why={why}" :why why)))

(defun zettel-workspace-spare-page-on-message (view message)
  "Take MESSAGE, `spareReady' or `spareLost', which VIEW's page sent.
A page that has been taken is no longer the spare, and what it said before it
read its assignment means nothing any more."
  (let ((kind (plist-get message :kind)))
    (cond
     ((not (eq view zettel-workspace--webhost-spare))
      (zettel-workspace--log zettel-workspace--webhost-central
                       "elisp.spare-page.message-after-take id={id} kind={kind}"
                       :id (zettel-workspace-webhost-view-id view) :kind kind))
     ((equal kind "spareReady")
      (zettel-workspace--webhost-end-bound view)
      (zettel-workspace--webhost-set-ready view)
      (zettel-workspace--info zettel-workspace--webhost-central "elisp.spare-page.ready url={url}"
                        :url (zettel-workspace-webhost-view-url view)))
     (t
      (zettel-workspace--info zettel-workspace--webhost-central "elisp.spare-page.lost cause={cause}"
                        :cause (plist-get message :cause))
      (zettel-workspace-spare-page-end "lost")))))

(defun zettel-workspace-spare-page-on-commit ()
  "The spare page's view committed a document: its own first, or one after it.
A SPARE THAT LOADS AGAIN ONCE IT WAS READY is not the page that said so (its
web content process ended, and WebKit loaded the address anew), so it is
ended rather than handed out before it has started."
  (if (zettel-workspace-webhost-view-ready zettel-workspace--webhost-spare)
      (zettel-workspace-spare-page-end "loaded-again")
    (zettel-workspace--webhost-note-process zettel-workspace--webhost-spare)))

(defun zettel-workspace-spare-page-follow-daemon ()
  "End a spare page of a daemon the link has left, and consider another.
Run by every edge of the link."
  (when (and zettel-workspace--webhost-spare
             (not (zettel-workspace-spare-page--of-daemon-p
                   (format "http://localhost:%s/"
                           (zettel-workspace-webhost-port (zettel-workspace-webhost-daemon-conn))))))
    (zettel-workspace-spare-page-end "daemon-changed"))
  (zettel-workspace-spare-page-want))

(defun zettel-workspace-spare-page--of-daemon-p (url)
  "Non-nil when the spare page was loaded from the daemon URL names."
  (equal (url-port (url-generic-parse-url (zettel-workspace-webhost-view-url zettel-workspace--webhost-spare)))
         (url-port (url-generic-parse-url url))))

(defun zettel-workspace-spare-page--refusal (id url)
  "Why page ID, wanted at URL, cannot be the spare page, a symbol, or nil."
  (let ((ws (zettel-workspace--webhost-ws-of id)))
    (cond
     ((null zettel-workspace--webhost-spare) 'none-stands)
     ((not (zettel-workspace-webhost-view-ready zettel-workspace--webhost-spare)) 'still-starting)
     ((not (and ws (zettel-workspace-spare-page--allowed-p ws))) 'not-allowed)
     ((not (zettel-workspace-spare-page--of-daemon-p url)) 'other-daemon))))

(defun zettel-workspace-spare-page-take (id url pending)
  "Make the spare page page ID's view, wanted at URL, handing it PENDING.
Answers the view, or nil when it cannot be, and the caller then loads the page
as though no spare existed.  The view keeps the host name it was loaded at, so
its URL is that host's with the workspace's query, which a reload loads."
  (let ((scope (zettel-workspace--webhost-answer-ws (list :id id)))
        (refusal (zettel-workspace-spare-page--refusal id url)))
    (if refusal
        (progn
          (zettel-workspace--info scope "elisp.spare-page.not-taken id={id} why={why}" :id id :why refusal)
          nil)
      (let* ((view zettel-workspace--webhost-spare)
             (path (url-filename (url-generic-parse-url url)))
             (query (substring path (string-search "?" path))))
        (setq zettel-workspace--webhost-spare nil)
        (zettel-workspace--webhost-give-view view id path)
        (zettel-workspace--webhost-place-view view pending)
        (zettel-workspace--webhost-post view (zettel-workspace--webhost-message "assign" :query query))
        (zettel-workspace--info scope "elisp.spare-page.taken id={id} url={url}"
                          :id id :url (zettel-workspace-webhost-view-url view))
        view))))

;; A LOAD OF THIS FILE INTO A RUNNING EMACS is an occasion of its own.
(zettel-workspace-spare-page-want)

(provide 'spare-page)
;;; spare-page.el ends here
