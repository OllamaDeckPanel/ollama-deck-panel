package main

import (
	"encoding/json"
	"testing"
)

func TestApplyPresetPrompt(t *testing.T) {
	dec := func(s string) map[string]any {
		var m map[string]any
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	// no system message: one is inserted first
	b := dec(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	if !applyPresetPrompt("/v1/chat/completions", b, "P") {
		t.Fatal("not applied")
	}
	msgs := b["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "system" || msgs[0].(map[string]any)["content"] != "P" {
		t.Fatalf("bad: %v", msgs)
	}
	// existing system message: appended
	b = dec(`{"messages":[{"role":"system","content":"S"},{"role":"user","content":"hi"}]}`)
	applyPresetPrompt("/api/chat", b, "P")
	if got := b["messages"].([]any)[0].(map[string]any)["content"]; got != "S\n\nP" {
		t.Fatalf("got %q", got)
	}
	// content parts
	b = dec(`{"messages":[{"role":"system","content":[{"type":"text","text":"S"}]}]}`)
	applyPresetPrompt("/v1/chat/completions", b, "P")
	if parts := b["messages"].([]any)[0].(map[string]any)["content"].([]any); len(parts) != 2 {
		t.Fatalf("parts %v", parts)
	}
	// generate
	b = dec(`{"model":"m","prompt":"hi"}`)
	applyPresetPrompt("/api/generate", b, "P")
	if b["system"] != "P" {
		t.Fatal("generate system")
	}
	// load call without prompt untouched
	b = dec(`{"model":"m"}`)
	if applyPresetPrompt("/api/generate", b, "P") {
		t.Fatal("should skip")
	}
	// embeddings untouched
	if applyPresetPrompt("/v1/embeddings", dec(`{"input":"x"}`), "P") {
		t.Fatal("embeddings")
	}
}
