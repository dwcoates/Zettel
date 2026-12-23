;;; config.el --- loads Zettel for a configuration that names this directory -*- lexical-binding: t; -*-

;;; Commentary:

;; A Doom configuration that loads this directory's config.el itself, after its
;; modules, gets the Doom adapter this way.  One that lists `zettel' under
;; `:app' loads the adapter from `doom/app/zettel/' and never reads this file.

;;; Code:

(load (expand-file-name "doom/app/zettel/adapter.el" (file-name-directory load-file-name)) nil 'nomessage 'nosuffix)
(+zettel-load)

;;; config.el ends here
