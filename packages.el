;; -*- no-byte-compile: t; lexical-binding: t; -*-
;;; app/zettel/packages.el

;; Zettel needs no extra packages here: its views are xwidget webviews.
;; The terminal it runs commands in is a vterm, which comes from Doom's
;; `:term vterm' module; doom/app/zettel/adapter-ui.el has Zettel use that
;; module's own terminal.
