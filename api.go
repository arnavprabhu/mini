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
func applyProviderHeaders(r *http.Request, cfg config, key string) {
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
	case "openrouter":
		r.Header.Set("X-Title", "mini")
		r.Header.Set("HTTP-Referer", "https://github.com/arnavprabhu/mini")
	default:
		r.Header.Set("X-Title", "mini")
	}
}

// parseStream consumes server-sent events, calling onText/onReason as they arrive.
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

// fallbackModels returns the built-in catalog when a provider's default URL does not list models.
func fallbackModels(cfg config) []modelInfo {
	switch {
	case cfg.provider == "clinepass" && cfg.baseURL == clinepassURL:
		return append([]modelInfo{}, clinepassDefaultModels...)
	}
	return nil
}

// modelListPayload is the OpenAI /models response, including OpenCode's extra fields.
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
}

// listModels fetches GET <baseURL>/models and caches the successful result per base URL.
func listModels(ctx context.Context, cfg config) ([]modelInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", cfg.baseURL+"/models", nil)
	if err != nil {
		return nil, err
	}
		applyProviderHeaders(req, cfg, cfg.key)
	resp, err := apiClient.Do(req)
	if err != nil {
		return nil, err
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
	models := make([]modelInfo, 0, len(payload.Data))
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

// toolSchemas describes the tools offered to the model in this request.
func toolSchemas() []map[string]any {
	var schemas []map[string]any
	for _, t := range offered() {
		props := map[string]any{}
		var req []string
		for _, p := range t.params {
			props[p.name] = map[string]any{"type": p.typ, "description": p.desc}
			if p.req {
				req = append(req, p.name)
			}
		}
		schemas = append(schemas, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        t.name,
				"description": t.desc,
				"parameters": map[string]any{
					"type":       "object",
					"properties": props,
					"required":   req,
				},
			},
		})
	}
	return schemas
}

// messagesFor returns the request messages: the system prompt, then the history.
func messagesFor(history []map[string]any) []map[string]any {
	return append([]map[string]any{{"role": "system", "content": systemPrompt()}}, history...)
}

// chatBody builds the body of one chat request; no schemas means no tools, and
// toolChoice is sent only when it is not empty.
func chatBody(cfg config, msgs []map[string]any, schemas []map[string]any, toolChoice string) map[string]any {
	body := map[string]any{
		"model":    cfg.model,
		"messages": msgs,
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

func streamChat(ctx context.Context, cfg config, history []map[string]any, onText, onReason func(string)) (string, string, string, []call, usage, error) {
	b, err := json.Marshal(chatBody(cfg, messagesFor(history), toolSchemas(), ""))
	if err != nil {
		return "", "", "", nil, usage{}, err
	}
	return postStream(ctx, cfg, b, onText, onReason)
}

// complete asks one question with the offered tools but none allowed, and
// returns the answer text. It keeps the request prefix identical to a normal
// request, so the provider can serve it from its cache.
func complete(ctx context.Context, cfg config, msgs []map[string]any) (string, usage, error) {
	b, err := json.Marshal(chatBody(cfg, msgs, toolSchemas(), "none"))
	if err != nil {
		return "", usage{}, err
	}
	text, _, _, _, u, err := postStream(ctx, cfg, b, func(string) {}, func(string) {})
	return text, u, err
}

// postStream sends one marshalled request and parses the streamed reply,
// retrying network errors and retryable HTTP statuses with a growing delay.
func postStream(ctx context.Context, cfg config, b []byte, onText, onReason func(string)) (string, string, string, []call, usage, error) {
	var lastErr error
	for attempt := 0; ; attempt++ {
		r, err := http.NewRequestWithContext(ctx, "POST", cfg.baseURL+"/chat/completions", bytes.NewReader(b))
		if err != nil {
			return "", "", "", nil, usage{}, err
		}
		applyProviderHeaders(r, cfg, cfg.key)
		r.Header.Set("Content-Type", "application/json")
		resp, err := apiClient.Do(r)
		if err != nil {
			lastErr = err // network error before any chunk: retry
		} else if resp.StatusCode != 200 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			lastErr = fmt.Errorf("HTTP %d: %s", resp.StatusCode, clip(string(b), 500))
			if resp.StatusCode != 429 && resp.StatusCode < 500 {
				return "", "", "", nil, usage{}, lastErr
			}
		} else {
			text, reason, reasonField, calls, u, err := parseStream(resp.Body, onText, onReason)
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
