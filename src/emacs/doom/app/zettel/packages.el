;; -*- no-byte-compile: t; lexical-binding: t; -*-
;;; app/zettel/packages.el

;; The packages Zettel needs that this Doom's modules may not bring, at the
;; commits src/emacs/init/packages.json pins.  A module that brings one keeps its own.
(unless (modulep! :ui workspaces)
  (package! persp-mode :pin "40e9993a9711cba5fb56dfec81a507fabeba9668"))
(unless (modulep! :completion company)
  (package! company :pin "42d3897308a992cd2268ba2d4e2ec013fc6c961e"))
(unless (modulep! :tools magit)
  (package! magit :pin "c800f79c2061621fde847f6a53129eca0e8da728"))
(unless (modulep! :term vterm)
  (package! vterm :pin "a01a2894a1c1e81a39527835a9169e35b7ec5dec"))
