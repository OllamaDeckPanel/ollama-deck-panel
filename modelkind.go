// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"regexp"
	"strings"
)

// What a model is for. The panel shows a symbol for each; admins may override the detected list
// and the symbol on a model route.
var modelKindOrder = []string{"image", "code", "vision", "video", "audio", "embed", "chat", "reasoning"}

var (
	reKindImage  = regexp.MustCompile(`flux|stable-?diffusion|sdxl|z-image|qwen-image|image-gen`)
	reKindCode   = regexp.MustCompile(`code|devstral|codestral|starcoder`)
	reKindVision = regexp.MustCompile(`llava|vision|vl\b|minicpm-v|moondream|bakllava|omni`)
	reKindVideo  = regexp.MustCompile(`video|qwen[0-9.]*-?vl|minicpm-v|omni|\bwan2`)
	reKindAudio  = regexp.MustCompile(`whisper|audio|\btts\b|omni`)
	reKindThink  = regexp.MustCompile(`\br1\b|qwq|thinking|reason`)
	reKindEmbed  = regexp.MustCompile(`embed|\bbge\b|minilm`)
)

// detectKinds derives the uses of a model from Ollama's capabilities and its name.
func detectKinds(name string, caps []string) []string {
	n := strings.ToLower(name)
	c := map[string]bool{}
	for _, x := range caps {
		c[x] = true
	}
	known := len(caps) > 0
	has := map[string]bool{}
	has["embed"] = c["embedding"] || !known && reKindEmbed.MatchString(n)
	if has["embed"] && !c["completion"] {
		return []string{"embed"}
	}
	has["image"] = c["image"] || !known && reKindImage.MatchString(n)
	has["chat"] = c["completion"] || !known && !has["image"]
	has["code"] = reKindCode.MatchString(n)
	has["vision"] = c["vision"] || !known && reKindVision.MatchString(n)
	has["video"] = reKindVideo.MatchString(n) && (has["vision"] || !known || !c["completion"])
	has["audio"] = c["audio"] || !known && reKindAudio.MatchString(n)
	has["reasoning"] = c["thinking"] || reKindThink.MatchString(n)
	out := []string{}
	for _, k := range modelKindOrder {
		if has[k] {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		out = append(out, "chat")
	}
	return out
}

func validKinds(in []string) ([]string, bool) {
	out := []string{}
	for _, k := range modelKindOrder {
		for _, x := range in {
			if x == k {
				out = append(out, k)
				break
			}
		}
	}
	for _, x := range in {
		if !containsStr(modelKindOrder, x) {
			return nil, false
		}
	}
	return out, true
}

func containsStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// chatNeeds guesses what a web chat message needs: "vision" for pictures or video frames in the
// conversation (required), "code" when the last user message carries code (preferred).
func chatNeeds(msgs []map[string]any) string {
	last := ""
	for _, m := range msgs {
		if im, ok := m["images"].([]string); ok && len(im) > 0 {
			return "vision"
		}
		if m["role"] == "user" {
			last, _ = m["content"].(string)
		}
	}
	if strings.Contains(last, "```") {
		return "code"
	}
	return ""
}

// autoChatModel picks the model for web chat's "auto": the user's own order first, then the score.
func (a *App) autoChatModel(v modelViewer, order []string, need string) string {
	var ok []*ModelEntry
	for _, e := range a.visibleModels(v) {
		if entryCanChat(e) && (need != "vision" || containsStr(e.Capabilities, "vision")) {
			ok = append(ok, e)
		}
	}
	pick := func(l []*ModelEntry) string {
		for _, m := range order {
			for _, e := range l {
				if normModel(e.Name) == normModel(m) {
					return e.Name
				}
			}
		}
		if len(l) > 0 {
			return l[0].Name
		}
		return ""
	}
	if need == "code" {
		var code []*ModelEntry
		for _, e := range ok {
			if containsStr(e.Kinds, "code") {
				code = append(code, e)
			}
		}
		if len(code) > 0 {
			return pick(code)
		}
	}
	return pick(ok)
}
