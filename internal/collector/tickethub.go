package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/reputationly/ticket-hub/internal/model"
	"github.com/reputationly/ticket-hub/internal/upstream"
)

// Bullbat 代维工单平台（tickethub）的只读采集实现。
//
// 接口（均已用真实账号验证）：
//
//	列表/明细：POST {business_base}/app/tickethub/ticket/list
//	           body {"page":1,"size":20}         → {"success":true,"total":N,"data":[...]}
//	           body {"page":1,"size":1,"id":123}  → 同样结构，只返回指定工单（明细也走这里）
//
// 列表返回的记录本身就带 fault_points / ticket_logs / ticket_stages，所以 Detail 不需要单独接口。
const (
	ticketHubListPath         = "/app/tickethub/ticket/list"
	ticketHubExternalListPath = "/api/tickethub/external/ticket/list"
	ticketHubDetailPath       = "/api/tickethub/ticket/"
	ticketHubPageSize         = 50
	ticketHubMaxPages         = 20
)

// tokenMode 使用官方对外接口（Authorization: Token）而非网页登录 Cookie。
func tokenMode(s *upstream.Session) bool { return strings.TrimSpace(s.Account.Token) != "" }

type TicketHub struct {
	// Base 覆盖平台地址，留空用上游账号的 business_base。
	Base string
}

func (TicketHub) Kind() string { return "tickethub" }

func (l TicketHub) base(s *upstream.Session) (string, error) {
	if s == nil || s.Client == nil {
		return "", errors.New("缺少上游会话")
	}
	base := strings.TrimRight(l.Base, "/")
	if base == "" {
		base = strings.TrimRight(s.Account.BusinessBase, "/")
	}
	if base == "" {
		return "", errors.New("未配置平台业务地址 business_base")
	}
	return base, nil
}

func (l TicketHub) List(ctx context.Context, s *upstream.Session, since time.Time) ([]RawTicket, error) {
	base, e := l.base(s)
	if e != nil {
		return nil, e
	}
	var out []RawTicket
	for page := 1; page <= ticketHubMaxPages; page++ {
		data, total, e := l.page(ctx, s, base, map[string]any{"page": page, "size": ticketHubPageSize})
		if e != nil {
			return nil, e
		}
		reached := false
		for _, item := range data {
			var head struct {
				ID         int64 `json:"id"`
				UpdateTime int64 `json:"update_time"`
			}
			if e = json.Unmarshal(item, &head); e != nil {
				return nil, errors.New("工单列表项解析失败")
			}
			if head.ID == 0 {
				continue
			}
			if !since.IsZero() && head.UpdateTime > 0 && time.Unix(head.UpdateTime, 0).Before(since) {
				reached = true
				break
			}
			out = append(out, RawTicket{ID: fmt.Sprint(head.ID), Data: item})
		}
		if reached || len(data) == 0 || page*ticketHubPageSize >= total {
			break
		}
	}
	return out, nil
}

func (l TicketHub) Detail(ctx context.Context, s *upstream.Session, id string) (RawTicket, error) {
	base, e := l.base(s)
	if e != nil {
		return RawTicket{}, e
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return RawTicket{}, errors.New("工单号为空")
	}
	if tokenMode(s) {
		// 文档 2.10：GET /api/tickethub/ticket/:id（返回完整字段，含 product/idc/rack/u_position）。
		data, e := l.tokenDetail(ctx, s, base, id)
		if e != nil {
			return RawTicket{}, e
		}
		return RawTicket{ID: id, Data: data}, nil
	}
	// 网页登录模式下那份 internal 列表接口支持 id 过滤，直接复用。
	data, _, e := l.page(ctx, s, base, map[string]any{"page": 1, "size": 1, "id": id})
	if e != nil {
		return RawTicket{}, e
	}
	if len(data) == 0 {
		return RawTicket{}, errors.New("上游未返回该工单")
	}
	return RawTicket{ID: id, Data: data[0]}, nil
}

// tokenDetail GET /api/tickethub/ticket/:id，token 模式下拿工单完整详情。
func (l TicketHub) tokenDetail(ctx context.Context, s *upstream.Session, base, id string) (json.RawMessage, error) {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, base+ticketHubDetailPath+url.PathEscape(id), nil)
	if e != nil {
		return nil, errors.New("平台地址错误")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Token "+s.Account.Token)
	resp, e := s.Client.Do(req)
	if e != nil {
		return nil, errors.New("平台请求失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, upstream.ErrSession
	}
	raw, e := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if e != nil {
		return nil, errors.New("读取平台响应失败")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("平台返回 HTTP %d", resp.StatusCode)
	}
	var env struct {
		Success bool            `json:"success"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if e = json.Unmarshal(raw, &env); e != nil {
		return nil, errors.New("平台响应不是有效 JSON")
	}
	if !env.Success || len(env.Data) == 0 || string(env.Data) == "null" {
		msg := strings.TrimSpace(env.Message)
		if msg == "" {
			msg = "未找到该工单"
		}
		return nil, fmt.Errorf("平台接口错误：%s", msg)
	}
	return env.Data, nil
}

// page 发一次列表请求，返回记录数组与总数。
func (l TicketHub) page(ctx context.Context, s *upstream.Session, base string, body map[string]any) ([]json.RawMessage, int, error) {
	payload, e := json.Marshal(body)
	if e != nil {
		return nil, 0, e
	}
	listPath := ticketHubListPath
	if tokenMode(s) {
		listPath = ticketHubExternalListPath
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, base+listPath, bytes.NewReader(payload))
	if e != nil {
		return nil, 0, errors.New("平台地址错误")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if tokenMode(s) {
		req.Header.Set("Authorization", "Token "+s.Account.Token)
	}
	resp, e := s.Client.Do(req)
	if e != nil {
		return nil, 0, errors.New("平台请求失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, 0, upstream.ErrSession
	}
	raw, e := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if e != nil {
		return nil, 0, errors.New("读取平台响应失败")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("平台返回 HTTP %d", resp.StatusCode)
	}
	var env struct {
		Success bool              `json:"success"`
		Msg     string            `json:"message"`
		Total   int               `json:"total"`
		Data    []json.RawMessage `json:"data"`
	}
	if e = json.Unmarshal(raw, &env); e != nil {
		return nil, 0, errors.New("平台响应不是有效 JSON")
	}
	if !env.Success {
		msg := strings.TrimSpace(env.Msg)
		if msg == "" {
			msg = "未知错误"
		}
		return nil, 0, fmt.Errorf("平台接口错误：%s", msg)
	}
	return env.Data, env.Total, nil
}

// ticketHubTicket 是列表/明细返回里本服务用到的部分。
type ticketHubTicket struct {
	ID         int64  `json:"id"`
	SN         string `json:"sn"`
	Product    string `json:"product"`
	Model      string `json:"model"`
	IDC        string `json:"idc"`
	Rack       string `json:"rack"`
	UPosition  string `json:"u_position"`
	CreateTime int64  `json:"create_time"`
	UpdateTime int64  `json:"update_time"`
	Source     string `json:"source"`
	Creator    string `json:"creator"`
	Operator   string `json:"operator"`
	IPv4       string `json:"ipv4"`
	IPv6       string `json:"ipv6"`
	Faults     []struct {
		Type   string `json:"type"`
		Detail string `json:"detail"`
		Slot   string `json:"slot"`
		Desc   string `json:"desc"`
	} `json:"fault_points"`
	Stages []struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		Status     string `json:"status"`
		Operator   string `json:"operator"`
		CreateTime int64  `json:"create_time"`
	} `json:"ticket_stages"`
	Logs []struct {
		OperateType string `json:"operate_type"`
		Detail      string `json:"detail"`
		Operator    string `json:"operator"`
		CreateTime  int64  `json:"create_time"`
	} `json:"ticket_logs"`
}

// 阶段名 → 中文状态；未知阶段原样透出，便于发现上游新增状态。
var ticketHubStages = map[string]string{
	"create":         "待处理",
	"repair_waiting": "待维修",
	"repairing":      "维修中",
	"finish":         "已完成",
	"finished":       "已完成",
	"cancel":         "已取消",
	"canceled":       "已取消",
	"revoke":         "已撤销",
}

func (TicketHub) Normalize(raw RawTicket) (model.Ticket, error) {
	var t ticketHubTicket
	if e := json.Unmarshal(raw.Data, &t); e != nil {
		return model.Ticket{}, errors.New("工单 JSON 解析失败")
	}
	out := model.Ticket{
		Kind:              "tickethub",
		UpstreamID:        fmt.Sprint(t.ID),
		Title:             ticketHubTitle(t),
		Status:            ticketHubStatus(t),
		Node:              ticketHubStageName(t),
		Site:              t.IDC,
		Assignee:          t.Operator,
		CreatedAtUpstream: unixTime(t.CreateTime),
		UpdatedAtUpstream: unixTime(t.UpdateTime),
		Raw:               raw.Data,
	}
	return out, nil
}

// ticketHubTitle 上游没有标题字段：用「产品 + 故障点 + 机柜/位」拼一个可读标题。
func ticketHubTitle(t ticketHubTicket) string {
	var b strings.Builder
	if t.Product != "" {
		b.WriteString(t.Product)
	}
	if len(t.Faults) > 0 {
		if t.Faults[0].Detail != "" {
			if b.Len() > 0 {
				b.WriteString("｜")
			}
			b.WriteString(t.Faults[0].Detail)
		}
		if t.Faults[0].Slot != "" {
			b.WriteString("（" + t.Faults[0].Slot + "）")
		}
	}
	if t.Rack != "" {
		b.WriteString("｜" + t.Rack)
		if t.UPosition != "" {
			b.WriteString(" U" + t.UPosition)
		}
	}
	if b.Len() == 0 {
		b.WriteString("代维工单 " + fmt.Sprint(t.ID))
	}
	return b.String()
}

// ticketHubStageName 取「当前阶段」的原始名。
// 对接文档明确：ticket_stages 固定按 create → repair_waiting → repairing → finish 全量返回，
// 未发生的阶段 status=todo（id=0、create_time=0、operator 为空）。
// 所以不能取数组最后一个（那是 finish），要取最后一个 status 非 todo 的阶段。
func ticketHubStageName(t ticketHubTicket) string {
	name := ""
	for _, st := range t.Stages {
		if strings.EqualFold(st.Status, "todo") || st.Status == "" {
			continue
		}
		name = st.Name
	}
	if name == "" && len(t.Stages) > 0 {
		// 没有状态信息（老数据/字段缺失）时退回第一阶段
		name = t.Stages[0].Name
	}
	if cn, ok := ticketHubStages[strings.ToLower(name)]; ok {
		return cn
	}
	return name
}

func ticketHubStatus(t ticketHubTicket) string {
	if s := ticketHubStageName(t); s != "" {
		return s
	}
	if len(t.Logs) > 0 {
		if cn, ok := ticketHubStages[strings.ToLower(t.Logs[len(t.Logs)-1].OperateType)]; ok {
			return cn
		}
	}
	return "未知"
}

func unixTime(sec int64) *time.Time {
	if sec <= 0 {
		return nil
	}
	t := time.Unix(sec, 0)
	return &t
}
