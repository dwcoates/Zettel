// Package chessboard re-exports what the daemon's tests take from the service's
// chessboard package. Only tests import it.
package chessboard

import src "zettel/services/chessboard/internal/chessboard"

const (
	EngineDirEnv     = src.EngineDirEnv
	MultiRepoRootEnv = src.MultiRepoRootEnv
)
