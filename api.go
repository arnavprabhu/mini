package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

type call struct {
	id, name, arguments string
}

type usage struct {
	prompt, completion, cached, last int
	cost                             float64
}

// applyProviderHeaders sets authorization and provider-specific headers on r.
func applyProviderHeaders(r *http.Request, cfg config, key, accountID string) {
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	r.Header.Set("User-Agent", "mini/"+version)
	switch cfg.provider {
	case "opencode":
		r.Header.Set("X-Title", "mini")
		if cfg.session != "" {
			r.Header.Set("x-opencode-session", cfg.session)
		}
	case "clinepass":
		r.Header.Set("X-Title", "mini")
		r.Header.Set("X-Response-Format", "openai")
	case "codex":
		if accountID != "" {
			r.Header.Set("ChatGPT-Account-Id", accountID)
		}
		r.Header.Set("OpenAI-Beta", "responses=experimental")
		r.Header.Set("originator", codexOriginator)
		if cfg.session != "" {
			r.Header.Set("session_id", cfg.session)
		}
	case "supergrok":
		ver := grokClientVersion
		if v := os.Getenv("MINI_GROK_VERSION"); v != "" {
			ver = v
		}
		r.Header.Set("x-grok-client-identifier", "grok-shell")
		r.Header.Set("x-grok-client-version", ver)
		r.Header.Set("User-Agent", "xai-grok-cli")
	case "openrouter":
		r.Header.Set("X-Title", "mini")
		r.Header.Set("HTTP-Referer", "https://github.com/arnavprabhu/mini")
	default:
		r.Header.Set("X-Title", "mini")
	}
}

// parseStream consumes OpenAI Chat Completions server-sent events, calling onText/onReason as they arrive.
// It returns the answer text, the reasoning text and the name of the delta field
// the reasoning arrived in ("reasoning" or "reasoning_content").
func parseStream(r io.Reader, onText, onReason func(string)) (text, reason, reasonField string, calls []call, u usage, err error) {
	var tcs []call
	br := bufio.NewReader(r)
	for {
		line, rerr := br.ReadString('\n')
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return text, reason, reasonField, nil, u, rerr // read error: the stream is not complete
		}
		if !strings.HasPrefix(line, "data:") {
			if rerr != nil {
				break
			}
			continue
		}
		payload := strings.TrimSpace(line[5:])
		if payload == "[DONE]" {
			break
		}
		var ev struct {
			Choices []struct {
				Delta struct {
					Content          string
					Reasoning        *string `json:"reasoning"`
					ReasoningContent *string `json:"reasoning_content"`
					ToolCalls        []struct {
						Index    int
						ID       string
						Function struct {
							Name      string
							Arguments string
						}
					} `json:"tool_calls"`
				}
			}
			Usage *struct {
				PromptTokens        int `json:"prompt_tokens"`
				CompletionTokens    int `json:"completion_tokens"`
				PromptTokensDetails *struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
				Cost *float64
			}
			Error *struct {
				Message string
			}
		}
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			return text, reason, reasonField, nil, u, err
		}
		if ev.Error != nil {
			return text, reason, reasonField, nil, u, errors.New(ev.Error.Message)
		}
		if ev.Usage != nil {
			u.prompt, u.completion = ev.Usage.PromptTokens, ev.Usage.CompletionTokens
			u.last = ev.Usage.PromptTokens
			if ev.Usage.PromptTokensDetails != nil {
				u.cached = ev.Usage.PromptTokensDetails.CachedTokens
			}
			if ev.Usage.Cost != nil {
				u.cost = *ev.Usage.Cost
			}
		}
		for _, ch := range ev.Choices {
			if ch.Delta.Content != "" {
				text += ch.Delta.Content
				onText(ch.Delta.Content)
			}
			for _, rc := range []struct {
				field string
				v     *string
			}{{"reasoning", ch.Delta.Reasoning}, {"reasoning_content", ch.Delta.ReasoningContent}} {
				if rc.v != nil && *rc.v != "" {
					reason += *rc.v
					reasonField = rc.field
					onReason(*rc.v)
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				for len(tcs) <= tc.Index {
					tcs = append(tcs, call{})
				}
				c := &tcs[tc.Index]
				if tc.ID != "" {
					c.id = tc.ID
				}
				if tc.Function.Name != "" {
					c.name = tc.Function.Name
				}
				c.arguments += tc.Function.Arguments
			}
		}
		if rerr != nil {
			break
		}
	}
	return text, reason, reasonField, tcs, u, nil
}

// parseResponsesStream consumes OpenAI/Codex Responses API server-sent events.
func parseResponsesStream(r io.Reader, onText, onReason func(string)) (text, reason, reasonField string, calls []call, u usage, err error) {
	var tcs []call
	byItem := map[string]int{}
	byIdx := map[int]int{}
	ensureCall := func(itemID string, outIdx int) *call {
		if itemID != "" {
			if i, ok := byItem[itemID]; ok {
				return &tcs[i]
			}
		}
		if outIdx >= 0 {
			if i, ok := byIdx[outIdx]; ok {
				if itemID != "" {
					byItem[itemID] = i
				}
				return &tcs[i]
			}
		}
		i := len(tcs)
		tcs = append(tcs, call{})
		if itemID != "" {
			byItem[itemID] = i
		}
		if outIdx >= 0 {
			byIdx[outIdx] = i
		}
		return &tcs[i]
	}

	br := bufio.NewReader(r)
	for {
		line, rerr := br.ReadString('\n')
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return text, reason, reasonField, nil, u, rerr
		}
		if !strings.HasPrefix(line, "data:") {
			if rerr != nil {
				break
			}
			continue
		}
		payload := strings.TrimSpace(line[5:])
		if payload == "" {
			if rerr != nil {
				break
			}
			continue
		}
		if payload == "[DONE]" {
			break
		}
		var ev struct {
			Type        string `json:"type"`
			Delta       string `json:"delta"`
			ItemID      string `json:"item_id"`
			OutputIndex *int   `json:"output_index"`
			Arguments   string `json:"arguments"`
			Message     string `json:"message"`
			Item        *struct {
				ID        string `json:"id"`
				Type      string `json:"type"`
				CallID    string `json:"call_id"`
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"item"`
			Response *struct {
				Usage *struct {
					InputTokens        int `json:"input_tokens"`
					OutputTokens       int `json:"output_tokens"`
					InputTokensDetails *struct {
						CachedTokens int `json:"cached_tokens"`
					} `json:"input_tokens_details"`
				} `json:"usage"`
				Error *struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"response"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			return text, reason, reasonField, nil, u, err
		}
		outIdx := -1
		if ev.OutputIndex != nil {
			outIdx = *ev.OutputIndex
		}
		switch ev.Type {
		case "response.output_text.delta":
			if ev.Delta != "" {
				text += ev.Delta
				onText(ev.Delta)
			}
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			if ev.Delta != "" {
				reason += ev.Delta
				reasonField = "reasoning"
				onReason(ev.Delta)
			}
		case "response.output_item.added":
			if ev.Item != nil && ev.Item.Type == "function_call" {
				c := ensureCall(ev.Item.ID, outIdx)
				if ev.Item.CallID != "" {
					c.id = ev.Item.CallID
				} else if c.id == "" {
					c.id = ev.Item.ID
				}
				if ev.Item.Name != "" {
					c.name = ev.Item.Name
				}
				if ev.Item.Arguments != "" && c.arguments == "" {
					c.arguments = ev.Item.Arguments
				}
			}
		case "response.function_call_arguments.delta":
			if ev.Delta != "" {
				c := ensureCall(ev.ItemID, outIdx)
				c.arguments += ev.Delta
			}
		case "response.function_call_arguments.done":
			if ev.Arguments != "" {
				c := ensureCall(ev.ItemID, outIdx)
				if c.arguments == "" {
					c.arguments = ev.Arguments
				}
			}
		case "response.output_item.done":
			if ev.Item != nil && ev.Item.Type == "function_call" {
				c := ensureCall(ev.Item.ID, outIdx)
				if ev.Item.CallID != "" {
					c.id = ev.Item.CallID
				} else if c.id == "" {
					c.id = ev.Item.ID
				}
				if ev.Item.Name != "" {
					c.name = ev.Item.Name
				}
				if ev.Item.Arguments != "" && c.arguments == "" {
					c.arguments = ev.Item.Arguments
				}
			}
		case "response.completed", "response.incomplete":
			if ev.Response != nil && ev.Response.Usage != nil {
				u.prompt = ev.Response.Usage.InputTokens
				u.completion = ev.Response.Usage.OutputTokens
				u.last = ev.Response.Usage.InputTokens
				if ev.Response.Usage.InputTokensDetails != nil {
					u.cached = ev.Response.Usage.InputTokensDetails.CachedTokens
				}
			}
		case "response.failed":
			msg := "response failed"
			if ev.Response != nil && ev.Response.Error != nil && ev.Response.Error.Message != "" {
				msg = ev.Response.Error.Message
			}
			return text, reason, reasonField, nil, u, errors.New(msg)
		case "error":
			msg := ev.Message
			if msg == "" && ev.Error != nil {
				msg = ev.Error.Message
			}
			if msg == "" {
				msg = "stream error"
			}
			return text, reason, reasonField, nil, u, errors.New(msg)
		}
		if rerr != nil {
			break
		}
	}
	return text, reason, reasonField, tcs, u, nil
}

// apiClient is shared so connections stay alive; no timeout, cancellation comes from the context.
var apiClient = &http.Client{}

// modelInfo is one entry of a provider's model list.
type modelInfo struct {
	id, name string
	levels   []string
}

// modelCache keeps the last successful model list per base URL.
var modelCache = map[string][]modelInfo{}
var modelCacheMu sync.Mutex

// Curated fallback model catalogs for subscription endpoints whose /models list
// is unavailable or does not enumerate subscription slugs.
var clinepassDefaultModels = []modelInfo{
	{id: "cline-pass/deepseek-v4.1-flash", name: "DeepSeek V4.1 Flash"},
	{id: "cline-pass/deepseek-v4-pro", name: "DeepSeek V4 Pro"},
	{id: "cline-pass/glm-5.3", name: "GLM-5.3"},
	{id: "cline-pass/glm-5.3-flash", name: "GLM-5.3 Flash"},
	{id: "cline-pass/kimi-k3.1-pro", name: "Kimi K3.1 Pro"},
	{id: "cline-pass/kimi-k3", name: "Kimi K3"},
	{id: "cline-pass/minimax-m3", name: "MiniMax-M3"},
	{id: "cline-pass/minimax-m3.1-flash", name: "MiniMax-M3.1-Flash"},
	{id: "cline-pass/mimo-v2.6-pro", name: "MiMo-V2.6-Pro"},
	{id: "cline-pass/mimo-v2.6-flash", name: "MiMo-V2.6-Flash"},
	{id: "cline-pass/qwen3.8-max", name: "Qwen3.8 Max"},
	{id: "cline-pass/qwen3.7-max", name: "Qwen3.7 Max"},
	{id: "cline-pass/qwen3.7-plus", name: "Qwen3.7 Plus"},
	{id: "cline-pass/muse-spark-1.3-contributor", name: "Muse Spark 1.3 Contributor"},
}

var codexDefaultModels = []modelInfo{
	{id: "gpt-6.3-astra", name: "GPT-6.3 Astra", levels: []string{"low", "medium", "high", "xhigh", "max"}},
	{id: "gpt-6.2-sol", name: "GPT-6.2 Sol", levels: []string{"low", "medium", "high", "xhigh", "max"}},
	{id: "gpt-6.1-terra", name: "GPT-6.1 Terra", levels: []string{"low", "medium", "high", "xhigh", "max"}},
	{id: "gpt-6-luna", name: "GPT-6 Luna", levels: []string{"low", "medium", "high", "max"}},
	{id: "gpt-5.4", name: "GPT-5.4", levels: []string{"low", "medium", "high", "xhigh"}},
	{id: "gpt-5.3-codex", name: "GPT-5.3 Codex", levels: []string{"low", "medium", "high", "xhigh"}},
}

var supergrokDefaultModels = []modelInfo{
	{id: "grok-4.7", name: "Grok 4.7"},
	{id: "grok-4.6", name: "Grok 4.6"},
	{id: "grok-4.5", name: "Grok 4.5"},
	{id: "grok-4.3", name: "Grok 4.3"},
}

// modelListPayload decodes OpenAI /models (including OpenCode's extra fields) and Codex /models.
type modelListPayload struct {
	Data []struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		Capabilities *struct {
			Reasoning *struct {
				Effort []string `json:"effort"`
			} `json:"reasoning"`
		} `json:"capabilities"`
	} `json:"data"`
	Models []struct {
		Slug            string            `json:"slug"`
		ID              string            `json:"id"`
		DisplayName     string            `json:"display_name"`
		Name            string            `json:"name"`
		Visibility      string            `json:"visibility"`
		SupportedLevels []json.RawMessage `json:"supported_reasoning_levels"`
	} `json:"models"`
}

// parseReasoningLevels extracts reasoning level strings from either strings or {"effort": "..."} objects.
func parseReasoningLevels(raw []json.RawMessage) []string {
	var out []string
	for _, item := range raw {
		var s string
		if json.Unmarshal(item, &s) == nil {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
			continue
		}
		var obj struct {
			Effort string `json:"effort"`
		}
		if json.Unmarshal(item, &obj) == nil {
			if s = strings.TrimSpace(obj.Effort); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

// fallbackModels returns the built-in catalog when a provider's default URL does not list models.
func fallbackModels(cfg config) []modelInfo {
	switch {
	case cfg.provider == "clinepass" && cfg.baseURL == clinepassURL:
		return append([]modelInfo{}, clinepassDefaultModels...)
	case cfg.provider == "codex" && cfg.baseURL == codexURL:
		return append([]modelInfo{}, codexDefaultModels...)
	case cfg.provider == "supergrok" && cfg.baseURL == supergrokURL:
		return append([]modelInfo{}, supergrokDefaultModels...)
	}
	return nil
}

// listModels fetches the provider's model list and caches the successful result per base URL.
func listModels(ctx context.Context, cfg config) ([]modelInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	endpoint := cfg.baseURL + "/models"
	if provWire(cfg.provider) == "responses" {
		ver := codexClientVersion
		if v := os.Getenv("MINI_CODEX_VERSION"); v != "" {
			ver = v
		}
		endpoint += "?client_version=" + ver
	}
	p, _ := provBuiltin(cfg.provider)
	refreshed := false
	for {
		key, accountID, err := oauthEnsureToken(ctx, cfg, refreshed)
		if err != nil {
			if cfg.provider == "clinepass" {
				if fb := fallbackModels(cfg); len(fb) > 0 {
					modelCacheMu.Lock()
					modelCache[cfg.baseURL] = fb
					modelCacheMu.Unlock()
					return fb, nil
				}
			}
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
		if err != nil {
			return nil, err
		}
		applyProviderHeaders(req, cfg, key, accountID)
		resp, err := apiClient.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == 401 && providerUsesOAuthKey(p, cfg) && !refreshed && oauthCanRefresh(cfg.provider) {
			resp.Body.Close()
			refreshed = true
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode == 404 {
			if fb := fallbackModels(cfg); len(fb) > 0 {
				modelCacheMu.Lock()
				modelCache[cfg.baseURL] = fb
				modelCacheMu.Unlock()
				return fb, nil
			}
		}
		if resp.StatusCode != 200 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
			return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(b))
		}
		var payload modelListPayload
		if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
			return nil, err
		}
		models := make([]modelInfo, 0, len(payload.Data)+len(payload.Models))
		for _, m := range payload.Data {
			if m.ID == "" {
				continue
			}
			info := modelInfo{id: m.ID, name: m.Name}
			if m.Capabilities != nil && m.Capabilities.Reasoning != nil {
				for _, l := range m.Capabilities.Reasoning.Effort {
					if l = strings.TrimSpace(l); l != "" {
						info.levels = append(info.levels, l)
					}
				}
			}
			models = append(models, info)
		}
		var codexVisible, codexAll []modelInfo
		for _, m := range payload.Models {
			id := m.Slug
			if id == "" {
				id = m.ID
			}
			if id == "" {
				continue
			}
			name := m.DisplayName
			if name == "" {
				name = m.Name
			}
			info := modelInfo{
				id:     id,
				name:   name,
				levels: parseReasoningLevels(m.SupportedLevels),
			}
			codexAll = append(codexAll, info)
			if m.Visibility != "hide" {
				codexVisible = append(codexVisible, info)
			}
		}
		if len(codexVisible) > 0 {
			models = append(models, codexVisible...)
		} else {
			models = append(models, codexAll...)
		}
		if cfg.provider == "clinepass" {
			var cp []modelInfo
			for _, m := range models {
				if strings.HasPrefix(m.id, "cline-pass/") {
					cp = append(cp, m)
				}
			}
			if len(cp) > 0 {
				models = cp
			} else if fb := fallbackModels(cfg); len(fb) > 0 {
				models = fb
			}
		} else if len(models) == 0 {
			if fb := fallbackModels(cfg); len(fb) > 0 {
				models = fb
			}
		}
		modelCacheMu.Lock()
		modelCache[cfg.baseURL] = models
		modelCacheMu.Unlock()
		return models, nil
	}
}

// modelCachedIDs returns the cached model ids for cfg's base URL in server order.
func modelCachedIDs(cfg config) []string {
	modelCacheMu.Lock()
	models := modelCache[cfg.baseURL]
	modelCacheMu.Unlock()
	ids := make([]string, 0, len(models))
	for _, m := range models {
		ids = append(ids, m.id)
	}
	return ids
}

// modelCachedLevels returns the cached levels for the current model, if known.
func modelCachedLevels(cfg config) ([]string, bool) {
	modelCacheMu.Lock()
	models := modelCache[cfg.baseURL]
	modelCacheMu.Unlock()
	for _, m := range models {
		if m.id == cfg.model && len(m.levels) > 0 {
			return m.levels, true
		}
	}
	return nil, false
}

// modelLevels returns off then the cached model levels, else thinkLevels.
func modelLevels(cfg config) []string {
	levels, ok := modelCachedLevels(cfg)
	if !ok {
		return thinkLevels
	}
	out := []string{"off"}
	for _, l := range levels {
		if thinkNormalize(l) != "off" {
			out = append(out, l)
		}
	}
	return out
}

// toolParamsSchema builds the JSON Schema object for one tool's parameters.
func toolParamsSchema(t tool) map[string]any {
	if s := mcpToolSchema(t.name); s != nil {
		return s
	}
	props := map[string]any{}
	var req []string
	for _, p := range t.params {
		props[p.name] = map[string]any{"type": p.typ, "description": p.desc}
		if p.req {
			req = append(req, p.name)
		}
	}
	return map[string]any{
		"type":       "object",
		"properties": props,
		"required":   req,
	}
}

// toolSchemas describes the tools offered to the model in an OpenAI Chat Completions request.
func toolSchemas() []map[string]any {
	return toolSchemasFor(offered())
}

// toolSchemasFor describes list as OpenAI Chat Completions function tool definitions.
func toolSchemasFor(list []tool) []map[string]any {
	var schemas []map[string]any
	for _, t := range list {
		schemas = append(schemas, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        t.name,
				"description": t.desc,
				"parameters":  toolParamsSchema(t),
			},
		})
	}
	return schemas
}

// responsesToolSchemas describes the tools offered to the model in a Codex Responses API request.
func responsesToolSchemas() []map[string]any {
	return responsesToolSchemasFor(offered())
}

// responsesToolSchemasFor describes list as Codex Responses API function tool definitions.
func responsesToolSchemasFor(list []tool) []map[string]any {
	var schemas []map[string]any
	for _, t := range list {
		schemas = append(schemas, map[string]any{
			"type":        "function",
			"name":        t.name,
			"description": t.desc,
			"parameters":  toolParamsSchema(t),
		})
	}
	return schemas
}

// needsCacheControl reports whether explicit cache_control breakpoints should be added.
// Anthropic Claude models (direct or via OpenRouter) and Gemini on OpenRouter use explicit breakpoints;
// OpenAI/DeepSeek/Grok do automatic prefix caching and some backends reject array system content.
func needsCacheControl(cfg config) bool {
	m := strings.ToLower(cfg.model)
	if strings.Contains(m, "claude") || strings.Contains(m, "anthropic") {
		return true
	}
	return cfg.provider == "openrouter" && strings.Contains(m, "gemini")
}

// withCacheBreakpoint clones msg and attaches an ephemeral cache_control hint to its content.
func withCacheBreakpoint(msg map[string]any) (map[string]any, bool) {
	cc := map[string]any{"type": "ephemeral"}
	switch v := msg["content"].(type) {
	case string:
		if v == "" {
			return msg, false
		}
		cp := make(map[string]any, len(msg))
		for k, val := range msg {
			cp[k] = val
		}
		cp["content"] = []map[string]any{{
			"type":          "text",
			"text":          v,
			"cache_control": cc,
		}}
		return cp, true
	case []any:
		if len(v) == 0 {
			return msg, false
		}
		last, ok := v[len(v)-1].(map[string]any)
		if !ok {
			return msg, false
		}
		parts := make([]any, len(v))
		copy(parts, v)
		lastCopy := make(map[string]any, len(last)+1)
		for k, val := range last {
			lastCopy[k] = val
		}
		lastCopy["cache_control"] = cc
		parts[len(parts)-1] = lastCopy
		cp := make(map[string]any, len(msg))
		for k, val := range msg {
			cp[k] = val
		}
		cp["content"] = parts
		return cp, true
	}
	return msg, false
}

// applyCacheControl adds ephemeral cache_control hints to the system prompt and the
// rolling conversation prefix without mutating msgs.
func applyCacheControl(cfg config, msgs []map[string]any) []map[string]any {
	if !needsCacheControl(cfg) || len(msgs) == 0 {
		return msgs
	}
	out := make([]map[string]any, len(msgs))
	copy(out, msgs)
	if str(out[0], "role") == "system" {
		if cp, ok := withCacheBreakpoint(out[0]); ok {
			out[0] = cp
		}
	}
	for i := len(out) - 2; i >= 1; i-- {
		if cp, ok := withCacheBreakpoint(out[i]); ok {
			out[i] = cp
			break
		}
	}
	return out
}

// messagesFor returns the request messages: the system prompt, then the history.
func messagesFor(history []map[string]any) []map[string]any {
	return append([]map[string]any{{"role": "system", "content": systemPrompt()}}, history...)
}

// chatBody builds the body of one OpenAI Chat Completions request; no schemas means no tools,
// and toolChoice is sent only when it is not empty.
func chatBody(cfg config, msgs []map[string]any, schemas []map[string]any, toolChoice string) map[string]any {
	body := map[string]any{
		"model":    cfg.model,
		"messages": applyCacheControl(cfg, msgs),
		"stream":   true,
		"stream_options": map[string]any{
			"include_usage": true,
		},
	}
	if len(schemas) > 0 {
		body["tools"] = schemas
	}
	if toolChoice != "" {
		body["tool_choice"] = toolChoice
	}
	if cfg.effort != "none" && cfg.effort != "off" {
		body["reasoning_effort"] = cfg.effort
	}
	return body
}

// responsesExtractCalls extracts tool calls from a history assistant message (in-memory or JSON-loaded).
func responsesExtractCalls(v any) []call {
	var raw []map[string]any
	switch xs := v.(type) {
	case []map[string]any:
		raw = xs
	case []any:
		for _, item := range xs {
			if m, ok := item.(map[string]any); ok {
				raw = append(raw, m)
			}
		}
	}
	var out []call
	for _, m := range raw {
		c := call{id: str(m, "id")}
		if fn, ok := m["function"].(map[string]any); ok {
			c.name = str(fn, "name")
			c.arguments = str(fn, "arguments")
		}
		if c.name != "" {
			out = append(out, c)
		}
	}
	return out
}

// responsesInput translates chat messages into Codex Responses API instructions and input items.
func responsesInput(msgs []map[string]any) (string, []map[string]any) {
	var inst []string
	var input []map[string]any
	for _, m := range msgs {
		role := str(m, "role")
		content := str(m, "content")
		switch role {
		case "system":
			if content != "" {
				inst = append(inst, content)
			}
		case "user":
			var parts []map[string]any
			switch v := m["content"].(type) {
			case string:
				parts = []map[string]any{{"type": "input_text", "text": v}}
			case []any:
				for _, item := range v {
					pm, ok := item.(map[string]any)
					if !ok {
						continue
					}
					switch str(pm, "type") {
					case "text":
						parts = append(parts, map[string]any{"type": "input_text", "text": str(pm, "text")})
					case "image_url":
						if iu, ok := pm["image_url"].(map[string]any); ok {
							if u := str(iu, "url"); u != "" {
								parts = append(parts, map[string]any{"type": "input_image", "image_url": u})
							}
						}
					}
				}
			}
			if len(parts) == 0 {
				parts = []map[string]any{{"type": "input_text", "text": content}}
			}
			input = append(input, map[string]any{
				"role":    "user",
				"content": parts,
			})
		case "assistant":
			if content != "" {
				input = append(input, map[string]any{
					"type":    "message",
					"role":    "assistant",
					"content": []map[string]any{{"type": "output_text", "text": content}},
				})
			}
			for _, tc := range responsesExtractCalls(m["tool_calls"]) {
				input = append(input, map[string]any{
					"type":      "function_call",
					"call_id":   tc.id,
					"name":      tc.name,
					"arguments": tc.arguments,
				})
			}
		case "tool":
			input = append(input, map[string]any{
				"type":    "function_call_output",
				"call_id": str(m, "tool_call_id"),
				"output":  content,
			})
		}
	}
	return strings.Join(inst, "\n\n"), input
}

// responsesBody builds the body of one Codex Responses API request.
func responsesBody(cfg config, msgs []map[string]any, schemas []map[string]any, toolChoice string) map[string]any {
	instructions, input := responsesInput(msgs)
	if instructions == "" {
		instructions = systemPrompt()
	}
	body := map[string]any{
		"model":               cfg.model,
		"instructions":        instructions,
		"input":               input,
		"stream":              true,
		"store":               false,
		"parallel_tool_calls": true,
	}
	if len(schemas) > 0 {
		body["tools"] = schemas
	}
	if toolChoice != "" {
		body["tool_choice"] = toolChoice
	} else if len(schemas) > 0 {
		body["tool_choice"] = "auto"
	}
	if cfg.effort != "none" && cfg.effort != "off" {
		body["reasoning"] = map[string]any{
			"effort":  cfg.effort,
			"summary": "auto",
		}
		body["include"] = []string{"reasoning.encrypted_content"}
	}
	return body
}

func streamChat(ctx context.Context, cfg config, history []map[string]any, onText, onReason func(string)) (string, string, string, []call, usage, error) {
	return streamChatWithTools(ctx, cfg, history, offered(), onText, onReason)
}

func streamChatWithTools(ctx context.Context, cfg config, history []map[string]any, list []tool, onText, onReason func(string)) (string, string, string, []call, usage, error) {
	if provWire(cfg.provider) == "responses" {
		b, err := json.Marshal(responsesBody(cfg, messagesFor(history), responsesToolSchemasFor(list), ""))
		if err != nil {
			return "", "", "", nil, usage{}, err
		}
		return postStreamAt(ctx, cfg, cfg.baseURL+"/responses", b, parseResponsesStream, onText, onReason)
	}
	b, err := json.Marshal(chatBody(cfg, messagesFor(history), toolSchemasFor(list), ""))
	if err != nil {
		return "", "", "", nil, usage{}, err
	}
	return postStream(ctx, cfg, b, onText, onReason)
}

// complete asks one question with the offered tools but none allowed, and
// returns the answer text. It keeps the request prefix identical to a normal
// request, so the provider can serve it from its cache.
func complete(ctx context.Context, cfg config, msgs []map[string]any) (string, usage, error) {
	if provWire(cfg.provider) == "responses" {
		b, err := json.Marshal(responsesBody(cfg, msgs, responsesToolSchemas(), "none"))
		if err != nil {
			return "", usage{}, err
		}
		text, _, _, _, u, err := postStreamAt(ctx, cfg, cfg.baseURL+"/responses", b, parseResponsesStream, func(string) {}, func(string) {})
		return text, u, err
	}
	b, err := json.Marshal(chatBody(cfg, msgs, toolSchemas(), "none"))
	if err != nil {
		return "", usage{}, err
	}
	text, _, _, _, u, err := postStream(ctx, cfg, b, func(string) {}, func(string) {})
	return text, u, err
}

// postStream sends one marshalled OpenAI Chat Completions request and parses the streamed reply.
func postStream(ctx context.Context, cfg config, b []byte, onText, onReason func(string)) (string, string, string, []call, usage, error) {
	return postStreamAt(ctx, cfg, cfg.baseURL+"/chat/completions", b, parseStream, onText, onReason)
}

type streamParser func(io.Reader, func(string), func(string)) (string, string, string, []call, usage, error)

// postStreamAt sends one marshalled request to endpoint and parses the streamed reply,
// refreshing OAuth tokens on 401 and retrying network errors and retryable HTTP statuses.
func postStreamAt(ctx context.Context, cfg config, endpoint string, b []byte, parse streamParser, onText, onReason func(string)) (string, string, string, []call, usage, error) {
	p, _ := provBuiltin(cfg.provider)
	var lastErr error
	refreshed := false
	for attempt := 0; ; attempt++ {
		key, accountID, err := oauthEnsureToken(ctx, cfg, refreshed)
		if err != nil {
			return "", "", "", nil, usage{}, err
		}
		r, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(b))
		if err != nil {
			return "", "", "", nil, usage{}, err
		}
		applyProviderHeaders(r, cfg, key, accountID)
		r.Header.Set("Content-Type", "application/json")
		if provWire(cfg.provider) == "responses" {
			r.Header.Set("Accept", "text/event-stream")
		}
		resp, err := apiClient.Do(r)
		if err != nil {
			lastErr = err // network error before any chunk: retry
		} else if resp.StatusCode == 401 && providerUsesOAuthKey(p, cfg) && !refreshed && oauthCanRefresh(cfg.provider) {
			resp.Body.Close()
			refreshed = true
			attempt--
			continue
		} else if resp.StatusCode != 200 {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			sbody := string(body)
			lastErr = fmt.Errorf("HTTP %d: %s", resp.StatusCode, clip(sbody, 500))
			if (resp.StatusCode != 429 && resp.StatusCode < 500) ||
				strings.Contains(sbody, "usage_limit_reached") ||
				strings.Contains(sbody, "insufficient_quota") ||
				strings.Contains(sbody, "INFERENCE_CAP_ERROR") {
				return "", "", "", nil, usage{}, lastErr
			}
		} else {
			text, reason, reasonField, calls, u, err := parse(resp.Body, onText, onReason)
			resp.Body.Close()
			return text, reason, reasonField, calls, u, err
		}
		if attempt >= 3 {
			break
		}
		d := time.Duration(1<<uint(attempt)) * time.Second // 1s, 2s, 4s
		select {
		case <-ctx.Done():
			return "", "", "", nil, usage{}, ctx.Err()
		case <-time.After(d):
		}
	}
	return "", "", "", nil, usage{}, lastErr
}
