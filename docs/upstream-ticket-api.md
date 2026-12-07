# 上游工单接口：IBN 链路恢复工单

记录对 `idc-service.bytedance.com` 前端（`ics-ibn` 微应用，即 `ibn_dora`）的只读观察结果，用于实现真实 Collector。本页区分**已观测**与**待真实响应校正**。

## 工单详情接口（已观测）

```text
GET https://idc-service.bytedance.com/proxy/ics-ibn/api/v1/ticketcenter/dora/ticket_detail/{ticketId}
```

- 页面路由 `/{模块}/link-recovery-ticket/:ticketId`，模块 `ics-ibn` 对应前端产物
  `//lf6-cdn2-tos.bytegoofy.com/gftar/data/net/ibn_dora/1.0.0.462/index.html`，
  在 `index.2d904a2c.js` 中注册为 `{path:"/link-recovery-ticket/:ticketId", name:"link-recovery-ticket"}`。
- 该 js 里工单详情调用的 axios 实例基址是 `/proxy/ics-ibn/api/v1`（浏览器带 `withCredentials`）。
  同文件里还有 `/proxy/ics-ibn/subsystem/ibn/api/v1` 与 `/api/v1` 两个实例，前者走子系统，后者是网关路由后的等价路径。
- 未登录直连返回的响应头为 `HTTP/2 401`，body：

```json
{"code":0,"msg":"Unauthorized","data":"https://onenet.bytedance.net/login"}
```

结论：**没有可用的 API Key 或匿名访问方式**，鉴权完全依赖浏览器里 onenet SSO 的会话 Cookie。服务端要抓取，必须持有该用户的会话（Cookie Jar），和现有 Dora Authenticator 的设计一致。

## 工单列表接口（已观测）

UI 入口：`https://idc-service.bytedance.com/job/all?kind=all&page=1&pageSize=20`

实际请求：

```text
GET https://idc-service.bytedance.com/app/compass/job/search
    ?page=1&page_size=20&process=ibn_recovery_link
```

- `process` 是逗号分隔的流程名，面板会一次传六个；本服务只传 `ibn_recovery_link`，
  因为列表里会混入 `ibn-external-inspection`（机房巡检）等其它工单，代码里再按 `name` 兜底过滤一次。
- 返回体**不是** `{code,msg,data}` 包装，而是 `{results,count,last_sort,next,previous,version}`。
- `results[].id` 就是详情里的 `xflow_ins.xflow_ticket_id`（已用 3826377476 两头对上），
  不是 dora 内部 id。
- 按 `updated` 倒序返回；`next` 是 xflow.bytedance.net 上的绝对地址，跨域且不是本服务该跟的域名，
  所以翻页用 `page` 参数自己递增。
- `results[]` 里没有 `title`：`name` 是流程名（`ibn_recovery_link`），`sino` 是中文流程名（`链路故障`）；
  业务字段都在 `variables[]`（`a_device/a_port/a_idc/a_role/z_*`、`source/creator/ctime/duty_man`、
  `ibn_ticket_id`、各类超时时间）。`duty_man` 变量经常是空串，真实处理人在 `applicant.username`。
- 当前轴上的节点在 `running_nodes[]`（`name` 英文、`sino` 中文），已结束的工单一般是空数组。

## 同一应用内已观测到的其它端点

| 端点 | 方法 | 说明 |
| --- | --- | --- |
| `/proxy/ics-ibn/api/v1/ticketcenter/dora/ticket_detail/{id}` | GET | 工单详情（本工单用这个） |
| `/proxy/ics-ibn/api/v1/ticketcenter/ticket_detail/{id}/comments` | GET | 评论 |
| `/proxy/ics-ibn/api/v1/ticketcenter/flow/node_journal` | GET | 流转节点日志（事件时间线候选） |
| `/proxy/ics-ibn/api/v1/ticketcenter/tickets_count/related` | GET | 关联工单计数 |
| `/proxy/ics-ibn/api/v1/ticketcenter/ibn_team` | GET | 值班/团队信息 |

写操作为 `add_comment/approve_node/deny_node/skip_node/retry_node/hand_over_ticket/revoke_ticket/lark_chat`，**本服务一律不调用**。
列表接口没有直接出现在该 bundle 的静态字符串里（多为拼接路径），需要抓一次列表页的网络请求才能确认分页与筛选参数。

## 取真实响应的方法

在工单页面按 F12 → Console，粘贴（Cookie 不出浏览器，直接把结果拷到剪贴板）：

```js
fetch('/proxy/ics-ibn/api/v1/ticketcenter/dora/ticket_detail/3826377476', {credentials: 'include'})
  .then(r => r.json())
  .then(d => { copy(JSON.stringify(d, null, 2)); console.log(d) })
```

拿到 JSON 后再补下面的字段映射，并据此实现 `internal/collector` 的真实实现替换 `Stub`。

## 字段映射（已按真实响应核定）

样例工单 `3826377476` 的真实响应已固化在 `internal/collector/testdata/link_recovery_ticket.json`（节选），
`internal/collector/linkrecovery.go` 的 `Normalize` 有对应回归用例。

| 模型字段 | 上游字段 | 样例值 | 说明 |
| --- | --- | --- | --- |
| `kind` | — | `link_recovery` | 本地常量，已加入 `collector.Kinds`「链路恢复」 |
| `upstream_id` | `xflow_ins.xflow_ticket_id` | `3826377476` | 地址栏那个号；`id`/`custom_data.ticket_center_id` 是 dora 内部号 `638033`，只在没有工作流时兜底 |
| `title` | `custom_data.ticket_note` | `IDC-SAMPLE-01_2_101-A-01-04.S1-0-0:Ethernet42/1<>…:800GE1/0/2:1` | 上游**没有 title 字段**，标题为 `链路恢复｜` + 这段链路描述（缺省时用 a/z 设备端口拼） |
| `status` | `state`（整型） | `3` → 已完成 | 见下方枚举 |
| `node` | `cur_node_name_cn`，为空时取 `xflow_instance.nodes` | 空 | 只在 `status=进行中` 时填；已结束工单不回填历史分支上的 `ready` 节点 |
| `site` | `custom_data.a_idc`（退化到 `z_idc`） | `IDC-SAMPLE-01` | 双端同机房时相等 |
| `assignee` | `duty_man` | `sample.user` | `creator` 是创建人，`custom_data.a_dct/z_dct` 是机房接口人（中文名） |
| `priority` | — | 空 | 该工单类型没有优先级字段 |
| `deadline` | — | null | 上游没有截止时间字段，SLA 写在流程节点回调里，不随工单下发 |
| `created_at_upstream` | `ctime` | `2026-11-06T14:58:23` | 无时区，按 `Asia/Shanghai` 解释 |
| `updated_at_upstream` | `mtime` | `2026-11-12T17:03:51` | 同上 |
| `raw` | 整个 `data` 对象 | — | 保留原始 JSON，`data` 之外的 `code/msg` 已剥离 |

### state 枚举

| state | 状态 | 依据 |
| --- | --- | --- |
| 1 | 进行中 | 前端状态下拉的顺序 `Running/Failed/Finished/Terminated/Revoked/Closed` 对应 1~6 |
| 2 | 已失败 | |
| 3 | 已完成 | **已用真实工单双向核对**：该单 journal 走到「结束」节点，且列表接口同一条返回 `state:"finished"` |
| 4 | 已终止 | |
| 5 | 已取消 | |
| 6 | 已关闭 | |

补充：列表接口直接给字符串枚举（`running/failed/finished/terminated/revoked/closed`），
其中 `finished`、`revoked`、`closed`、`failed` 都在真实列表里出现过；详情接口给整型。
两套写法在 `linkStatus` 里归一到同一套中文标签，`1~6` 的对应关系只有 `3=已完成` 被双向验证过，
其余按前端下拉的枚举顺序推断，拿到对应状态的工单后改一行即可。

### 其它可用但暂未入库的字段

`custom_data` 里还有双端设备/端口/角色/OTN（`a_*`/`z_*`）、`link_type`（如 `TCP_LINK`）、
`fault_phenomenon{zh,en}`、`fault_action`、`fault_reason`、`idc_do.items`（机房操作建议与
反馈）、`dora_url`；`ticket_journals` 是完整流转时间线（含操作人与中英描述），可作为事件
时间线的补充来源。这些都在 `raw` 里，需要展示时再单独建字段。

## 实现状态

- `Detail`：已实现，走 `business_base` + 详情路径，401/403 映射为「上游会话已失效」。
- `List`：已实现，按 `updated` 倒序翻页、遇到早于 `since` 的记录停止，只返回 ID 供调度器取详情。
- `Normalize`：已实现，**同时支持详情与列表项两种结构**。列表项缺 `title`/`custom_data` 时从
  `variables` 取同名字段，保证两条路径解析出同一张工单（`internal/collector/linkrecovery_test.go`
  里有专门的「列表 vs 详情」一致性用例）。

已知代价：调度器对 `List` 返回的每条记录都要再拉一次详情，而详情带着整张 `xflow_graph`
（单张百 KB 级）。`since` 过滤保证了每次只有变化过的工单，量级可控；如果以后列表项不够用，
可以考虑只在「首次见到该工单」或「状态变化」时拉详情。
