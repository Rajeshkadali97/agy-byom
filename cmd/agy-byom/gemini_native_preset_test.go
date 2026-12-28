package main

import (
	"path/filepath"
	"testing"

	"agy-byom/internal/config"
)

func TestAddProviderGeminiPresetAsNative(t *testing.T) {
	for _, tc := range []struct{ model, mode, baseURL string }{
		{"", "gemini-level", ""}, {"gemini-2.5-flash", "enabled", ""},
		{"", "gemini-level", "https://generativelanguage.googleapis.com/v1beta"},
	} {
		cfgPath := filepath.Join(cliEnv(t), "config.json")
		args := []string{"--config", cfgPath, "--preset", "gemini", "--api", "gemini-native", "--api-key", "k", "--json"}
		if tc.model != "" {
			args = append(args, "--model", tc.model)
		}
		if tc.baseURL != "" {
			args = append(args, "--base-url", tc.baseURL)
		}
		if _, _, err := runCLI(t, func() error { return cmdAddProvider(args) }); err != nil {
			t.Fatal(err)
		}
		store, err := config.NewStore(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		p := store.Get().Providers
		got := p[len(p)-1]
		if got.BaseURL != "https://generativelanguage.googleapis.com/v1beta" || got.AuthType != "apiKey" || got.Models[0].Thinking.Mode != tc.mode {
			t.Errorf("provider = %s %s mode=%s, want mode %s", got.BaseURL, got.AuthType, got.Models[0].Thinking.Mode, tc.mode)
		}
	}
}
