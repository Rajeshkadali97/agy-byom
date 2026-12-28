package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"agy-byom/internal/config"
	"agy-byom/internal/protocol"
)

// Shapes taken from the real v1beta/models listing.
func TestParseDiscoveredGeminiNativeModelUsesListingMetadata(t *testing.T) {
	for _, tc := range []struct {
		entry     string
		listed    bool
		reasoning bool
	}{
		{`{"name":"models/gemini-3.5-flash","supportedGenerationMethods":["generateContent"],"thinking":true}`, true, true},
		{`{"name":"models/gemini-2.5-flash-image","supportedGenerationMethods":["generateContent"]}`, true, false},
		{`{"name":"models/gemini-3.8-live","supportedGenerationMethods":["bidiGenerateContent"]}`, false, false},
		// Interactions-API-only models carry no method list at all.
		{`{"name":"models/gemini-live-1","thinking":true}`, false, false},
	} {
		var raw any
		if err := json.Unmarshal([]byte(tc.entry), &raw); err != nil {
			t.Fatal(err)
		}
		m, ok := parseDiscoveredModel(raw, "gemini", true)
		if ok != tc.listed {
			t.Errorf("%s: listed = %v, want %v", tc.entry, ok, tc.listed)
			continue
		}
		if ok && (m.Reasoning == nil || *m.Reasoning != tc.reasoning) {
			t.Errorf("%s: reasoning = %v, want %v", tc.entry, m.Reasoning, tc.reasoning)
		}
	}
}

// A 2.5 model left on a non-Gemini thinking mode takes a budget in the proxy,
// so the probe must send one too.
func TestGeminiNativeProbeSendsBudgetTo25(t *testing.T) {
	for _, mode := range []string{"", "anthropic-adaptive"} {
		var got protocol.GeminiRequest
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = protocol.GeminiRequest{}
			_ = json.NewDecoder(r.Body).Decode(&got)
			_, _ = io.WriteString(w, `{"candidates":[{"finishReason":"STOP"}]}`)
		}))
		prov := reviewNativeProvider("gn", up.URL, "gemini-2.5-flash")
		prov.Models[0].Reasoning = true
		prov.Models[0].Thinking = config.ThinkingConfig{Mode: mode}
		cfg := config.DefaultConfig()
		cfg.Providers = []config.ProviderConfig{prov}
		reviewPost(newGeminiNativeTestServer(t, cfg), "/api/v1/providers/test", `{"providerId":"gn","modelId":"gemini-2.5-flash"}`)
		up.Close()
		gc := got.GenerationConfig
		if gc == nil || gc.ThinkingConfig == nil || gc.ThinkingConfig.ThinkingLevel != "" || gc.ThinkingConfig.ThinkingBudget <= 0 {
			t.Errorf("mode %q: want a budget, got %+v", mode, gc)
		}
	}
}
