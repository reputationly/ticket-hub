# 阿里云短信配置清单

短信渠道用阿里云 `dysmsapi`（国内短信）。服务端只负责调 `SendSms`，所以需要我们这边**提供**的
就是下面这几项，缺一项都发不出去。

## 需要你提供的东西

| # | 项 | 从哪来 | 填到哪 |
| --- | --- | --- | --- |
| 1 | **AccessKey ID** | 阿里云控制台 → RAM 访问控制 → 用户 → 创建 AccessKey | 渠道配置 `access_key_id` |
| 2 | **AccessKey Secret** | 同上，创建时只显示一次，务必保存 | 渠道配置 `access_key_secret`（加密落库，回显 `********`） |
| 3 | **短信签名** | 短信服务 → 国内消息 → 签名管理，审核通过的签名内容，如「某某科技」 | 渠道配置 `sign_name` |
| 4 | **短信模板 CODE** | 短信服务 → 国内消息 → 模板管理，形如 `SMS_123456789` | 渠道配置 `template_code` |
| 5 | **模板变量名** | 模板正文里 `${变量}` 的名字，如 `${title}` `${status}` | 渠道配置 `template_params` 映射 |
| 6 | 接收人手机号 | 用户资料里的 `phone`，需为 `13800138000`（国内）或 `+8613800138000`（E.164） | 用户管理 / 个人资料 |

另外有两个前置条件（不用给我们值，但要确认已开通）：

- 账号已完成**实名认证**，短信服务已开通，账户有余量；
- 短信模板和签名都处于**审核通过**状态（新签名通常 2 小时内，模板 1-2 个工作日）。

## RAM 最小权限

不建议直接用主账号 AccessKey。建一个子账号，只给短信发送权限：

```json
{
  "Version": "1",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": ["dysms:SendSms", "dysms:QuerySendDetails"],
      "Resource": "*"
    }
  ]
}
```

`QuerySendDetails` 用于排查「发了但没收到」，可选。

## 模板与变量映射

模板示例（需审核）：**正文里不要写签名和【】，签名由接口的 `SignName` 参数单独传**。

```text
您有新的${kind_name}工单，机房${datacenter}，当前状态${status}，请登录工单中心查看处理。
```

变量只用 3 个：`kind_name`（工单类型中文名）、`datacenter`（机房）、`status`。
阿里云禁止把 `email`/`mobile`/`nick`/`id`/`site` 当变量名，所以机房变量用 `datacenter`，
在 `template_params` 里映射到系统的 `site` 字段即可。不要用 `${title}`——
链路恢复的标题可能超过 100 字符，阿里云变量限制 1~35 字符，且会按多条计费；也不要用 `${link}`，
通知模板带网址基本必拒。

对应渠道配置：

```json
{
  "name": "短信通知",
  "type": "sms_aliyun",
  "enabled": true,
  "config": {
    "access_key_id": "LTAI...",
    "access_key_secret": "...",
    "sign_name": "某某科技",
    "template_code": "SMS_123456789",
    "template_params": {
      "kind_name": "kind_name",
      "datacenter": "site",
      "status": "status"
    }
  }
}
```

`template_params` 是「模板变量名 → 工单字段」，可用的工单字段：

`title` `status` `kind` `kind_name` `site` `upstream_id` `node` `assignee` `priority` `event` `link`

`kind` 是英文代号（`link_recovery`），`kind_name` 是中文名（`链路恢复`），短信里应该用后者。
变量值为空时（例如某些工单没有机房）会自动填「无」，避免阿里云因空变量拒发。

映射到不存在的字段会返回「短信模板字段不存在」，不会发出半条短信。

## 验证

1. 建渠道后，`POST /api/admin/channels/:id/test`，body 传 `user_id`（该用户要有手机号）；
2. `GET /api/admin/notify-jobs?channel_id=<id>` 看结果，失败时 `last_error` 会是
   `阿里云短信返回错误码：XXX`。

常见错误码：

| 错误码 | 原因 |
| --- | --- |
| `isv.SMS_SIGNATURE_ILLEGAL` | 签名未审核通过或与账号不匹配 |
| `isv.SMS_TEMPLATE_ILLEGAL` | 模板未审核通过 / CODE 写错 |
| `isv.MOBILE_NUMBER_ILLEGAL` | 手机号格式不对 |
| `isv.AMOUNT_NOT_ENOUGH` | 余额不足 |
| `isv.BUSINESS_LIMIT_CONTROL` | 触发流控（同号码 1 分钟 1 条，本服务已内置同样限频） |

## 费用与限额

- 国内短信约 0.045 元/条（以官网为准），通知类模板即可，不需要营销资质；
- 默认只对「新建工单」和「紧急工单」发短信（见 [通知说明](notifications.md)），避免放大成本；
- 同一个手机号本服务限 1 条/分钟，超出会延迟到下一窗口，不消耗重试次数。
