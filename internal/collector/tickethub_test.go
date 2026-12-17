package collector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/reputationly/ticket-hub/internal/model"
	"github.com/reputationly/ticket-hub/internal/upstream"
)

const sampleTicket = `{
  "id": 1, "sn": "2102315TUP10S8100027", "product": "cloud53-950", "model": "default",
  "idc": "IDC-SAMPLE-01", "rack": "IDC-SAMPLE-01_2_101-A-07", "u_position": "28",
  "create_time": 1796628007, "update_time": 1796628489,
  "source": "Alto", "creator": "creator@example.com", "operator": "operator@example.com",
  "ipv4": "", "ipv6": "fdbd:dccd:9011::30",
  "fault_points": [{"id":1,"type":"GPU","detail":"GPU PCIe Link Speed Degradation","slot":"gpuxxx","desc":"test ---","sn":"","pn":"","manufacturer":""}],
  "ticket_logs": [
    {"id":1,"operate_type":"create","detail":"create ticket","operator":"a","create_time":1796628007},
    {"id":3,"operate_type":"finish","detail":"complete the repair","operator":"b","create_time":1796628489}
  ],
  "ticket_stages": [
    {"id":1,"name":"create","create_time":1796628007,"status":"done","operator":"a"},
    {"id":4,"name":"finish","create_time":1796628489,"status":"done","operator":"b"}
  ],
  "repair_records": [{"id":1,"detail":"更换网线","create_time":1796628288,"operator":"b"}]
}`

const sampleTicketFull = `{
  "id": 3, "sn": "2102315TUP10S8100027", "product": "cloud53-950", "model": "default",
  "idc": "IDC-SAMPLE-01", "rack": "IDC-SAMPLE-01_2_101-A-07", "u_position": "28",
  "create_time": 1796636128, "update_time": 1796636196, "source": "Alto",
  "creator": "creator@example.com", "operator": "operator@example.com",
  "fault_points": [{"type":"GPU","slot":"GPU","detail":"Clock Downclocking (SW Power Cap)"}],
  "ticket_stages": [{"name":"create","status":"done"},{"name":"repair_waiting","status":"doing"},{"name":"repairing","status":"todo"},{"name":"finish","status":"todo"}]
}`

func ticketHubSession(t *testing.T, base string) *upstream.Session {
	t.Helper()
	s, e := upstream.NewSession(model.UpstreamAccount{BusinessBase: base}, "", nil)
	if e != nil {
		t.Fatal(e)
	}
	return s
}

func TestTicketHubListAndDetail(t *testing.T) {
	var gotBodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app/tickethub/ticket/list" {
			t.Errorf("路径=%s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		if r.Method != http.MethodPost {
			t.Errorf("方法=%s", r.Method)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotBodies = append(gotBodies, body)
		if id, ok := body["id"]; ok && id != nil {
			_, _ = w.Write([]byte(`{"success":true,"total":1,"data":[` + sampleTicket + `]}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"total":1,"data":[` + sampleTicket + `]}`))
	}))
	defer srv.Close()
	s := ticketHubSession(t, srv.URL)

	all, e := TicketHub{}.List(context.Background(), s, time.Time{})
	if e != nil {
		t.Fatal(e)
	}
	if len(all) != 1 || all[0].ID != "1" {
		t.Fatalf("列表=%+v", all)
	}
	raw, e := TicketHub{}.Detail(context.Background(), s, "1")
	if e != nil {
		t.Fatal(e)
	}
	if len(gotBodies) < 2 || gotBodies[1]["id"] != "1" {
		t.Fatalf("明细未按 id 过滤：%+v", gotBodies)
	}
	if string(raw.Data) == "" {
		t.Fatal("明细为空")
	}

	// since 过滤：更新时间早于 since 时不应再返回
	recent, e := TicketHub{}.List(context.Background(), s, time.Unix(1796628489+10, 0))
	if e != nil {
		t.Fatal(e)
	}
	if len(recent) != 0 {
		t.Fatalf("since 过滤失效：%+v", recent)
	}
}

func TestTicketHubNormalize(t *testing.T) {
	ticket, e := TicketHub{}.Normalize(RawTicket{ID: "1", Data: json.RawMessage(sampleTicket)})
	if e != nil {
		t.Fatal(e)
	}
	if ticket.Kind != "tickethub" || ticket.UpstreamID != "1" {
		t.Fatalf("kind=%q id=%q", ticket.Kind, ticket.UpstreamID)
	}
	if !strings.Contains(ticket.Title, "cloud53-950") || !strings.Contains(ticket.Title, "GPU PCIe Link Speed Degradation") {
		t.Fatalf("title=%q", ticket.Title)
	}
	if ticket.Status != "已完成" || ticket.Node != "已完成" {
		t.Fatalf("status=%q node=%q", ticket.Status, ticket.Node)
	}
	if ticket.Site != "IDC-SAMPLE-01" || ticket.Assignee != "operator@example.com" {
		t.Fatalf("site=%q assignee=%q", ticket.Site, ticket.Assignee)
	}
	if ticket.CreatedAtUpstream == nil || ticket.CreatedAtUpstream.Unix() != 1796628007 {
		t.Fatalf("created=%v", ticket.CreatedAtUpstream)
	}
}

func TestTicketHubSessionExpired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	_, e := TicketHub{}.List(context.Background(), ticketHubSession(t, srv.URL), time.Time{})
	if e != upstream.ErrSession {
		t.Fatalf("错误=%v", e)
	}
}

// 文档：ticket_stages 固定返回全量 4 个阶段，未发生阶段 status=todo。
// 当前阶段必须取最后一个非 todo 的，而不是数组最后一个（否则进行中的单会被判成已完成）。
func TestTicketHubStageSkipsTodo(t *testing.T) {
	raw := `{
	  "id": 7, "product": "cloud53-950", "idc": "IDC-SAMPLE-01", "operator": "operator@example.com",
	  "create_time": 1796636128, "update_time": 1796636182,
	  "ticket_stages": [
	    {"id": 1, "name": "create", "status": "done"},
	    {"id": 2, "name": "repair_waiting", "status": "doing"},
	    {"id": 0, "name": "repairing", "status": "todo"},
	    {"id": 0, "name": "finish", "status": "todo"}
	  ]
	}`
	ticket, e := TicketHub{}.Normalize(RawTicket{ID: "7", Data: json.RawMessage(raw)})
	if e != nil {
		t.Fatal(e)
	}
	if ticket.Status != "待维修" || ticket.Node != "待维修" {
		t.Fatalf("进行中的单阶段判错了：status=%q node=%q", ticket.Status, ticket.Node)
	}

	// 三个阶段都 todo（刚建单）→ 兜底取第一阶段
	raw2 := `{"id":8,"ticket_stages":[{"id":1,"name":"create","status":"doing"},{"id":0,"name":"repair_waiting","status":"todo"},{"id":0,"name":"repairing","status":"todo"},{"id":0,"name":"finish","status":"todo"}]}`
	t2, e := TicketHub{}.Normalize(RawTicket{ID: "8", Data: json.RawMessage(raw2)})
	if e != nil {
		t.Fatal(e)
	}
	if t2.Status != "待处理" {
		t.Fatalf("status=%q", t2.Status)
	}
}

// token 模式：List 走 /api/tickethub/external/ticket/list，Detail 走 GET /api/tickethub/ticket/:id，
// 请求都带 Authorization: Token；external 列表字段少，明细补全 product/idc/rack/u_position。
func TestTicketHubTokenModeEndpoints(t *testing.T) {
	var sawAuth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = append(sawAuth, r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") != "Token ext-token-123" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"success":false,"message":"Authorization() invalid"}`))
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/tickethub/external/ticket/list":
			// external 列表字段较少（没有 product/idc/rack）
			_, _ = w.Write([]byte(`{"success":true,"total":1,"message":"success","data":[{"id":3,"sn":"S1","source":"Alto","create_time":1796636128,"update_time":1796636196,"fault_points":[{"type":"GPU","detail":"Clock Downclocking (SW Power Cap)","slot":"GPU"}],"ticket_stages":[{"name":"create","status":"done"},{"name":"finish","status":"todo"}]}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/tickethub/ticket/3":
			_, _ = w.Write([]byte(`{"success":true,"message":"success","data":` + sampleTicketFull + `}`))
		default:
			t.Errorf("未预期的请求 %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	s, e := upstream.NewSession(model.UpstreamAccount{Type: "token", BusinessBase: srv.URL, Token: "ext-token-123"}, "", srv.Client())
	if e != nil {
		t.Fatal(e)
	}
	rows, e := TicketHub{}.List(context.Background(), s, time.Time{})
	if e != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), e)
	}
	detail, e := TicketHub{}.Detail(context.Background(), s, "3")
	if e != nil {
		t.Fatal(e)
	}
	tk, e := TicketHub{}.Normalize(detail)
	if e != nil {
		t.Fatal(e)
	}
	if tk.Site != "IDC-SAMPLE-01" || tk.Title == "" {
		t.Fatalf("详情字段未补全：site=%q title=%q", tk.Site, tk.Title)
	}
	for _, a := range sawAuth {
		if a != "Token ext-token-123" {
			t.Fatalf("Authorization 缺失：%v", sawAuth)
		}
	}
}
