;;; zettel-env.el --- the environment of the user's login shell -*- lexical-binding: t; -*-

;;; Commentary:

;; macOS starts an app with none of what the user's shell profile sets, so the
;; installer (and `zettel-emacs-refresh', after a change to that profile)
;; writes it to `env' in Zettel's state directory: a Lisp list of
;; "NAME=value" strings.  init.el gives it to this Emacs, and so to everything
;; Emacs starts, and each new daemon reads the file again
;; (src/daemon/internal/userenv).

;;; Code:

(require 'seq)

(defconst zettel-env-omitted
  '(;; What the shell itself keeps.
    "^_$" "^HOME$" "^\\(OLD\\)?PWD$" "^SHLVL$" "^PS1$" "^R?PROMPT$" "^TERM\\(CAP\\)?$"
    "^USER$" "^GIT_CONFIG" "^INSIDE_EMACS$"
    ;; One login session's screen, services and sockets.
    "^\\(WAYLAND_\\)?DISPLAY$" "^DBUS_SESSION_BUS_ADDRESS$" "^XAUTHORITY$" "^WSL_INTEROP$"
    "^XDG_CURRENT_DESKTOP$" "^XDG_RUNTIME_DIR$" "^XDG_\\(VTNR$\\|SEAT$\\|BACKEND$\\|SESSION_\\)"
    "SOCK\\(ET\\)?$" "^SSH_AGENT_PID$" "^\\(SSH\\|GPG\\)_TTY$" "^GPG_AGENT_INFO$"
    "^DEBUG$" "^INSECURE$" "^__"
    ;; What leads a Doom Emacs to its own files.
    "^\\(EMACS\\|DOOM\\(LOCAL\\)?\\)DIR$" "^DOOM\\(PATH\\|PROFILE\\)$"
    ;; What names one running program: the home and the state directory are the
    ;; starter's to state at each start, and an agent's own variables would
    ;; make every program Emacs starts take itself for that agent's.
    "^ZETTEL_\\(HOME\\|STATE_DIR\\|EMACS_PROGRAM\\|STARTER_NO_ALERT\\|BACKGROUND_PRIORITY\\)$"
    "^CLAUDECODE$" "^CLAUDE_CODE_")
  "Regexps matching the names of the variables the environment file leaves out.")

(defconst zettel-env-program-directories
  (append (list (expand-file-name "~/.local/bin"))
          (when (eq system-type 'darwin) '("/opt/homebrew/bin" "/usr/local/bin")))
  "The directories the installer puts programs in.
Emacs and the daemon look for them on PATH, and a profile need not name them:
with Homebrew's gcc not found, Emacs cannot compile what `evil-mode' needs,
and init.el ends there (seen with PATH=/usr/bin:/bin, 2026-12-23).")

(defun zettel-env--with-program-directories (entry)
  "Return ENTRY, \"NAME=value\", with the installer's directories on its PATH.
Those a PATH lacks come after the user's own; any other variable is as it was."
  (if (not (string-prefix-p "PATH=" entry))
      entry
    (let ((dirs (split-string (substring entry (length "PATH=")) path-separator t)))
      (concat "PATH=" (string-join (append dirs (seq-difference zettel-env-program-directories dirs))
                                   path-separator)))))

(defun zettel-env--omitted-p (entry)
  "Return non-nil when ENTRY, \"NAME=value\", stays out of the file."
  (let ((name (car (split-string entry "=")))
        (case-fold-search nil))
    (seq-some (lambda (regexp) (string-match-p regexp name)) zettel-env-omitted)))

(defun zettel-env--shell-command (shell command)
  "Run COMMAND in SHELL as the user's login shell, and return (STATUS . OUTPUT).
It starts from the user's name and home alone, so what COMMAND sees is what
the profile sets, whatever program runs this.  It is interactive too, since
many people set variables where only an interactive shell reads them."
  (let ((process-environment
         (append (seq-keep (lambda (name) (when-let* ((value (getenv name))) (concat name "=" value)))
                           '("HOME" "USER" "LOGNAME"))
                 (list (concat "SHELL=" shell) "TERM=dumb" "PATH=/usr/bin:/bin:/usr/sbin:/sbin"))))
    (with-temp-buffer
      (cons (call-process shell nil t nil "-l" "-i" "-c" command) (buffer-string)))))

(defun zettel-env-read-shell (shell)
  "Return the environment SHELL gives the user, as \"NAME=value\" strings."
  (unless (and shell (file-executable-p shell))
    (error "zettel: SHELL is %S, no program to read your environment with" shell))
  (let ((file (make-temp-file "zettel-env")))
    (unwind-protect
        ;; Into a file, since a profile may print whatever it likes.
        (pcase-let ((`(,status . ,output)
                     (zettel-env--shell-command
                      shell (concat "/usr/bin/env -0 >" (shell-quote-argument file)))))
          (let ((entries (with-temp-buffer
                           (let ((coding-system-for-read 'utf-8-unix))
                             (insert-file-contents file))
                           (split-string (buffer-string) "\0" t))))
            (unless (and (eq status 0) entries)
              (error "zettel: %s did not give your environment (status %s): %s" shell status output))
            entries))
      (delete-file file))))

(defun zettel-env-write (file)
  "Write what the user's login shell sets to FILE, for the user alone to read."
  (let ((entries (mapcar #'zettel-env--with-program-directories
                         (seq-remove #'zettel-env--omitted-p (zettel-env-read-shell (getenv "SHELL")))))
        (print-escape-newlines nil)
        (new (concat file ".new")))
    (make-directory (file-name-directory file) t)
    (with-file-modes #o600
      (when (file-exists-p new) (delete-file new))
      (let ((coding-system-for-write 'utf-8-unix))
        (write-region
         (concat ";; The environment of your login shell, written by `zettel-emacs-refresh'.\n("
                 (mapconcat #'prin1-to-string entries "\n ") ")\n")
         nil new nil 'quiet)))
    (rename-file new file t)))

(defun zettel-env-write-command ()
  "Write the environment file the command line names."
  (zettel-env-write (pop command-line-args-left)))

(defun zettel-env-load (file)
  "Give this Emacs the environment FILE holds."
  (let ((entries (condition-case err
                     (with-temp-buffer
                       (let ((coding-system-for-read 'utf-8-unix))
                         (insert-file-contents file))
                       (read (current-buffer)))
                   (error (error "zettel: the environment file %s could not be read: %s; run `zettel-emacs-refresh'"
                                 file (error-message-string err))))))
    (setq-default process-environment (append entries (default-value 'process-environment)))
    (setq-default exec-path (append (split-string (or (getenv "PATH") (error "zettel: %s sets no PATH" file))
                                                  path-separator t)
                                    (list exec-directory)))
    (setq-default shell-file-name (or (getenv "SHELL") shell-file-name))))

(provide 'zettel-env)

;;; zettel-env.el ends here
