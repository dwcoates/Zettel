;;; test-spare-page.el --- ERT tests for spare-page.el -*- lexical-binding: t; -*-

;;; Commentary:

;; The page loaded ahead for the first switch: when one is made, what stands in
;; its way, how it is handed to a workspace, and what ends it.  The web views
;; are the stand-ins of test-helpers.el's web view harness.
;;
;; Run with:
;;   ZETTEL_FORBID_VENDOR_CALLS=1 emacs -batch -Q -l ert \
;;     -l src/emacs/lisp/test-spare-page.el -f ert-run-tests-batch-and-exit

;;; Code:

(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))

(require 'cl-lib)

;;;; ---- Harness ----

(defvar zettel-workspace-test-sp--asks nil
  "Every ask for leave to make a spare page, newest first, as (CONN . KEYS).")

(defvar zettel-workspace-test-sp--armed 0
  "How many times a spare page was said to be wanted.")

(defvar zettel-workspace-test-sp--allowed nil
  "The workspaces the daemon allows the spare page.")

(defvar zettel-workspace-test-sp--quiet nil
  "Whether the quiet state stands.")

(defvar zettel-workspace-test-sp--port 1
  "The port of the daemon every workspace is on.")

(defun zettel-workspace-test-sp--url (ws)
  "The address WS's page loads at when it loads at its own."
  (format "http://ws-%s.localhost:%d/?workspace=id-%s&dir=%%2Ftmp%%2F%s" ws zettel-workspace-test-sp--port ws ws))

(defmacro zettel-workspace-test-sp--with (&rest body)
  "Run BODY with \"alpha\" shown and drawn, and \"beta\" open with no page.
The daemon allows both the spare page."
  (declare (indent 0))
  `(zettel-workspace-test-wh--with-host
     (let ((zettel-workspace-test-sp--asks nil)
           (zettel-workspace-test-sp--armed 0)
           (zettel-workspace-test-sp--allowed '("alpha" "beta"))
           (zettel-workspace-test-sp--quiet nil)
           (zettel-workspace-test-sp--port 1)
           (zettel-workspace-spare-page-arm-function
            (lambda () (setq zettel-workspace-test-sp--armed (1+ zettel-workspace-test-sp--armed)))))
       (cl-letf (((symbol-function 'zettel-workspace-rpc-admit-spare-page)
                  (lambda (conn _request &rest keys) (push (cons conn keys) zettel-workspace-test-sp--asks)))
                 ((symbol-function 'zettel-workspace-host-state)
                  (lambda (ws) (list :spare-page-allowed (and (member ws zettel-workspace-test-sp--allowed) t))))
                 ((symbol-function 'zettel-workspace--live-ws-names) (lambda () (list "alpha" "beta")))
                 ((symbol-function 'zettel-workspace-persistent-wifi-quiet-p)
                  (lambda () zettel-workspace-test-sp--quiet))
                 ((symbol-function 'zettel-workspace-frontend-webview-url) #'zettel-workspace-test-sp--url))
         (zettel-workspace-webhost-ensure-page "alpha" 'shown)
         (zettel-workspace-webhost-show "alpha")
         (zettel-workspace-test-sp--draw "alpha")
         (setq zettel-workspace-test-sp--armed 0)
         ,@body))))

(defun zettel-workspace-test-sp--draw (ws)
  "WS's page says hello and that it has drawn."
  (zettel-workspace-test-wh--hello ws)
  (zettel-workspace-test-wh--message ws "drawn" :what "page"))

(defun zettel-workspace-test-sp--answer (answer)
  "Answer the newest ask for a spare page with ANSWER, a decoded response."
  (funcall (plist-get (cdr (car zettel-workspace-test-sp--asks)) :on-response) answer))

(defun zettel-workspace-test-sp--make ()
  "Have a spare page made, as an idle moment and the daemon's leave do."
  (zettel-workspace-spare-page--consider)
  (zettel-workspace-test-sp--answer '(:arm :admitted :value nil)))

(defun zettel-workspace-test-sp--xw ()
  "The spare page's stand-in xwidget."
  (zettel-workspace-test-wh--xw (zettel-workspace-webhost-view-buffer zettel-workspace--webhost-spare)))

(defun zettel-workspace-test-sp--say (kind &rest fields)
  "The spare page sends a message of KIND with FIELDS."
  (zettel-workspace-test-wh--message-from (zettel-workspace-test-sp--xw) kind fields))

(defun zettel-workspace-test-sp--ready ()
  "Have a spare page made, and say it is ready."
  (zettel-workspace-test-sp--make)
  (zettel-workspace-test-sp--say "spareReady"))

(defun zettel-workspace-test-sp--switch (ws)
  "The user switches to WS, whose unloaded page the show loads."
  (zettel-workspace-webhost-note-switch ws)
  (unless (zettel-workspace-webhost-has-page-p ws)
    (zettel-workspace-webhost-ensure-page ws 'shown))
  (zettel-workspace-webhost-show ws))

;;;; ---- When one is made ----

(ert-deftest zettel-workspace-test-spare-page-an-idle-moment-asks-the-daemon-for-leave ()
  "With a workspace that could take it, the daemon the host is on is asked."
  (zettel-workspace-test-sp--with
    ;; Act
    (zettel-workspace-spare-page--consider)
    ;; Assert
    (should (equal (mapcar #'car zettel-workspace-test-sp--asks) (list zettel-workspace-test-wh--primary)))
    (should-not zettel-workspace--webhost-spare)))

(ert-deftest zettel-workspace-test-spare-page-an-admitted-one-is-made-at-an-address-of-its-own ()
  "It is a view at a host name no page has, and in no table of workspaces' pages."
  (zettel-workspace-test-sp--with
    ;; Act
    (zettel-workspace-test-sp--make)
    ;; Assert
    (should (equal (car (car zettel-workspace-test-wh--views)) "http://page-1.localhost:1/?spare=1"))
    (should zettel-workspace--webhost-spare)
    (should (equal (hash-table-keys zettel-workspace--webhost-views) '("id-alpha")))
    (should (zerop (hash-table-count zettel-workspace--webhost-incoming)))
    (should (assq (zettel-workspace-test-sp--xw) zettel-workspace-test-wh--attached))))

(ert-deftest zettel-workspace-test-spare-page-nothing-is-asked-while-something-is-in-the-way ()
  "Each thing in the way keeps a spare page from being asked for, and is named."
  (pcase-dolist
      (`(,why ,arrange)
       (list (list 'one-stands (lambda () (zettel-workspace-test-sp--make)))
             (list 'asking (lambda () (setq zettel-workspace-spare-page--asking t)))
             (list 'nothing-shown (lambda () (setq zettel-workspace--webhost-shown nil)))
             (list 'quiet (lambda () (setq zettel-workspace-test-sp--quiet t)))
             (list 'no-link (lambda () (setq zettel-workspace-test-wh--primary nil)))
             (list 'handover (lambda () (setq zettel-workspace-test-wh--successor (zettel-workspace-test-wh--conn "127.0.0.1:2"))))
             (list 'reloading (lambda () (setq zettel-workspace--webhost-reload-timer t)))
             (list 'page-loading (lambda () (zettel-workspace-webhost-ensure-page "gamma" 'slot)))
             (list 'none-could-take-it (lambda () (setq zettel-workspace-test-sp--allowed '("alpha"))))))
    (ert-info ((symbol-name why))
      (zettel-workspace-test-sp--with
        (funcall arrange)
        (setq zettel-workspace-test-sp--asks nil)
        ;; Act
        (let ((blocker (zettel-workspace-spare-page--blocker)))
          (zettel-workspace-spare-page--consider)
          ;; Assert
          (should (eq blocker why))
          (should-not zettel-workspace-test-sp--asks))))))

(ert-deftest zettel-workspace-test-spare-page-a-page-that-has-not-said-hello-is-loading ()
  "A page loading again in its own view stands under no bound, and is loading."
  (zettel-workspace-test-sp--with
    (zettel-workspace--webhost-reload-view (zettel-workspace-test-wh--view "alpha") 1 nil)
    ;; Act / Assert
    (should (eq (zettel-workspace-spare-page--blocker) 'page-loading))))

(ert-deftest zettel-workspace-test-spare-page-none-is-made-while-the-host-is-short-of-memory ()
  "The daemon's refusal makes none, and is recorded with the pressure it read."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-wh--capturing
      (zettel-workspace-spare-page--consider)
      ;; Act
      (zettel-workspace-test-sp--answer '(:arm :memory-short :value (:pressure-level 2)))
      ;; Assert
      (should-not zettel-workspace--webhost-spare)
      (should (zerop zettel-workspace-test-sp--armed))
      (should (zettel-workspace-test-wh--logged-p 'info "why=memory-short pressure-level=2"))
      ;; The next occasion asks again.
      (should-not (zettel-workspace-spare-page--blocker)))))

(ert-deftest zettel-workspace-test-spare-page-an-ask-that-fails-makes-none-and-may-be-asked-again ()
  "A transport failure is recorded, and holds up no later ask."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-wh--capturing
      (zettel-workspace-spare-page--consider)
      ;; Act
      (funcall (plist-get (cdr (car zettel-workspace-test-sp--asks)) :on-failure) '(:kind :refused))
      ;; Assert
      (should-not zettel-workspace--webhost-spare)
      (should (zettel-workspace-test-wh--logged-p 'warn "why=ask-failed"))
      (should-not (zettel-workspace-spare-page--blocker)))))

(ert-deftest zettel-workspace-test-spare-page-an-answer-with-an-arm-not-known-is-an-error ()
  "An answer this build cannot read makes none, and is recorded at ERROR."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-wh--capturing
      (zettel-workspace-spare-page--consider)
      ;; Act
      (zettel-workspace-test-sp--answer '(:arm :later :value nil))
      ;; Assert
      (should-not zettel-workspace--webhost-spare)
      (should (zettel-workspace-test-wh--logged-p 'error "elisp.spare-page.answer-unknown arm=:later")))))

(ert-deftest zettel-workspace-test-spare-page-leave-that-comes-during-a-switch-makes-none-yet ()
  "What came up while the daemon was asked puts it off to the next idle moment."
  (pcase-dolist
      (`(,why ,arrange)
       (list (list "page-loading" (lambda () (zettel-workspace-test-sp--switch "beta")))
             (list "input-pending" (lambda () (setq unread-command-events (list ?a))))
             (list "daemon-changed" (lambda () (setq zettel-workspace-test-wh--primary (zettel-workspace-test-wh--conn "127.0.0.1:2"))))))
    (ert-info (why)
      (zettel-workspace-test-sp--with
        (zettel-workspace-test-wh--capturing
          (let ((unread-command-events nil))
            (zettel-workspace-spare-page--consider)
            (funcall arrange)
            (setq zettel-workspace-test-sp--armed 0)
            ;; Act
            (zettel-workspace-test-sp--answer '(:arm :admitted :value nil))
            ;; Assert
            (should-not zettel-workspace--webhost-spare)
            (should (= zettel-workspace-test-sp--armed 1))
            (should (zettel-workspace-test-wh--logged-p 'info (concat "elisp.spare-page.not-made why=" why)))))))))

(ert-deftest zettel-workspace-test-spare-page-an-occasion-considers-one-once-idle ()
  "A page drawn, shown or dropped, and the quiet state moving, are occasions."
  (pcase-dolist
      (`(,what ,act)
       (list (list "drawn" (lambda () (zettel-workspace-test-wh--message "alpha" "drawn" :what "page")))
             (list "shown" (lambda () (zettel-workspace-webhost-show "beta")))
             (list "dropped" (lambda () (zettel-workspace-webhost-remove "alpha" t)))
             (list "quiet" (lambda () (cl-letf (((symbol-function 'zettel-workspace-sidebar-view-set-quiet) #'ignore))
                                        (zettel-workspace-webhost-set-quiet nil))))))
    (ert-info (what)
      (zettel-workspace-test-sp--with
        ;; Act
        (funcall act)
        ;; Assert
        (should (> zettel-workspace-test-sp--armed 0))))))

(ert-deftest zettel-workspace-test-spare-page-an-occasion-arms-nothing-while-one-stands ()
  "With a spare page standing there is nothing to consider."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--ready)
    ;; Act
    (zettel-workspace-spare-page-want)
    ;; Assert
    (should (zerop zettel-workspace-test-sp--armed))))

(ert-deftest zettel-workspace-test-spare-page-the-timer-waits-for-the-user-to-be-idle ()
  "The timer is an idle one, registered so that one stands at a time."
  (let (armed registered)
    (cl-letf (((symbol-function 'run-with-idle-timer)
               (lambda (seconds repeat function &rest _) (setq armed (list seconds repeat function)) 'timer))
              ((symbol-function 'zettel-workspace--register-timer) (lambda (key timer) (setq registered (list key timer)))))
      ;; Act
      (zettel-workspace-spare-page--arm-timer)
      ;; Assert
      (should (equal armed (list zettel-workspace-spare-page-idle-seconds nil #'zettel-workspace-spare-page--consider)))
      (should (equal registered '(zettel-workspace-spare-page timer))))))

;;;; ---- Standing by ----

(ert-deftest zettel-workspace-test-spare-page-one-that-is-ready-stands-under-no-bound ()
  "Its word that it is ready ends the bound it was made under."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--make)
    (should (zettel-workspace-webhost-view-timer zettel-workspace--webhost-spare))
    ;; Act
    (zettel-workspace-test-sp--say "spareReady")
    ;; Assert
    (should (zettel-workspace-webhost-view-ready zettel-workspace--webhost-spare))
    (should-not (zettel-workspace-webhost-view-timer zettel-workspace--webhost-spare))
    (should (= (length zettel-workspace-test-wh--cancelled) 2))))

(ert-deftest zettel-workspace-test-spare-page-one-that-is-never-ready-is-ended ()
  "One that says nothing within its bound is recorded at WARN and ended."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-wh--capturing
      (zettel-workspace-test-sp--make)
      ;; Act
      (zettel-workspace-test-wh--fire #'zettel-workspace-spare-page--overdue)
      ;; Assert
      (should-not zettel-workspace--webhost-spare)
      (should-not (buffer-live-p (cdr (car zettel-workspace-test-wh--views))))
      (should (zettel-workspace-test-wh--logged-p 'warn "elisp.spare-page.overdue")))))

(ert-deftest zettel-workspace-test-spare-page-a-bound-that-outlives-its-page-ends-no-other ()
  "The bound of a spare page that is gone leaves the one that stands now."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--make)
    (let ((gone zettel-workspace--webhost-spare))
      (zettel-workspace-spare-page-end "killed")
      (zettel-workspace-test-sp--ready)
      ;; Act
      (zettel-workspace-spare-page--overdue gone)
      ;; Assert
      (should zettel-workspace--webhost-spare))))

(ert-deftest zettel-workspace-test-spare-page-a-lost-one-is-ended-and-not-remade-at-once ()
  "A spare page that says it is lost is ended; only an occasion makes another."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-wh--capturing
      (zettel-workspace-test-sp--ready)
      ;; Act
      (zettel-workspace-test-sp--say "spareLost" :cause "its stream ended")
      ;; Assert
      (should-not zettel-workspace--webhost-spare)
      (should (zerop zettel-workspace-test-sp--armed))
      (should (zettel-workspace-test-wh--logged-p 'info "elisp.spare-page.lost cause=its stream ended")))))

(ert-deftest zettel-workspace-test-spare-page-one-that-loads-again-once-ready-is-ended ()
  "A second document in its view is not the page that said it was ready."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--ready)
    ;; Act
    (zettel-workspace-test-wh--load-of (zettel-workspace-test-sp--xw) "load-committed" "http://page-1.localhost:1/?spare=1")
    ;; Assert
    (should-not zettel-workspace--webhost-spare)))

(ert-deftest zettel-workspace-test-spare-page-its-process-is-read-and-restated-for-no-workspace ()
  "Its process is known before it is taken, and no workspace is said to hold it."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--make)
    (setf (alist-get (zettel-workspace-test-sp--xw) zettel-workspace-test-wh--pids) 4242)
    (setq zettel-workspace-test-wh--page-states nil)
    ;; Act
    (zettel-workspace-test-wh--load-of (zettel-workspace-test-sp--xw) "load-committed" "http://page-1.localhost:1/?spare=1")
    ;; Assert
    (should (eql (zettel-workspace-webhost-view-pid zettel-workspace--webhost-spare) 4242))
    (should-not zettel-workspace-test-wh--page-states)))

(ert-deftest zettel-workspace-test-spare-page-it-hears-nothing-meant-for-the-workspaces-pages ()
  "What every page is told is not told to the spare page, which could not read it."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--ready)
    ;; Act
    (zettel-workspace--webhost-broadcast (zettel-workspace--webhost-message "dismissOverlays"))
    ;; Assert
    (should (member "dismissOverlays" (zettel-workspace-test-wh--kinds "alpha")))
    (should-not (zettel-workspace-test-wh--posts-to (zettel-workspace-test-sp--xw)))))

(ert-deftest zettel-workspace-test-spare-page-it-is-kept-by-what-tends-every-web-view ()
  "It is attached again, sampled by the profiler, and never taken for a leak."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--ready)
    (setq zettel-workspace-test-wh--attached nil)
    ;; Act
    (zettel-workspace--webhost-reattach-pages)
    (zettel-workspace--webhost-kill-untracked-buffers)
    ;; Assert
    (should (assq (zettel-workspace-test-sp--xw) zettel-workspace-test-wh--attached))
    (should (buffer-live-p (zettel-workspace-webhost-view-buffer zettel-workspace--webhost-spare)))
    (should (member "spare" (mapcar #'car (zettel-workspace-webhost-page-buffers))))))

;;;; ---- What ends one ----

(ert-deftest zettel-workspace-test-spare-page-the-link-leaving-its-daemon-ends-it ()
  "One loaded from the daemon the link stays on is kept, any other is ended."
  (pcase-dolist (`(,address ,kept) '(("127.0.0.1:1" t) ("127.0.0.1:2" nil)))
    (ert-info (address)
      (zettel-workspace-test-sp--with
        (cl-letf (((symbol-function 'zettel-workspace-sidebar-view-follow-daemon) #'ignore))
          (zettel-workspace-test-sp--ready)
          (setq zettel-workspace-test-wh--primary (zettel-workspace-test-wh--conn address))
          ;; Act
          (zettel-workspace-webhost-follow-daemon)
          ;; Assert
          (should (eq (and zettel-workspace--webhost-spare t) kept))
          (should (= zettel-workspace-test-sp--armed (if kept 0 1))))))))

(ert-deftest zettel-workspace-test-spare-page-a-webapp-reload-ends-it ()
  "It runs the build the reload replaces."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--ready)
    ;; Act
    (zettel-workspace-test-wh--reload)
    ;; Assert
    (should-not zettel-workspace--webhost-spare)))

(ert-deftest zettel-workspace-test-spare-page-it-goes-down-with-the-host ()
  "Killing the host kills every page view, the spare page's too."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--ready)
    (let ((buf (zettel-workspace-webhost-view-buffer zettel-workspace--webhost-spare)))
      ;; Act
      (zettel-workspace-webhost-kill)
      ;; Assert
      (should-not zettel-workspace--webhost-spare)
      (should-not (buffer-live-p buf)))))

;;;; ---- Taking it ----

(ert-deftest zettel-workspace-test-spare-page-a-first-switch-takes-it ()
  "The switch makes no web view: the spare's becomes the workspace's page.
It keeps its host name, is told the workspace's query, and its slot shows
nothing of it until it has drawn."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--ready)
    (let ((view zettel-workspace--webhost-spare)
          (made (length zettel-workspace-test-wh--views)))
      ;; Act
      (zettel-workspace-test-sp--switch "beta")
      ;; Assert
      (should (= (length zettel-workspace-test-wh--views) made))
      (should (eq (zettel-workspace-test-wh--view "beta") view))
      (should-not zettel-workspace--webhost-spare)
      (should (equal (zettel-workspace-webhost-view-url view)
                     "http://page-1.localhost:1/?workspace=id-beta&dir=%2Ftmp%2Fbeta"))
      (should (equal (buffer-name (zettel-workspace-webhost-view-buffer view)) " *agent-page-id-beta*"))
      (should-not (zettel-workspace-webhost-page-ready-p "beta"))
      (should (zettel-workspace-webhost-view-timer view))
      (let ((assign (car (zettel-workspace-test-wh--posts "beta"))))
        (should (equal (plist-get assign :kind) "assign"))
        (should (equal (plist-get assign :query) "?workspace=id-beta&dir=%2Ftmp%2Fbeta"))))))

(ert-deftest zettel-workspace-test-spare-page-a-taken-one-is-told-the-switch-at-its-hello ()
  "It is timed from the key press, as a page that had loaded would be."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--ready)
    (let ((started (zettel-workspace-webhost-note-switch "beta")))
      (zettel-workspace-webhost-ensure-page "beta" 'shown)
      (zettel-workspace-webhost-show "beta")
      ;; Act
      (zettel-workspace-test-sp--draw "beta")
      ;; Assert
      (let ((presence (seq-find (lambda (m) (equal (plist-get m :kind) "presence"))
                                (zettel-workspace-test-wh--posts "beta"))))
        (should (eq (plist-get presence :shown) t))
        (should (equal (plist-get presence :switchStartedAtMs) started)))
      (should (zettel-workspace-webhost-page-ready-p "beta")))))

(ert-deftest zettel-workspace-test-spare-page-a-page-a-reload-deferred-takes-it-when-shown ()
  "A deferred page has no view, so its next show may take the spare page."
  (zettel-workspace-test-sp--with
    (zettel-workspace-webhost-ensure-page "beta" 'slot)
    (zettel-workspace--webhost-defer-page "id-beta")
    (zettel-workspace-test-sp--ready)
    (let ((view zettel-workspace--webhost-spare))
      ;; Act
      (zettel-workspace-webhost-show "beta")
      ;; Assert
      (should (eq (zettel-workspace-test-wh--view "beta") view)))))

(ert-deftest zettel-workspace-test-spare-page-a-page-that-cannot-take-it-loads-at-its-own-address ()
  "Whatever keeps the spare page from a switch, the page loads as it always did."
  (pcase-dolist
      (`(,why ,arrange)
       (list (list "none-stands" #'ignore)
             (list "still-starting" (lambda () (zettel-workspace-test-sp--make)))
             (list "not-allowed" (lambda () (zettel-workspace-test-sp--ready) (setq zettel-workspace-test-sp--allowed nil)))
             (list "other-daemon" (lambda () (zettel-workspace-test-sp--ready) (setq zettel-workspace-test-sp--port 2)))))
    (ert-info (why)
      (zettel-workspace-test-sp--with
        (zettel-workspace-test-wh--capturing
          (funcall arrange)
          (let ((spare zettel-workspace--webhost-spare))
            ;; Act
            (zettel-workspace-test-sp--switch "beta")
            ;; Assert
            (should (equal (zettel-workspace-webhost-view-url (zettel-workspace-test-wh--view "beta"))
                           (zettel-workspace-test-sp--url "beta")))
            (should (eq zettel-workspace--webhost-spare spare))
            (should-not (member "assign" (zettel-workspace-test-wh--kinds "beta")))
            (should (zettel-workspace-test-wh--logged-p 'info (concat "elisp.spare-page.not-taken id=id-beta why=" why)))))))))

(ert-deftest zettel-workspace-test-spare-page-a-page-nobody-is-looking-at-leaves-it ()
  "Only a page the user looks at the place of takes the spare page."
  (pcase-dolist (`(,why ,takes) '((shown t) (load-requested t) (ungated t) (slot nil) (allocated nil)))
    (ert-info ((symbol-name why))
      (zettel-workspace-test-sp--with
        (zettel-workspace-test-sp--ready)
        ;; Act
        (zettel-workspace-webhost-ensure-page "beta" why)
        ;; Assert
        (should (eq (null zettel-workspace--webhost-spare) takes))))))

(ert-deftest zettel-workspace-test-spare-page-what-a-taken-one-said-before-is-passed-over ()
  "A page lost as it was taken is its workspace's now, and boots as any page."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--ready)
    (zettel-workspace-test-sp--switch "beta")
    ;; Act
    (zettel-workspace-test-wh--message "beta" "spareLost" :cause "its stream ended")
    ;; Assert
    (should (zettel-workspace-test-wh--view "beta"))
    (should (zettel-workspace-webhost-has-page-p "beta"))))

(ert-deftest zettel-workspace-test-spare-page-the-next-one-is-made-at-another-address ()
  "A page that was the spare keeps its host name, so the next has another."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--ready)
    (zettel-workspace-test-sp--switch "beta")
    ;; Act / Assert
    (should (equal (zettel-workspace-spare-page--url zettel-workspace-test-wh--primary) "http://page-2.localhost:1/?spare=1"))
    (zettel-workspace-webhost-remove "beta" t)
    (should (equal (zettel-workspace-spare-page--url zettel-workspace-test-wh--primary) "http://page-1.localhost:1/?spare=1"))))

;;;; ---- A page that was the spare ----

(ert-deftest zettel-workspace-test-spare-page-a-taken-one-stands-where-its-workspace-is-held ()
  "Holding its page again changes nothing: it is that workspace's on that daemon."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--ready)
    (zettel-workspace-test-sp--switch "beta")
    (let ((view (zettel-workspace-test-wh--view "beta")))
      ;; Act
      (zettel-workspace-webhost-ensure-page "beta" 'shown)
      ;; Assert
      (should (eq (zettel-workspace-test-wh--view "beta") view))
      (should (zerop (hash-table-count zettel-workspace--webhost-incoming))))))

(ert-deftest zettel-workspace-test-spare-page-a-taken-one-reloads-at-the-address-it-has ()
  "A reload of its page navigates its own view, on the host name it was loaded at."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--ready)
    (zettel-workspace-test-sp--switch "beta")
    ;; Act
    (zettel-workspace-webhost-reload-page "beta")
    ;; Assert
    (should (equal (cdr (car zettel-workspace-test-wh--navigated))
                   "http://page-1.localhost:1/?workspace=id-beta&dir=%2Ftmp%2Fbeta"))))

(ert-deftest zettel-workspace-test-spare-page-a-taken-one-moves-with-its-workspaces-daemon ()
  "A handover points its page at the successor, at the workspace's own address."
  (zettel-workspace-test-sp--with
    (zettel-workspace-test-sp--ready)
    (zettel-workspace-test-sp--switch "beta")
    (zettel-workspace-test-sp--draw "beta")
    (setq zettel-workspace-test-sp--port 2)
    ;; Act
    (zettel-workspace-webhost-reload-page "beta")
    ;; Assert
    (should (equal (zettel-workspace-webhost-view-url (gethash "id-beta" zettel-workspace--webhost-incoming))
                   (zettel-workspace-test-sp--url "beta")))))

(provide 'test-spare-page)
;;; test-spare-page.el ends here
