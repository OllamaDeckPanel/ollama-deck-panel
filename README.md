# OllamaDeck

**一个装在 Linux 服务器上的 Ollama 管理面板 + 带鉴权的 API 网关。**

点几下就能装好 Ollama、拉取和定制模型、给别人发 API 密钥、按 IP 控制谁能访问、统计 Token 用量，并通过 Cloudflare Tunnel 把 API 发布到你自己的域名（如 `https://ai.example.com/v1`），服务器不需要公网 IP，也不用开端口。

**有没有 GPU 都能用**：没有显卡的服务器会自动以纯 CPU 模式运行，模型推荐列表会按本机内存标注“CPU 流畅 / 可用 / 较慢”。

- 单个二进制 + SQLite，零外部依赖；前端打包在程序里
- 兼容 OpenAI 接口，Open WebUI、LobeChat、Cherry Studio、各类 SDK 填地址和密钥即可用
- Ollama 被锁定只监听本机，所有外部请求都要经过网关的 IP 规则和密钥校验
- 许可证 AGPL-3.0

## 快速安装

Ubuntu 22.04+ / Debian 12+，amd64 或 arm64，需要 root：

```bash
curl -fsSL https://raw.githubusercontent.com/OllamaDeckPanel/ollama-deck-panel/main/scripts/install.sh | sudo bash
```

脚本会自动下载最新版本，安装 Ollama（官方脚本）和 cloudflared，注册 systemd 服务。结束时打印面板地址和**初始化码**，浏览器打开 `http://服务器IP:9090`，用初始化码创建管理员即可。

带参数安装（例如面板只听本机、关闭局域网入口）：

```bash
curl -fsSL https://raw.githubusercontent.com/OllamaDeckPanel/ollama-deck-panel/main/scripts/install.sh | sudo bash -s -- --bind 127.0.0.1 --no-lan
```

升级：重新执行同一条命令即可，数据和配置都会保留。指定版本：加 `--version v0.1.0`。

卸载：

```bash
curl -fsSL https://raw.githubusercontent.com/OllamaDeckPanel/ollama-deck-panel/main/scripts/install.sh | sudo bash -s -- --uninstall
```

不方便直接联网下载时，可以在 [Releases](https://github.com/OllamaDeckPanel/ollama-deck-panel/releases) 下载 `ollamadeck-<版本>-linux.tar.gz`，传到服务器后：

```bash
tar xzf ollamadeck-*-linux.tar.gz && cd ollamadeck-*/ && sudo ./install.sh
```

安装参数：

| 参数 | 作用 |
|---|---|
| `--port 9090` | 面板端口 |
| `--bind 127.0.0.1` | 面板只听本机，通过 `ssh -L 9090:127.0.0.1:9090 用户@服务器` 访问（更安全） |
| `--lan-port 8081` / `--no-lan` | 局域网 API 入口端口 / 关闭局域网入口 |
| `--skip-ollama` | 不安装 Ollama（稍后在面板里点按钮装） |
| `--skip-cloudflared` | 不安装 cloudflared |
| `--proxy http://IP:端口` | 下载时走代理 |
| `--version v0.1.0` | 安装指定版本（默认最新） |
| `--uninstall [--purge]` | 卸载（`--purge` 同时删除数据；Ollama 和模型不动） |

## 功能一览

| 模块 | 功能 |
|---|---|
| Ollama | 一键安装/升级（可选版本）、启停、查看日志、可视化配置运行参数（常驻时长、并发、上下文、模型目录、代理等） |
| 模型 | 已装列表、拉取（带进度）、推荐目录（按内存/CPU 标注）、详情、复制、删除、预加载/卸载 |
| 自定义模型 | 表单或 Modelfile 创建派生模型；上传或从服务器路径导入 GGUF，可选重新量化 |
| API 密钥 | 创建/吊销/过期时间；限制可用模型、每分钟请求数、并发；密钥级 IP 白名单；模型管理权限默认关闭 |
| IP 访问控制 | 全局允许/拒绝规则（IPv4/IPv6/CIDR），公网与局域网入口分开设置；局域网免密钥；规则测试 |
| 外网访问 | Cloudflare Tunnel：粘贴 API Token 自动建隧道 + DNS；或手动粘贴隧道 Token；连通测试；解除绑定自动清理 |
| 用量与日志 | Token 用量按天/密钥/模型统计；请求日志（不存内容）；管理操作审计 |
| 用户 | 管理员与普通用户；普通用户只管理自己的密钥、看自己的用量 |
| 试一试 | 面板内流式对话，可随时停止；显示思考过程、首字延迟和 tokens/秒；离开页面对话不丢 |
| ollama.com 账号 | 在面板里登录/退出 ollama.com（拉取云端模型、私有模型需要） |
| 找回模型 | 扫描服务器上其他目录（如 `~/.ollama/models`）里用终端下载的模型，一键导入到 Ollama 服务 |

## 它做了什么

```
客户端 ──https──► Cloudflare ──► cloudflared ──► 网关公网入口 127.0.0.1:8080 ─┐
局域网客户端 ─────────────────────────────────► 网关局域网入口 0.0.0.0:8081 ──┼─► Ollama 127.0.0.1:11434
浏览器 ───────────────────────────────────────► 管理面板 0.0.0.0:9090         ─┘
```

- Ollama 被锁定只监听 127.0.0.1，外部永远碰不到 11434。
- 所有 API 请求都经过网关：全局 IP 规则 → API 密钥 → 密钥级 IP 白名单 → 接口权限 → 模型权限 → 限流 → 转发（流式透传）→ 记录用量。
- 兼容 OpenAI 接口（`/v1/chat/completions`、`/v1/completions`、`/v1/embeddings`、`/v1/models`）和 Ollama 原生接口（`/api/chat`、`/api/generate`、`/api/embed` 等）。

## 系统要求

- Ubuntu 22.04+ 或 Debian 12+，amd64 或 arm64，systemd
- 内存：纯 CPU 跑 1.5B 模型至少 4 GB，跑 4B 建议 8 GB，跑 7–8B 建议 16 GB
- 能访问 ollama.com、github.com（装 Ollama 和 cloudflared 用；网络不好可加 `--proxy`）

## 第一次使用（约 5 分钟）

1. **登录面板**，概览页有“快速开始”清单。
2. **模型 → 拉取模型**：推荐列表会按本机内存和是否有 GPU 标注“CPU 流畅 / 可用 / 较慢”。没有显卡的机器建议先拉 `qwen3:1.7b` 或 `qwen2.5:1.5b`。
3. **试一试**：直接对话，看看速度（会显示 tokens/秒）。
4. **API 密钥 → 创建密钥**：密钥只显示一次，复制保存。可以限制模型、每分钟请求数、并发、过期时间和 IP 白名单。
5. 局域网内测试：

   ```bash
   curl http://服务器IP:8081/v1/chat/completions \
     -H "Authorization: Bearer odk_xxx" -H "Content-Type: application/json" \
     -d '{"model":"qwen3:1.7b","stream":true,"messages":[{"role":"user","content":"你好"}]}'
   ```

6. **外网访问**（可选）：见下一节。

## 绑定 Cloudflare 域名

前提：域名已经托管在 Cloudflare。

**自动配置（推荐）**：在 Cloudflare 创建一个 API Token，权限为 `Account · Cloudflare Tunnel · Edit` 和 `Zone · DNS · Edit`（Zone 范围可只选这个域名）。在面板「外网访问」粘贴 Token → 选域名 → 填子域名（如 `ai`）→ 创建。面板会自动建隧道、写入口规则和 DNS、启动 cloudflared。完成后点“测试公网连通”，看到 401 提示即表示整条链路已通（未带密钥被网关拒绝，说明请求确实到了网关）。

**手动模式**：自己在 Cloudflare Zero Trust 里建隧道，Public Hostname 的服务填 `http://127.0.0.1:8080`，把隧道 Token 粘贴到面板即可。

解除绑定时，自动模式会把 Cloudflare 上的隧道和 DNS 记录一起删掉。

> **纯 CPU 机器注意**：Cloudflare 对约 100 秒内没有任何数据返回的请求会断开（524 错误）。CPU 推理较慢，请让客户端使用流式输出（`"stream": true`），流式时第一个字一出来连接就保持活跃。

## IP 访问控制

- **全局规则**（「IP 访问控制」页）：允许/拒绝某个 IP 或 CIDR，可只作用于公网入口或局域网入口。拒绝优先；某入口只要有一条“允许”，该入口就进入白名单模式。
- **密钥级白名单**（编辑密钥时设置）：比如“这个密钥只能从公司出口 IP 使用”。
- **局域网免密钥**：列出的内网地址从局域网入口访问可以不带密钥（只能对话和向量），方便内网的 Open WebUI 直连。公网入口永远需要密钥。
- 公网请求的真实 IP 取自 Cloudflare 的 `CF-Connecting-IP`。
- 页面上有“规则测试”，输入 IP 和密钥即可看到会不会被放行。
- 规则配错导致自己无法调用：`sudo ollamadeck reset-acl` 清空全局规则。

## 权限说明

| 密钥权限 | 允许的接口 |
|---|---|
| 对话/补全（默认） | `/v1/chat/completions` `/v1/completions` `/api/chat` `/api/generate` |
| 向量（默认） | `/v1/embeddings` `/api/embed` `/api/embeddings` |
| 任何有效密钥 | `/v1/models` `/api/tags` `/api/show` `/api/version` `/api/ps`（列表按密钥可用模型过滤） |
| 模型管理（默认关，仅管理员可授予） | `/api/pull` `/api/create` `/api/delete` `/api/copy` `/api/push` `/api/blobs/*` |

面板用户分两种：**管理员**管理一切；**普通用户**只能看模型、管理自己的密钥、看自己的用量。

## 用量统计

网关从 Ollama 的响应里读取 Token 数（原生接口的 `prompt_eval_count` / `eval_count`，OpenAI 接口的 `usage`；流式 OpenAI 请求会自动加上 `stream_options.include_usage`，并把多出来的统计块过滤掉，客户端无感）。按天、按密钥、按模型汇总；只统计、不做配额。请求日志只记录元数据，不保存提示词和回复内容。

## 常见问题

**终端里 `ollama pull` 的模型，面板看不到 / 调用不了？**
多半是之前在终端里自己运行过 `ollama serve`，那时下载的模型存在你自己的 `~/.ollama/models`，而后台服务（systemd）用的是 `/usr/share/ollama/.ollama/models`。到「Ollama 服务 → 找回终端下载的模型」点“扫描服务器”，然后点“导入”即可（同一块磁盘上用硬链接，不占额外空间）。页面也会提示是否有非服务启动的 `ollama serve` 进程在占用端口。

**拉取模型提示需要登录？**
名称带 `-cloud` 的云端模型和私有模型需要把服务器关联到 ollama.com 账号。到「Ollama 服务 → ollama.com 账号」点“登录 ollama.com”，在打开的页面里确认 Connect 即可。

**纯 CPU 回复很慢？**
选 4B 以下的模型；推理模型（qwen3、deepseek-r1）在“试一试”里把“思考”设为关，速度会快很多；「Ollama 服务」里把“单模型并发数”和“同时加载模型数”设为 1。

## 清空数据

「用量与日志」页可以分别清空请求日志、Token 用量统计和操作审计日志；模型页的后台任务可以“清除已完成”。

## 常用命令

```bash
sudo systemctl status ollamadeck        # 面板状态
sudo journalctl -u ollamadeck -f        # 面板日志
sudo journalctl -u ollama -f            # Ollama 日志
sudo ollamadeck setup-code              # 查看初始化码
sudo ollamadeck reset-password admin 新密码
sudo ollamadeck reset-acl               # 清空全局 IP 规则
```

配置文件：`/etc/ollamadeck/ollamadeck.env`（监听地址等，改完 `sudo systemctl restart ollamadeck`）
数据目录：`/var/lib/ollamadeck`（SQLite 数据库 + 主密钥，备份复制整个目录）
Ollama 覆盖配置：`/etc/systemd/system/ollama.service.d/ollamadeck.conf`（由面板生成）

## 安全设计要点

- 面板进程以普通用户 `ollamadeck` 运行；需要 root 的操作（装 Ollama、改 Ollama 环境变量、重启服务、读日志）通过 `sudo ollamadeck helper <固定动作>` 完成，sudoers 只放行这一个程序，参数严格校验。
- 密码 argon2id；API 密钥只存 SHA-256 哈希；Cloudflare Token 用本机主密钥 AES-256-GCM 加密。
- 会话 Cookie 为 HttpOnly + SameSite=Strict，写操作需要自定义请求头防 CSRF；登录失败 5 次后按 IP 临时封禁。
- 首次初始化需要安装时生成的一次性初始化码，防止被人抢先注册管理员。
- 面板会检查 11434 是否意外监听在非本机地址并告警。
- **面板端口不要直接暴露到公网。** 如需外网管理，可在绑定域名时填“面板子域名”，并在 Cloudflare Zero Trust 里给它加 Access 登录保护。

## 已知限制（v0.1）

- 只支持单机；Docker 部署、多版本 Ollama 并存、面板自升级、2FA、按 Token 配额都还没有。
- 不帮你安装显卡驱动，只检测和提示。
- GGUF 浏览器上传不支持断点续传；经 Cloudflare 访问面板时单次上传上限 100 MB，大文件请在局域网上传或用“服务器路径”导入。分卷 GGUF 需先合并。
- 面板“安装 Ollama”使用官方在线脚本；国内镜像尚未内置，可在「设置」里配置代理。

## 从源码构建

需要 Go 1.26+（旧版 Go 会自动下载新工具链）和 Node 18+：

```bash
./scripts/build.sh      # 产物：dist/ollamadeck-<版本>-linux.tar.gz（含 amd64 和 arm64）
```

开发时：`cd web && npm run dev`（Vite 会把 `/panel/api` 代理到 127.0.0.1:9090），后端 `OLLAMADECK_DATA=./data go run . serve`。
