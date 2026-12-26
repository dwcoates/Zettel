// Package filestate is what the state database's file is, whatever its tables
// hold: its space and how much of it is kept, the kinds of step that carry its
// layout forward, the moves of its stored rows, and whose connection an
// operation runs on.
//
// It holds no statement: internal/wsm opens, migrates and compacts the file.
package filestate
