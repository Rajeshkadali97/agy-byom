package protocol

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"agy-byom/internal/config"
)

var geminiSupportedThinkingLevels = []string{"minimal", "low", "medium", "high", "xhigh"}

// Typed errors for native Gemini responses that carry nothing usable.
var (
	ErrGeminiEmptyStream       = errors.New("empty gemini SSE stream")
	ErrGeminiMalformedStream   = errors.New("malformed gemini SSE stream")
	ErrGeminiEmptyResponse     = errors.New("empty gemini upstream response")
	ErrGeminiMalformedResponse = errors.New("decode gemini unary response")
)

// GeminiUpstreamError models an error payload emitted by a native Gemini endpoint
// (either as a unary JSON error or inside an SSE stream).
type GeminiUpstreamError struct {
	Code    int    `json:"code,omitempty"`
	Status  string `json:"status,omitempty"`
	Message string `json:"message"`
}

func (e *GeminiUpstreamError) Error() string {
	msg := strings.TrimSpace(e.Message)
	if msg == "" {
		msg = "unknown upstream error"
	}
	if e.Status != "" {
		return fmt.Sprintf("%s: %s", e.Status, msg)
	}
	if e.Code > 0 {
		return fmt.Sprintf("HTTP %d: %s", e.Code, msg)
	}
	return msg
}

// GeminiToGeminiNative deep-copies and sanitizes a Gemini GenerateContentRequest
// for forwarding to a native Gemini v1beta upstream without mutating req.
func GeminiToGeminiNative(req *GeminiRequest, opts TranslateOptions) (*GeminiRequest, error) {
	if req == nil {
		return nil, errors.New("empty gemini request")
	}

	out := &GeminiRequest{
		CachedContent: req.CachedContent,
	}

	// Normalize system_instruction -> systemInstruction and append model SystemPrompt.
	var sysParts []GeminiPart
	if sys := req.EffectiveSystem(); sys != nil {
		for _, p := range sys.Parts {
			sysParts = append(sysParts, cloneGeminiPart(p))
		}
	}
	if prompt := strings.TrimSpace(opts.Model.SystemPrompt); prompt != "" {
		sysParts = append(sysParts, GeminiPart{Text: prompt})
	}
	if len(sysParts) > 0 {
		role := ""
		if sys := req.EffectiveSystem(); sys != nil {
			role = sys.Role
		}
		degradeUnsupportedMedia(sysParts, opts.Model)
		out.SystemInstruction = &GeminiContent{Role: role, Parts: sysParts}
	}

	// Preserve contents, thought parts, and genuine native signatures while
	// stripping only foreign BYOM-synthetic or placeholder signatures.
	if len(req.Contents) > 0 {
		out.Contents = make([]GeminiContent, len(req.Contents))
		for i, c := range req.Contents {
			copied := GeminiContent{Role: c.Role}
			if len(c.Parts) > 0 {
				copied.Parts = make([]GeminiPart, len(c.Parts))
				for j, p := range c.Parts {
					copied.Parts[j] = cloneGeminiPart(p)
				}
				degradeUnsupportedMedia(copied.Parts, opts.Model)
			}
			out.Contents[i] = copied
		}
	}

	// Preserve tools & toolConfig while honoring SupportsTools and NONE mode.
	toolChoiceNone := req.ToolConfig != nil &&
		req.ToolConfig.FunctionCallingConfig != nil &&
		strings.EqualFold(strings.TrimSpace(req.ToolConfig.FunctionCallingConfig.Mode), "NONE")

	if opts.Model.SupportsTools && !toolChoiceNone {
		for _, t := range req.Tools {
			var decls []GeminiFunctionDeclaration
			for _, fn := range t.FunctionDeclarations {
				if strings.TrimSpace(fn.Name) == "" {
					continue
				}
				decls = append(decls, GeminiFunctionDeclaration{
					Name:        fn.Name,
					Description: fn.Description,
					Parameters:  normalizeJSONSchema(fn.EffectiveParameters()),
				})
			}
			if len(decls) > 0 {
				out.Tools = append(out.Tools, GeminiTool{FunctionDeclarations: decls})
			}
		}
		if len(out.Tools) > 0 && req.ToolConfig != nil && req.ToolConfig.FunctionCallingConfig != nil {
			fcc := req.ToolConfig.FunctionCallingConfig
			copiedFCC := &GeminiFunctionCallingConfig{
				Mode: fcc.Mode,
			}
			if len(fcc.AllowedFunctionNames) > 0 {
				copiedFCC.AllowedFunctionNames = append([]string(nil), fcc.AllowedFunctionNames...)
			}
			out.ToolConfig = &GeminiToolConfig{FunctionCallingConfig: copiedFCC}
		}
	}

	if len(req.SafetySettings) > 0 {
		out.SafetySettings = make([]json.RawMessage, len(req.SafetySettings))
		for i, raw := range req.SafetySettings {
			out.SafetySettings[i] = append(json.RawMessage(nil), raw...)
		}
	}

	gc := &GeminiGenConfig{
		MaxOutputTokens: resolveMaxOutputTokens(req, opts),
	}
	var incomingStops []string
	if req.GenerationConfig != nil {
		src := req.GenerationConfig
		if src.Temperature != nil {
			v := *src.Temperature
			gc.Temperature = &v
		}
		if src.TopP != nil {
			v := *src.TopP
			gc.TopP = &v
		}
		if src.TopK != nil {
			v := *src.TopK
			gc.TopK = &v
		}
		gc.ResponseMimeType = src.ResponseMimeType
		incomingStops = src.StopSequences
	}
	if merged := mergeStopSequences(incomingStops, opts.Model.StopSequences); len(merged) > 0 {
		gc.StopSequences = merged
	}
	gc.ThinkingConfig = buildGeminiNativeThinkingConfig(req, opts)
	out.GenerationConfig = gc

	return out, nil
}

// degradeUnsupportedMedia replaces media the model does not accept with a text
// note. It edits parts in place, so callers must pass cloned parts.
func degradeUnsupportedMedia(parts []GeminiPart, model config.ModelConfig) {
	for i := range parts {
		p := &parts[i]
		if note := unsupportedMediaNote(*p, model); note != "" {
			p.Text, p.InlineData, p.FileData = note, nil, nil
		}
		fr := p.FunctionResponse
		if fr == nil {
			continue
		}
		// functionResponse.parts accepts media only, so notes go in the response.
		var kept []GeminiPart
		var notes []string
		for _, nested := range fr.Parts {
			if note := unsupportedMediaNote(nested, model); note != "" {
				notes = append(notes, note)
			} else {
				kept = append(kept, nested)
			}
		}
		if len(notes) > 0 {
			if fr.Response == nil {
				fr.Response = map[string]any{}
			}
			fr.Parts, fr.Response["omitted_media"] = kept, notes
		}
	}
}

func unsupportedMediaNote(p GeminiPart, model config.ModelConfig) string {
	switch {
	case p.InlineData != nil && !acceptsGeminiMedia(model, p.InlineData.MimeType):
		return fmt.Sprintf("[Attached inline media (%s) — not supported by selected model or transport]", p.InlineData.MimeType)
	case p.FileData != nil && !acceptsGeminiMedia(model, p.FileData.MimeType):
		return fmt.Sprintf("[Attached file (%s) — not supported by selected model or transport]", p.FileData.MimeType)
	}
	return ""
}

// acceptsGeminiMedia gates images, video and audio on their own input kind.
// Documents have no Studio input toggle, so any multimodal model receives them.
func acceptsGeminiMedia(model config.ModelConfig, mime string) bool {
	mime = strings.TrimSpace(mime)
	switch {
	case isMimePrefix(mime, "image/"):
		return model.SupportsMedia("image")
	case isMimePrefix(mime, "video/"):
		return model.SupportsMedia("video")
	case isMimePrefix(mime, "audio/"):
		return model.SupportsMedia("audio")
	}
	return slices.ContainsFunc(model.Inputs, func(in string) bool { return in != "text" })
}

func buildGeminiNativeThinkingConfig(req *GeminiRequest, opts TranslateOptions) *GeminiThinkingConfig {
	if !opts.Model.Reasoning || thinkingOff(opts.Model.Thinking.Mode) {
		return nil
	}

	mode := strings.ToLower(strings.TrimSpace(opts.Model.Thinking.Mode))
	if mode == "" {
		mode = "gemini-level"
	}

	effort := strings.ToLower(strings.TrimSpace(opts.EffortOverride))
	incomingBudget := 0
	if effort == "" && req != nil && req.GenerationConfig != nil && req.GenerationConfig.ThinkingConfig != nil {
		tc := req.GenerationConfig.ThinkingConfig
		effort = strings.ToLower(strings.TrimSpace(tc.ThinkingLevel))
		if tc.ThinkingBudget > 0 {
			incomingBudget = tc.ThinkingBudget
		}
	}
	if effort == "" {
		effort = strings.ToLower(strings.TrimSpace(opts.Model.Thinking.DefaultLevel))
	}
	if thinkingOff(effort) {
		return disabledGeminiThinking(mode, opts.Model.Thinking.Efforts)
	}

	switch mode {
	case "gemini-level", "anthropic-adaptive":
		supported := filterGeminiThinkingLevels(opts.Model.Thinking.Efforts)
		if effort == "" {
			effort = "high"
		}
		return &GeminiThinkingConfig{
			IncludeThoughts: true,
			ThinkingLevel:   clampEffort(effort, supported),
			ThinkingBudget:  0,
		}
	case "enabled":
		budget := incomingBudget
		if budget <= 0 {
			budget = opts.Model.Thinking.BudgetTokens
		}
		if budget <= 0 && effort != "" {
			budget = effortToBudget(effort)
		}
		if budget <= 0 {
			return nil
		}
		return &GeminiThinkingConfig{
			IncludeThoughts: true,
			ThinkingBudget:  budget,
			ThinkingLevel:   "",
		}
	default:
		return nil
	}
}

// disabledGeminiThinking expresses "off" upstream; omitting thinkingConfig
// would leave the model's default thinking on. Level models cannot disable
// thinking, so they get their lowest level. Budget models get a zero budget only
// when they declare "off", because some reject it.
func disabledGeminiThinking(mode string, efforts []string) *GeminiThinkingConfig {
	declares := func(level string) bool {
		return slices.ContainsFunc(efforts, func(e string) bool { return strings.EqualFold(strings.TrimSpace(e), level) })
	}
	switch mode {
	case "gemini-level", "anthropic-adaptive":
		level := "minimal"
		if !declares(level) {
			level = clampEffort("low", filterGeminiThinkingLevels(efforts))
		}
		return &GeminiThinkingConfig{ThinkingLevel: level}
	case "enabled":
		if declares("off") {
			return &GeminiThinkingConfig{ZeroBudget: true}
		}
	}
	return nil
}

func filterGeminiThinkingLevels(efforts []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, e := range efforts {
		norm := strings.ToLower(strings.TrimSpace(e))
		switch norm {
		case "minimal", "low", "medium", "high", "xhigh":
			if !seen[norm] {
				seen[norm] = true
				out = append(out, norm)
			}
		}
	}
	if len(out) == 0 {
		return geminiSupportedThinkingLevels
	}
	return out
}

func cloneGeminiPart(p GeminiPart) GeminiPart {
	out := p
	if out.ThoughtSignature != "" && (IsBYOMSyntheticThoughtSignature(out.ThoughtSignature) || IsPlaceholderThoughtSignature(out.ThoughtSignature)) {
		// Google rejects a signed-history functionCall without a signature, so
		// foreign ones become its skip-validation placeholder there.
		if p.FunctionCall != nil {
			out.ThoughtSignature = PlaceholderThoughtSignature
		} else {
			out.ThoughtSignature = ""
		}
	}
	if p.InlineData != nil {
		d := *p.InlineData
		out.InlineData = &d
	}
	if p.FileData != nil {
		f := *p.FileData
		out.FileData = &f
	}
	if p.FunctionCall != nil {
		fc := &GeminiFunctionCall{
			ID:   p.FunctionCall.ID,
			Name: p.FunctionCall.Name,
			Args: cloneAnyMap(p.FunctionCall.Args),
		}
		out.FunctionCall = fc
	}
	if p.FunctionResponse != nil {
		fr := &GeminiFunctionResponse{
			ID:       p.FunctionResponse.ID,
			Name:     p.FunctionResponse.Name,
			Response: cloneAnyMap(p.FunctionResponse.Response),
		}
		if len(p.FunctionResponse.Parts) > 0 {
			fr.Parts = make([]GeminiPart, len(p.FunctionResponse.Parts))
			for i, np := range p.FunctionResponse.Parts {
				fr.Parts[i] = cloneGeminiPart(np)
			}
		}
		out.FunctionResponse = fr
	}
	return out
}

func cloneAnyMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = cloneAny(v)
	}
	return out
}

func cloneAny(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		return cloneAnyMap(typed)
	case []any:
		arr := make([]any, len(typed))
		for i, elem := range typed {
			arr[i] = cloneAny(elem)
		}
		return arr
	default:
		return v
	}
}

// GeminiNativeUnaryToGemini parses a unary native Gemini GenerateContentResponse,
// returning a normalized response and usage snapshot or a typed error on error JSON.
func GeminiNativeUnaryToGemini(raw []byte, modelLabel string) (*GeminiResponse, UsageSnapshot, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, UsageSnapshot{}, ErrGeminiEmptyResponse
	}
	if err := parseGeminiErrorJSON(trimmed); err != nil {
		return nil, UsageSnapshot{}, err
	}
	var resp GeminiResponse
	if err := json.Unmarshal(trimmed, &resp); err != nil {
		return nil, UsageSnapshot{}, fmt.Errorf("%w: %w", ErrGeminiMalformedResponse, err)
	}
	if !hasGeminiResponseContent(&resp) {
		return nil, UsageSnapshot{}, ErrGeminiEmptyResponse
	}
	if modelLabel != "" {
		resp.ModelVersion = modelLabel
	}
	var usage UsageSnapshot
	extractGeminiNativeUsage(&resp, &usage)
	return &resp, usage, nil
}

// StreamGeminiNativeToGemini streams native Gemini SSE `data: {...}` events
// directly to w (flushing after each chunk when flusher is non-nil), preserving
// thought parts, native thoughtSignature values, and finishReason.
func StreamGeminiNativeToGemini(r io.Reader, w io.Writer, flusher http.Flusher, modelLabel string) (UsageSnapshot, error) {
	return StreamGeminiNativeChunks(r, modelLabel, func(chunk *GeminiResponse) error {
		b, err := json.Marshal(chunk)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	})
}

// StreamGeminiNativeChunks parses a native Gemini SSE stream and invokes
// emitChunk for each valid GenerateContentResponse event.
func StreamGeminiNativeChunks(r io.Reader, modelLabel string, emitChunk func(*GeminiResponse) error) (UsageSnapshot, error) {
	var usage UsageSnapshot
	sawValidEvent := false
	var lastMalformed string
	var truncated string // broken JSON with no valid event after it
	var nonSSEBuf bytes.Buffer
	const maxNonSSEBytes = 8192

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			if !sawValidEvent && line != "" && nonSSEBuf.Len() < maxNonSSEBytes {
				remain := maxNonSSEBytes - nonSSEBuf.Len()
				if len(line) > remain {
					nonSSEBuf.WriteString(line[:remain])
				} else {
					nonSSEBuf.WriteString(line)
					if nonSSEBuf.Len() < maxNonSSEBytes {
						nonSSEBuf.WriteByte('\n')
					}
				}
			}
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		raw := []byte(payload)
		if err := parseGeminiErrorJSON(raw); err != nil {
			return usage, err
		}
		var chunk GeminiResponse
		if err := json.Unmarshal(raw, &chunk); err != nil || !hasGeminiResponseContent(&chunk) {
			lastMalformed = payload
			// Non-JSON keepalives and content-less objects are tolerated; a cut-off
			// JSON document means part of the response was lost.
			if (raw[0] == '{' || raw[0] == '[') && !json.Valid(raw) {
				truncated = payload
			}
			continue
		}
		sawValidEvent = true
		truncated = ""
		if modelLabel != "" {
			chunk.ModelVersion = modelLabel
		}
		extractGeminiNativeUsage(&chunk, &usage)
		if err := emitChunk(&chunk); err != nil {
			return usage, err
		}
	}
	if err := scanner.Err(); err != nil {
		return usage, fmt.Errorf("read gemini stream: %w", err)
	}
	if !sawValidEvent {
		if nonSSEBuf.Len() > 0 {
			if err := parseGeminiErrorJSON(bytes.TrimSpace(nonSSEBuf.Bytes())); err != nil {
				return usage, err
			}
		}
		if lastMalformed != "" {
			return usage, fmt.Errorf("%w: %s", ErrGeminiMalformedStream, truncate(lastMalformed, 200))
		}
		return usage, ErrGeminiEmptyStream
	}
	if truncated != "" {
		return usage, fmt.Errorf("%w: %s", ErrGeminiMalformedStream, truncate(truncated, 200))
	}
	return usage, nil
}

func hasGeminiResponseContent(resp *GeminiResponse) bool {
	if resp == nil {
		return false
	}
	for _, c := range resp.Candidates {
		if c.FinishReason != "" || (c.Content != nil && (c.Content.Role != "" || len(c.Content.Parts) > 0)) {
			return true
		}
	}
	return resp.UsageMetadata != nil || len(resp.PromptFeedback) > 0
}

func extractGeminiNativeUsage(resp *GeminiResponse, usage *UsageSnapshot) {
	if resp == nil || usage == nil {
		return
	}
	if resp.ResponseID != "" {
		usage.ResponseID = resp.ResponseID
	}
	if len(resp.Candidates) > 0 && resp.Candidates[0].FinishReason != "" {
		usage.StopReason = resp.Candidates[0].FinishReason
	}
	if resp.UsageMetadata != nil {
		um := resp.UsageMetadata
		usage.CacheReadTokens = um.CachedContentTokenCount
		usage.InputTokens = um.PromptTokenCount
		if usage.CacheReadTokens > 0 && usage.InputTokens >= usage.CacheReadTokens {
			usage.InputTokens -= usage.CacheReadTokens
		}
		usage.OutputTokens = um.CandidatesTokenCount
		usage.ThoughtTokens = um.ThoughtsTokenCount
	}
}

func parseGeminiErrorJSON(raw []byte) error {
	var single struct {
		Error *GeminiUpstreamError `json:"error"`
	}
	if err := json.Unmarshal(raw, &single); err == nil && single.Error != nil && (single.Error.Message != "" || single.Error.Status != "" || single.Error.Code != 0) {
		return single.Error
	}
	var list []struct {
		Error *GeminiUpstreamError `json:"error"`
	}
	if err := json.Unmarshal(raw, &list); err == nil {
		for _, item := range list {
			if item.Error != nil && (item.Error.Message != "" || item.Error.Status != "" || item.Error.Code != 0) {
				return item.Error
			}
		}
	}
	return nil
}
