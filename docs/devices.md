# 设备定位工具（/devices）

工作台左侧「设备定位」菜单 → KT 项目设备定位工具（原 HTML 单文件工具 1:1 移植进工作台）。
已登录即可使用（原访问口令门已去掉，不再有本机访问记录/同步条）。

## 数据

- `devices`：一台设备一行（`name` 唯一），`data` 存原工具设备对象的整段 JSON
- `device_metas`：初始快照的元数据 `generated / sources / stats / racks / rackDevices`
- **初始设备台账（483 台）只导入生产数据库，不提交到代码仓库**（含默认账号密码，属敏感数据）

## 功能

搜索（同原评分：SN / MAC 全称或后 6 位 / IP / 设备名 / 类型 / 机柜 → 按匹配度排序，前 24 条）、
设备详情卡（基本信息 / 配对 / IP 表 / MAC 表 / 连线表 / 账号密码）、机柜 48U 立面图 + SFU 特殊视图、
浏览全部设备（类型 / 关键字 / 只看有规划 IP 筛选）、修改 SN / IP / MAC / 账号密码（修改原因必填）、
变更日志、导出变更 CSV。

## 接口（登录用户均可用）

- `GET /api/devices` → `{devices, meta}`
- `PUT /api/devices/:id` → `{op:"sn|ip|mac|account", label?, value?, user?, pass?, reason}`；同事务写审计
- `GET /api/devices/changes?device=<设备名>` → 设备修改审计（分页首 500 条 + total）

## 审计

`audit_logs` 新增 `field / before / after / reason` 字段（其它审计留空）。设备每次修改写一条：
`action=设备修改`、`target=设备名`、`username=当前登录用户`、修改前/修改后/原因。
管理后台「审计日志」页已增加 字段 / 修改前 / 修改后 / 修改原因 列。

原工具设备 JSON 里自带的 `log`（2026-12-09 采集时的历史记录）仍在设备卡「日志 N」里合并展示。
