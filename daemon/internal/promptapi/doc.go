// Package promptapi is a prompt as it is submitted and handed to the prompt queue,
// what became of it, the held one's edits and release, and every refusal of any of
// them, the cold gate's included.
//
// It is a contract: values and pure functions, and nothing that does I/O. The
// submission path is internal/prompthandler, and the queue internal/promptqueue.
package promptapi
