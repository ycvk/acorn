package config

// DefaultConfig returns the kernel's defaults. StorageDir is empty: the
// product that embeds the config gives it.
func DefaultConfig() *Config {
	return &Config{
		Providers: []ProviderConfig{
			{
				Name:           "default",
				API:            "responses",
				Model:          "gpt-6-astra",
				BaseURL:        "https://api.openai.com/v1",
				APIKey:         "",
				TimeoutSeconds: 0,
				Enabled:        true,
			},
		},
		Review: ReviewConfig{
			APIKey:         "${SUBQ_API_KEY}",
			Model:          "subq-snap-1.1",
			TimeoutSeconds: 20,
		},
		Files: FilesConfig{MaxUploadMiB: 50, MaxSendMiB: 100},
		WebAccess: WebAccessConfig{
			AllowPrivateNetworks: false,
			Search:               WebSearchConfig{Provider: "exa", APIKey: "${EXA_API_KEY}"},
		},
	}
}
