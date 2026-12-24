// What the settings search in the admin sidebar can find. Admin pages are Chinese only, so labels are too.
// When you add a setting to a page, add its label here. `label` must be the start of the text shown on the
// page (heading, field label, checkbox or button), because the jump looks for that text and highlights it.
// For things inside a dialog, set `find` to the button or heading on the page that leads to it.
export type SettingItem = { page: string; tab?: string; tabLabel?: string; label: string; words: string; find: string }
type Row = [label: string, words?: string, find?: string]

const group = (page: string, tab: string | undefined, tabLabel: string | undefined, rows: Row[]): SettingItem[] =>
  rows.map(([label, words, find]) => ({ page, tab, tabLabel, label, words: words || '', find: find || label }))

export const SETTINGS: SettingItem[] = [
  ...group('commercial', 'settings', '基本设置', [
    ['开放注册', '用户端 客户 sign up signup register'],
    ['允许邮箱注册', 'email signup'],
    ['对外地址', '域名 网址 回调 public url domain'],
    ['禁止的国家', '地区 屏蔽 制裁 country block geo'],
    ['条款版本', '同意 terms version'],
    ['新用户测试额度', '试用 赠送 免费 token trial credit'],
    ['只向普通用户开放可商用模型', '许可 commercial license'],
    ['月结默认单价', '企业 后付费 价格 postpaid price b2b'],
  ]),
  ...group('commercial', 'currency', '货币与汇率', [
    ['基础货币', '定价 美元 日元 欧元 人民币 usd jpy eur cny base currency'],
    ['汇率', '换算 自动更新 exchange rate fx'],
  ]),
  ...group('commercial', 'login', '登录方式', [
    ['第三方登录', 'oauth sso social login 回调地址 callback'],
    ['Google', '谷歌 第三方登录 oauth login client id secret'],
    ['GitHub', '第三方登录 oauth login client id secret'],
    ['LINE', '第三方登录 oauth login channel id secret'],
  ]),
  ...group('commercial', 'pay', 'Stripe 与邮件', [
    ['Stripe 在线支付', '信用卡 收款 webhook secret key payment card'],
    ['收款货币', 'stripe 美元 日元 换算 currency'],
    ['自动购买', '自动续费 自动充值 自动扣款 auto buy renew'],
    ['邮件（SMTP）', '邮箱 发件人 服务器 端口 验证邮件 找回密码 mail email'],
  ]),
  ...group('commercial', 'channels', '支付渠道', [
    ['支付渠道', '支付文件 上传 汇率 payment channel file'],
    ['示例支付文件', '支付宝 微信 银行转账 epay komoju nowpayments usdt'],
  ]),
  ...group('commercial', 'b2b', '企业审核', [['企业审核', '月结 公司 上限 b2b company']]),
  ...group('commercial', 'orders', '订单', [['订单', '付款 退款 标记已付款 order']]),
  ...group('commercial', 'statements', '月结账单', [['月结账单', '发票 开票 收款 invoice statement']]),
  ...group('commercial', 'licenses', '商用模型', [['商用模型', '许可证 登记 license']]),
  ...group('commercial', 'customers', '客户', [['客户', '注册用户 customer']]),
  ...group('commercial', 'legal', '法律文本', [['法律文本', '服务条款 隐私政策 特定商取引法 terms privacy legal']]),

  ...group('settings', undefined, undefined, [
    ['安装 Ollama 时使用的 HTTP 代理', 'proxy'],
    ['Hugging Face 镜像地址', 'hf mirror'],
    ['允许没有 IP 白名单的 API 密钥', 'whitelist key'],
    ['外网入口最大并发请求数', 'concurrency 限流'],
    ['Cloudflare 超时保护', '心跳 524 heartbeat timeout'],
    ['允许在「设备」里打开网页终端', 'terminal ssh'],
    ['异步任务最长运行时间', 'async timeout'],
    ['请求日志保留天数', 'log retention'],
    ['品牌外观', '名称 图标 logo brand'],
    ['广告语', '品牌 登录页 slogan'],
    ['登录页底部文字', '品牌 公告 notice'],
    ['Telegram 机器人', 'bot token 预警 通知'],
    ['允许用户使用公用机器人', 'telegram bot 客户 shared bot'],
    ['允许用户绑定自己的 Telegram 机器人', 'bot 群 客户 own bot'],
    ['数据库备份', 'cloudflare r2 bucket endpoint access key 恢复 backup restore'],
    ['备份加密密码', 'backup password'],
    ['自动备份间隔', 'backup'],
    ['保留份数', '备份 backup'],
    ['监听地址', '端口 网关 数据目录 port listen'],
    ['应急命令', '重置密码 忘记密码 日志 reset password'],
  ]),

  ...group('ollama', undefined, undefined, [
    ['安装 / 升级', '版本 更新 install update version'],
    ['ollama.com 账号', '登录 云模型 account'],
    ['找回终端下载的模型', '扫描 模型不见了'],
    ['运行参数', '环境变量 env'],
    ['模型常驻时长', '卸载 内存 OLLAMA_KEEP_ALIVE'],
    ['单模型并发数', 'OLLAMA_NUM_PARALLEL'],
    ['同时加载模型数', 'OLLAMA_MAX_LOADED_MODELS'],
    ['排队上限', '503 OLLAMA_MAX_QUEUE'],
    ['默认上下文长度', 'context OLLAMA_CONTEXT_LENGTH'],
    ['Flash Attention', '显存 OLLAMA_FLASH_ATTENTION'],
    ['KV 缓存类型', '显存 OLLAMA_KV_CACHE_TYPE'],
    ['模型存放目录', '路径 磁盘 OLLAMA_MODELS'],
    ['禁用云模型', 'OLLAMA_NO_CLOUD'],
    ['拉取模型用的代理', 'proxy HTTPS_PROXY'],
    ['使用哪些 GPU', '显卡 CUDA_VISIBLE_DEVICES'],
    ['服务日志', 'log'],
  ]),

  ...group('tunnel', undefined, undefined, [
    ['临时地址', 'trycloudflare quick tunnel'],
    ['固定域名', '绑定 cloudflare tunnel api token 隧道 domain'],
    ['后台域名', '面板域名 子域名 panel admin domain', '固定域名'],
    ['用户端域名', '客户 子域名 customer domain', '固定域名'],
    ['隧道诊断', '502 连不上 修复 diagnose', '固定域名'],
    ['域名直连', 'ssl https 证书 let\'s encrypt domain'],
    ['HTTPS 端口', '443 证书 port'],
    ['HTTP 端口', '80 port'],
    ['证书通知邮箱', 'ssl acme email'],
    ['后台与用户端分离', '用户端域名 后台域名 split domain'],
    ['用自己的反向代理', '后台域名 用户端域名 nginx caddy proxy host'],
  ]),

  ...group('updates', undefined, undefined, [
    ['检查更新', '一键更新 升级 新版本 update upgrade release'],
    ['每 6 小时自动检查', '更新 自动 update'],
    ['有新版本和更新结果时用 Telegram 通知管理员', '更新 推送 update notify'],
  ]),

  ...group('access', undefined, undefined, [
    ['全局规则', 'ip 白名单 黑名单 允许 拒绝 cidr'],
    ['局域网免密钥', 'lan 内网 open webui'],
    ['规则测试', 'ip'],
  ]),

  ...group('security', 'events', '安全事件', [['安全事件', '告警 alert']]),
  ...group('security', 'inspect', '安全巡检', [
    ['自动巡检间隔', '基线 inspect'],
    ['AI 分析模型', '巡检 入侵分析'],
  ]),
  ...group('security', 'scan', '木马 / 挖矿扫描', [['木马 / 挖矿扫描', '病毒 malware']]),
  ...group('security', 'attacks', '攻击监控', [['攻击监控', 'ssh 爆破 异常访问 attack']]),
  ...group('security', 'models', '模型安全检查', [['模型安全检查', '对外连接']]),
  ...group('security', 'guard', '守护与预警', [
    ['启用守护服务', '预警 guard'],
    ['完整扫描间隔', '守护'],
    ['SSH 失败登录预警阈值', '爆破'],
    ['API 拒绝请求预警阈值', '异常访问'],
    ['磁盘使用率预警', 'disk'],
    ['内存使用率预警', 'memory'],
    ['「注意」级别也推送', '预警 telegram'],
    ['设备离线 / 恢复时推送', '预警 掉线 telegram'],
  ]),

  ...group('devices', 'list', '设备与设备组', [
    ['设备组', '分组 group', '＋ 设备组'],
    ['添加设备', 'ssh 远程 服务器 device', '＋ 添加设备'],
    ['SSH 加固', '密钥登录 改端口 harden', '设备'],
    ['直连入口', 'edge 子域名', '设备'],
  ]),
  ...group('devices', 'vast', 'Vast.ai 租机', [
    ['Vast.ai API Key', '租用 gpu'],
    ['单台价格上限', '租用 预算'],
    ['总预算', '租用'],
  ]),

  ...group('models', 'pull', '拉取模型', [
    ['按名称拉取', '下载 pull download'],
    ['通过链接拉取', 'hugging face gguf 下载'],
  ]),
  ...group('models', 'library', '常用库 / 不适合记录', [['常用模型库', 'library'], ['不适合的模型记录', '标记']]),
  ...group('models', 'create', '自定义模型', [['自定义模型', 'modelfile 系统提示词 system prompt']]),
  ...group('models', 'import', '导入 GGUF', [['导入 GGUF 文件', '上传 量化']]),
  ...group('rank', 'bench', '自动测试', [
    ['测试题', '跑分 问题 bench'],
    ['自动测试间隔', '跑分 bench'],
    ['每题最多输出 tokens', '跑分 bench'],
    ['每题超时', '跑分 bench timeout'],
  ]),
  ...group('routes', undefined, undefined, [['模型调配', '合并 别名 调用名 负载均衡 route alias']]),
  ...group('products', undefined, undefined, [
    ['商品套餐', '价格 额度 有效期 上架 product plan price'],
    ['用户套餐', '开通 续期 grant'],
  ]),
  ...group('users', undefined, undefined, [
    ['添加用户', '新建 账号 密码 角色 管理员 user', '＋ 添加用户'],
    ['用户可用模型', '限制 权限 预设提示词 allowed models', '用户'],
  ]),
]

const norm = (s: string) => s.toLowerCase().replace(/\s+/g, ' ').trim()

/** Every word typed must match somewhere; hits in the label rank above hits in the page name or keywords. */
export function searchSettings(items: SettingItem[], query: string, pageLabel: (page: string) => string): SettingItem[] {
  const q = norm(query)
  if (!q) return []
  const terms = q.split(' ')
  const scored: { it: SettingItem; score: number }[] = []
  for (const it of items) {
    const label = norm(it.label)
    const all = [label, norm(it.words), norm(pageLabel(it.page)), norm(it.tabLabel || '')].join(' ')
    if (!terms.every(x => all.includes(x))) continue
    scored.push({ it, score: label === q ? 0 : label.startsWith(q) ? 1 : terms.every(x => label.includes(x)) ? 2 : 3 })
  }
  return scored.sort((a, b) => a.score - b.score).map(s => s.it)
}
