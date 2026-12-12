// Package output provides JSON/Markdown output formatting and error handling.
package output

import clioutput "github.com/basecamp/cli/output"

// Exit codes matching the Bash implementation (re-exported from shared module).
const (
	ExitOK        = clioutput.ExitOK
	ExitUsage     = clioutput.ExitUsage
	ExitNotFound  = clioutput.ExitNotFound
	ExitAuth      = clioutput.ExitAuth
	ExitForbidden = clioutput.ExitForbidden
	ExitRateLimit = clioutput.ExitRateLimit
	ExitNetwork   = clioutput.ExitNetwork
	ExitAPI       = clioutput.ExitAPI
	ExitAmbiguous = clioutput.ExitAmbiguous
)

// Error codes for JSON envelope (re-exported from shared module).
const (
	CodeUsage     = clioutput.CodeUsage
	CodeNotFound  = clioutput.CodeNotFound
	CodeAuth      = clioutput.CodeAuth
	CodeForbidden = clioutput.CodeForbidden
	CodeRateLimit = clioutput.CodeRateLimit
	CodeNetwork   = clioutput.CodeNetwork
	CodeAPI       = clioutput.CodeAPI
	CodeAmbiguous = clioutput.CodeAmbiguous
)

// Codes the shared module does not know yet. The SDK started emitting both at
// v0.13.0/v0.14.0 (422 validation, 507 account limits); values match the SDK's
// own exit-code mapping. Local arms below keep them from collapsing into the
// shared table's ExitAPI default until the shared module catches up.
const (
	CodeValidation    = "validation"
	CodeLimitExceeded = "limit_exceeded"
	CodeCacheMiss     = "cache_miss"

	ExitValidation = 9  // Validation error (422)
	ExitLimit      = 10 // Account limit reached (507)
	ExitCacheMiss  = 11 // A cache-only read found nothing stored
)

// CodeInterrupted marks a command the person stopped with Ctrl-C after it
// had started waiting on them (a login waiting for approval);
// CodeTerminated the same stop by a SIGTERM from whatever supervises the
// process. The command has already said what happened on its own terms, so
// the root renders nothing more and exits with the shell's conventional
// status for a process the signal ended.
const (
	CodeInterrupted = "interrupted"
	ExitInterrupted = 130
	CodeTerminated  = "terminated"
	ExitTerminated  = 143
)

// CodeBusy marks work another process is doing right now — a profile's
// credential or connector policy locked by another command — and
// CodeLockUnavailable a host that cannot lock at all, so a command whose
// guarantee is the lock refuses to run. Both are the caller's cue to try
// again (the first shortly, the second after fixing the host), which is
// what the rate-limit status says in this table.
const (
	CodeBusy            = "busy"
	CodeLockUnavailable = "lock_unavailable"
)

// CodeKeyringUnavailable marks a credential the OS keyring did not give up
// in time: the keyring is slow or not answering, which says nothing about
// whether a credential is stored. It is a cue to try again, not to log in,
// and exits with the try-again status as CodeBusy does, never ExitAuth.
const CodeKeyringUnavailable = "keyring_unavailable"

// CodeInProgress marks work Basecamp accepted and is still doing in the
// background when the command stopped waiting for it, such as a card being
// moved or copied to another project. It is not a failure to retry: the hint
// says how to see the result once the work is done.
const CodeInProgress = "in_progress"

// CodeSessionQueueNotRunning marks a call on a profile's session queue with
// no connector running it (`basecamp connect next`, `pending`), and
// CodeSessionQueueStopped one whose connector stopped before it answered.
// A session reading the queue starts the connector on the first and calls
// again on the second, so each has an exit status of its own. Neither took
// anything from the queue.
const (
	CodeSessionQueueNotRunning = "session_queue_not_running"
	ExitSessionQueueNotRunning = 11
	CodeSessionQueueStopped    = "session_queue_stopped"
	ExitSessionQueueStopped    = 12
)

// ExitCodeFor returns the exit code for a given error code.
func ExitCodeFor(code string) int {
	switch code {
	case CodeValidation:
		return ExitValidation
	case CodeLimitExceeded:
		return ExitLimit
	case CodeCacheMiss:
		return ExitCacheMiss
	case CodeInterrupted:
		return ExitInterrupted
	case CodeTerminated:
		return ExitTerminated
	case CodeBusy, CodeLockUnavailable, CodeKeyringUnavailable:
		return ExitRateLimit
	case CodeSessionQueueNotRunning:
		return ExitSessionQueueNotRunning
	case CodeSessionQueueStopped:
		return ExitSessionQueueStopped
	}
	return clioutput.ExitCodeFor(code)
}
