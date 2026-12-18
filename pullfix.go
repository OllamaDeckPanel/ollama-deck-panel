package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

var reOllamaName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._\-/]*(:[A-Za-z0-9._\-]+)?$`)

// normalizePullName accepts what people usually paste and turns it into a name /api/pull takes:
//
//	"ollama pull qwen2.5:7b", "ollama run qwen2.5", "https://ollama.com/library/qwen2.5:7b",
//	"ollama.com/user/model", "registry.ollama.ai/library/x", Hugging Face links, "Qwen2.5:7B" ...
func normalizePullName(in string) (string, error) {
	s := strings.TrimSpace(strings.Trim(strings.TrimSpace(in), "`'\""))
	s = strings.Join(strings.Fields(s), " ")
	low := strings.ToLower(s)
	for _, p := range []string{"sudo ollama pull ", "sudo ollama run ", "ollama pull ", "ollama run ", "pull ", "run "} {
		if strings.HasPrefix(low, p) {
			s = s[len(p):]
			low = low[len(p):]
			break
		}
	}
	// drop CLI flags such as --insecure / --verbose
	var parts []string
	for _, f := range strings.Fields(s) {
		if !strings.HasPrefix(f, "-") {
			parts = append(parts, f)
		}
	}
	if len(parts) != 1 {
		return "", errors.New("模型名里不能有空格。示例：qwen2.5:7b、hf.co/用户/仓库:Q4_K_M")
	}
	s = parts[0]
	low = strings.ToLower(s)
	if strings.Contains(low, "huggingface.co/") || strings.HasPrefix(low, "hf.co/") && strings.Contains(low, "/blob/") {
		m, direct, err := hfToModel(s)
		if err != nil {
			return "", err
		}
		if direct != "" {
			return "", errors.New("这是一个 GGUF 文件直链，请用「链接拉取」导入")
		}
		return m, nil
	}
	for _, p := range []string{"https://", "http://"} {
		if strings.HasPrefix(low, p) {
			s, low = s[len(p):], low[len(p):]
		}
	}
	for _, p := range []string{"www.ollama.com/library/", "ollama.com/library/", "registry.ollama.ai/library/", "www.ollama.com/", "ollama.com/", "registry.ollama.ai/"} {
		if strings.HasPrefix(low, p) {
			s, low = s[len(p):], low[len(p):]
			break
		}
	}
	// ollama.com/library/qwen2.5/tags or ...?tab=xxx
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSuffix(strings.TrimSuffix(s, "/"), "/tags")
	if strings.HasPrefix(strings.ToLower(s), "hf.co/") || strings.HasPrefix(strings.ToLower(s), "huggingface.co/") {
		// keep repo case; Hugging Face quant tags are matched case-insensitively by Ollama
		return s, nil
	}
	s = strings.ToLower(s)
	if !reOllamaName.MatchString(s) {
		return "", fmt.Errorf("模型名 %q 格式不对。示例：qwen2.5:7b、llama3.2、用户名/模型:标签", s)
	}
	return s, nil
}

// explainPullError adds a plain explanation in front of Ollama's pull errors.
func explainPullError(name string, err error) error {
	if err == nil {
		return nil
	}
	var se *SigninError
	if errors.As(err, &se) {
		return err
	}
	raw := err.Error()
	l := strings.ToLower(raw)
	hint := ""
	switch {
	case strings.Contains(l, "file does not exist") || strings.Contains(l, "manifest unknown") || strings.Contains(l, "not found"):
		hint = "仓库里找不到 " + name + "：名称或标签写错了（注意大小写、版本号和 :标签）。在 ollama.com 搜索确认，或把终端里能成功的那条命令原样粘贴进来"
	case strings.Contains(l, "tls") || strings.Contains(l, "x509") || strings.Contains(l, "certificate"):
		hint = "TLS/证书错误：多半是代理或网络劫持。检查「设置 → HTTP 代理」，或者用「命令行拉取」"
	case strings.Contains(l, "timeout") || strings.Contains(l, "i/o timeout") || strings.Contains(l, "deadline"):
		hint = "连接 Ollama 仓库超时：这台设备上的 Ollama 服务访问不了外网。在「设置」里配置代理后重启 Ollama，或用「命令行拉取」"
	case strings.Contains(l, "connection refused") || strings.Contains(l, "no such host") || strings.Contains(l, "dial tcp"):
		hint = "Ollama 服务连不上模型仓库（DNS 或网络问题），或者面板连不上这台设备的 Ollama"
	case strings.Contains(l, "max retries") || strings.Contains(l, "unexpected eof") || strings.Contains(l, "reset by peer"):
		hint = "下载中途断开：网络不稳定。重新拉取会从断点继续"
	case strings.Contains(l, "no space left"):
		hint = "硬盘满了，到「文件」页面清理一下（模型默认在 /usr/share/ollama/.ollama/models）"
	case strings.Contains(l, "forbidden"):
		hint = "访问被拒绝（403）：通常是服务器所在网络、防火墙或代理拦截了 registry.ollama.ai / huggingface.co。在「Ollama 服务 → 运行参数」给 Ollama 配置可用的代理后重试"
	case strings.Contains(l, "unauthorized") || strings.Contains(l, "401"):
		hint = "这个模型需要登录 ollama.com，或者是私有/受限仓库（Hugging Face 受限仓库需要先在网页上同意协议）"
	}
	if hint == "" {
		return err
	}
	return fmt.Errorf("%s（原始错误：%s）", hint, raw)
}

// hModelPullCLI runs "ollama pull" on the device itself, the same way as in a terminal there.
// It talks to the device's Ollama on its port, so it pulls with the same server, but with the
// CLI's own name parsing and retry logic; output (including the full error) goes to the task log.
func (a *App) hModelPullCLI(w http.ResponseWriter, r *http.Request) {
	_, dev, err := a.ollamaFor(r)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var in struct {
		Name     string `json:"name"`
		Insecure bool   `json:"insecure"`
	}
	readJSON(r, &in)
	name, err := normalizePullName(in.Name)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if a.pullBlocked(w, r, dev, name) {
		return
	}
	if strings.ContainsAny(name, "$`;|&<>'\\ ") {
		writeErr(w, 400, "模型名不合法")
		return
	}
	port := 11434
	if dev.Kind != "local" && dev.OllamaPort > 0 {
		port = dev.OllamaPort
	}
	flag := ""
	if in.Insecure {
		flag = "--insecure "
	}
	script := `set -o pipefail
export OLLAMA_HOST=127.0.0.1:` + strconv.Itoa(port) + `
if ! command -v ollama >/dev/null; then echo "这台设备上没有 ollama 命令"; exit 1; fi
echo ">>> $(ollama -v 2>&1 | tail -1)"
echo ">>> OLLAMA_HOST=$OLLAMA_HOST ollama pull ` + flag + name + `"
ollama pull ` + flag + `'` + name + `' 2>&1 | tr '\r' '\n' | sed -r 's/\x1b\[[0-9;?]*[a-zA-Z]//g' | awk 'length($0)>0 && (NR%25==0 || !/%/)'
rc=${PIPESTATUS[0]}
if [ "$rc" != 0 ]; then
  echo ">>> 失败（退出码 $rc）。如果你在终端里能成功，请确认终端里的 OLLAMA_HOST："
  echo ">>> 终端默认连 127.0.0.1:11434，面板这台设备的 Ollama 端口是 ` + strconv.Itoa(port) + `；两边不是同一个 Ollama 时模型会装到别处"
  exit $rc
fi
echo ">>> 完成：` + name + `"
`
	t := a.tasks.start("pull", "命令行拉取 "+name+" → "+dev.Name, func(ctx context.Context, t *Task) error {
		lastErr := ""
		err := a.devices.exec(ctx, dev.ID, script, func(l string) {
			if strings.HasPrefix(strings.TrimSpace(l), "Error:") {
				lastErr = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "Error:"))
			}
			a.tasks.update(t, func(t *Task) { t.Message = l; t.Log = append(t.Log, l) })
		})
		if err != nil && lastErr != "" {
			return explainPullError(name, errors.New(lastErr))
		}
		return err
	})
	a.audit(currentUser(r), panelIP(r), "model_pull_cli", name, map[string]any{"device": dev.Name})
	writeJSON(w, 202, map[string]any{"task": t, "model": name})
}
