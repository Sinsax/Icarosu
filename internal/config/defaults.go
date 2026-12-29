package config

const defaultVLMPrompt = "你是一个通用图片理解助手。描述这张图片的内容，并判断它是否适合作为群聊表情包/梗图，以及是否符合 bot 的人设。只输出 JSON：{\"description\":\"图片内容描述\",\"is_meme\":true/false,\"fits_persona\":true/false,\"reason\":\"简短原因\",\"tags\":[\"标签\"],\"name\":\"表情名\"}"

// Default 返回新版配置的默认值。
func Default() *Config {
	return &Config{
		Version:       CurrentVersion,
		ProvidersFile: "providers.yaml",
		PluginsDir:    "plugins",
		Log:           LogConfig{Level: "info"},
		Store:         StoreConfig{Driver: "sqlite", DSN: "data/bot.db"},
		Queue:         QueueConfig{Workers: 4, Buffer: 128},
		Context:       ContextConfig{MaxTokens: 3000},
		Providers: map[string]ProviderConfig{
			"deepseek": {
				BaseURL: "https://api.deepseek.com/v1",
				Models: []ProviderModel{
					{Name: "deepseek-chat", Kind: "llm"},
					{Name: "deepseek-vl2", Kind: "vlm"},
				},
			},
		},
		LLM: LLMConfig{
			Provider:       "deepseek",
			BaseURL:        "https://api.deepseek.com/v1",
			Model:          "deepseek-chat",
			Temperature:    0.95,
			MaxTokens:      500,
			TimeoutSeconds: 30,
			LogCache:       true,
		},
		VLM: VLMConfig{
			Provider:       "deepseek",
			BaseURL:        "https://api.deepseek.com/v1",
			Model:          "deepseek-vl2",
			TimeoutSeconds: 30,
			Prompt:         defaultVLMPrompt,
		},
	}
}
