# OllamaDeck

**一个装在 Linux 服务器上的 Ollama 管理面板 + 带鉴权的 API 网关。**

点几下就能装好 Ollama、拉取和定制模型、给别人发 API 密钥、按 IP 控制谁能访问、统计 Token 用量，并通过 Cloudflare Tunnel 把 API 发布到你自己的域名（如 `https://ai.example.com/v1`），服务器不需要公网 IP，也不用开端口。

**有没有 GPU 都能用**：没有显卡的服务器会自动以纯 CPU 模式运行，模型推荐列表会按本机内存标注“CPU 流畅 / 可用 / 较慢”。

**也能装在 Vast.ai 这类 Docker 容器里**：没有 systemd 时自动进入容器模式，由面板直接管理 Ollama；装完马上给一个 Cloudflare 临时地址（`https://xxx.trycloudflare.com`），不用开放端口就能打开面板，之后再绑定自己的域名。

- 单个二进制，前端打包在程序里；数据库默认 PostgreSQL（安装脚本自动配置），容器里用 SQLite
- 兼容 OpenAI 接口，Open WebUI、LobeChat、Cherry Studio、各类 SDK 填地址和密钥即可用
- Ollama 被锁定只监听本机，所有外部请求都要经过网关的 IP 规则和密钥校验
- 许可证 AGPL-3.0

## v0.10 新功能：模型调配

- **一个 API、一个模型名，多台设备一起回答**：管理员在「模型调配」新建一个调用名（例如 `chat-pro`），选择本机和其他设备上的哪些模型来回答。用户只用一个地址和这个名字，可以把名字和量化版本不同的同类模型合在一起；面板会列出可以合并的模型。
- **四种调配方式**：最快优先、按权重分配、最空闲优先、按顺序主备；每个成员可以设置权重和并发上限。设备连不上或返回 404 / 500 / 502 / 503 时自动换下一台，出错的设备 30 秒内排到最后。已经开始输出的回答中途断开时不会重试。
- **自定义用户看到的模型名**：调用名、显示名和说明都可以改。真实名可以选「只显示自定义名」（老程序仍可用真实名）、「完全隐藏」（不显示、不能调用，返回内容里也换成自定义名）或「都显示」。管理员始终能看到真实名，请求日志里能看到每次实际用了哪台设备的哪个模型。
- 商用模型白名单始终按真实模型检查，改名不会绕过；密钥和用户的可用模型里可以填调用名或真实名。网页对话、Telegram、`model=auto` 和直连入口都支持。
- 不同的向量模型互不兼容，不能放进同一组。
- **用途符号**：文本对话 💬、代码 💻、看图 👁️、生成图片 🎨、视频 🎬、语音 🎧、推理 🧠、向量 🔎 按模型能力和名称自动识别；新建调配时可以改用途，也可以换成自己的符号。
- **对话页匹配多设备模型**：模型列表显示用途符号和参与回答的设备数，可以按用途筛选；选「自动匹配」时，带图片或视频的消息发给能看图的模型，带代码块的优先发给代码模型，其他发给用户排序里的第一个模型。
- **中途断开也计用量**：流式回答中途断开时，按已经输出的内容估算 Token 并扣额度（Ollama 只在回答结束时给出准确数字），日志里会注明是估算；设备自己中途出错的不计。

## v0.9 新功能：商用用户端

在「商用设置」里打开后，客户可以自己注册、登录、购买额度。默认关闭，不影响自用。

- **注册与登录**：邮箱注册（发验证邮件，需在「商用设置 → 支付与邮件」配置 SMTP）、找回密码；Google、GitHub、LINE 一键登录（只申请用户 ID、邮箱、名字）。第三方账号第一次登录自动注册；同一邮箱已有账号时，只有双方都验证过邮箱才自动合并，否则要先用密码登录再到「账户」里绑定，防止账号被抢注劫持。客户也可以用邮箱当用户名登录。
- **国家 / 地区限制**：默认不向中国大陆（CN）以及受全面制裁的 CU、IR、KP、SY 开放。注册、第三方登录、购买、企业申请都会同时检查客户选择的国家和 Cloudflare 识别的访问国家。
- **条款同意**：注册时必须勾选服务条款、隐私政策和可接受使用政策；第三方登录的新客户进入前先选国家并同意条款。条款改版后把版本号加 1，所有客户下次登录要重新同意。服务条款、隐私政策、特定商取引法表示、AUP 在「商用设置 → 法律文本」用 Markdown 编写（日文为正本，可加英中韩译文），公开地址 `/#/legal/terms` 等。
- **购买额度（预付）**：接入 Stripe Checkout，客户在「购买与账单」里买商品，付款成功后由 Webhook 自动开通（重复通知、金额不符都会拒绝）。只有有效期 1–180 天的商品能在线卖，购买后额度的有效期不超过商品天数（不超过 6 个月，避开日本资金结算法的预付式支付手段申报）。卡号只经过 Stripe。也可以在订单里手动“标记已付款”。
- **企业月结（后付费）**：企业客户填写公司名、总部所在国、地址、适格请求书登记号、联系人和用途后提交申请，管理员在「企业审核」里通过、拒绝或暂停，可以设置单价（美元 / 100 万 tokens）和每月上限。通过后按月统计用量，在「月结账单」里标记已开票、已收款，客户能看到自己的账单。
- **只上架可商用模型**：「商用设置 → 商用模型」登记每个模型的许可证，打开“只向普通用户开放可商用模型”后，没登记或不可商用的模型对普通用户的模型列表、对话、API 和 Telegram 全部隐藏（管理员不受限）。可一键导入常见模型的许可作为起点（Llama、Gemma 等带附加条件的默认不上架）。
- **自助注册的客户必须有额度**：邮箱未验证、没同意条款、没有有效额度也没有月结账户时都不能调用模型（不受“没开通套餐禁止调用”开关影响）。可以设置邮箱验证后自动赠送一个试用商品。
- **多语言**：客户能看到的页面（登录注册、我的用量、对话、购买与账单、账户、法律文本、邮件）支持日本語、English、简体中文、繁體中文、한국어，按浏览器语言自动选择，也可以手动切换并保存到账户；日期、数字、金额按所选语言显示，主题跟随系统。
- **账户与数据**：客户可以改显示名、换邮箱（重新验证）、设置密码、绑定 / 解绑第三方登录、下载自己的全部数据（JSON）、删除账号（有未结清月结账单时不能删，订单记录保留）。
- 「商用设置 → 客户」列出所有自助注册的客户、来源、验证状态、国家和条款版本。

## v0.8.1

- 浏览器标签图标跟着「设置 → 品牌外观」里的 Logo 变（没上传 Logo 时用名称首字生成），标签标题也用品牌名称，保存后立即生效。
- 品牌外观新增“登录页底部文字”，显示在登录框下方，例如“暂未开放，敬请期待”，留空不显示。

## v0.8 新功能

- **商品套餐**：管理员在「商品套餐」里新建商品，设置总 Token 额度、每月 Token 额度（每月 1 日重置）、有效期（天）和价格（美元），然后给用户“开通”（重新计算用量）或“续费”（在当前套餐上叠加天数和额度），也可以手动调整到期日、额度或结束套餐，备注里可以记订单号。套餐到期返回 402，额度用完返回 429（`insufficient_quota`），API、网页对话和 Telegram 都会限制；管理员不受限。可以选择“没开通套餐的普通用户禁止调用”。目前是管理员手动开通，还没有在线支付。
- **用户首页**：普通用户的首页改为「我的用量」，只显示当前套餐、到期时间、剩余天数、总额度和本月额度的使用进度、今日 / 本月用量和最近 30 天图表。接入地址和调用示例都放在「API 密钥」页。
- **默认进入对话页**，「对话」放在导航最上面。
- **对话页改版**：回答按 Markdown 显示（标题、列表、表格、代码块），代码块可以一键复制；新的输入框会随内容变高，附件和发送按钮在框内；空白对话给出示例问题；模型的思考参数、系统提示词、视频抽帧等收进“⚙ 设置”。

## v0.7 新功能

- **隧道 502 一键诊断和自动修复**：「外网访问 → 一键诊断 502」逐项检查 cloudflared 是否在运行并连上 Cloudflare、本机网关和面板端口是否在监听、隧道入口规则指向的端口和本机是否一致（自动模式读 Cloudflare API，手动模式读 cloudflared 日志）、日志里的“Unable to reach the origin service”，最后从公网请求一次。自动模式下端口不一致时一键改回；手动模式下可以让面板额外监听入口规则里的端口（只监听 127.0.0.1）。每次启动时自动模式会自动校正入口规则。
- **域名直连 + SSL 证书**：把域名的 A 记录解析到本机公网 IP，在「外网访问 → 域名直连」添加，按域名分到 API 网关或面板，OllamaDeck 自己在 443 端口提供 HTTPS。证书三选一：**Let's Encrypt 免费自动申请和续期**、**Cloudflare 源站证书**（免费 15 年，给开了橙色云的域名用，可用隧道里保存的 Token 一键申请）、上传自己的证书。添加前可以检查 DNS 是否指向本机。不经过 Cloudflare 时没有 100 秒限制。
- **设备网页终端**：「设备」里每台设备都有“终端”按钮，打开 root 终端（本机或 SSH 远程机）。每次打开都要谷歌验证器验证，会话输出全程录像保存 90 天，打开和关闭都写入审计日志；30 分钟无操作自动断开；可在「设置」里关闭。
- **安全巡检（入侵分析）**：「安全中心 → 安全巡检」第一次运行时记录基线，之后每天自动对比：新增账号、UID 为 0 的账号、新增 SSH 公钥、SUID 程序、监听端口、定时任务（含 `curl | sh` 之类的可疑命令）、系统服务、`/etc/ld.so.preload`、系统程序是否被替换（dpkg/rpm 校验）、关键文件指纹（passwd、shadow、sudoers、sshd_config、OllamaDeck 程序和配置）、SSH 密码登录设置、新的 SSH 登录来源 IP。可选用本机模型写一段 AI 入侵分析，有问题时推送 Telegram。
- **防篡改**：审计日志改成哈希链，任何一条被改或被删都会在巡检页提示；关键程序和配置的指纹变化会被巡检报告。
- **R2 自动备份**：「设置 → 数据库备份」填 Cloudflare R2（或任何 S3 兼容存储）的地址和密钥，按间隔自动备份，保留指定份数。备份包含所有数据和主密钥，用你设的密码加密（AES-256-GCM）后才上传；恢复时先自动备份当前数据，可以跨 SQLite / PostgreSQL 恢复。也可以不用 R2，直接下载加密备份。
- **SSH 升级为密钥登录**：「设备 → SSH 加固」生成新的 ed25519 密钥，先下载私钥；面板把公钥加到服务器，新旧端口同时监听，3 分钟内不确认就自动还原；面板用新密钥登录新端口成功后，才关闭密码登录、root 只允许密钥、关闭旧端口，并把设备连接切换到新密钥。会自动放行 ufw / firewalld，Ubuntu 24.04 的 ssh.socket 也能处理。
- **品牌外观**：「设置 → 品牌外观」可以改名称、上传 Logo、设置登录页广告语；登录页不再显示版本号和重置密码命令（公开接口也不再返回版本号）。

## v0.6 新功能

- **标记不适合的模型**：在「模型 → 已安装」给某台设备上的模型标记“不适合”，写上原因（内存不足、太慢、经常崩溃、输出质量差、不兼容等）和备注。**删除模型后记录仍保留**；以后在这台设备上拉取它会先提醒，自动测试默认跳过它。自动测试中某个模型的所有题目都因内存不足 / 崩溃 / 不兼容 / 超时失败时，会自动标记。
- **常用模型库**：把常用模型名存起来（可以从已安装列表点 ☆ 加入），勾选模型和设备一次安装到多台机器；已安装的自动跳过，标记过不适合的先提醒。
- **面板的外网访问**：除了 API 域名，面板也可以绑定域名，和 API 共用同一条隧道：自动模式可以选账号里的其它域名、一键填常用子域名（panel / admin / console…）；手动隧道模式给出在 Cloudflare 后台添加 Public Hostname 的步骤并可测试。临时地址（trycloudflare）也能分别给面板和 API 开。
- **Telegram 群组**：把机器人拉进群，在群里发送 `/bind@机器人 绑定码` 即可绑定群。群成员 @机器人 或回复机器人的消息来提问（也可以设成回复所有消息），可以限制为只有绑定者本人能用；群里不会带上绑定者的个人画像和记忆；用量计入绑定的面板用户。
- **网页对话计入 Token 统计**：「对话」页（包括向量测试）和 Telegram 的调用都会记录到请求日志和用量统计，按用户、按来源（API / 网页对话 / Telegram）统计；普通用户能看到自己的全部用量。
- **Cloudflare 拦截识别**（v0.5.1）：外网测试识别 Cloudflare WAF / Bot Fight Mode 的拦截页，给出处理办法，可一键添加 WAF 跳过规则。

## v0.5 新功能

- **文件管理**：在面板里浏览任意设备（本机或 SSH 远程机）的硬盘，统计每个文件夹占用、按大小排序找大文件，预览、下载、上传（32 MB 分片，可经过 Cloudflare）、新建、改名、删除。系统关键目录本身不能删除或改名，删除前要确认，所有写操作记入审计日志。
- **进程与网络**：按 CPU / 内存排序的实时进程列表（每 5 秒刷新），可以结束（SIGTERM）或强制结束（SIGKILL）进程；查看所有 TCP 连接和对外开放的监听端口。
- **安全中心**
  - 木马 / 挖矿扫描：已知挖矿程序和矿池参数、连接矿池端口的进程、反弹 shell、从 /tmp 等临时目录运行的程序、程序文件已删除的进程、长期高 CPU、crontab / rc.local / onstart.sh 里的可疑下载执行、/etc/ld.so.preload 劫持、可疑 systemd 服务、最近被改的 SSH 公钥、对外开放的端口。装了 ClamAV 会提示用它做病毒特征扫描。
  - 攻击监控：SSH 暴力破解（按 IP 统计失败次数）、最近成功登录、API 被拒请求激增、面板登录被反复尝试。
  - 模型安全检查：模型来源（官方库 / 第三方 / Hugging Face）、文件是否齐全、模板和系统提示词里有没有网址和可疑指令、完整 SHA-256 校验（检测篡改/损坏）、Ollama 进程实时对外连接。页面上写明了能查什么、不能查什么（权重里训练进去的“后门行为”目前无法可靠检测）。
  - 守护服务：每分钟检查设备在线、磁盘、内存，按设定间隔对所有在线设备做完整扫描；发现问题记为安全事件（24 小时内同一问题只记一次）并推送 Telegram 预警。
- **Telegram**：管理员在「设置」填机器人 Token；每个用户可以绑定**一个或多个** Telegram 账号，每个账号单独设置名称、默认模型、**默认附加提示词**、是否启用，管理员账号可以开启“接收预警”。在 Telegram 里直接和机器人对话就会用这个用户的权限调用模型（/new、/model、/models、/prompt、/whoami、/status）。
- **模型测试按需选择**：勾选要测的模型再测试，也可以设置自动测试只测哪些模型；每题超时可调。失败的测试显示**失败原因**（超时、内存不足、推理进程崩溃、向量模型不能对话、模板不兼容、连接失败、模型不存在等）和原始错误。
- **拉取更宽容**：可以直接粘贴 `ollama pull xxx`、`ollama run xxx`、ollama.com 的模型网址或 Hugging Face 链接，自动提取模型名；失败时显示原因（名称写错、403/代理拦截、超时、硬盘满等）。新增「命令行拉取」：在设备上执行同样的 `ollama pull` 并显示完整输出，失败的拉取任务可以一键用命令行重试。
- **异步接口（绕开 Cloudflare 100 秒限制）**：在推理接口前加 `/async`，立即返回任务 ID，之后轮询取结果，见下面「Cloudflare 100 秒限制」。

## v0.4 新功能

- **管理端 + 多台设备**：面板可以单独装在一台 VPS 上（`--manager`，本机不装 Ollama），在「设备」页通过 SSH（管理端公钥、密码或私钥）添加任意多台机器，包括 Vast.ai 租用机。远程 Ollama 只监听它自己的 127.0.0.1，管理端经 SSH 隧道访问，**不用在远程机上开端口**。可以远程安装/启停 Ollama、看日志、看 CPU/内存/磁盘/GPU，在「模型」页切换设备拉取和管理模型。
- **设备组**：设备可以分组；每个用户可以选择自己用哪些组、按什么顺序。
- **自动路由与故障切换**：API 请求自动发到有这个模型、实测速度最快且最空闲的设备；设备连不上时自动换下一台。模型名填 `auto` 时按用户自己的模型顺序或“速度 × 权重”自动选模型。
- **自动测试与模型排行**：管理员设置测试题，面板定时在每台设备上跑每个模型，记录回答、tokens/秒、首字延迟和成功率；「模型排行」页所有用户都能看到速度和擅长内容，并自定义自己的模型调用顺序。
- **直连入口（远程机自己的 Cloudflare 隧道）**：在设备卡片上一键给远程机开隧道（临时地址 / 用面板的 CF Token 自动建子域名 / 粘贴自己的隧道 Token）。远程机上运行一个精简网关，用户、密钥、IP 白名单由管理端自动同步过去，请求日志定期拉回统计；**API 流量直接到远程机，不经过管理端**，也分摊了单条隧道的并发和流量限制。只有设备组包含这台设备的用户才能用这个入口。用户在「API 密钥」页能看到自己可用的全部接入地址。
- **Cloudflare 限制处理**：单个请求 100 秒内无返回会被 Cloudflare 断开（524），网关对非流式请求提前返回并发送空白心跳、对 /v1 流式请求发送 SSE 心跳；临时隧道超过 200 并发会被拒，网关在 180 时先返回 429；请求体上限 100 MB，面板上传 GGUF 改成 32 MB 分片。
- **Vast.ai 自动租机**：填 Vast API Key、单台价格上限、总预算、地区、GPU 型号、显存、磁盘等条件，搜索符合条件的机器，管理员确认后自动租用 → 添加面板 SSH 公钥 → 开机 → 加入设备 → 安装 Ollama → 拉取模型（可选开直连入口）。支持停机、开机、销毁，超预算不允许再租。
- **对话**（原“试一试”）：对话保存在服务器上、按账号隔离，换浏览器也能看到；每个用户有自己的**画像和记忆**，只带给自己的对话，不会混到别人那里；显示回答的设备和速度。**向量模型**（bge-m3、mxbai-embed-large 等）在模型列表里标出“向量（不能对话）”，对话页有“向量测试”。
- **API 密钥安全**：创建密钥必须绑定并验证**谷歌验证器**（Google Authenticator 等 TOTP 应用），并填写 IP 白名单（可多个 IP/网段）；之后查看、编辑密钥也要验证；网关**只接受白名单内 IP 的请求**。
- **Hugging Face 链接拉取**：粘贴 huggingface.co 仓库或 .gguf 文件链接即可安装，可设置 HF 镜像。
- **日间 / 夜间模式**：侧边栏底部切换（跟随系统 / 日间 / 夜间）。

## 快速安装

Ubuntu 22.04+ / Debian 12+，amd64 或 arm64，需要 root：

```bash
curl -fsSL https://raw.githubusercontent.com/OllamaDeckPanel/ollama-deck-panel/main/scripts/install.sh | sudo bash
```

脚本会自动下载最新版本，安装 Ollama（官方脚本）和 cloudflared，注册 systemd 服务，并开一个 Cloudflare 临时地址。结束时打印面板地址（局域网地址 + `https://xxx.trycloudflare.com` 临时地址）和**初始化码**，打开任意一个，用初始化码创建管理员即可。不想要临时地址加 `--no-quick-tunnel`，之后也可以在「外网访问」页随时开关。

常用参数：

- `--manager`：只装管理端（单独的 VPS），本机不装 Ollama，模型都跑在「设备」页添加的远程机上。
- 数据库：systemd 主机默认自动安装 PostgreSQL 并创建数据库（只监听本机，随机密码写入 `/etc/ollamadeck/ollamadeck.env`）；从旧版本升级时会自动把 SQLite 数据迁移过去。`--postgres postgres://用户:密码@主机/库` 使用已有数据库，`--sqlite` 继续用 SQLite。

### 在 Vast.ai（或其他没有 systemd 的容器）上安装

在实例的终端里（Vast 默认就是 root）执行同一条命令，不需要 `sudo`：

```bash
curl -fsSL https://raw.githubusercontent.com/OllamaDeckPanel/ollama-deck-panel/main/scripts/install.sh | bash
```

- 自动识别为容器模式：面板以 root 运行，Ollama 由面板直接启动（`ollama serve`，只听 127.0.0.1），GPU 实例会自动用上显卡。
- 装完会打印 `https://xxx.trycloudflare.com/?code=初始化码`，直接在浏览器打开即可，不需要在 Vast 模板里映射端口。
- 实例重启后自动启动：如果有 `/root/onstart.sh`（Vast 会在每次启动时执行），脚本会把 `/usr/local/bin/ollamadeck-start` 加进去；没有的话在模板的 On-start Script 里加这一行。
- 临时地址每次重启都会变。长期使用请到「外网访问」绑定自己的域名，并填写“面板子域名”（例如 `panel.example.com`），之后就可以关掉临时地址。
- 日志：`tail -f /var/log/ollamadeck.log`；模型默认存在 `/root/.ollama/models`，可在「Ollama 服务」里改成持久化磁盘（如 `/workspace/ollama-models`）。

带参数安装（例如面板只听本机、关闭局域网入口）：

```bash
curl -fsSL https://raw.githubusercontent.com/OllamaDeckPanel/ollama-deck-panel/main/scripts/install.sh | sudo bash -s -- --bind 127.0.0.1 --no-lan
```

升级：重新执行同一条命令即可，数据和配置都会保留。指定版本：加 `--version v0.1.0`。

版本线：发布分为两条线。`main` 是自用版（标签 `vX.Y.Z`，默认）；`commercial` 是商用版（标签 `vX.Y.Z-commercial`，以 pre-release 发布）。安装时会把版本线记在 `/etc/ollamadeck/ollamadeck.env` 的 `OLLAMADECK_CHANNEL`，以后重新执行同一条命令只会更新到同一条线的最新版，不会互相覆盖。首次安装商用版、或要换线时，加 `--channel commercial`（或 `--channel main`）。没有这条记录的旧机器，按当前程序的版本号判断：带 `-commercial` 的算商用版，其余算自用版。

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
| `--channel main` / `--channel commercial` | 选择版本线（默认沿用这台机器原来的线，新装为 main） |
| `--version v0.1.0` | 安装指定版本（默认该版本线的最新版；`v0.9.0-commercial` 这种会自动归到商用版本线） |
| `--no-quick-tunnel` | 安装后不自动开 Cloudflare 临时地址 |
| `--container` | 强制使用容器模式（没有 systemd 时会自动启用） |
| `--uninstall [--purge]` | 卸载（`--purge` 同时删除数据；Ollama 和模型不动） |

## 功能一览

| 模块 | 功能 |
|---|---|
| Ollama | 一键安装/升级（可选版本）、启停、查看日志、可视化配置运行参数（常驻时长、并发、上下文、模型目录、代理等） |
| 模型 | 已装列表、拉取（带进度）、推荐目录（按内存/CPU 标注）、详情、复制、删除、预加载/卸载 |
| 自定义模型 | 表单或 Modelfile 创建派生模型；上传或从服务器路径导入 GGUF，可选重新量化 |
| API 密钥 | 创建/吊销/过期时间；限制可用模型、每分钟请求数、并发；密钥级 IP 白名单；**附加提示词**（自动加到每次调用的系统提示词后面）；模型管理权限默认关闭 |
| IP 访问控制 | 全局允许/拒绝规则（IPv4/IPv6/CIDR），公网与局域网入口分开设置；局域网免密钥；规则测试 |
| 外网访问 | 临时地址（trycloudflare，面板/API 各一个开关）；Cloudflare Tunnel：粘贴 API Token 自动建隧道 + DNS，可随时添加/更换面板域名；或手动粘贴隧道 Token；连通测试；解除绑定自动清理 |
| 资源监控 | CPU、内存、磁盘空间、磁盘读写、网络、NVIDIA GPU（利用率/显存/温度）的实时图表，保留最近 30 分钟；容器里按容器的资源限额计算 |
| 用量与日志 | Token 用量按天/密钥/模型统计；请求日志（不存内容）；管理操作审计 |
| 用户 | 管理员与普通用户；可为每个用户限定可用模型、设置**预设提示词**（作用于他在面板里的对话和他的所有密钥）；普通用户登录后可直接在「试一试」里对话 |
| 试一试 | 面板内流式对话，可随时停止；显示思考过程、首字延迟和 tokens/秒；离开页面对话不丢；**可发送图片和视频**（视觉模型，视频在浏览器里抽帧）；显示模型能力 |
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

- Ubuntu 22.04+ 或 Debian 12+，amd64 或 arm64；有 systemd 的服务器，或 Vast.ai 等没有 systemd 的 Docker 容器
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

## 图片和视频

「试一试」可以上传、粘贴或拖入图片和视频，交给**视觉模型**（例如 `qwen2.5vl`、`gemma3`、`llava`、`minicpm-v`，模型页拉取后能力里会显示“看图”）。

- 图片会在浏览器里压缩到 1280px 以内再发送。
- Ollama 不能直接读视频，面板会在浏览器里按时间均匀截取 4–12 帧，连同时间点一起作为图片发给模型。
- **输出目前只能是文字**（描述、问答、OCR、总结等）。Ollama 在 Linux 上还不支持生成图片或视频（它的文生图目前只是 macOS 上的实验功能，Linux 版会返回 “image generation models are not currently supported”）。
- 通过 API 调用时，OpenAI 格式的 `image_url`（base64）和 Ollama 原生的 `images` 字段都可以直接用。

## 预设提示词

- **用户预设提示词**（「用户」页 → 模型与提示词）：这个用户在面板里的对话、以及他所有 API 密钥的调用，都会自动把这段内容附加到系统提示词后面。
- **密钥附加提示词**（创建/编辑密钥时填写）：只对这个密钥生效，排在用户预设之后。
- 生效接口：`/v1/chat/completions`、`/api/chat`（附加到第一条 system 消息后，没有就新加一条）、`/api/generate`（附加到 `system` 字段）。向量接口不受影响。
- 注意：请求里带了 system 消息时，模型 Modelfile 里自带的 SYSTEM 会被覆盖，这是 Ollama 本身的行为。

## 绑定 Cloudflare 域名

前提：域名已经托管在 Cloudflare。还没有域名时，可以先用「外网访问」页的**临时地址**（trycloudflare，不需要账号，但每次重启会变、有并发限制，不适合生产）。

**自动配置（推荐）**：在 Cloudflare 创建一个 API Token，权限为 `Account · Cloudflare Tunnel · Edit` 和 `Zone · DNS · Edit`（Zone 范围可只选这个域名）。在面板「外网访问」粘贴 Token → 选域名 → 填子域名（如 `ai`）→ 创建。面板会自动建隧道、写入口规则和 DNS、启动 cloudflared。完成后点“测试公网连通”，看到 401 提示即表示整条链路已通（未带密钥被网关拒绝，说明请求确实到了网关）。

**手动模式**：自己在 Cloudflare Zero Trust 里建隧道，Public Hostname 的服务填 `http://127.0.0.1:8080`，把隧道 Token 粘贴到面板即可。

**面板域名**：创建时填“面板子域名”，或者绑定以后在「外网访问」里随时添加/更换，面板就能通过 `https://panel.example.com` 长期访问。强烈建议在 Cloudflare Zero Trust → Access 里给它加一层登录保护。绑好之后可以把临时地址关掉。

解除绑定时，自动模式会把 Cloudflare 上的隧道和 DNS 记录一起删掉。

> **纯 CPU 机器注意**：Cloudflare 对约 100 秒内没有任何数据返回的请求会断开（524 错误）。CPU 推理较慢，请让客户端使用流式输出（`"stream": true`），流式时第一个字一出来连接就保持活跃。

### 测试返回 403 “Sorry, you have been blocked”

这是 Cloudflare 自己的安全功能（Bot Fight Mode、WAF 规则、浏览器完整性检查、Under Attack 模式）把请求拦在了 Cloudflare 边缘，请求没有到达面板。API 调用方都是程序，正好是机器人防护拦截的对象，所以 API 子域名需要例外：

1. 安全性 → 机器人：关闭 **Bot Fight Mode**（免费版不能按子域名例外，只能关闭）。
2. 安全性 → WAF → 自定义规则：新建规则，条件“主机名 等于 你的 API 域名”，操作 **跳过**，勾选所有剩余自定义规则、速率限制、托管规则、Super Bot Fight Mode，以及浏览器完整性检查、安全级别、User Agent 阻止、区域锁定，并把它放到第一位。
3. 关闭 “I'm Under Attack” 模式（如果开了）。

用“API 自动创建”方式绑定的，可以在「外网访问」测试失败后点 **自动添加跳过规则**（Token 需要额外的 `Zone · WAF · Edit` 和 `Zone · Bot Management · Edit` 权限）。面板测试结果里会给出 Ray ID，可在 Cloudflare 后台 安全性 → 事件 里查到是哪条规则拦的。

## Cloudflare 100 秒限制

经过 Cloudflare（隧道或代理）的请求，如果源站 100 秒内一个字节都没返回，Cloudflare 会断开并返回 524。在 CPU 机器上跑大模型、长文本时很容易超过。OllamaDeck 提供这几种办法，按推荐顺序：

1. **流式输出**（`"stream": true`）：边生成边返回，只要模型在出字就不会超时。对话类应用首选。
2. **异步接口**（v0.5）：任何推理/向量接口前加 `/async`，立即返回 202 和任务 ID，再用同一个密钥取结果。没有长连接，完全不受 100 秒限制，也不占用临时隧道的并发名额。
   ```bash
   # 提交
   curl -s https://你的域名/async/v1/chat/completions -H "Authorization: Bearer $KEY" \
     -H "Content-Type: application/json" -d '{"model":"qwen2.5:7b","messages":[{"role":"user","content":"..."}]}'
   # => {"id":"job_xxx","status":"queued","poll_url":"/async/jobs/job_xxx"}
   # 取结果：wait=秒数 会等任务完成再返回（最多 90 秒），没完成就再请求一次
   curl -s "https://你的域名/async/jobs/job_xxx?wait=60" -H "Authorization: Bearer $KEY"
   # => {"status":"done","http_status":200,"result":{...原接口的返回...}}
   # 取消：DELETE /async/jobs/job_xxx    列出自己的任务：GET /async/jobs
   ```
   任务走和普通请求完全一样的检查（IP 白名单、密钥权限、模型权限、限速、路由、日志），流式参数会被关掉。结果在内存里保留 1 小时，面板重启会丢失；最长运行时间在「设置」里调（默认 30 分钟）；每个密钥最多 20 个未完成任务。
3. **心跳**（v0.4 起默认开启）：非流式请求 25 秒还没结果时，网关先返回 200 并定时发送空白字符（JSON 允许前导空白），/v1 流式请求发送 SSE 注释。缺点是之后出错时 HTTP 状态码仍为 200，错误在 JSON 里。可在「设置」关闭。
4. **不经过 Cloudflare**：用设备的直连入口（远程机自己的隧道，只是分摊并发，同样有 100 秒限制）、局域网地址 `http://服务器IP:8081`，或者 Tailscale / WireGuard 等组网后直接访问网关。
5. **Cloudflare 企业版**可以调大 Proxy Read Timeout（免费/Pro/Business 版不能改）。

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

面板用户分两种：**管理员**管理一切；**普通用户**可以在「试一试」里和模型对话、管理自己的密钥、看自己的用量（可用模型和预设提示词由管理员设置）。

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
sudo ollamadeck reset-totp 用户名        # 手机丢失：解除谷歌验证器绑定
sudo ollamadeck migrate-to-postgres 'postgres://…'   # 手动把 SQLite 数据迁到 PostgreSQL
```

容器模式（Vast.ai 等）没有 systemctl：日志 `tail -f /var/log/ollamadeck.log`，重启面板 `pkill -f '/usr/local/bin/ollamadeck serve'; sleep 1; /usr/local/bin/ollamadeck-start`，Ollama 的启停和日志都在面板「Ollama 服务」页。

配置文件：`/etc/ollamadeck/ollamadeck.env`（监听地址等，改完 `sudo systemctl restart ollamadeck`）
数据目录：`/var/lib/ollamadeck`（主密钥、SSH 管理密钥；用 SQLite 时还有数据库）。用 PostgreSQL 时备份数据库用 `sudo -u postgres pg_dump ollamadeck > backup.sql`，**主密钥 `master.key` 也要一起备份**，否则密钥副本、SSH 密码等加密数据无法解密。
Ollama 覆盖配置：`/etc/systemd/system/ollama.service.d/ollamadeck.conf`（由面板生成）

## 安全设计要点

- 面板进程以普通用户 `ollamadeck` 运行；需要 root 的操作（装 Ollama、改 Ollama 环境变量、重启服务、读日志）通过 `sudo ollamadeck helper <固定动作>` 完成，sudoers 只放行这一个程序，参数严格校验。
- 密码 argon2id；API 密钥只存 SHA-256 哈希；Cloudflare Token 用本机主密钥 AES-256-GCM 加密。
- 会话 Cookie 为 HttpOnly + SameSite=Strict，写操作需要自定义请求头防 CSRF；登录失败 5 次后按 IP 临时封禁。
- 首次初始化需要安装时生成的一次性初始化码，防止被人抢先注册管理员。
- 面板会检查 11434 是否意外监听在非本机地址并告警。
- **面板端口不要直接暴露到公网。** 如需外网管理，可在绑定域名时填“面板子域名”，并在 Cloudflare Zero Trust 里给它加 Access 登录保护。

## 已知限制（v0.8）

- 套餐由管理员手动开通，没有在线支付；用量按天统计，额度检查有约 30 秒缓存，用完的那一刻正在进行的请求不会被中断，所以实际用量可能略超额度。

- 域名直连的 Let's Encrypt 需要公网能访问本机 80 或 443 端口；面板以 ollamadeck 用户运行时需要重新运行 install.sh（给服务加 CAP_NET_BIND_SERVICE）才能监听 443，或在页面里改用 8443 等端口。
- 安全巡检的基线对比只能发现“变化”，入侵发生在第一次巡检之前的话要靠其它检查项（UID 0、可疑定时任务、软件包校验等）；软件包校验目前覆盖 dpkg / rpm 系统的核心包。
- 审计日志哈希链能发现单条记录被改或被删；拥有数据库完全权限的人可以重建整条链，所以每次备份都会带上最新的链指纹，巡检推送里也会附上。
- 网页终端经过 Cloudflare 时依赖 WebSocket（Cloudflare 默认开启）。
- SSH 加固在 Vast.ai 实例上不能改端口（端口由平台映射）。

- 多版本 Ollama 并存、面板自升级、按 Token 配额还没有。
- 安全扫描是基于规则的启发式检查，能发现常见的挖矿和入侵手法，不能替代专业的杀毒/EDR；“高危”结果需要人工确认（例如你自己放在 /tmp 运行的程序也会被标出）。
- 无法检测模型权重里训练进去的后门行为；模型检查只能确认文件来源、完整性和模板内容。
- 异步任务保存在内存里，面板重启后丢失；不支持回调（webhook）。
- Telegram 机器人用长轮询，服务器需要能访问 api.telegram.org（可用「设置」里的 HTTP 代理）；Telegram 对话目前只支持文字。
- 直连入口用临时隧道（trycloudflare）时：地址重启会变、不支持 /v1 的 SSE 流式输出、最多 200 并发，正式使用请绑定域名。
- 超过 100 秒的非流式请求开启心跳后，之后再出错时 HTTP 状态码仍是 200，错误信息在 JSON 里。
- Vast.ai 对接按其公开 API 编写，没有在真实账号上做过完整测试；租用会立即开始扣费，请设置好预算。
- 不能生成图片/视频（Ollama 在 Linux 上不支持），只能看图/看视频帧后输出文字。
- 容器模式下面板以 root 运行（容器本身就是隔离边界）。
- 资源监控只在内存里保留最近 30 分钟；GPU 监控只支持 NVIDIA（需要 nvidia-smi）。
- 不帮你安装显卡驱动，只检测和提示。
- GGUF 浏览器上传按 32 MB 分片发送（可经过 Cloudflare），但不支持断点续传。分卷 GGUF 需先合并。
- 面板“安装 Ollama”使用官方在线脚本；国内镜像尚未内置，可在「设置」里配置代理。

## 从源码构建

需要 Go 1.26+（旧版 Go 会自动下载新工具链）和 Node 18+：

```bash
./scripts/build.sh      # 产物：dist/ollamadeck-<版本>-linux.tar.gz（含 amd64 和 arm64）
```

开发时：`cd web && npm run dev`（Vite 会把 `/panel/api` 代理到 127.0.0.1:9090），后端 `OLLAMADECK_DATA=./data go run . serve`。

## 许可与贡献

OllamaDeck 采用 [GNU AGPL-3.0](LICENSE) 许可。提交代码前需要签署[贡献者许可协议（CLA）](CLA.md)，详见 [CONTRIBUTING.md](CONTRIBUTING.md)。
