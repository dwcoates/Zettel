;;; test-zettel-env.el --- ERT tests for src/emacs/init/zettel-env.el -*- lexical-binding: t; -*-

;;; Code:

(require 'ert)
(require 'test-helpers (expand-file-name "test-helpers.el" (file-name-directory (or load-file-name buffer-file-name))))
(load (expand-file-name "../init/zettel-env.el" (file-name-directory (or load-file-name buffer-file-name))) nil t)

(defmacro zettel-test-env--with-shell (answer &rest body)
  "Run BODY with `file' free, and a login shell that prints ANSWER.
ANSWER is (STATUS OUTPUT . ENTRIES): the shell's exit status, what the
profile prints, and the variables `env -0' then writes."
  (declare (indent 1))
  `(let* ((dir (make-temp-file "zettel-env" t))
          (file (expand-file-name "state/env" dir))
          (zettel-env-program-directories nil)
          (process-environment (cons "SHELL=/bin/sh" process-environment)))
     (unwind-protect
         (cl-letf (((symbol-function 'zettel-env--shell-command)
                    (lambda (_shell command)
                      (string-match "\\`/usr/bin/env -0 >\\(.*\\)\\'" command)
                      (write-region (mapconcat (lambda (entry) (concat entry "\0")) (cddr ,answer))
                                    nil (match-string 1 command) nil 'quiet)
                      (cons (car ,answer) (cadr ,answer)))))
           ,@body)
       (delete-directory dir t))))

(defun zettel-test-env--read (file)
  "Return the list FILE holds."
  (with-temp-buffer (insert-file-contents file) (read (current-buffer))))

(ert-deftest zettel-test-env-write-keeps-each-value-whole ()
  "Quotes, backslashes, line breaks and other letters come back as they were."
  (let ((entries '("PATH=/a:/b" "Q=say \"hi\" \\ there" "LINES=one\ntwo" "NAME=h\u00e9" "EMPTY=")))
    (zettel-test-env--with-shell (append '(0 "a profile's own greeting") entries)
      (zettel-env-write file)
      (should (equal (zettel-test-env--read file) entries))
      (should (= (file-modes file) #o600)))))

(ert-deftest zettel-test-env-path-names-the-installers-directories ()
  "The ones the profile leaves out come last, and one it names keeps its place."
  (zettel-test-env--with-shell '(0 "" "PATH=/brew:/mine" "MANPATH=/m")
    (let ((zettel-env-program-directories '("/local" "/brew")))
      (zettel-env-write file))
    (should (equal (zettel-test-env--read file) '("PATH=/brew:/mine:/local" "MANPATH=/m")))))

(ert-deftest zettel-test-env-write-replaces-the-file ()
  "An earlier file is replaced whole, and nothing is left beside it."
  (zettel-test-env--with-shell '(0 "" "A=2")
    (make-directory (file-name-directory file) t)
    (write-region "(\"A=1\" \"B=1\")" nil file nil 'quiet)
    (zettel-env-write file)
    (should (equal (zettel-test-env--read file) '("A=2")))
    (should (equal (directory-files (file-name-directory file) nil "\\`[^.]") '("env")))))

(ert-deftest zettel-test-env-leaves-out-what-belongs-to-one-program ()
  "One session's and one program's variables stay out, the user's settings stay."
  (dolist (name '("HOME" "PWD" "SHLVL" "TERM" "_" "SSH_AUTH_SOCK" "XDG_RUNTIME_DIR" "DOOMDIR" "EMACSDIR"
                  "ZETTEL_HOME" "ZETTEL_STATE_DIR" "ZETTEL_EMACS_PROGRAM" "CLAUDECODE" "CLAUDE_CODE_ENTRYPOINT"))
    (ert-info (name) (should (zettel-env--omitted-p (concat name "=x")))))
  (dolist (name '("PATH" "SHELL" "ZETTEL_CHESSCOM" "ZETTEL_HOMES" "CLAUDE_CONFIG_DIR" "MULTI_REPO_ROOT" "TERMINFO"))
    (ert-info (name) (should-not (zettel-env--omitted-p (concat name "=x"))))))

(ert-deftest zettel-test-env-write-refuses-a-shell-that-failed ()
  "A shell that fails, or gives nothing, is an error with what it printed."
  (dolist (answer '((3 "bad profile line" "A=1") (0 "ended early")))
    (zettel-test-env--with-shell answer
      (let ((message (error-message-string (should-error (zettel-env-write file)))))
        (should (string-match-p (regexp-quote (format "/bin/sh did not give your environment (status %d): %s"
                                                      (car answer) (cadr answer)))
                                message)))
      (should-not (file-exists-p file)))))

(ert-deftest zettel-test-env-refuses-a-shell-that-is-no-program ()
  "No SHELL, or one that is not there, is said by name."
  (dolist (shell '(nil "/no/such/shell"))
    (should (string-match-p (regexp-quote (format "SHELL is %S, no program" shell))
                            (error-message-string (should-error (zettel-env-read-shell shell)))))))

(ert-deftest zettel-test-env-shell-starts-from-the-name-and-home-alone ()
  "The shell is a login and interactive one, given nothing this Emacs inherited."
  (let (got)
    (cl-letf (((symbol-function 'call-process)
               (lambda (&rest args) (setq got (cons process-environment args)) (insert "said") 0)))
      (let ((process-environment '("HOME=/h" "USER=u" "LOGNAME=u" "PATH=/mine" "SECRET=x")))
        (should (equal (zettel-env--shell-command "/bin/zsh" "do it") '(0 . "said")))))
    (should (equal got '(("HOME=/h" "USER=u" "LOGNAME=u" "SHELL=/bin/zsh" "TERM=dumb" "PATH=/usr/bin:/bin:/usr/sbin:/sbin")
                         "/bin/zsh" nil t nil "-l" "-i" "-c" "do it")))))

(defmacro zettel-test-env--with-file (text &rest body)
  "Run BODY with `file' holding TEXT, and this Emacs's environment put back after."
  (declare (indent 1))
  `(let ((file (make-temp-file "zettel-env" nil nil ,text))
         (saved (list (default-value 'process-environment) (default-value 'exec-path) (default-value 'shell-file-name))))
     (unwind-protect (progn ,@body)
       (setq-default process-environment (nth 0 saved) exec-path (nth 1 saved) shell-file-name (nth 2 saved))
       (delete-file file))))

(ert-deftest zettel-test-env-load-gives-this-emacs-the-file ()
  "The file's variables win over what Emacs inherited, and programs follow its PATH."
  (zettel-test-env--with-file ";; (a comment)\n(\"PATH=/one:/two\"\n \"SHELL=/bin/its-own\")\n"
    (zettel-env-load file)
    (should (equal (getenv "PATH") "/one:/two"))
    (should (equal exec-path (list "/one" "/two" exec-directory)))
    (should (equal shell-file-name "/bin/its-own"))))

(ert-deftest zettel-test-env-load-names-a-file-it-cannot-read ()
  "A file cut short is an error naming it and the command that writes it."
  (zettel-test-env--with-file "(\"PATH=/one\""
    (should (string-match-p (concat "the environment file " (regexp-quote file) " could not be read: .*; run .zettel-emacs-refresh.")
                            (error-message-string (should-error (zettel-env-load file)))))))

(provide 'test-zettel-env)

;;; test-zettel-env.el ends here
