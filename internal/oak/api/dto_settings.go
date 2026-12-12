package api

import (
	"github.com/ycvk/acorn/internal/oak/settings"
)

// SettingsDTO is the owner's settings: Customized names the settings the
// owner saved; the rest are at their defaults.
type SettingsDTO struct {
	Values     settings.Values `json:"values"`
	Defaults   settings.Values `json:"defaults"`
	Customized []string        `json:"customized"`
	Usage      settings.Usage  `json:"usage"`
}

// NewSettingsDTO is the settings under the JSON names of the values, as
// acorn settings show --json gives them.
func NewSettingsDTO(current settings.Current) SettingsDTO {
	customized := make([]string, len(current.Customized))
	for i, key := range current.Customized {
		customized[i] = settings.NameForKey(key)
	}
	return SettingsDTO{Values: current.Values, Defaults: current.Defaults, Customized: customized, Usage: current.Usage}
}
