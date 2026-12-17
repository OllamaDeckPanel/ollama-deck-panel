package main

import "strings"

// Preset ("附加") prompts: text an admin attaches to a user or an API key, which is
// appended to the system prompt of every model call made by that user / with that key.

// appendSystemPrompt adds preset to the first system message, or inserts one at the top.
// Works for Ollama /api/chat and OpenAI chat messages (string or content-part arrays).
func appendSystemPrompt(msgs []map[string]any, preset string) []map[string]any {
	preset = strings.TrimSpace(preset)
	if preset == "" {
		return msgs
	}
	for _, m := range msgs {
		if role, _ := m["role"].(string); role != "system" && role != "developer" {
			continue
		}
		switch c := m["content"].(type) {
		case string:
			if strings.TrimSpace(c) == "" {
				m["content"] = preset
			} else {
				m["content"] = c + "\n\n" + preset
			}
			return msgs
		case []any:
			m["content"] = append(c, map[string]any{"type": "text", "text": "\n\n" + preset})
			return msgs
		case nil:
			m["content"] = preset
			return msgs
		}
	}
	return append([]map[string]any{{"role": "system", "content": preset}}, msgs...)
}

// applyPresetPrompt edits a decoded request body in place. Returns true if it changed.
func applyPresetPrompt(path string, body map[string]any, preset string) bool {
	switch path {
	case "/api/chat", "/v1/chat/completions":
		raw, ok := body["messages"].([]any)
		if !ok {
			return false
		}
		msgs := make([]map[string]any, 0, len(raw))
		for _, it := range raw {
			m, ok := it.(map[string]any)
			if !ok {
				return false // unexpected shape: leave the request alone
			}
			msgs = append(msgs, m)
		}
		out := make([]any, 0, len(msgs)+1)
		for _, m := range appendSystemPrompt(msgs, preset) {
			out = append(out, m)
		}
		body["messages"] = out
		return true
	case "/api/generate":
		if p, _ := body["prompt"].(string); p == "" {
			return false // load/unload calls have no prompt
		}
		if s, _ := body["system"].(string); strings.TrimSpace(s) != "" {
			body["system"] = s + "\n\n" + preset
		} else {
			body["system"] = preset
		}
		return true
	case "/v1/responses":
		if s, _ := body["instructions"].(string); strings.TrimSpace(s) != "" {
			body["instructions"] = s + "\n\n" + preset
		} else {
			body["instructions"] = preset
		}
		return true
	}
	return false
}
