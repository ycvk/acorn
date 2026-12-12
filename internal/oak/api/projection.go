package api

import (
	"encoding/json"
	"fmt"

	kernel "github.com/ycvk/acorn/internal/api"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// Events projects the run events clients are shown: the runtime's, and the
// views runs show and update.
type Events struct {
	kernel.RuntimeEvents
}

// Live reports whether clients are shown events of kind.
func (e Events) Live(kind string) bool {
	return viewEvent(kind) || e.RuntimeEvents.Live(kind)
}

// Data maps a live event kind and payload to a typed client data struct.
func (e Events) Data(kind string, payload map[string]any) (any, error) {
	if !viewEvent(kind) {
		return e.RuntimeEvents.Data(kind, payload)
	}
	value, ok := payload["view"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: %s payload missing view object", kernel.ErrClientProjectionFailed, kind)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("%w: %s view: %v", kernel.ErrClientProjectionFailed, kind, err)
	}
	var view domain.ViewData
	if err := json.Unmarshal(raw, &view); err != nil {
		return nil, fmt.Errorf("%w: %s view: %v", kernel.ErrClientProjectionFailed, kind, err)
	}
	return domain.ViewShownData{View: view}, nil
}

func viewEvent(kind string) bool {
	return kind == "view.shown" || kind == "view.updated"
}
