// Package promptapi is a prompt as it is submitted and handed to the prompt queue,
// what became of it, the held one's edits and release, and every refusal of any of
// them, the cold gate's included. A held prompt's submission is the held-prompt
// ingress's to ask and the server's to make.
//
// It is a contract: values and functions, and nothing that does I/O. Two of its
// functions are not pure: MintKey draws a random key, and SubmitCompaction submits
// through the Submitter it is handed. The submission path is internal/prompthandler, and the queue internal/promptqueue.
package promptapi
