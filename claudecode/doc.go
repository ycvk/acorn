// Package claudecode runs a thread's turns through Claude Code over its own
// stream-json control protocol (claude -p with stream-json input and
// output). Each thread keeps one process across its turns: a turn writes the
// owner's message into it and ends once Claude Code reports the session idle
// after answering it. The package turns what Claude Code writes into the
// kernel's stream items and relays its permission requests and questions to
// the owner. A turn Claude Code starts on its own, as when a background task
// ends, becomes a run the kernel opens for it.
package claudecode
