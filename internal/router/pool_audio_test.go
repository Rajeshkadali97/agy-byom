package router

import (
	"testing"

	"agy-byom/internal/config"
	"agy-byom/internal/protocol"
)

// Pool members and global fallbacks must both honor audio signals.
func TestFallbackPoolKeepsAudioFilter(t *testing.T) {
	model := func(id string, in ...string) config.ModelConfig {
		return config.ModelConfig{ID: id, Enabled: true, Inputs: in}
	}
	for name, sig := range map[string]protocol.RequestSignals{
		"audio": {HasAudio: true},
		"mp4":   {HasAudioMP4: true},
	} {
		for _, pooled := range []bool{true, false} {
			cfg := config.Config{
				Providers: []config.ProviderConfig{{ID: "p", Enabled: true, Models: []config.ModelConfig{
					model("main", "text", "audio"), model("mute", "text"), model("hears", "text", "audio"),
				}}},
				Routing: config.RoutingConfig{FallbackEnabled: true},
			}
			if pooled {
				cfg.Routing.FallbackPools = map[string]config.FallbackPoolConfig{"a": {Models: []string{"p/main", "p/mute", "p/hears"}}}
			}
			res, err := Resolve(cfg, "p/main", sig, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Fallbacks) != 1 || res.Fallbacks[0].Ref != "p/hears" {
				t.Errorf("%s pooled=%v: fallbacks = %+v, want only p/hears", name, pooled, res.Fallbacks)
			}
		}
	}
}
