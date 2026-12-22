package notifier

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/reputationly/ticket-hub/internal/collector"
	"github.com/reputationly/ticket-hub/internal/model"
)

const DefaultTemplate = `您好：

贵司一台设备发生故障，请协助分析原因。相关信息如下：

工单编号：{{.Fields.upstream_id}}
工单链接：{{.Link}}
{{if .UpstreamLink}}Bullbat系统链接：{{.UpstreamLink}}
{{end}}当前状态：{{.Fields.status}}
工单来源：{{.Fields.source}}
报障责任人：{{.Fields.creator}}
当前操作人：{{.Fields.operator}}
报障时间：{{.Fields.create_time}}
更新时间：{{.Fields.update_time}}
故障设备：{{.Fields.sn}}
设备型号：{{.Fields.model}}
设备序列号：{{.Fields.sn}}
产品：{{.Fields.product}}
机房：{{.Fields.idc}}
机柜：{{.Fields.rack}}
U位：{{.Fields.u_position}}
{{if .Fields.ipv4}}IPv4：{{.Fields.ipv4}}
{{end}}IPv6：{{.Fields.ipv6}}
故障现象：{{.Fields.fault_type}} - {{.Fields.fault_detail}}
故障槽位：{{.Fields.fault_slot}}
故障现象描述：{{.Fields.fault_desc}}
{{if .Fields.fault_sn}}部件序列号：{{.Fields.fault_sn}}
{{end}}{{if .Fields.fault_pn}}部件PN：{{.Fields.fault_pn}}
{{end}}{{if .Fields.fault_manufacturer}}部件厂商：{{.Fields.fault_manufacturer}}
{{end}}故障点明细（共 {{.Fields.fault_count}} 个）：
{{.Fields.faults}}
维修记录：
{{.Fields.repair_records}}
操作日志：
{{.Fields.ticket_logs}}

`

type TemplateData struct {
	Ticket model.Ticket
	Event  model.TicketEvent
	Link   string
	// KindName / EventName 是中文名；Kind / Event.Type 仍是英文代号。
	KindName  string
	EventName string
	// Fields 是把工单原始数据扁平化后的可读字段（sn/model/idc/rack/fault_* …）加基础字段。
	// 模板里写 {{.Fields.sn}}、{{.Fields.fault_detail}} 即可；缺的字段是空串（不会 missingkey 报错）。
	Fields map[string]string
	// UpstreamLink 上游工单系统（Bullbat）的详情链接；没有已知地址规则时为空串。
	UpstreamLink string
}
type limitedBuffer struct{ bytes.Buffer }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 64<<10 {
		return 0, errors.New("模板结果不能超过 64KB")
	}
	return b.Buffer.Write(p)
}
func Render(source string, t model.Ticket, e model.TicketEvent, publicURL string, upstreamLink ...string) (string, error) {
	if source == "" {
		source = DefaultTemplate
	}
	upLink := ""
	if len(upstreamLink) > 0 {
		upLink = upstreamLink[0]
	}
	if len(source) > 16<<10 {
		return "", errors.New("模板不能超过 16KB")
	}
	tpl, err := template.New("提醒").Option("missingkey=error").Parse(source)
	if err != nil {
		return "", errors.New("模板语法错误")
	}
	link := strings.TrimRight(publicURL, "/") + fmt.Sprintf("/tickets/%d", t.ID)
	fields := templateFields(t, e, link)
	fields["upstream_link"] = upLink
	data := TemplateData{Ticket: t, Event: e, Link: link, KindName: collector.Name(t.Kind), EventName: EventName(e.Type), Fields: fields, UpstreamLink: upLink}
	var out limitedBuffer
	err = tpl.Execute(&out, data)
	if err != nil {
		return "", errors.New("模板字段或输出错误")
	}
	return out.String(), nil
}

var eventNames = map[string]string{
	"ticket.created":        "新建工单",
	"ticket.status_changed": "状态变更",
	"ticket.updated":        "信息更新",
}

// EventName 返回事件的中文名，未知事件回退原值。
func EventName(t string) string {
	if n, ok := eventNames[t]; ok {
		return n
	}
	return t
}

func timeText(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Format("2006-01-02 15:04:05")
}

// fieldText 取 map 里的标量文本（不存在或非标量返回空串）。
func fieldText(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := scalarText(v); ok {
			return s
		}
	}
	return ""
}

// unixText 把 map 里的 Unix 秒转成本地可读时间，非法/缺失返回空串。
func unixText(v any) string {
	if f, ok := v.(float64); ok && f > 0 {
		return time.Unix(int64(f), 0).Format("2006-01-02 15:04:05")
	}
	return ""
}

func scalarText(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case bool:
		return strconv.FormatBool(x), true
	}
	return "", false
}

// templateFields 把 Ticket.Raw 里的字段摊平成 map，供模板用 {{.Fields.xxx}} 引用。
// tickethub 的原始结构里有 sn/product/model/idc/rack/u_position/creator/operator、
// fault_points[]（type/detail/slot/desc/sn/pn/manufacturer）等；这里取第一个故障点
// 摊平为 fault_type / fault_detail / fault_slot / fault_desc / fault_sn / fault_pn / fault_manufacturer。
func templateFields(t model.Ticket, e model.TicketEvent, link string) map[string]string {
	f := map[string]string{
		"id":          strconv.FormatUint(uint64(t.ID), 10),
		"upstream_id": t.UpstreamID,
		"title":       t.Title,
		"kind":        t.Kind,
		"kind_name":   collector.Name(t.Kind),
		"status":      t.Status,
		"node":        t.Node,
		"site":        t.Site,
		"assignee":    t.Assignee,
		"priority":    t.Priority,
		"event":       e.Type,
		"event_name":  EventName(e.Type),
		"link":        link,
		"created_at":  timeText(t.CreatedAtUpstream),
		"updated_at":  timeText(t.UpdatedAtUpstream),
	}
	if len(t.Raw) > 0 {
		var m map[string]any
		if json.Unmarshal(t.Raw, &m) == nil {
			for k, v := range m {
				if s, ok := scalarText(v); ok {
					f[k] = s
				}
			}
			if fps, ok := m["fault_points"].([]any); ok && len(fps) > 0 {
				if fp, ok := fps[0].(map[string]any); ok {
					for k, v := range fp {
						if s, ok := scalarText(v); ok {
							f["fault_"+k] = s
						}
					}
				}
			}
			// 全部故障点（可能多个）拼成文本；同时记个数
			if fps, ok := m["fault_points"].([]any); ok && len(fps) > 0 {
				f["fault_count"] = strconv.Itoa(len(fps))
				var lines []string
				for i, item := range fps {
					fp, ok := item.(map[string]any)
					if !ok {
						continue
					}
					line := fmt.Sprintf("%d. %s - %s", i+1, fieldText(fp, "type"), fieldText(fp, "detail"))
					if v := fieldText(fp, "slot"); v != "" {
						line += "（槽位 " + v + "）"
					}
					if v := fieldText(fp, "desc"); v != "" {
						line += "：" + v
					}
					var parts []string
					if v := fieldText(fp, "sn"); v != "" {
						parts = append(parts, "SN "+v)
					}
					if v := fieldText(fp, "pn"); v != "" {
						parts = append(parts, "PN "+v)
					}
					if v := fieldText(fp, "manufacturer"); v != "" {
						parts = append(parts, "厂商 "+v)
					}
					if len(parts) > 0 {
						line += "（" + strings.Join(parts, "，") + "）"
					}
					lines = append(lines, line)
				}
				f["faults"] = strings.Join(lines, "\n")
			}
			// 维修记录：每行「时间 操作人：内容」
			if recs, ok := m["repair_records"].([]any); ok && len(recs) > 0 {
				var lines []string
				for _, item := range recs {
					rm, ok := item.(map[string]any)
					if !ok {
						continue
					}
					line := strings.TrimSpace(fieldText(rm, "operator") + "：" + fieldText(rm, "detail"))
					if ts := unixText(rm["create_time"]); ts != "" {
						line = ts + " " + line
					}
					lines = append(lines, line)
				}
				f["repair_records"] = strings.Join(lines, "\n")
			}
			// 操作日志：每行「时间 类型 操作人：内容」
			if logs, ok := m["ticket_logs"].([]any); ok && len(logs) > 0 {
				var lines []string
				for _, item := range logs {
					lm, ok := item.(map[string]any)
					if !ok {
						continue
					}
					line := strings.TrimSpace(fieldText(lm, "operate_type") + " " + fieldText(lm, "operator") + "：" + fieldText(lm, "detail"))
					if ts := unixText(lm["create_time"]); ts != "" {
						line = ts + " " + line
					}
					lines = append(lines, line)
				}
				f["ticket_logs"] = strings.Join(lines, "\n")
			}
			// Unix 秒转可读时间（同时也留一份原值）
			for _, k := range []string{"create_time", "update_time"} {
				if v, ok := m[k].(float64); ok && v > 0 {
					ts := int64(v)
					f[k] = time.Unix(ts, 0).Format("2006-01-02 15:04:05")
					f[k+"_ts"] = strconv.FormatInt(ts, 10)
				}
			}
		}
	}
	// 固定把常用字段名补齐，模板 missingkey=error 时不会因为缺字段而失败
	for _, k := range []string{"sn", "product", "model", "idc", "rack", "u_position", "source", "creator", "operator",
		"ipv4", "ipv6", "fault_type", "fault_detail", "fault_slot", "fault_desc", "fault_sn", "fault_pn", "fault_manufacturer",
		"create_time", "update_time", "fault_count", "faults", "repair_records", "ticket_logs"} {
		if _, ok := f[k]; !ok {
			f[k] = ""
		}
	}
	return f
}

// terminalStatuses 终态：这些状态的工单不再触发个人订阅提醒。
// （管理员规则另有状态白名单，如 tickethub 的 待处理/待维修/维修中。）
var terminalStatuses = map[string]bool{
	"已完成": true, "已取消": true, "已撤销": true, "已终止": true, "已关闭": true, "已失败": true,
}

// IsTerminalStatus 判断工单状态是否为终态（不再需要提醒）。
func IsTerminalStatus(status string) bool { return terminalStatuses[status] }

func includes(list []string, value string) bool {
	if len(list) == 0 {
		return true
	}
	for _, v := range list {
		if v == value {
			return true
		}
	}
	return false
}
func Matches(c model.Conditions, t model.Ticket, e model.TicketEvent) bool {
	return includes(c.Kinds, t.Kind) && includes(c.Statuses, t.Status) && includes(c.Sites, t.Site) && includes(c.EventTypes, e.Type) && (c.Keyword == "" || strings.Contains(strings.ToLower(t.Title+" "+t.UpstreamID), strings.ToLower(c.Keyword)))
}
func Urgent(t model.Ticket) bool {
	switch strings.ToLower(t.Priority) {
	case "urgent", "critical", "p0", "p1", "紧急":
		return true
	}
	return false
}
func Quiet(s model.Subscription, now time.Time, urgent bool) bool {
	if s.QuietStart == "" || s.QuietEnd == "" || urgent && s.UrgentBypass {
		return false
	}
	loc := time.Local
	if s.Timezone != "" {
		l, e := time.LoadLocation(s.Timezone)
		if e == nil {
			loc = l
		}
	}
	minute := now.In(loc).Format("15:04")
	if s.QuietStart == s.QuietEnd {
		return true
	}
	if s.QuietStart < s.QuietEnd {
		return minute >= s.QuietStart && minute < s.QuietEnd
	}
	return minute >= s.QuietStart || minute < s.QuietEnd
}
func ValidateSubscription(s model.Subscription) error {
	if (s.QuietStart == "") != (s.QuietEnd == "") {
		return errors.New("免打扰开始和结束必须同时填写")
	}
	for _, v := range []string{s.QuietStart, s.QuietEnd} {
		if v != "" {
			if parsed, e := time.Parse("15:04", v); e != nil || parsed.Format("15:04") != v {
				return errors.New("免打扰时间格式必须为 HH:MM")
			}
		}
	}
	if s.Timezone != "" {
		if _, e := time.LoadLocation(s.Timezone); e != nil {
			return errors.New("时区不正确")
		}
	}
	return nil
}
