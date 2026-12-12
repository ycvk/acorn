package api

import (
	"log/slog"

	"github.com/ycvk/acorn/internal/config"
	"github.com/ycvk/acorn/internal/settings"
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

type Server struct {
	threads       *ThreadService
	runs          *RunService
	events        *EventService
	pendingAction *PendingActionService
	skills        *SkillService
	capabilities  *CapabilitiesService
	deviceAuth    *DeviceAuthService
	inbox         *InboxService
	knowledge     *KnowledgeService
	memories      *MemoryService
	portrait      *PortraitService
	persona       *PersonaService
	owner         *OwnerService
	settings      *settings.Service
	now           *NowService
	browser       BrowserView
	logger        *slog.Logger
	cfg           *config.Config
}
