# 邮件监听与上游同步框架

本阶段不调用任何猜测的 Dora 业务 API，不认领、审批、结单或回写上游。真实采集器返回 `未实现，待抓包`，配置页可从 `last_error` 看到原因。所有预注册采集器默认禁用。

已确认的 IBN 链路恢复工单详情接口、鉴权方式和字段映射待确认项见 [上游工单接口](upstream-ticket-api.md)。

## 配置与管理接口

以下接口均仅管理员可用；使用已有登录 Cookie、统一 JSON 响应格式。列表中的 upstream、mail-rules、sync-logs 支持 `page/page_size`，collectors 与 mail-accounts 返回 `data.items`。PUT 为整体配置替换，需提交完整配置。

| 路径 | 方法及用途 |
| --- | --- |
| `/api/admin/mail-accounts` | GET / POST，邮箱列表、新建 |
| `/api/admin/mail-accounts/:id` | GET / PUT / DELETE |
| `/api/admin/mail-accounts/:id/test` | POST，IMAP 登录并 SELECT INBOX，返回 `inbox_count` |
| `/api/admin/upstream` | GET / POST，上游账号列表、新建 |
| `/api/admin/upstream/:id` | GET / PUT / DELETE |
| `/api/admin/upstream/:id/status` | GET，登录状态、时间、失败次数；无 Cookie 或验证码 |
| `/api/admin/upstream/:id/login` | POST，发码→等待邮件→验码→保活；请求最多等待十分钟 |
| `/api/admin/upstream/:id/manual-code` | POST `{ "code":"验证码" }`，等待流程中的手工兜底 |
| `/api/admin/collectors` | GET，所有采集器与最近运行状态 |
| `/api/admin/collectors/:kind` | PUT，更新配置 |
| `/api/admin/collectors/:kind/sync` | POST，异步排队立即同步；`queued:true` 表示已接收或去抖合并，不代表同步成功 |
| `/api/admin/mail-rules` | GET / POST，邮件触发规则 |
| `/api/admin/mail-rules/:id` | GET / PUT / DELETE |
| `/api/admin/sync-logs` | GET，按 `kind`、`status=success/error`、`from/to` 筛选 |

邮箱示例（仅示例域名，切勿填写未经授权的账号）：

```json
{"name":"上游收件箱","host":"imap.example.com","port":993,"tls":"ssl","username":"tickets@example.com","password":"授权码","smtp_host":"smtp.example.com","smtp_port":465,"smtp_tls":"ssl","enabled":true}
```

IMAP 与 SMTP 共用用户名和授权码；`tls/smtp_tls` 为 `ssl/starttls/none`，生产应使用 TLS。授权码 AES-GCM 加密入库，返回 `********`；更新时该值或省略 password 表示保留。SMTP 配置仅保存，本阶段测试连接只验证 IMAP，不发送邮件。被上游账号或邮件规则引用的邮箱不能删除。

邮件监听每秒重新读取账号启停/连接配置，变更后重连。优先 IDLE，十五秒校准扫描；无 IDLE 则十五秒轮询。断线按 1/2/4…60 秒退避，稳定连接一分钟后重置。每次连接扫描最近一天、最多五百封邮件；验证码等待历史仅保留内存中最近二百五十六封。首次扫描的历史信件可用于按 since 过滤的提码，但不会触发历史通知（启动所在秒的新信除外）。UID 增量、UIDVALIDITY 变化后重新校准；进程重启不持久化邮件游标，业务同步仍靠工单唯一键去重。处理 MIME base64、quoted-printable、中文主题和 HTML 文本。

规则示例：

```json
{"name":"维修新单","mail_account_id":1,"from":"notifications@example\\.com","subject":"维修|待认领","kind":"tickethub","enabled":true}
```

正则使用 Go RE2；from/subject 为空表示任意，code 默认为 `\b\d{6}\b`，可使用第一个捕获组。等待器按邮箱账号和 since 区分验证码，since 使用 IMAP 秒级时间精度。

## Dora 登录配置与边界

```json
{"name":"Dora 供应商","type":"dora","email":"tickets@example.com","mail_account_id":1,"filter":{"from":"授权确认后的发件人正则","subject":"验证码","code":"\\b\\d{6}\\b"},"iam_base":"https://已确认IAM主机","business_base":"https://已确认业务主机","check_url":"https://已确认保活地址","account_type":"email","enabled":true}
```

创建 Dora 账号必须明确提供 IAM、业务和保活 URL，并关联已启用的 IMAP 账号；没有生产默认地址。配置只允许可信管理员操作，服务器必须能访问所配置主机。

- **已确认真实 IAM**：`iam_base = https://dora.iam.bytedance.com`（idc-service 的 401 会把人导到这里做 OIDC 登录）。
- 发码（已实测）：`POST {iam_base}/api/v1/login/sms`，body `{"account":"邮箱","account_type":"email","scene":"login"}`，
  返回 `{"expires_in":600,"token":"..."}`；无 csrftoken Cookie 时不要发 `X-CSRFToken`。
- 验码（已实测存在）：`POST {iam_base}/api/v1/login/account/code`，body `{code,token,account_type}`；
  错误码 `10205` = 验证码无效。
- 业务地址：`business_base = https://idc-service.bytedance.com`，`check_url` 留空即用列表接口探活。
- **OIDC 后要选择公司**：邮箱验证码 OIDC 登录出的 session 默认没有当前公司，`GET /accounts/v2/user_tenant` 的
  `relations`（内嵌 roles）为空，业务接口全 403「您没有执行该操作的权限」。绑定完成后自动调用
  `PUT /accounts/v2/user_tenant {"company_label":"<公司 label>"}`（等价于页面右上角「切换公司」；优先选 apps 含 `dora` 的公司）。
  选中后 `relations` 有 1 条（如 4 个 `dc_netop_*` 角色），`job/search` 从 403 变 200。
- 登录 Cookie 需要业务域的 `sessionid`（HttpOnly）和 `DORA_REGION=cn`。
- 使用 Cookie Jar 和 `csrftoken`→`X-CSRFToken`。Cookie Jar 与 challenge 均加密落库；Redis/内存缓存 Cookie 加密副本一小时，手填验证码通过加密的短期缓存传给正在持锁的流程。
- **仍待确认**：验码成功后 IAM 的 SSO Cookie 是否带 `Domain=.bytedance.net`。若只写在 `dora.iam.bytedance.com` 主机上，
  idc-service 仍会 401，需要在验码后补一次 OIDC 兑换（`/oidc/v1/authorize?...` → `https://idc-service.bytedance.com/accounts/login/?code=...`）。
  登录失败时看账号的 `last_error` 就能判断是不是这一步。
- 状态：未登录→发码中→等待验证码→登录中→在线；保活失效标过期并重登；失败计数累计，连续三次后停止自动登录，并向启用管理员写站内告警。管理员显式登录或手填验证码仍可重试，成功清零。每分钟保活/重试在线、过期和失败且次数未满三次的账号。
- 同一账号登录使用十二分钟分布式锁，登录最多十分钟。手填接口在已有登录锁时交付验证码；没有活跃锁时可继续未过期的已发码流程。前端发起登录应保留该请求，同时通过另一个请求查状态或手填，不应在客户端设置短超时。
- 未完成流程崩溃后，十二分钟后标过期再自动重试。错误公开描述不含 token、Cookie、授权码或邮件验证码。

## 自动登录与恢复（邮箱验证码）

管理员只需要配三样：上游账号的邮箱、一个能收信的邮箱账号（IMAP）、以及提码规则。之后会话失效由程序自己恢复：

```text
每分钟 Run()
  └─ Ensure(账号)
       ├─ Check()  未登录/会话过期 → ErrSession
       ├─ Login(自动)
       │    ├─ SendCode()       POST {iam_base}/api/v1/login/sms  账号+邮箱类型
       │    ├─ 等邮件           mailwatch.WaitCode(按 from/subject/code 过滤)
       │    ├─ VerifyCode()     POST {iam_base}/api/v1/login/account/code
       │    └─ Check()          会话可用才算成功，Cookie Jar 加密落库
       └─ 失败计数 +1，连续三次停自动登录并给管理员发站内告警
```

调度器侧同样兜底：`List` 收到 401/403 时会强制重登一次再重试。

- **探活地址**：`check_url` 留空时自动用列表接口 `{business_base}/app/compass/job/search?page=1&page_size=1&process=ibn_recovery_link`。这个接口未登录确定返回 401（实测），比拿业务首页的 200 当登录成功可靠。
- **失败原因**：登录失败会把脱敏后的真实原因写进账号 `last_error`（例如 `IAM 返回 HTTP 400：验证码错误`）。4 位以上连续数字统一替换为 `****`，避免把验证码本身落库。
- **提码规则**：`filter.from`/`filter.subject` 用正则匹配发码邮件，`filter.code` 用第一个捕获组提码；`since` 取发码前的整秒，历史邮件不会误用。
- **覆盖情况**：`internal/upstream/relogin_test.go` 用假 IAM + 假邮箱跑通「Cookie 失效 → 自动重登 → 提码 → 恢复」，并断言探针 401 会被判成过期、失败原因脱敏。

### 还需要一次抓包确认的三件事

现有发码/验码路径与请求体是仓库早期的假设（`/api/v1/login/sms`、`/api/v1/login/account/code`），**未经真实 IAM 验证**。拿到下面三样就能对齐，代码只需要改常量：

1. **发码请求**：登录页选「邮箱验证」时那条请求的 URL、方法、请求体（字段名可能是 `account`/`email`/`scene`/`captcha` 等）。
2. **验码请求**：填入验证码后那条请求的 URL、方法、请求体（字段名可能是 `code`/`token`/`account_type`）。
3. **会话 Cookie 是否跨域**：登录成功后的 `Set-Cookie` 是否带 `Domain=.bytedance.net`。idc-service 的 401 指向 `onenet.bytedance.net/login`，如果 Cookie 只写在 onenet 主机上，业务请求仍会 401 —— 这种情况需要在登录后补一步换取业务侧会话。

抓法：开一个无痕窗口打开 `https://onenet.bytedance.net/login`，走一遍邮箱验证码登录，F12 → Network 过滤 `login`，把这两条请求 `Copy as cURL` 发过来即可（Cookie 不必给，事后可以退出登录）。


## 账号密码型平台（Bullbat 代维工单）

除 Dora 外，上游账号还支持 `type: "password"`，对接 Bullbat 平台（当前 `http://180.184.100.248:65301`，平台换 IP 后需同步改上游账号地址）。

| 环节 | 接口 | 说明 |
| --- | --- | --- |
| 验证码 | `GET /api/gateway/captcha` | 返回 `{id, img}`，图片给管理员辨认后手填 |
| 登录 | `POST /api/gateway/login` | `{username,password,captcha:{id,code}}`，成功下发 `Token` Cookie（24h） |
| 探活 | `GET /api/gateway/getUserInfo` | 200 在线 / 401 过期 |
| 工单列表 | `POST /app/tickethub/ticket/list` | `{page,size}`；带 `id` 即查单条，返回记录内含故障点/阶段/日志 |
| 工单字段 | — | `id/sn/product/idc/rack/u_position/operator/create_time/update_time/fault_points/ticket_stages/ticket_logs` |

- 图形验证码有两种处理：
  1. **视觉模型自动识别（推荐）**：在上游账号里填「验证码识别 API 地址 / API Key / 模型」三项，登录时程序把图片按 OpenAI 兼容格式
     （`{base}/chat/completions`，`image_url` 传 data URI）发给模型，取回 4 位字符自动登录；识别结果被平台拒绝时自动换图重试，最多 3 次；
  2. **人工输入（兜底）**：任一项留空即走人工——前端展示图片（`GET /api/admin/upstream/:id/captcha`），管理员在「手填验证码」里输入；
- API Key 与平台密码一样 AES-GCM 加密落库、接口只回显 `********`；
- 状态取自 `ticket_stages` 最后一个阶段：`create→待处理`、`repair_waiting→待维修`、`repairing→维修中`、`finish→已完成`；
- 采集器 `tickethub`（代维工单）按 `update_time` 增量，`List`/`Detail` 都走同一个列表接口；
- 平台侧有 **IP 白名单**：需要在平台方放行部署服务器出口 IP（如 `27.18.114.41` → `180.184.100.248:65301`）。


### Token 模式（官方外部接口，推荐）

文档《Bullbat 现场代维工单 API 对接-厂商版》规定外部系统用静态 Token：

| 用途 | 方法与路径 | 说明 |
| --- | --- | --- |
| 列表 | `POST /api/tickethub/external/ticket/list` | body `{page,size,...}`，返回 `{success,total,data,message}` |
| 详情 | `GET /api/tickethub/ticket/:id` | 返回完整字段（product/idc/rack/u_position…） |
| 鉴权 | 请求头 `Authorization: Token <token>` | content-type: application/json |

- token 由平台方颁发（文档写着找 雒新元），**不需要登录、没有验证码**；
- external 列表字段比内部接口少（没有 product/idc/rack/u_position/ipv4/ipv6，也没有 id 过滤），
  同步时逐条调 `GET /api/tickethub/ticket/:id` 补全；列表的 `update_time` 用于增量水位；
- 文档提示该接口额外启用 **RateLimit**，线上采集间隔设为 300 秒；
- 上游账号类型选 `token`：填 `平台 Base URL` + `API Token`，Token AES-GCM 加密落库、接口只回显 `********`。

## 采集器与调度

预注册：tickethub 代维工单、link_recovery 链路恢复（其余 14 个早期占位 kind 已清理，不再预注册）。

Collector 提供 Kind/List/Detail/Normalize，注册表可替换真实实现；Filters 通过 Session 传递。`link_recovery` 已实现真实 List、Detail 与字段映射，其余 kind 仍是 `Stub`。

增量同步的 `since = last_success_at - 5 分钟`（回看窗口）：上游列表的 `update_time` 可见性有延迟，只取「上次成功之后」会把刚可见但 `update_time` 更早的更新被按时间截断永久跳过。窗口内重复拉到的工单靠 Upsert 的 hash 去重，不会重复产生事件。另外每 `last_reconcile_at` 满 **1 小时**做一次全量对账（`since` 置零、全量翻列表），兜住超过回看窗口的漏单。

启用 kind 后，调度器每秒检查到期配置，调度、手动和邮件都调用同一 Trigger。相同 kind 三秒去抖；执行另持十二分钟锁、十一分钟超时，跨实例互斥（多实例必须共用 Redis）。不同 kind 并行执行。每次真正执行写同步日志，记录开始/结束/尝试条数/新建/变更/错误；锁冲突、禁用、去抖或退避跳过不计一次同步。List 会话失效时重新登录并重试一次；Upsert 仍负责工单和通知事件的去重。

间隔均为 10~600 秒，work_start/work_end 为 HH:MM，可跨午夜，timezone 为 IANA 时区；都为空时用 interval_seconds，否则根据工作时段选 work_interval_seconds/off_interval_seconds。失败次数增加，下一次取正常间隔与 10/20/40…600 秒指数退避的较大值。邮件和手动触发也尊重错误退避。

开发配置示例：

```json
{"enabled":true,"mock":true,"interval_seconds":10,"work_interval_seconds":10,"off_interval_seconds":10,"work_start":"09:00","work_end":"18:00","timezone":"Asia/Shanghai","filters":{"site":"模拟机房"}}
```

仅 `DEV_MODE=true` 可启用 mock Collector 或 mock Authenticator。任意预注册 kind 可使用 mock，随机新建工单或推进“待认领→处理中→已完成”；mock 过滤配置支持 site。非开发模式即使数据库残留 mock 配置也拒绝执行。mock 登录账号 `type:"mock"`、任意合法测试邮箱、enabled:true，`POST /login` 自动使用固定 `123456`，无需真实 IMAP，成功状态在线。创建站内通知渠道和规则后启用 tickethub，等至少一个周期，即可在 `/api/tickets` 与 `/api/notifications` 查看链路结果。

## 本地测试

`go vet ./... && go test ./...`。mailwatch 使用 go-imap 内存 backend 的本地 TCP 服务和 IDLE 更新；Dora 使用 httptest；scheduler 覆盖触发去抖、执行锁、退避、会话重登、空同步与未实现错误；mock→Upsert→站内通知端到端测试；管理员接口覆盖权限、打码保留、加密落库、引用保护与开发限制。不会访问真实 Dora、真实邮箱或发送真实外部通知。
