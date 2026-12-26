# ReportCreatePrompt

A create that supplies no name waits for a model to name the workspace before anything else can start, because the name becomes the branch and the directory. Most of that wait is the vendor process starting. The user types the prompt for seconds before the create is sent, so the process can be started while they type, if the daemon is told that a create prompt is open.

## Assumptions, and what they rest on

- The start is most of the wait. Measured 2026-12-24 with the daemon's own argv, cold and ready calls alternated, six of each, load average 108 to 151: 4.0 s cold against 0.9 s asked of a process started 4 s before (medians, question to answer).
- The user types long enough. The editor's own records of 65 prompts sent: median 32 s open, longest 117 s, and 61 of them 5 s or more.
- Of 89 prompts opened, 24 were abandoned, half of those within about a second, so an abandoned prompt has to be reported.

## Landed changes

### `zettel.v1.ReportCreatePrompt`, a new unary call in the SIDEBAR section

- **What**: the request names the prompt (`zettel.v1.CreatePromptRef`) and says it `opened`, in a repository, or `closed`. The success arm is empty. The error arm names an unknown repository.
- **Why a call of its own**: no existing call says the user is about to create something. The reads the editor makes beforehand (`zettel.v1.ListCreationModels`) are made by only some of the create commands.
- **Why the repository is on the `opened` arm**: it decides the login the call bills, and it means nothing for a prompt that closed.
- **Why a sent prompt is not reported closed**: its create takes the process. A close would race the create for it. The one exception is a prompt sent before its opening was answered: the process may start after the create asked for it, so the client closes it on that answer.
- **Why the answer does not say whether a process is ready**: one may end at any moment, so the answer could be stale before it is read, and no client can act on it.

### `zettel.v1.CreateWorkspaceRequest.create_prompt`

- **What**: the prompt the create was typed in, optional.
- **Why the create names its prompt rather than taking whatever process waits**: agents create workspaces while the user types. Such a create would take the user's process, and the user would then wait for a new one. The id makes that impossible instead of unlikely.
- **When the create takes the process**: as it starts, before its checks. A process still waiting is handed to the next prompt that opens, so a create that took it only at its naming call could lose it to a prompt opened while it was being checked.
- **Why the client mints the id**: the prompt must open at once, so it cannot wait for the daemon to answer with one. `zettel.v1.CreateWorkspaceRequest.op_id` is minted by the client for the same reason.

## Rejected

- **A stream held open for as long as the prompt is.** Its end would report the abandonment by itself, even when the editor dies. It costs a connection for each prompt and still has to be told apart from the send, and the daemon's time limit already covers an editor that dies.
- **Letting the daemon keep one process standing between creates.** It needs no contract at all, but holds more than 100 MB for as long as the daemon runs.
