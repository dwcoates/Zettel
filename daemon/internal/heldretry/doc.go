// Package heldretry is a held prompt as the held-prompt ingress submits it again. It
// carries the workspace's row, which nothing else of the prompt's contract
// (internal/promptapi) does.
//
// It is a contract: values, and nothing that does I/O.
package heldretry
