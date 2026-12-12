package api

import (
	"github.com/ycvk/acorn/internal/oak/settings"
)

// Services is the set of services an interface calls to work with threads,
// runs, approvals and the owner's data.
type Services struct {
	Threads       *ThreadService
	Runs          *RunService
	Events        *EventService
	PendingAction *PendingActionService
	Skills        *SkillService
	Capabilities  *CapabilitiesService
	Inbox         *InboxService
	Knowledge     *KnowledgeService
	Memories      *MemoryService
	Portrait      *PortraitService
	Persona       *PersonaService
	Owner         *OwnerService
	Settings      *settings.Service
	Now           *NowService
}
