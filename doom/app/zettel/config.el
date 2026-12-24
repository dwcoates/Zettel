;;; app/zettel/config.el --- the Doom module that loads Zettel -*- lexical-binding: t; -*-

;;; Commentary:

;; ZETTEL IS LOADED AFTER EVERY MODULE, never while this one is: Doom's
;; `:config default' binds its own keys later than any `:app' module loads, and
;; took Zettel's when Zettel loaded here.

;;; Code:

(load! "adapter")
(add-hook 'doom-after-modules-config-hook #'+zettel-load)

;;; config.el ends here
