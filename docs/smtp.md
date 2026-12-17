# 邮箱与 SMTP 配置

本服务有两处用到邮箱，配置入口不同，不要混用：

| 用途 | 位置 | 用到的参数 |
| --- | --- | --- |
| 发通知邮件给用户 | `/api/admin/channels`，`type: "email"` | `host/port/username/password/from/tls/auth/html_template/cc` |
| 收上游验证码/通知邮件 | `/api/admin/mail-accounts` | `host/port/tls/username/password`（IMAP）；同账号的 `smtp_*` 仅保存，当前不用于发信 |

## 渠道字段

发信渠道不绑定任何服务商，换邮箱只改这几项，代码不用动：

| 界面名称 | `config` 键 | 必填 | 说明 |
| --- | --- | --- | --- |
| SMTP 服务器地址 | `host` | 是 | 如 `smtphz.qiye.163.com`、`smtp.exmail.qq.com` |
| SMTP 端口 | `port` | 是 | 字符串形式，常用 `465`/`587`/`25` |
| SMTP 账户 | `username` | 否 | 完整邮箱地址；留空表示匿名中继 |
| SMTP 访问凭证 | `password` | 否 | 授权码或应用专用密码，AES-GCM 加密落库、接口回显 `********` |
| 发送者邮箱 | `from` | 否 | 留空回落到 `username`；多数服务商要求两者是同一地址 |
| 传输加密 | `tls` | 是 | `ssl`（隐式 TLS）/`starttls`/`none`；留空时按端口推断：465 用 `ssl`，其余 `starttls` |
| 认证方式 | `auth` | 否 | `auto`（默认）/`login`/`plain`，见下节 |
| 邮件 HTML 模板 | `html_template` | 否 | 可用 `.Title/.Content/.TicketID` 等，留空用默认模板 |
| 抄送邮箱（CC） | `cc` | 否 | 收到告警后同步抄送；多个用逗号/分号分隔。**留空默认 `support_e@huawei.com`**；与收件人相同的地址会自动跳过 |

`tls` 用 `none` 只建议本地测试：凭据会明文过网络。

## 认证方式与 AUTH LOGIN

Go 标准库只提供 `AUTH PLAIN`。网易 163/126/yeah、Exchange/Outlook、sendcloud 等一批服务端
只宣告 `AUTH LOGIN`，用 PLAIN 会直接失败。所以 `auth` 有三种取值：

- `auto`（默认）：读取服务端 EHLO 里宣告的机制，只给 `LOGIN` 就切 LOGIN，否则用 PLAIN。
- `login`：强制 `AUTH LOGIN`（界面上对应「强制使用 AUTH LOGIN」勾选）。
- `plain`：强制 `AUTH PLAIN`。

LOGO 的实现按质询关键字匹配用户名/口令两轮，不依赖固定的 `Username:` 文案。

## 收验证码要 IMAP：凭据和 SMTP 是同一份

上游自动登录要从邮箱里取验证码，走的是 **IMAP**（SMTP 只能发信，不能查信）。好消息是凭据不用另外申请：

- 163 / 126 / 网易企业邮的「客户端授权码」**同时**用于 IMAP 和 SMTP，邮箱地址也是同一个。
- 但必须在本服务里**重新录一次明文授权码**：这里的密钥由 `APP_SECRET_KEY` 派生 AES-GCM 加密，其它系统（例如已配好的 new-api）库里存的是它自己的密文，搬不过来。
- 同一个邮箱录一次「邮箱账号」即可（IMAP 收码）；要让通知也从这个邮箱发出去，再在「通知渠道 → email」里按同一套 `host/port/账号/授权码/发件人` 建一条。
- 前置条件：后台已开启 IMAP 协议（网易企业邮默认开启）、没有限制第三方客户端；企业邮「收取范围」默认近 30 天，验证码是新到邮件，不受影响。
- 若 onenet 账号绑定的不是这个邮箱，验证码会发到另一个地址 —— 要么用这个邮箱登录 onenet，要么在邮箱侧加一条转发。
- 验证方式：`POST /api/admin/mail-accounts/:id/test` 返回 `inbox_count`。失败时错误里会带上服务端原文（例如 `IMAP 登录失败：… Unsafe Login. Please contact kefu@188.com`），便于区分「授权码错」和「协议被限制」。

## 网易邮箱参数

密码一栏填**客户端授权码**，不是网页登录密码。

| 邮箱 | IMAP（收信） | SMTP（发信） | 加密 |
| --- | --- | --- | --- |
| 网易企业邮 | `imaphz.qiye.163.com` 993 | `smtphz.qiye.163.com` 465 | SSL |
| 163 个人邮 | `imap.163.com` 993 | `smtp.163.com` 465 | SSL |
| 126 个人邮 | `imap.126.com` 993 | `smtp.126.com` 465 | SSL |
| yeah.net | `imap.yeah.net` 993 | `smtp.yeah.net` 465 | SSL |

开通与取授权码（官方口径）：

- 网易企业邮：登录 `mail.qiye.163.com` → 设置 → 账户与安全 → 客户端设置 → 生成客户端授权码，
  同页确认 IMAP/SMTP 协议权限已开启。
- 163/126/yeah：登录网页邮箱 → 设置 → POP3/SMTP/IMAP → 开启 IMAP/SMTP 服务 → 短信验证 → 得到授权码。
- 参考：[163 IMAP 报 Unsafe Login 的官方说明](https://help.mail.163.com/searchFAQ.do?m=search&word=imap)、[网易企业邮三方客户端配置指引](https://office.163.com/helpCenter/mail/d/1967405873862115330.html)。

按现在这套企业邮的填写方式（示例，换成你们自己的账号）：

```json
{
  "name": "网易企业邮通知",
  "type": "email",
  "enabled": true,
  "config": {
    "host": "smtphz.qiye.163.com",
    "port": "465",
    "username": "account@example.com",
    "password": "客户端授权码",
    "from": "account@example.com",
    "tls": "ssl",
    "auth": "auto",
    "html_template": "<h3>{{.Title}}</h3><p>{{.Content}}</p>"
  }
}
```

企业邮后台常见还需要把收件域名加进白名单（对应你截图上方那项设置），否则外发会被拦。

## 验证步骤

1. `POST /api/admin/channels` 建渠道，拿 `id`。
2. 给用户填收件地址：`PUT /api/me/profile {"email":"me@example.com"}`。
3. `POST /api/admin/channels/:id/test`，body 指定 `user_id`（也可直接传 `email`）。
4. `GET /api/admin/notify-jobs?channel_id=<id>` 看该任务 `status` 与 `last_error`。异步发送，通常一秒内出结果。

`last_error` 对照：`SMTP 认证失败` 先确认授权码，再试 `auth: "login"`；`SMTP 发件人被拒绝`
说明 `from` 与登录账号不一致或被服务商限制；`SMTP 连接失败` 查端口与出网策略（465 常被安全组拦）。

## 为国内邮箱做的几处兼容

- **IMAP ID（RFC 2971）**：163/126/yeah 在客户端未声明身份时对 `SELECT` 直接回
  `Unsafe Login. Please contact kefu@188.com`，邮件完全读不到。`internal/mailwatch` 在登录成功后
  按服务器能力声明 ID，非网易服务器不宣告该能力则跳过。
- **邮件头 `Date` / `Message-ID`**：`internal/sender` 补齐这两个头，缺头会显著提高被判垃圾邮件的概率。
- **`from` 回落 `username`**：避免只填账户时发件人为空。
- **`tls` 按端口推断**：留空时 465 自动走隐式 SSL。

## 已知限制

- 网易对单账号有日发送量与频率限制，超出会被静默丢弃或退信，本服务不解析退信。
- 服务不校验 SPF/DKIM：用自有域发信时需要在 DNS 侧为发信服务配好 SPF，否则易进垃圾箱。
- 本服务不读取 `mail-accounts` 上的 `smtp_*` 字段发信；发信只走 `email` 渠道。
- 证书校验是真校验（不跳过），自签证书的内网中继需要换成受信任证书。
