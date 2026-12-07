# 在线升级

超级管理员在「站点设置 → 系统信息与在线升级」点一下即可把线上版本换成镜像仓库里的新版本，
不需要登录服务器。实现方式与 new-api 一致：应用只下发指令，真正的升级由 Watchtower sidecar 执行。

## 组成

```text
浏览器 → Caddy → app 容器 ──POST /v1/update──→ watchtower 容器 ──→ docker.sock
                     │                                              │
                     └─ 被重建后自动执行 gorm 迁移，会话密钥来自 .env（不变）←┘
```

- `watchtower` 服务只监听 compose 内部网络（不发布端口），带 Bearer 令牌；
- 只管理带 `com.centurylinklabs.watchtower.enable=true` 标签的容器，即 app 自己，不会动 PG/Redis；
- 升级后容器重建，`APP_SECRET_KEY` 来自 `.env` 不变，**已有登录会话继续有效**。

## 前提条件

| 项 | 说明 |
| --- | --- |
| 镜像在仓库 | `TICKET_HUB_IMAGE` 必须是 `仓库地址/镜像:tag` 形式（阿里云 ACR / Docker Hub）。本地 `ticket-hub:local` 拉不到，按钮会自动禁用并给出原因 |
| `WATCHTOWER_API_TOKEN` | 随机串，`.env` 里配一份（`openssl rand -hex 24`），app 与 watchtower 共用 |
| `WATCHTOWER_API_URL` | 默认写死 `http://watchtower:8080`，compose 已配好 |
| `IMAGE_TAG` | 由 compose 从 `TICKET_HUB_IMAGE` 注入，用于在页面上展示当前镜像 |

`/api/admin/system` 的 `update_ready` 会告诉前端按钮是否可用，`update_reason` 说明不可用原因。

## 现在用的镜像仓库（阿里云 ACR）

```text
crpi-xzr81d0490mc3794.cn-shanghai.personal.cr.aliyuncs.com/reputationly/ticket-hub
```

- `.env` 里 `TICKET_HUB_IMAGE` 指向 `:latest`，升级即「拉最新 latest」；
- 同时保留不可变标签（如 `:20261113-7`），回滚时把它写回 `.env`；
- 服务器已 `docker login` 过该仓库，Watchtower 用守护进程的凭据拉取；
- 手工推一次：

```sh
REG=crpi-xzr81d0490mc3794.cn-shanghai.personal.cr.aliyuncs.com
docker tag ticket-hub:<ver> $REG/reputationly/ticket-hub:<ver>
docker tag ticket-hub:<ver> $REG/reputationly/ticket-hub:latest
docker push $REG/reputationly/ticket-hub:<ver>
docker push $REG/reputationly/ticket-hub:latest
```

CI 侧同时支持 Docker Hub 与 ACR，配了哪个推哪个（见 README 的「测试与 CI」）。

## 操作步骤

1. CI 构建并推送新镜像到 ACR / Docker Hub（`main` 分支或 `v*` 标签），得到新 tag；
2. 修改 `.env` 的 `TICKET_HUB_IMAGE` 指向新 tag（或保持在浮动 tag 如 `latest`）；
3. 设置页点「检查并升级到最新镜像」→ 确认；
4. 约 30-60 秒不可用，页面 60 秒后自动刷新；期间 `/healthz` 会短暂失败。

也可用命令行做同样的事：

```sh
ssh t 'cd /opt/ticket-hub && docker compose pull app && docker compose up -d --no-build'
```

## 回滚

Watchtower 只负责拉取，不支持自动回退。回滚就是**把 `TICKET_HUB_IMAGE` 改成旧 tag 再拉起**：

```sh
ssh t 'cd /opt/ticket-hub && sed -i "s|^TICKET_HUB_IMAGE=.*|TICKET_HUB_IMAGE=<旧tag>|" .env \
  && docker compose up -d --no-build'
```

数据库迁移只前进不后退，回滚前请先备份：

```sh
ssh t 'docker exec ticket-hub-postgres-1 pg_dump -U ticket ticket_hub' > backup-before-rollback.sql
```

## 版本号

镜像构建时用 `ARG VERSION` 注入（`-X main.version`），页面展示的就是它。CI 里传 tag 名：

```yaml
      - uses: docker/build-push-action@v6
        with:
          build-args: VERSION=${{ github.ref_name }}
```

本地构建不传时显示 `dev`。

## 实测记录

2026-11-13 在线上连续做了三轮真实升级，暴露并修掉两个问题：

| 现象 | 原因 | 处理 |
| --- | --- | --- |
| 点升级后浏览器收到空响应 / 502 | 原实现同步等待 Watchtower，Watchtower 在响应刷出前就 SIGTERM 了本容器 | 改为「预检 → 落审计 → 立即响应 → 异步下发」 |
| 审计里没有「触发在线升级」 | 同上，容器被停时审计还没提交 | 审计提前到响应之前同步写入 |

修复后实测：`HTTP 200` → 10 秒内版本从 `20261113-6` 变为 `20261113-7`，审计有 `触发在线升级 admin ip=... target=<镜像>`。

## 安全与审计

- 接口只对 `admin` 角色开放，非管理员返回 403；
- 每次下发写一条审计：`触发在线升级`，带操作者、来源 IP、目标镜像；
- 60 秒冷却，连点会被 429 拦住（标记存缓存，容器重启后仍生效的 Redis 部署更稳）。

## 不适用场景

Kubernetes / CCE 上不要用这套：Pod 里没有 docker.sock，即使挂上，重建容器也会被
Deployment 拉回声明的镜像。迁 K8s 时**把 `WATCHTOWER_API_URL` 与 `WATCHTOWER_API_TOKEN` 整行删掉**
（不是留空），按钮会自动隐藏，升级交给 CCE 的滚动升级与回退。
