;; -*- no-byte-compile: t; lexical-binding: t; -*-
;;; packages.el --- the packages Zettel's Emacs adds to Doom's modules

;; Zettel needs none of its own: every package it uses comes from the modules
;; init.el enables, at the commits the pinned Doom names.  One added here is
;; pinned (`:pin') to a commit, as bin/test-requirements.sh checks.

;; The user's own packages, from `config/' under Zettel's home.
(zettel-user-config-load "packages.el")
