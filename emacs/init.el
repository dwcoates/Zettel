;;; init.el --- Zettel Emacs -*- lexical-binding: t; -*-

;;; Commentary:

;; In order: the environment of the user's login shell, the packages, the
;; shipped defaults (zettel-defaults.el), the user's own config.el and custom.el
;; from `config/' under Zettel's home, and Zettel itself.  Zettel is last, so the
;; user's settings beat the defaults and Zettel's keys beat both.
;;
;; early-init.el has put Zettel's Lisp on the load path and pointed everything
;; Emacs writes at Zettel's home.
;;
;; THIS FILE RUNS UNCOMPILED, so it holds the order and little else.  What it
;; loads runs from what an earlier start or the installer prepared, when that is
;; made from the very files that stand here now (zettel-prepared.el).

;;; Code:

(defvar zettel-init-checkout)
(defvar server-name)
(defvar zettel-workspace-env-file)
(declare-function server-running-p "server" (&optional name))
(declare-function zettel-env-load "zettel-env" (file))
(declare-function zettel-home "home" (&optional path))
(declare-function zettel-home-name-server "home" ())
(declare-function zettel-home-state-dir "home" ())
(declare-function zettel-packages-activate "zettel-packages" (manifest dir &optional autoloads))
(declare-function zettel-prepared-file "zettel-prepared" (name))
(declare-function zettel-prepared-finish "zettel-prepared" ())
(declare-function zettel-prepared-load "zettel-prepared" (source))
(declare-function zettel-prepared-open "zettel-prepared" ())
(declare-function zettel-user-config-load "user-config" (name))
(declare-function zettel-user-config-report "user-config" ())
(declare-function zettel-user-config-try "user-config" (name read))
(declare-function zettel-warnings-record "warning-route" (level message &optional scope))
(declare-function zettel-warnings-release "warning-route" ())

(defconst zettel-init-collect-limit (1- (* 256 1024 1024))
  "Bytes Emacs may allocate before it collects its garbage, up to the user's files.
A start allocates less and keeps nearly all of it, so a collection in it finds
nothing to free.  One less than the round number somebody else might set, so the
limit is known for this file's own.")

(defvar zettel-init--collect-limit-before gc-cons-threshold
  "The limit in force before this file, which the user's files find again.")

(setq gc-cons-threshold zettel-init-collect-limit)

(unwind-protect
    (progn
      (load (expand-file-name "emacs/zettel-prepared.el" zettel-init-checkout) nil 'nomessage 'nosuffix)
      (zettel-prepared-open)
      (unwind-protect
          (progn
            (zettel-prepared-load "lisp/log-site.el")
            (zettel-prepared-load "lisp/user-config.el")
            (zettel-prepared-load "emacs/zettel-env.el")
            (zettel-prepared-load "emacs/zettel-packages.el")

            ;; The environment.  Each new daemon reads the same file, whose default
            ;; place this is (daemon.el).
            (setq zettel-workspace-env-file (expand-file-name "env" (zettel-home-state-dir)))
            (zettel-env-load zettel-workspace-env-file)

            ;; The packages.
            (let ((dir (zettel-home "emacs/packages")))
              (zettel-packages-activate (expand-file-name "emacs/packages.json" zettel-init-checkout) dir
                                        (zettel-prepared-file "autoloads.elc"))
              (zettel-user-config-try "packages.json" (lambda (file) (zettel-packages-activate file dir))))

            ;; The defaults.
            (zettel-prepared-load "emacs/zettel-defaults.el")

            ;; `emacsclient' reaches this Emacs by the name of its install.  Started
            ;; before the user's files and Zettel, so an Emacs one of them broke still
            ;; answers.
            (zettel-home-name-server)
            (unless noninteractive
              (require 'server)
              (if (server-running-p)
                  (zettel-warnings-record
                   'warn
                   (zettel-workspace--log-msg
                    "another Emacs already serves {server}, so emacsclient does not reach this one"
                    :server server-name)
                   '(:zettel-workspace-central "the server is process-wide"))
                (server-start))))
        ;; However far it came, an index that could not be read is reported.
        (zettel-prepared-finish)))
  ;; Before the user's files, which may keep the limit they find to put it back
  ;; later.  A package that set another meanwhile keeps its own.
  (when (eql gc-cons-threshold zettel-init-collect-limit)
    (setq gc-cons-threshold zettel-init--collect-limit-before)))

;; The user's own, then Zettel.
(zettel-user-config-load "config.el")
(zettel-user-config-load "custom.el")
;; Reported even when Zettel's own load signals a module of its that failed.
(unwind-protect
    (require 'zettel)
  (zettel-user-config-report)
  (zettel-warnings-release))

;;; init.el ends here
