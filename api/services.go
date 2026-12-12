package api

// Services is the set of services an interface calls to work with threads,
// runs, approvals, skills and what the runtime can do.
type Services struct {
	Threads       *ThreadService
	Runs          *RunService
	Events        *EventService
	PendingAction *PendingActionService
	Skills        *SkillService
	Capabilities  *CapabilitiesService
	Inbox         *InboxService
}
