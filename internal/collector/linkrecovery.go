package collector

import (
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

// 链路恢复（link_recovery）工单的只读采集实现，两条已确认的上游接口：
//
//	列表：GET {business_base}/app/compass/job/search?page=1&page_size=20&process=ibn_recovery_link
//	详情：GET {business_base}/proxy/ics-ibn/api/v1/ticketcenter/dora/ticket_detail/{id}
//
// 列表项的 id 就是详情里的 xflow_ins.xflow_ticket_id（浏览器地址栏那个号）。
// 两者都靠上游账号保存的 Cookie 会话鉴权，401/403 视为会话失效。
const (
	linkRecoveryDetailPath = "/proxy/ics-ibn/api/v1/ticketcenter/dora/ticket_detail/"
	linkRecoveryListPath   = "/app/compass/job/search"
	// process=ibn_recovery_link 只取链路故障自愈；该参数不带会连带返回巡检、协查等其它工单。
	linkRecoveryProcess  = "ibn_recovery_link"
	linkRecoveryPageSize = 20
	linkRecoveryMaxPages = 20
	// 上游时间戳多为不带时区的本地时间，按中国区解释。
	linkRecoveryTZ = "Asia/Shanghai"
)

const statusRunning = "进行中"

// 详情接口的 state 是整型，前端下拉顺序即枚举声明顺序（1 起）。
// 已用真实工单核对：3826377476 详情 state=3，列表接口同一条 state="finished"。
var linkRecoveryStates = map[int]string{
	1: "进行中",
	2: "已失败",
	3: "已完成",
	4: "已终止",
	5: "已取消",
	6: "已关闭",
}

// 列表接口直接给字符串枚举，与上面的中文标签保持同一套文案。
var linkRecoveryStateNames = map[string]string{
	"running":    statusRunning,
	"failed":     "已失败",
	"unpassed":   "已失败",
	"finished":   "已完成",
	"terminated": "已终止",
	"revoked":    "已取消",
	"closed":     "已关闭",
}

type LinkRecovery struct {
	// Base 覆盖业务地址前缀，留空时使用上游账号配置的 business_base。
	Base string
}

func (LinkRecovery) Kind() string { return "link_recovery" }

// List 按 updated 倒序翻页，遇到早于 since 的记录就停止，返回的 ID 交给调度器再取详情。
func (l LinkRecovery) List(ctx context.Context, s *upstream.Session, since time.Time) ([]RawTicket, error) {
	base, e := l.base(s)
	if e != nil {
		return nil, e
	}
	var out []RawTicket
	for page := 1; page <= linkRecoveryMaxPages; page++ {
		q := url.Values{}
		q.Set("page", fmt.Sprint(page))
		q.Set("page_size", fmt.Sprint(linkRecoveryPageSize))
		q.Set("process", linkRecoveryProcess)
		body, e := l.get(ctx, s, base+linkRecoveryListPath+"?"+q.Encode())
		if e != nil {
			return nil, e
		}
		var resp struct {
			Results []json.RawMessage `json:"results"`
			Next    string            `json:"next"`
		}
		if e = json.Unmarshal(body, &resp); e != nil {
			return nil, errors.New("列表响应不是有效 JSON")
		}
		reached := false
		for _, item := range resp.Results {
			var head struct {
				ID      int64  `json:"id"`
				Name    string `json:"name"`
				Updated string `json:"updated"`
			}
			if e = json.Unmarshal(item, &head); e != nil {
				return nil, errors.New("列表项解析失败")
			}
			// 上游偶尔会忽略 process 过滤，这里再筛一次，避免把巡检工单当成链路恢复。
			if head.Name != "" && head.Name != linkRecoveryProcess {
				continue
			}
			if !since.IsZero() {
				if at := parseLinkTime(head.Updated); at != nil && at.Before(since) {
					reached = true
					break
				}
			}
			out = append(out, RawTicket{ID: fmt.Sprint(head.ID), Data: item})
		}
		if reached || len(resp.Results) == 0 || resp.Next == "" {
			break
		}
	}
	return out, nil
}

func (l LinkRecovery) Detail(ctx context.Context, s *upstream.Session, id string) (RawTicket, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return RawTicket{}, errors.New("工单号为空")
	}
	base, e := l.base(s)
	if e != nil {
		return RawTicket{}, e
	}
	body, e := l.get(ctx, s, base+linkRecoveryDetailPath+url.PathEscape(id))
	if e != nil {
		return RawTicket{}, e
	}
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if e = json.Unmarshal(body, &env); e != nil {
		return RawTicket{}, errors.New("上游响应不是有效 JSON")
	}
	if env.Code != 0 {
		return RawTicket{}, fmt.Errorf("上游接口错误：%s", env.Msg)
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return RawTicket{}, errors.New("上游未返回工单数据")
	}
	return RawTicket{ID: id, Data: env.Data}, nil
}

func (l LinkRecovery) base(s *upstream.Session) (string, error) {
	if s == nil || s.Client == nil {
		return "", errors.New("缺少上游会话")
	}
	base := strings.TrimRight(l.Base, "/")
	if base == "" {
		base = strings.TrimRight(s.Account.BusinessBase, "/")
	}
	if base == "" {
		return "", errors.New("未配置上游业务地址 business_base")
	}
	return base, nil
}

func (l LinkRecovery) get(ctx context.Context, s *upstream.Session, raw string) ([]byte, error) {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Accept", "application/json")
	resp, e := s.Client.Do(req)
	if e != nil {
		return nil, errors.New("上游请求失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, upstream.ErrSession
	}
	body, e := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if e != nil {
		return nil, errors.New("读取上游响应失败")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("上游返回 HTTP %d", resp.StatusCode)
	}
	return body, nil
}

// linkTicket 同时容纳详情与列表项两种结构：详情有 custom_data/xflow_instance，
// 列表项把同样的信息放在 variables/running_nodes/applicant 里。
// 两条路径解析出同一套字段，避免同一张工单在两次同步里算出不同结果。
type linkTicket struct {
	ID      int64           `json:"id"`
	Name    string          `json:"name"`
	State   json.RawMessage `json:"state"`
	Creator string          `json:"creator"`
	DutyMan string          `json:"duty_man"`
	CTime   string          `json:"ctime"`
	MTime   string          `json:"mtime"`
	Created string          `json:"created"`
	Updated string          `json:"updated"`
	Custom  struct {
		ID         int64  `json:"id"`
		ADevice    string `json:"a_device"`
		APort      string `json:"a_port"`
		AIDC       string `json:"a_idc"`
		ADCT       string `json:"a_dct"`
		ZDevice    string `json:"z_device"`
		ZPort      string `json:"z_port"`
		ZIDC       string `json:"z_idc"`
		ZDCT       string `json:"z_dct"`
		LinkType   string `json:"link_type"`
		TicketNote string `json:"ticket_note"`
		FaultAct   string `json:"fault_action"`
		FaultCause string `json:"fault_reason"`
		CTime      string `json:"ctime"`
		MTime      string `json:"mtime"`
		Fault      struct {
			ZH string `json:"zh"`
			EN string `json:"en"`
		} `json:"fault_phenomenon"`
	} `json:"custom_data"`
	Applicant *struct {
		Username  string `json:"username"`
		FirstName string `json:"first_name"`
	} `json:"applicant"`
	Variables []struct {
		Name  string          `json:"name"`
		Value json.RawMessage `json:"value"`
	} `json:"variables"`
	RunningNodes []struct {
		Name string `json:"name"`
		Sino string `json:"sino"`
	} `json:"running_nodes"`
	XFlowInstance *struct {
		Nodes []struct {
			NodeNameCN string `json:"node_name_cn"`
			NodeNameEN string `json:"node_name_en"`
			State      string `json:"state"`
			MTime      string `json:"mtime"`
		} `json:"nodes"`
	} `json:"xflow_instance"`
	XFlowIns *struct {
		ID            int64 `json:"id"`
		XFlowTicketID int64 `json:"xflow_ticket_id"`
	} `json:"xflow_ins"`
}

func (l LinkRecovery) Normalize(raw RawTicket) (model.Ticket, error) {
	var t linkTicket
	if e := json.Unmarshal(raw.Data, &t); e != nil {
		return model.Ticket{}, errors.New("工单 JSON 解析失败")
	}
	out := model.Ticket{
		Kind:              l.Kind(),
		UpstreamID:        upstreamID(t),
		Title:             linkTitle(t),
		Status:            linkStatus(t.State),
		Site:              firstNonEmpty(t.Custom.AIDC, t.Custom.ZIDC, variable(t, "a_idc"), variable(t, "z_idc")),
		Assignee:          assignee(t),
		CreatedAtUpstream: parseLinkTime(firstNonEmpty(t.CTime, variable(t, "ctime"), t.Created)),
		UpdatedAtUpstream: parseLinkTime(firstNonEmpty(t.MTime, t.Updated)),
		Raw:               raw.Data,
	}
	// 工单仍在进行时，节点用于提醒「卡在哪个节点」；已结束的工单保留空节点，
	// 避免把历史分支上残留的 ready 节点误报成当前节点。
	if out.Status == statusRunning {
		out.Node = currentNode(t)
	}
	return out, nil
}

// upstreamID 优先用 xflow 工单号（浏览器地址栏里的那个），没有工作流时退回 dora 内部 id。
func upstreamID(t linkTicket) string {
	if t.XFlowIns != nil && t.XFlowIns.XFlowTicketID > 0 {
		return fmt.Sprint(t.XFlowIns.XFlowTicketID)
	}
	if t.ID > 0 {
		return fmt.Sprint(t.ID)
	}
	return fmt.Sprint(t.Custom.ID)
}

// linkStatus 兼容两种上游写法：详情给整型枚举，列表给字符串枚举。
func linkStatus(raw json.RawMessage) string {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 {
		return "未知"
	}
	if raw[0] == '"' {
		var name string
		if json.Unmarshal(raw, &name) == nil {
			if s, ok := linkRecoveryStateNames[strings.ToLower(name)]; ok {
				return s
			}
			return name
		}
		return "未知"
	}
	var code int
	if json.Unmarshal(raw, &code) == nil {
		if s, ok := linkRecoveryStates[code]; ok {
			return s
		}
		return fmt.Sprintf("未知(%d)", code)
	}
	return "未知"
}

// linkTitle 上游没有 title 字段：详情用 custom_data.ticket_note，列表用 variables 里的
// 双端设备端口拼出同一段链路描述，保证两次同步标题一致。
func linkTitle(t linkTicket) string {
	desc := t.Custom.TicketNote
	if strings.TrimSpace(desc) == "" {
		a := firstNonEmpty(t.Custom.ADevice, variable(t, "a_device"))
		z := firstNonEmpty(t.Custom.ZDevice, variable(t, "z_device"))
		if p := firstNonEmpty(t.Custom.APort, variable(t, "a_port")); p != "" {
			a += ":" + p
		}
		if p := firstNonEmpty(t.Custom.ZPort, variable(t, "z_port")); p != "" {
			z += ":" + p
		}
		// 与上游 ticket_note 的字面格式保持一致（无空格），否则同一张工单在
		// 列表与详情两条路径上会算出不同标题，触发假更新事件。
		desc = strings.TrimSpace(a + "<>" + z)
	}
	if desc == "" {
		desc = fmt.Sprint(t.ID)
	}
	return "链路恢复｜" + desc
}

// assignee 取值班人：详情是 ticket.duty_man，列表是变量的 duty_man 或申请人。
func assignee(t linkTicket) string {
	if s := firstNonEmpty(t.DutyMan, variable(t, "duty_man")); s != "" {
		return s
	}
	if t.Applicant != nil {
		if s := firstNonEmpty(t.Applicant.Username, t.Applicant.FirstName); s != "" {
			return s
		}
	}
	return t.Creator
}

// currentNode 列表项看 running_nodes，详情看 cur_node_name_cn 或工作流节点。
func currentNode(t linkTicket) string {
	if len(t.RunningNodes) > 0 {
		return firstNonEmpty(t.RunningNodes[0].Sino, t.RunningNodes[0].Name)
	}
	if n := variable(t, "cur_node_name_cn"); n != "" {
		return n
	}
	if t.XFlowInstance == nil {
		return ""
	}
	var best, fallback string
	var bestAt, fallbackAt *time.Time
	for _, n := range t.XFlowInstance.Nodes {
		name := firstNonEmpty(n.NodeNameCN, n.NodeNameEN)
		if name == "" {
			continue
		}
		at := parseLinkTime(n.MTime)
		switch n.State {
		case "running", "unpassed", "waiting":
			if best == "" || later(at, bestAt) {
				best, bestAt = name, at
			}
		case "ready":
			if fallback == "" || later(at, fallbackAt) {
				fallback, fallbackAt = name, at
			}
		}
	}
	return firstNonEmpty(best, fallback)
}

// variable 读列表项的 variables[].name/value；只有字符串值会被返回。
func variable(t linkTicket, name string) string {
	for _, v := range t.Variables {
		if v.Name != name {
			continue
		}
		var s string
		if json.Unmarshal(v.Value, &s) == nil {
			return strings.TrimSpace(s)
		}
		return ""
	}
	return ""
}

// later 判断 a 是否晚于 b；缺时间的一方视为更早，便于用「最新节点」兜底。
func later(a, b *time.Time) bool {
	if a == nil {
		return false
	}
	if b == nil {
		return true
	}
	return a.After(*b)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// parseLinkTime 兼容上游的三种时间串：不带时区的本地时间（工单 ctime/mtime）、
// 带偏移的 RFC3339（列表 created/updated、节点 mtime）、以及空格分隔的 ctime 变量。
func parseLinkTime(raw string) *time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	loc, e := time.LoadLocation(linkRecoveryTZ)
	if e != nil {
		loc = time.UTC
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, e := time.ParseInLocation(layout, raw, loc); e == nil {
			t = t.Round(0)
			return &t
		}
	}
	return nil
}
