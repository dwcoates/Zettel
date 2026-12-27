;;; test-panels-cover.el --- ERT tests for panels-cover.el -*- lexical-binding: t; -*-

;;; Commentary:

;; What covered the panels is opened, shown and quit through the real
;; primitives on real windows; only the workspace's identity, the sidebar's
;; web view and the gui registry's validation are stood in for.

;;; Code:

(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))
(require 'dired)

(defmacro zettel-workspace-test-cover--with-panels (&rest body)
  "Run BODY with ws1's panels mounted over a window showing `under'.
BODY sees `view', `input', `under', `other', `infos' (the INFO records,
newest first) and `sidebar' (how often the sidebar was shown)."
  (declare (indent 0))
  `(zettel-workspace-test--with-clean-state
     (let* ((view (generate-new-buffer "*agent-frontend-ws1*"))
            (input (generate-new-buffer "*agent-panel-input-ws1*"))
            (under (generate-new-buffer "under"))
            (other (generate-new-buffer "other"))
            (current "ws1")
            (infos nil)
            (sidebar 0)
            (post-command-hook nil)
            (zettel-workspace--panels-cover-due nil)
            (zettel-workspace--panels-cover-timer nil)
            (wconf (current-window-configuration)))
       (ignore sidebar infos)
       (unwind-protect
           (cl-letf (((symbol-function 'zettel-workspace--ws-current-name) (lambda () current))
                     ((symbol-function 'zettel-workspace--ensure-input-buffer) (lambda (_ws) input))
                     ((symbol-function 'zettel-workspace-sidebar-view-show)
                      (lambda () (cl-incf sidebar)))
                     ((symbol-function 'zettel-workspace-sidebar-view-hide) #'ignore)
                     ((symbol-function 'zettel-workspace--emit-info)
                      (zettel-workspace-test--record-into infos)))
             (delete-other-windows)
             (set-window-buffer (selected-window) under)
             (dolist (ws '("ws1" "ws2"))
               (zettel-workspace--ws-put ws :project-dir "/w"))
             (zettel-workspace--ws-put "ws1" :frontend-buffer view)
             (zettel-workspace--ws-put "ws1" :input-buffer input)
             (zettel-workspace--frontend-dispatch-show "ws1")
             (should (zettel-workspace--panels-visible-p))
             ,@body)
         (when (timerp zettel-workspace--panels-cover-timer)
           (cancel-timer zettel-workspace--panels-cover-timer))
         (dolist (win (window-list nil 'nomini))
           (set-window-dedicated-p win nil))
         (set-window-configuration wconf)
         (dolist (buffer (list view input under other))
           (when (buffer-live-p buffer) (kill-buffer buffer)))))))

(defvar zettel-workspace-test-cover--magit-windows nil
  "The window configuration magit saves as it takes the frame.")

(defun zettel-workspace-test-cover--end-command ()
  "Run what the end of a command runs."
  (run-hooks 'post-command-hook))

(defun zettel-workspace-test-cover--shown ()
  "Return the names of the buffers on the frame, sorted."
  (sort (mapcar (lambda (win) (buffer-name (window-buffer win)))
                (window-list nil 'nomini))
        #'string<))

(defconst zettel-workspace-test-cover--panels
  '("*agent-frontend-ws1*" "*agent-panel-input-ws1*")
  "What the frame holds with ws1's panels up.")

(ert-deftest zettel-workspace-test-panels-cover-quitting-dired-restores-every-panel ()
  "`q' in a dired opened over the panels brings the view, composer and sidebar
back."
  (zettel-workspace-test-cover--with-panels
    (let ((dired-buffer nil) (before sidebar))
      (unwind-protect
          (progn
            ;; Act
            (dired temporary-file-directory)
            (setq dired-buffer (current-buffer))
            (zettel-workspace-test-cover--end-command)
            (should (equal (zettel-workspace-test-cover--shown) (list (buffer-name dired-buffer))))
            (quit-window)
            (zettel-workspace-test-cover--end-command)
            ;; Assert
            (should (equal (zettel-workspace-test-cover--shown) zettel-workspace-test-cover--panels))
            (should (> sidebar before))
            (should (eq (window-buffer (selected-window)) input))
            (should-not (zettel-workspace--ws-get "ws1" :panels-closed-by-user))
            (should-not (zettel-workspace--ws-get "ws1" :panels-cover)))
        (when (buffer-live-p dired-buffer) (kill-buffer dired-buffer))))))

(ert-deftest zettel-workspace-test-panels-cover-killing-the-cover-restores-the-panels ()
  "Killing the buffer that covered the panels brings them back."
  (zettel-workspace-test-cover--with-panels
    (switch-to-buffer other)
    (kill-buffer other)
    (zettel-workspace-test-cover--end-command)
    (should (equal (zettel-workspace-test-cover--shown) zettel-workspace-test-cover--panels))))

(ert-deftest zettel-workspace-test-panels-cover-burying-the-cover-restores-the-panels ()
  "`bury-buffer' on the buffer that covered the panels brings them back."
  (zettel-workspace-test-cover--with-panels
    (switch-to-buffer other)
    (bury-buffer)
    (zettel-workspace-test-cover--end-command)
    (should (equal (zettel-workspace-test-cover--shown) zettel-workspace-test-cover--panels))))

(ert-deftest zettel-workspace-test-panels-cover-burying-an-unshown-buffer-settles-nothing ()
  "A bury that names a buffer takes nothing off the frame."
  (zettel-workspace-test-cover--with-panels
    (switch-to-buffer other)
    (bury-buffer under)
    (should-not zettel-workspace--panels-cover-due)
    (should (equal (zettel-workspace-test-cover--shown) '("other")))))

(ert-deftest zettel-workspace-test-panels-cover-nested-quits-step-back-then-restore ()
  "Quitting a buffer opened from the cover lands on the cover; quitting that
restores."
  (zettel-workspace-test-cover--with-panels
    (let ((inner (generate-new-buffer "inner")))
      (unwind-protect
          (progn
            (switch-to-buffer other)
            (pop-to-buffer-same-window inner)
            (quit-window)
            (zettel-workspace-test-cover--end-command)
            (should (equal (zettel-workspace-test-cover--shown) '("other")))
            (quit-window)
            (zettel-workspace-test-cover--end-command)
            (should (equal (zettel-workspace-test-cover--shown)
                           zettel-workspace-test-cover--panels)))
        (kill-buffer inner)))))

(ert-deftest zettel-workspace-test-panels-cover-restores-over-a-split-layout ()
  "The panels come back when the layout under them held several windows."
  (zettel-workspace-test-cover--with-panels
    (zettel-workspace--simple-hide-and-preserve-status)
    (set-window-buffer (split-window) (get-buffer-create "beside"))
    (unwind-protect
        (progn
          (zettel-workspace--frontend-dispatch-show "ws1")
          (switch-to-buffer other)
          (should (equal (zettel-workspace-test-cover--shown) '("beside" "other")))
          (quit-window)
          (zettel-workspace-test-cover--end-command)
          (should (equal (zettel-workspace-test-cover--shown)
                         zettel-workspace-test-cover--panels)))
      (kill-buffer "beside"))))

(ert-deftest zettel-workspace-test-panels-cover-split-beside-a-standing-cover-stays ()
  "Quitting a second window leaves the cover that still stands."
  (zettel-workspace-test-cover--with-panels
    (let ((beside (generate-new-buffer "beside")))
      (unwind-protect
          (progn
            (switch-to-buffer other)
            (let ((win (split-window)))
              (set-window-buffer win beside)
              (quit-window nil win))
            (zettel-workspace-test-cover--end-command)
            (should (memq other (mapcar #'window-buffer (window-list nil 'nomini))))
            (should-not (zettel-workspace--panels-visible-p)))
        (kill-buffer beside)))))

(ert-deftest zettel-workspace-test-panels-cover-magit-quit-restores-every-panel ()
  "A cover quit through a saved window configuration showing the view alone, as
magit's is, brings every panel back."
  (zettel-workspace-test-cover--with-panels
    (cl-letf (((symbol-function 'zettel-workspace--magit-status-same-window)
               (lambda (_dir)
                 (setq zettel-workspace-test-cover--magit-windows (current-window-configuration))
                 (display-buffer other '(display-buffer-same-window)))))
      (let ((zettel-workspace-test-cover--magit-windows nil))
        ;; Act
        (zettel-workspace-magit-status-workspace)
        (zettel-workspace-test-cover--end-command)
        (should (equal (zettel-workspace-test-cover--shown) '("other")))
        (quit-window)
        (set-window-configuration zettel-workspace-test-cover--magit-windows)
        (zettel-workspace-test-cover--end-command)
        ;; Assert
        (should (equal (zettel-workspace-test-cover--shown)
                       zettel-workspace-test-cover--panels))))))

(ert-deftest zettel-workspace-test-panels-cover-none-when-the-panels-were-closed ()
  "A buffer opened with the panels closed brings nothing back when quit."
  (zettel-workspace-test-cover--with-panels
    (zettel-workspace--simple-hide-and-preserve-status)
    (switch-to-buffer other)
    (quit-window)
    (zettel-workspace-test-cover--end-command)
    (should-not (zettel-workspace--panels-any-visible-p))))

(ert-deftest zettel-workspace-test-panels-cover-user-close-ends-it ()
  "Closing the panels while something covers them owes nothing any more."
  (zettel-workspace-test-cover--with-panels
    (switch-to-buffer other)
    (zettel-workspace--on-simple-close "ws1")
    (should-not (zettel-workspace--ws-get "ws1" :panels-cover))))

(ert-deftest zettel-workspace-test-panels-cover-waits-for-the-minibuffer ()
  "A quit under an open minibuffer settles at the first command after it."
  (zettel-workspace-test-cover--with-panels
    (switch-to-buffer other)
    (quit-window)
    (cl-letf (((symbol-function 'active-minibuffer-window) (lambda () t)))
      (zettel-workspace-test-cover--end-command)
      (should-not (zettel-workspace--panels-visible-p)))
    (zettel-workspace-test-cover--end-command)
    (should (zettel-workspace--panels-visible-p))))

(ert-deftest zettel-workspace-test-panels-cover-left-workspace-restores-on-return ()
  "A workspace left in the quitting command is owed its panels on the switch
back, and the frame shows the other workspace untouched."
  (zettel-workspace-test-cover--with-panels
    (switch-to-buffer other)
    (quit-window)
    (setq current "ws2")
    (zettel-workspace-test-cover--end-command)
    (should-not (get-buffer-window view))
    (should (zettel-workspace--ws-panels-open-preferred-p "ws1"))))

(ert-deftest zettel-workspace-test-panels-cover-settles-without-a-command ()
  "A buffer killed outside any command is settled by the timer."
  (zettel-workspace-test-cover--with-panels
    (switch-to-buffer other)
    (kill-buffer other)
    (should (eq (timer--function zettel-workspace--panels-cover-timer)
                #'zettel-workspace--panels-cover-settle))
    (timer-event-handler zettel-workspace--panels-cover-timer)
    (should (zettel-workspace--panels-visible-p))
    (should-not (memq #'zettel-workspace--panels-cover-settle post-command-hook))))

(ert-deftest zettel-workspace-test-panels-cover-fallback-buffer-is-no-cover ()
  "The buffer a window falls back to never keeps the panels away."
  (zettel-workspace-test-cover--with-panels
    (switch-to-buffer other)
    (cl-letf (((symbol-function 'zettel-perspectives-fallback-buffer) (lambda () under)))
      (set-window-buffer (selected-window) under))
    (should (equal (plist-get (zettel-workspace--ws-get "ws1" :panels-cover) :buffers)
                   (list other)))))

(ert-deftest zettel-workspace-test-panels-cover-records-its-beginning-and-end ()
  "The cover's beginning and what its quit did are INFO records."
  (zettel-workspace-test-cover--with-panels
    (switch-to-buffer other)
    (quit-window)
    (zettel-workspace-test-cover--end-command)
    (let ((texts (mapcar (lambda (record) (format "%s" record)) infos)))
      (should (seq-some (lambda (s) (string-match-p "cover-begun ws=ws1" s)) texts))
      (should (seq-some (lambda (s) (string-match-p "cover-quit ws=ws1 outcome=panels-restored" s))
                        texts)))))

;;; test-panels-cover.el ends here
