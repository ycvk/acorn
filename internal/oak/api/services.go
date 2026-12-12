package api

import (
	kernel "github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/oak/settings"
)

// Services are the kernel's services and the personal agent's: its coding
// threads, views, story asks, knowledge base, memory, portrait, persona,
// name, settings and the now page.
type Services struct {
	kernel.Services
	Coding    *CodingService
	Views     *ViewService
	Stories   *StoryService
	Knowledge *KnowledgeService
	Memories  *MemoryService
	Portrait  *PortraitService
	Persona   *PersonaService
	Owner     *OwnerService
	Settings  *settings.Service
	Now       *NowService
}
