// Package acp runs a thread's turn through an external agent that speaks the
// Agent Client Protocol: it starts the agent's command, opens or reattaches
// the thread's session and sends the owner's message, and turns what the
// agent reports into the kernel's stream items. The agent runs its own tools;
// the kernel only relays the permission requests it sends.
package acp
