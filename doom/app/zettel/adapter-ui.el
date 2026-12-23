;;; app/zettel/adapter-ui.el --- Zettel's screens and popups in Doom -*- lexical-binding: t; -*-

;;; Commentary:

;; Loaded by adapter.el before Zettel.  It points what Zettel shows at Doom's
;; own version of it: the dashboard, the popups, the terminal, escape, the
;; environment file, and the setup Doom keeps for the first file and buffer.

;;; Code:

(require 'log-site)

(require 'cl-lib)
(require 'seq)

(declare-function +doom-dashboard--center "ext:doom-dashboard" (len s))
(declare-function +doom-dashboard-reload "ext:doom-dashboard" (&optional force))
(declare-function doom-run-hooks "ext:doom-lib" (&rest hooks))
(declare-function zettel-workspace-splash-banner-lines "splash" ())
(declare-function zettel-workspace-splash-banner-width "splash" ())
(declare-function zettel-workspace-splash-settings-button "splash" ())
(declare-function zettel-workspace-splash-title "splash" ())
(defvar +doom-dashboard-ascii-banner-fn)
(defvar +doom-dashboard-menu-sections)
(defvar +doom-dashboard-functions)
(defvar +doom-dashboard--width)
(defvar +doom-dashboard-name)
(defvar +doom-dashboard-mode-hook)
(defvar doom-env-file)
(defvar doom-version)
(defvar zettel-workspace-env-file)
(defvar zettel-workspace-escape-function)
(defvar zettel-workspace-sibling-popup-side-function)
(defvar zettel-workspace-splash--log-scope)
(defvar zettel-workspace-splash-buffer-name)
(defvar zettel-workspace-splash-menu)
(defvar zettel-workspace-startup--central)
(defvar zettel-workspace-terminal-toggle-function)
(defvar zettel-workspace-terminal-toggle-keys)

(setq zettel-workspace-env-file doom-env-file
      zettel-workspace-escape-function #'doom/escape)

(when (modulep! :ui popup)
  (setq zettel-workspace-sibling-popup-side-function #'+popup-display-buffer-stacked-side-window-fn))

(when (modulep! :term vterm)
  (setq zettel-workspace-terminal-toggle-function #'+vterm/toggle
        zettel-workspace-terminal-toggle-keys "SPC o t"))

;;; adapter-ui.el ends here
