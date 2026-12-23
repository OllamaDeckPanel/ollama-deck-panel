# 支付文件标准写法（ollamadeck-payment/1）

支付文件是一个 UTF-8 编码的 `.json` 文件，告诉 OllamaDeck 某个支付平台怎样**下单**、怎样**回调和验签**，以及可选的**查单**和**自动扣款**。在「商用设置 → 支付渠道」上传、填参数、启用。

文件只是描述，不能包含程序代码。写不进这个格式的平台（例如要先换取临时令牌、回调内容整体加密的平台）目前不支持。

## 1. 最快的开始方法

1. 在「支付渠道」页下载一个和你的平台最接近的示例：

| 示例 | 适合参考的情况 |
|---|---|
| `epay` | 浏览器提交表单、MD5 签名、GET 回调 |
| `komoju` | 服务器调 JSON 接口、HMAC-SHA256 回调、支持自动扣款 |
| `nowpayments` | JSON 接口、按键名排序后的 JSON 签名 |
| `bank-transfer` | 没有接口，人工确认到账 |

2. 改 `id`、`name`、`hosts`、`params`，再对照平台文档改 `create` 和 `notify`。
3. 用「粘贴内容 → 只检查格式」检查，出错时会指出是哪一项。
4. 安装后填参数，用「预览请求」核对要发出的内容（不会真的发送）。
5. 启用，买一个低价商品试付，在「记录」里确认回调正常。

## 2. 完整示例

一个虚构的平台：服务器下单，HMAC-SHA256 签名回调，带查单。

```json
{
  "format": "ollamadeck-payment/1",
  "id": "example-pay",
  "name": { "zh-CN": "示例支付", "ja": "サンプル決済", "en": "Example Pay" },
  "version": "1.0.0",
  "currency": "JPY",
  "amount_unit": "minor",
  "hosts": ["api.example.com"],
  "params": [
    { "key": "api_key", "label": "API Key", "type": "secret", "required": true },
    { "key": "webhook_secret", "label": "Webhook 密钥", "type": "secret", "required": true }
  ],
  "create": {
    "type": "request",
    "method": "POST",
    "url": "https://api.example.com/v1/payments",
    "headers": { "Authorization": "Bearer {{param.api_key}}" },
    "body_type": "json",
    "body": {
      "amount": { "$number": "{{order.amount_minor}}" },
      "currency": "{{order.currency}}",
      "order_id": "{{order.no}}",
      "title": "{{order.product}}",
      "callback_url": "{{notify_url}}",
      "return_url": "{{return_url}}"
    },
    "result": { "pay_url": "data.checkout_url", "ref": "data.id", "error": "message" }
  },
  "notify": {
    "method": "POST",
    "format": "json",
    "verify": {
      "algorithm": "hmac-sha256",
      "source": "raw",
      "key": "{{param.webhook_secret}}",
      "header": "X-Signature",
      "header_prefix": "sha256="
    },
    "result": {
      "order": "order_id",
      "amount": "amount",
      "currency": "currency",
      "ref": "id",
      "paid": { "path": "status", "in": ["paid"] },
      "failed": { "path": "status", "in": ["failed", "expired"] }
    },
    "reply": { "body": "OK" }
  },
  "query": {
    "method": "GET",
    "url": "https://api.example.com/v1/payments",
    "query": { "order_id": "{{order.no}}" },
    "headers": { "Authorization": "Bearer {{param.api_key}}" },
    "result": {
      "order": "items.0.order_id",
      "amount": "items.0.amount",
      "currency": "items.0.currency",
      "paid": { "path": "items.0.status", "in": ["paid"] }
    }
  }
}
```

## 3. 顶层字段

| 字段 | 必填 | 说明 |
|---|---|---|
| `format` | 是 | 固定写 `ollamadeck-payment/1` |
| `id` | 是 | 2–40 位小写字母、数字、`-`。决定回调地址，上线后不要改 |
| `name` | 是 | 给客户看的名称。写一个字符串，或按语言写 `zh-CN` `zh-TW` `en` `ja` `ko` |
| `description` | | 说明，写法同 `name` |
| `version` | 是 | 你的文件版本，例如 `1.0.0` |
| `homepage` | | 平台官网或文档，`https://` 开头 |
| `currency` | 是 | 收款货币，三位大写代码，例如 `JPY`。也可以写 `{{param.x}}`，引用一个必填的 `select` 参数 |
| `amount_unit` | | 平台**返回**的金额单位：`decimal`（默认，`9.90`）或 `minor`（最小单位，`990`）。日元、韩元没有小数，两种写法一样 |
| `hosts` | 视情况 | 会连接的域名列表。只写域名，不带 `https://`、端口、路径，不支持通配符和 IP |
| `params` | | 需要管理员填写的参数，最多 40 个 |
| `create` | 是 | 下单 |
| `notify` | 是 | 回调（人工确认的渠道不写） |
| `query` | 建议 | 主动查单。回调丢失时靠它补单 |
| `create_save` `charge` | | 自动购买，见第 9 节 |

不认识的字段会直接报错，避免拼错字段名后少了一项检查。要写备注可以用顶层的 `$comment`。

## 4. 参数 `params`

| 字段 | 说明 |
|---|---|
| `key` | 小写字母开头，用小写字母、数字、下划线。用 `{{param.key}}` 引用 |
| `label` / `hint` | 显示名和提示 |
| `type` | 见下表 |
| `required` | 必填。没填完不能启用 |
| `default` | 默认值。`secret` 不允许写默认值 |
| `options` | 只用于 `select`：`[{"value":"a","label":"选项 A"}]` |
| `multiline` | 用于 `secret`：多行输入，填 PEM 私钥时用 |

| `type` | 用途 |
|---|---|
| `text` `textarea` `number` `select` | 普通参数 |
| `secret` | 密钥。加密保存，保存后不再显示，也不能用在客户能看到的地方 |
| `url` | 网关地址，用于每个商户域名不同的平台。填写的域名会自动允许连接 |

不要把真实密钥写进支付文件。密钥只在后台填写，这样文件可以放心分享。

汇率、单笔最低和最高金额、显示名称、排序是每个渠道都有的设置，不用写进文件。商品用管理员选的基础货币定价（默认美元）。渠道的收款货币不同时，下单金额 = 价格 × 汇率，再四舍五入到该货币的最小单位。汇率默认按市场汇率自动更新，也可以在渠道设置里固定。

## 5. 变量

写成 `{{变量名}}`，可以用在 `url` 的路径、`query`、`headers`、`body`、`basic_auth` 和签名里。

| 变量 | 内容 |
|---|---|
| `order.no` | 商户订单号，字母和数字，22 位。**传给平台的订单号用它** |
| `order.id` | 面板里的订单编号（数字），适合给人看 |
| `order.amount` | 收款货币金额，例如 `9.90`，日元为 `1485` |
| `order.amount_minor` | 最小单位金额，例如 `990` |
| `order.amount_usd` | 换算成美元的金额，仅供参考；收款请用 `order.amount` |
| `order.currency` / `order.currency_lower` | `JPY` / `jpy` |
| `order.product` / `order.days` | 商品名 / 有效天数 |
| `user.id` `user.email` `user.locale` `user.country` `user.ip` | 客户信息。只传平台要求的，不要多传 |
| `notify_url` / `return_url` / `cancel_url` | 回调地址 / 付款后返回 / 取消后返回 |
| `now` / `now_ms` / `now_iso` | 当前时间：秒 / 毫秒 / ISO 8601（UTC） |
| `nonce` | 24 位随机字符串，每次请求不同 |
| `param.xxx` | 后台填写的参数 |
| `order.ref` | 平台的订单号，只能用在 `query` |
| `saved.token` | 保存的支付方式，只能用在 `charge` |

JSON 里默认输出字符串。平台要求数字时写成 `{"$number": "{{order.amount_minor}}"}`。

为了防止有人利用特殊字符伪造签名内容，商品名和客户信息里的 `&` 会换成全角 `＆`。

## 6. 下单 `create`

| `type` | 做法 | 需要写 |
|---|---|---|
| `request` | 服务器调用接口，拿到支付地址或二维码 | `url` `body` 等，以及 `result` |
| `redirect` | 客户的浏览器直接打开一个带参数的地址 | `url` `query` |
| `form` | 客户的浏览器用 POST 提交表单 | `url` `body` |
| `manual` | 显示付款说明，管理员确认到账后开通 | `instructions` |

请求字段：

| 字段 | 说明 |
|---|---|
| `method` | `GET` 或 `POST`。只用于服务器请求 |
| `url` | `https://域名/路径`，域名要在 `hosts` 里；或 `{{param.网关参数}}/路径`。不能带 `?` |
| `query` | 地址参数。空值不会发送 |
| `headers` | 请求头 |
| `basic_auth` | `{"username":"{{param.key}}","password":""}` |
| `body_type` | `json` 或 `form` |
| `body` | 请求内容。`form` 不能嵌套，空值不会发送 |
| `sign` | 请求签名，见第 8 节 |

`result`（只用于 `request`）：

| 字段 | 说明 |
|---|---|
| `pay_url` | 支付页面地址所在的路径，内容必须是 `https://` 地址 |
| `qr` | 二维码内容所在的路径。`pay_url` 和 `qr` 至少写一个，都有时优先打开 `pay_url` |
| `ref` | 平台订单号 |
| `ok` | 成功的条件，例如 `{"path":"code","in":["1"]}`。HTTP 状态码 300 以上一律算失败 |
| `error` | 错误信息，只记在后台「记录」里，不给客户看 |

**路径**用点连接，数组用数字下标：`data.0.id`。**`in`** 里都写成字符串，数字 `1` 写 `"1"`，布尔值写 `"true"`。

## 7. 回调 `notify`

回调地址是 `https://你的域名/panel/api/billing/pay/<id>/notify`，在渠道的「设置」里可以复制。

| 字段 | 说明 |
|---|---|
| `method` | `POST`（默认）或 `GET` |
| `format` | `json`、`form`，GET 回调写 `query` |
| `verify` | 验签，**必填**，见第 8 节 |
| `result` | 从回调里取哪些值 |
| `reply` | 处理成功后返回给平台的内容，例如 `{"body":"success"}`。需要 JSON 时加 `"content_type":"application/json"` |

`result` 字段（`query` 和 `charge` 也用同样的写法）：

| 字段 | 必填 | 说明 |
|---|---|---|
| `order` | 回调必填 | 商户订单号，也就是下单时传的 `{{order.no}}` |
| `amount` | 是 | 客户实际支付的订单金额，单位按 `amount_unit` |
| `currency` | 建议 | 货币。平台有这个字段就要写 |
| `paid` | 是 | 支付成功的条件。只写**最终成功**的状态，不要写“处理中”“已授权” |
| `failed` | | 支付失败或过期的条件 |
| `ref` | | 平台订单号 |

处理顺序是固定的：

1. 验签，不通过返回 400。
2. 不满足 `paid` 也不满足 `failed` 时，只应答，不做任何事。
3. 核对订单号、货币和金额，不一致返回 422，不开通。
4. 开通套餐，返回 `reply`。同一订单重复通知只开通一次。

平台收到错误码后一般会重新通知。

## 8. 签名 `sign` 和 `verify`

两者写法相同：`sign` 是给请求签名，`verify` 是检查回调。

| 字段 | 说明 |
|---|---|
| `algorithm` | `hmac-sha256` `hmac-sha512` `hmac-sha1` `rsa-sha256` `md5` `sha1` `sha256` `sha512` |
| `encoding` | `hex`（默认）、`HEX`（大写）、`base64` |
| `source` | 签名原文怎么来，见下表 |
| `key` | HMAC 密钥；`rsa-sha256` 时 `sign` 填私钥参数，`verify` 填平台公钥参数（PEM，或不带头尾的 Base64） |
| `prefix` / `suffix` | 加在原文前后的内容。MD5、SHA 类把密钥写在这里 |
| `exclude` | `sorted` 和 `sorted_json` 时不参与签名的字段。存放签名的字段会自动排除 |
| `keep_empty` | `true` 表示空值也参与签名。默认不参与 |
| `field` 或 `header` | 签名放在哪个字段或请求头，二选一 |
| `header_prefix` | 请求头里签名前面的固定文字，例如 `sha256=` |

| `source` | 签名原文 |
|---|---|
| `raw` | 请求内容的原始字节 |
| `sorted` | 字段按名称 ASCII 顺序排成 `a=1&b=2`，不做 URL 编码 |
| `sorted_json` | 各层字段按名称排序后的紧凑 JSON |
| `template` | 自己拼，写在 `template` 里。`{{field.字段名}}` 取字段的值，回调还可以用 `{{raw_body}}` 和 `{{timestamp}}` |

常见写法：

```json
{ "algorithm": "md5", "source": "sorted", "exclude": ["sign_type"], "suffix": "{{param.key}}", "field": "sign" }
```

```json
{ "algorithm": "md5", "encoding": "HEX", "source": "sorted", "suffix": "&key={{param.key}}", "field": "sign" }
```

```json
{ "algorithm": "sha256", "source": "template", "template": "{{field.mch_id}}|{{field.order_id}}|{{field.amount}}|{{field.status}}|{{param.key}}", "field": "signature" }
```

请求头是 `t=1700000000,v1=abcd…` 这种格式，并且要防止旧回调重放：

```json
{
  "algorithm": "hmac-sha256",
  "source": "template",
  "template": "{{timestamp}}.{{raw_body}}",
  "key": "{{param.webhook_secret}}",
  "header": "X-Signature",
  "parts": { "separator": ",", "signature": "v1", "timestamp": "t" },
  "tolerance_seconds": 300
}
```

会被拒绝的写法：

- 没有 `verify`，或签名里没有用到任何 `secret` 参数（RSA 用公钥参数）。
- 用到的密钥参数不是 `required: true`。
- 回调用 `template` 但没有包含订单号、金额、货币或状态字段。

## 9. 自动购买

客户可以自己开启“到期自动续费”和“额度快用完自动充值”。支付文件要支持它，需要同时写四处：

| 字段 | 作用 |
|---|---|
| `create_save` | 首次购买并保存支付方式的下单请求，写法同 `create` |
| `notify.result.token` | 回调里可重复使用的支付方式编号的路径。`token_label` 可选，是给客户看的名称，例如卡号后四位 |
| `charge` | 用 `{{saved.token}}` 扣款的服务器请求，`result` 写法同 `notify.result` |
| `query` | 必填。扣款超时后靠它确认结果，不会重复扣款 |

`charge` 的返回按下面的规则处理：

- 满足 `paid` 且金额一致：开通。
- 满足 `failed`，或 HTTP 4xx（408、409、429 除外）：扣款失败。6 小时和 24 小时后各重试一次，连续三次失败就暂停并通知客户。
- 其他情况（超时、5xx、处理中）：结果不明，不再扣款，等回调或查单。20 小时仍无结果就暂停，需要人工核对。

重复扣款的保护依赖 `{{order.no}}`，请一定把它作为商户订单号传给平台。

完整写法见 `komoju` 示例。不支持保存支付方式的平台不要写这几项，客户仍然可以手动购买并自动开通。

## 10. 人工确认 `manual`

```json
{
  "format": "ollamadeck-payment/1",
  "id": "my-bank",
  "name": "银行转账",
  "version": "1.0.0",
  "currency": "JPY",
  "params": [
    { "key": "account", "label": "收款账户", "type": "textarea", "required": true }
  ],
  "create": {
    "type": "manual",
    "instructions": "请转账 {{order.amount}} {{order.currency}} 到：\n{{param.account}}\n备注请写订单号 {{order.id}}。"
  }
}
```

收到款后，在「商用设置 → 订单」里点“标记已付款”。

## 11. 安全限制

- 只能用 HTTPS，只能连接 `hosts` 里的域名和 `url` 参数填写的域名。解析到内网或本机地址时拒绝连接，不跟随跳转。
- 上传或替换文件后，渠道都是停用状态。请先核对会连接的域名，再启用。
- 停用渠道后不能再下新订单，但已经付款的订单仍会正常开通。
- 只安装来源可信的支付文件。文件决定你的密钥会发给哪个域名。

## 12. 常见问题

| 现象 | 原因和处理 |
|---|---|
| 启用时提示缺少对外地址 | 在「商用设置 → 基本设置」填 `https://` 开头的对外地址 |
| 付了款没到账，「记录」里没有回调 | 平台后台的回调地址没填或填错；或 Cloudflare 拦截了回调，需要对回调路径放行 |
| 验签失败 | 密钥填错；`exclude`、`encoding`、`suffix` 和平台文档不一致；`source` 用错 |
| 金额不符 | `amount_unit` 写错，或 `amount` 取成了扣除手续费后的金额 |
| 回调方法不对 | 按「记录」里的提示改 `notify.method` 和 `format` |
| 下单失败 | 看「记录」里的错误信息，用「预览请求」对照平台文档 |

## 13. 上线前检查

- [ ] `paid` 只包含最终成功的状态
- [ ] `amount` 和 `currency` 都能从回调里取到
- [ ] 用错误的密钥试过，回调会被拒绝
- [ ] 小额试付成功，额度到账，订单只开通一次
- [ ] 关闭浏览器不返回页面，额度也能到账
- [ ] 文件里没有真实密钥
