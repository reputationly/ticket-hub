# 安全与审计

公网暴露后需要关注三件事：**防爆破、可审计、能追溯到人和 IP**。下面按应用层和主机层分开写。

## 应用层

### 登录防爆破

| 机制 | 阈值 | 说明 |
| --- | --- | --- |
| 用户名维度 | 15 分钟内失败 5 次 | 保护单个账号，超限返回 `429 登录失败次数过多` |
| **来源 IP 维度** | 15 分钟内失败 20 次 | 防「换着用户名扫」和撞库；成功登录会清零用户名计数 |
| 并发串行化 | 15 秒锁 | 同一个用户名同时只允许一个登录请求在跑，避免并发绕过计数 |

用户名计数按账号哈希存储，IP 计数按 `X-Forwarded-For` 解析出的真实来源存储。

### 审计日志

`audit_logs` 表记录：`username`、`user_id`、`action`、`target`、`ip`、`user_agent`、`created_at`。

自动写入的事件：

| action | 触发时机 | target 内容 |
| --- | --- | --- |
| `登录成功` | 登录成功 | 空 |
| `登录失败` | 口令错误或账号停用 | 失败原因（不含口令） |
| `登录被限流` | 命中 IP 限次 | 来源 IP 失败次数过多 |
| `退出登录` | 主动登出 | 空 |
| 管理写操作 | 用户/渠道/规则/上游/采集器等 CRUD | 被操作对象的 ID 或名称 |

为避免攻击时把审计表刷爆，`登录失败`/`登录被限流` 按来源 IP **每分钟最多 5 条**；真正的持续攻击由 IP 限次直接拦住。

查询接口（仅管理员）：

```text
GET /api/admin/audit-logs?username=&action=&ip=&user_id=&from=&to=&page=1&page_size=20
```

`from`/`to` 用 RFC3339。管理界面「审计日志」页支持按账号、操作、来源 IP 筛选。

### 每个用户的登录 IP

`users` 表新增 `last_login_at` / `last_login_ip`，每次成功登录覆盖一次；用户管理列表直接展示这两列。历史 IP 轨迹看审计日志（按 `username` 或 `ip` 过滤）。

### 来源 IP 的正确解析

容器部署时请求链路是 `浏览器 → Caddy → docker 网关 → app 容器`，`RemoteAddr` 在容器里会变成 `172.18.0.1`。因此应用只信任特定来源的 `X-Forwarded-For`：

- 默认：`127.0.0.1`、`::1`、`10.0.0.0/8`、`172.16.0.0/12`、`192.168.0.0/16`
- 可用 `TRUSTED_PROXIES`（逗号分隔的 IP/CIDR）覆盖

只信任内网网段意味着：外部直连无法伪造 `X-Forwarded-For`，而反代写入的真实 IP 会被采用。自定义来源的测试见 `internal/api/security_test.go`。

### 其它已有措施

- 会话 Cookie：`HttpOnly` + `Secure`（HTTPS 部署时）+ `SameSite=Lax`；写请求校验 Origin/Sec-Fetch-Site。
- 会话吊销：退出写入黑名单，重置密码/停用账号会递增 `auth_version` 使旧会话立即失效。
- 渠道密钥、邮箱授权码、上游 Cookie 均 AES-GCM 加密落库，接口只回显 `********`。

## 主机层

### SSH

| 项 | 现状 |
| --- | --- |
| root | **仅密钥**登录（`PasswordAuthentication no`） |
| 监控/agent 服务账号 | `Match User donau_guest,ccs_master,ccs_agent,ccs_auth,ccs_cli` 单独放开密码 + 交互式认证 |
| 端口转发 | `AllowTcpForwarding yes`（运维隧道需要） |
| 备份 | `/etc/ssh/sshd_config.bak-<时间>` |

### fail2ban（SSH 爆破防护）

Kylin V10 官方源里没有 fail2ban，从 EPEL8 取 `noarch` 包装（不依赖 Kylin 源）：

```sh
rpm -ivh --nodeps fail2ban-server-1.0.2-3.el8.noarch.rpm   # 来自 mirrors.huaweicloud.com/epel/8/.../Packages/f/
```

包是按 python3.6 编的，而系统是 python3.7，装完需要两处修正（**重装/升级 RPM 后要重做**）：

```sh
ln -sfn /usr/lib/python3.6/site-packages/fail2ban /usr/lib/python3.7/site-packages/fail2ban
sed -i '1s|^#!.*python3\.6.*$|#!/usr/bin/python3 -s|' /usr/bin/fail2ban-server /usr/bin/fail2ban-client /usr/bin/fail2ban-regex
```

配置在 `/etc/fail2ban/jail.local`：

| 参数 | 值 | 说明 |
| --- | --- | --- |
| `backend` | `auto` | 优先 journal（本机 sshd 只把 `Failed password` 写 journal，`/var/log/secure` 只有 pam 会话行） |
| `maxretry` / `findtime` | 5 次 / 10 分钟 | 触发阈值 |
| `bantime` | 1 小时起 | 开启 `bantime.increment`，屡犯按 ×2 递增，上限 1 周 |
| `banaction` | `iptables-multiport` | 写入 `f2b-sshd` 链，REJECT |
| `ignoreip` | 回环 + `10/8`、`172.16/12`、`192.168/16`、`169.254/16` | 监控/agent 来源永不封禁 |

```sh
fail2ban-client status sshd                 # 失败数、封禁列表
fail2ban-client set sshd banip <ip>         # 手动封
fail2ban-client set sshd unbanip <ip>       # 手动解
tail -f /var/log/fail2ban.log
```

验证方式（不封自己）：`fail2ban-regex "<一条真实失败日志>" /etc/fail2ban/filter.d/sshd.conf` 应显示 `1 matched`；
`fail2ban-client set sshd banip 203.0.113.200` 后 `iptables -S | grep 203.0.113.200` 应有 `f2b-sshd` 规则。

### 备用守卫（已停用）

`/usr/local/sbin/sshd-guard` + `sshd-guard.timer` 是 fail2ban 到位前的自研等价实现（journal + iptables + 1 小时自动解封），
现在定时器已 `disable`，脚本保留作为没有 Python 环境时的兜底。若重新启用，先停 fail2ban 避免两套规则打架。

### 容器与网络

- 容器 `read_only: true`、`no-new-privileges:true`、`/tmp` tmpfs，运行用户 UID 10001。
- PostgreSQL / Redis 不映射宿主端口，只走容器网络。
- 对外仅 Caddy 的 80/443，且 HTTP 强制跳 HTTPS，证书自动续期。

## 已知缺口（后续可做）

1. **审计保留期**：`audit_logs` 目前无自动清理，量大后需要定期归档/删除（可加定时任务保留 90 天）。
2. **登录失败审计会丢失部分明细**：为防刷表做了每分钟 5 条节流，被限流期间的详细记录不落库，但限流事件本身有记录。
3. **无 IP 白名单/异地登录告警**：可基于 `audit_logs.ip` 做「新 IP 登录提醒」。
4. **sshd-guard 依赖 journal**：如果 sshd 日志改为文件输出，需要调整解析来源。
