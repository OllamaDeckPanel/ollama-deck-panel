package main

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizePullName(t *testing.T) {
	ok := map[string]string{
		"qwen2.5:7b":                                                  "qwen2.5:7b",
		"  ollama pull qwen2.5:7b ":                                   "qwen2.5:7b",
		"ollama run Llama3.2":                                         "llama3.2",
		"sudo ollama pull --insecure deepseek-r1:1.5b":                "deepseek-r1:1.5b",
		"https://ollama.com/library/qwen3:8b":                         "qwen3:8b",
		"ollama.com/library/gemma3/tags":                              "gemma3",
		"https://ollama.com/huihui_ai/qwen3-abliterated:8b":           "huihui_ai/qwen3-abliterated:8b",
		"registry.ollama.ai/library/phi4":                             "phi4",
		"hf.co/bartowski/Llama-3.2-1B-Instruct-GGUF:Q4_K_M":           "hf.co/bartowski/Llama-3.2-1B-Instruct-GGUF:Q4_K_M",
		"https://huggingface.co/bartowski/Llama-3.2-1B-Instruct-GGUF": "hf.co/bartowski/Llama-3.2-1B-Instruct-GGUF",
		"`qwen2.5:0.5b`":                                              "qwen2.5:0.5b",
	}
	for in, want := range ok {
		got, err := normalizePullName(in)
		if err != nil || got != want {
			t.Errorf("%q -> %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "qwen 7b", "a;rm -rf /", "$(id)"} {
		if got, err := normalizePullName(bad); err == nil {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
}

func TestBenchFailReason(t *testing.T) {
	cases := map[string]string{
		"model requires more system memory (8.0 GiB) than is available (3.1 GiB)": "内存不足",
		"timeout after 600s: context deadline exceeded":                           "超时",
		`model "x" not found, try pulling it first`:                               "不存在",
		"llama runner process has terminated: signal: killed":                     "崩溃",
		"\"bge-m3\" does not support chat":                                        "不支持对话",
		"dial tcp 127.0.0.1:11434: connect: connection refused":                   "连接设备",
	}
	for raw, want := range cases {
		if got := benchFailReason(errors.New(raw), "", 0); !strings.Contains(got, want) || !strings.Contains(got, raw[:10]) {
			t.Errorf("%q -> %q, want %q", raw, got, want)
		}
	}
	if got := benchFailReason(errors.New("empty answer"), "", 50); !strings.Contains(got, "思考") {
		t.Errorf("empty: %q", got)
	}
}

func TestExplainPullError(t *testing.T) {
	e := explainPullError("qwen9:7b", errors.New("pull model manifest: file does not exist"))
	if !strings.Contains(e.Error(), "名称或标签写错") {
		t.Error(e)
	}
	se := &SigninError{Msg: "x", URL: "u"}
	if explainPullError("a", se) != error(se) {
		t.Error("signin error must pass through")
	}
}

func TestCheckWritableProtected(t *testing.T) {
	for _, p := range []string{"/", "/etc", "/usr", "/var/lib", "/root"} {
		if checkWritable(p) == nil {
			t.Errorf("%s must be protected", p)
		}
	}
	if err := checkWritable("/tmp/some-file"); err != nil {
		t.Error(err)
	}
}
