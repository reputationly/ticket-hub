package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/reputationly/ticket-hub/internal/model"
	"github.com/reputationly/ticket-hub/internal/upstream"
)

// 真实响应节选：详情（工单 3826377476）与列表（同名接口 /app/compass/job/search）。
func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, e := os.ReadFile("testdata/" + name)
	if e != nil {
		t.Fatal(e)
	}
	return body
}

func detailData(t *testing.T) json.RawMessage {
	t.Helper()
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if e := json.Unmarshal(readFixture(t, "link_recovery_ticket.json"), &env); e != nil {
		t.Fatal(e)
	}
	return env.Data
}

func listItem(t *testing.T, id string) json.RawMessage {
	t.Helper()
	var raw struct {
		Results []json.RawMessage `json:"results"`
	}
	if e := json.Unmarshal(readFixture(t, "link_recovery_list.json"), &raw); e != nil {
		t.Fatal(e)
	}
	for _, item := range raw.Results {
		var head struct {
			ID int64 `json:"id"`
		}
		if e := json.Unmarshal(item, &head); e != nil {
			t.Fatal(e)
		}
		if fmt.Sprint(head.ID) == id {
			return item
		}
	}
	t.Fatalf("列表里没有工单 %s", id)
	return nil
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, e := url.Parse(raw)
	if e != nil {
		t.Fatal(e)
	}
	return u
}

func newSession(t *testing.T, base string) *upstream.Session {
	t.Helper()
	s, e := upstream.NewSession(model.UpstreamAccount{BusinessBase: base}, "", nil)
	if e != nil {
		t.Fatal(e)
	}
	return s
}

func TestLinkRecoveryNormalizeDetail(t *testing.T) {
	ticket, e := LinkRecovery{}.Normalize(RawTicket{ID: "3826377476", Data: detailData(t)})
	if e != nil {
		t.Fatal(e)
	}
	if ticket.Kind != "link_recovery" {
		t.Fatalf("kind=%q", ticket.Kind)
	}
	// 浏览器地址里的 3826377476 是 xflow 工单号，不是 dora 内部 id 638033。
	if ticket.UpstreamID != "3826377476" {
		t.Fatalf("upstream_id=%q", ticket.UpstreamID)
	}
	if !strings.HasPrefix(ticket.Title, "链路恢复｜") || !strings.Contains(ticket.Title, "Ethernet42/1") {
		t.Fatalf("title=%q", ticket.Title)
	}
	if ticket.Status != "已完成" {
		t.Fatalf("status=%q", ticket.Status)
	}
	if ticket.Site != "IDC-SAMPLE-01" || ticket.Assignee != "sample.user" {
		t.Fatalf("site=%q assignee=%q", ticket.Site, ticket.Assignee)
	}
	// 已结束的工单不该把历史分支上残留的 ready 节点当成当前节点。
	if ticket.Node != "" {
		t.Fatalf("node=%q", ticket.Node)
	}
	if ticket.CreatedAtUpstream == nil || ticket.CreatedAtUpstream.Format(time.RFC3339) != "2026-11-06T14:58:23+08:00" {
		t.Fatalf("created_at_upstream=%v", ticket.CreatedAtUpstream)
	}
	if ticket.UpdatedAtUpstream == nil || ticket.UpdatedAtUpstream.Format(time.RFC3339) != "2026-11-12T17:03:51+08:00" {
		t.Fatalf("updated_at_upstream=%v", ticket.UpdatedAtUpstream)
	}
	if len(ticket.Raw) == 0 {
		t.Fatal("raw 未保留")
	}
}

// 列表项与详情必须解析出同一张工单，否则每次同步都会因字段漂移产生假事件。
func TestLinkRecoveryListMatchesDetail(t *testing.T) {
	detail, e := LinkRecovery{}.Normalize(RawTicket{ID: "3826377476", Data: detailData(t)})
	if e != nil {
		t.Fatal(e)
	}
	listed, e := LinkRecovery{}.Normalize(RawTicket{ID: "3826377476", Data: listItem(t, "3826377476")})
	if e != nil {
		t.Fatal(e)
	}
	if listed.UpstreamID != detail.UpstreamID {
		t.Fatalf("upstream_id 不一致：列表 %q，详情 %q", listed.UpstreamID, detail.UpstreamID)
	}
	if listed.Title != detail.Title {
		t.Fatalf("title 不一致：\n列表 %q\n详情 %q", listed.Title, detail.Title)
	}
	if listed.Status != detail.Status || listed.Site != detail.Site || listed.Assignee != detail.Assignee {
		t.Fatalf("字段不一致：列表 %+v / 详情 %+v", listed, detail)
	}
	if listed.Node != "" {
		t.Fatalf("已结束工单的 node=%q", listed.Node)
	}
}

func TestLinkRecoveryNormalizeListRevoked(t *testing.T) {
	ticket, e := LinkRecovery{}.Normalize(RawTicket{ID: "3763916612", Data: listItem(t, "3763916612")})
	if e != nil {
		t.Fatal(e)
	}
	if ticket.Status != "已取消" {
		t.Fatalf("status=%q", ticket.Status)
	}
	// 列表的 duty_man 变量为空，退回申请人。
	if ticket.Assignee != "onenet" {
		t.Fatalf("assignee=%q", ticket.Assignee)
	}
	if !strings.Contains(ticket.Title, "Ethernet34/1") {
		t.Fatalf("title=%q", ticket.Title)
	}
}

func TestLinkRecoveryRunningNode(t *testing.T) {
	raw := json.RawMessage(`{
		"id": 1, "state": 1, "ctime": "2026-11-06T14:58:23", "mtime": "2026-11-06T15:00:00",
		"custom_data": {"a_idc": "IDC-A", "z_idc": "IDC-Z", "a_device": "A1", "a_port": "p1", "z_device": "Z1", "z_port": "p2"},
		"xflow_instance": {"nodes": [
			{"node_name_cn": "老节点", "state": "ready", "mtime": "2026-11-06T14:59:00+08:00"},
			{"node_name_cn": "A 机房处理", "state": "running", "mtime": "2026-11-06T15:00:00+08:00"}
		]},
		"xflow_ins": {"xflow_ticket_id": 42}
	}`)
	ticket, e := LinkRecovery{}.Normalize(RawTicket{ID: "42", Data: raw})
	if e != nil {
		t.Fatal(e)
	}
	if ticket.Status != "进行中" || ticket.Node != "A 机房处理" {
		t.Fatalf("status=%q node=%q", ticket.Status, ticket.Node)
	}
	if ticket.UpstreamID != "42" {
		t.Fatalf("upstream_id=%q", ticket.UpstreamID)
	}
	// 列表形态用 running_nodes 给当前节点。
	listed := json.RawMessage(`{"id": 43, "state": "running", "name": "ibn_recovery_link",
		"applicant": {"username": "u1"}, "running_nodes": [{"name": "A-end DCT handled", "sino": "A 机房处理"}]}`)
	ticket, e = LinkRecovery{}.Normalize(RawTicket{ID: "43", Data: listed})
	if e != nil {
		t.Fatal(e)
	}
	if ticket.Status != "进行中" || ticket.Node != "A 机房处理" {
		t.Fatalf("列表形态 status=%q node=%q", ticket.Status, ticket.Node)
	}
}

func TestLinkRecoveryStatusMapping(t *testing.T) {
	for in, want := range map[int]string{1: "进行中", 2: "已失败", 3: "已完成", 4: "已终止", 5: "已取消", 6: "已关闭"} {
		raw, _ := json.Marshal(in)
		if got := linkStatus(raw); got != want {
			t.Fatalf("整型 state %d => %q，期望 %q", in, got, want)
		}
	}
	if got := linkStatus(json.RawMessage("99")); got != "未知(99)" {
		t.Fatalf("未知整型 => %q", got)
	}
	// 列表接口给字符串枚举，与整型映射必须落到同一套中文标签。
	for in, want := range map[string]string{"running": "进行中", "failed": "已失败", "finished": "已完成", "terminated": "已终止", "revoked": "已取消", "closed": "已关闭"} {
		raw, _ := json.Marshal(in)
		if got := linkStatus(raw); got != want {
			t.Fatalf("字符串 state %q => %q，期望 %q", in, got, want)
		}
	}
	if got := linkStatus(json.RawMessage(`"whatever"`)); got != "whatever" {
		t.Fatalf("未知字符串 => %q", got)
	}
	if got := linkStatus(nil); got != "未知" {
		t.Fatalf("空 state => %q", got)
	}
}

func TestLinkRecoveryList(t *testing.T) {
	var seen []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Query())
		if r.URL.Path != "/app/compass/job/search" {
			t.Errorf("路径=%s", r.URL.Path)
		}
		if r.URL.Query().Get("page") == "1" {
			// 首页带上 next，验证会继续翻页
			body := readFixture(t, "link_recovery_list.json")
			body = []byte(strings.Replace(string(body), `"next": null`, `"next": "https://xflow.bytedance.net/app/compass/job/search?page=2"`, 1))
			_, _ = w.Write(body)
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"id":3000000002,"name":"ibn_recovery_link","state":"finished","updated":"2026-09-01T10:00:00.000000+08:00","applicant":{"username":"older"},"variables":[]}],"next":null}`))
	}))
	defer srv.Close()
	s := newSession(t, srv.URL)

	all, e := LinkRecovery{}.List(context.Background(), s, time.Time{})
	if e != nil {
		t.Fatal(e)
	}
	// 巡检工单被 process 过滤掉，翻页拿到第二页的旧单。
	if len(all) != 4 {
		t.Fatalf("全量取到 %d 条：%+v", len(all), all)
	}
	if all[0].ID != "3763916612" || all[1].ID != "3826377476" || all[3].ID != "3000000002" {
		t.Fatalf("顺序/内容不符：%v %v %v", all[0].ID, all[1].ID, all[3].ID)
	}
	if len(seen) != 2 {
		t.Fatalf("翻页请求 %d 次", len(seen))
	}
	for _, q := range seen {
		if q.Get("process") != "ibn_recovery_link" || q.Get("page_size") != "20" {
			t.Fatalf("查询参数不符：%v", q)
		}
	}

	// since 之后没有新记录时，遇到旧单就停止翻页。
	seen = nil
	since := time.Date(2026, 11, 1, 0, 0, 0, 0, time.FixedZone("CST", 8*3600))
	recent, e := LinkRecovery{}.List(context.Background(), s, since)
	if e != nil {
		t.Fatal(e)
	}
	if len(recent) != 2 || recent[0].ID != "3763916612" || recent[1].ID != "3826377476" {
		t.Fatalf("since 过滤不符：%+v", recent)
	}
	if len(seen) != 1 {
		t.Fatalf("since 命中后不该继续翻页，实际 %d 次", len(seen))
	}
}

func TestLinkRecoveryListErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":0,"msg":"Unauthorized","data":"https://onenet.bytedance.net/login"}`))
	}))
	defer srv.Close()
	if _, e := (LinkRecovery{}).List(context.Background(), newSession(t, srv.URL), time.Time{}); e != upstream.ErrSession {
		t.Fatalf("401 未映射为会话失效：%v", e)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html>oops</html>`))
	}))
	defer bad.Close()
	if _, e := (LinkRecovery{}).List(context.Background(), newSession(t, bad.URL), time.Time{}); e == nil || !strings.Contains(e.Error(), "有效 JSON") {
		t.Fatalf("非 JSON 未拒绝：%v", e)
	}
	if _, e := (LinkRecovery{}).List(context.Background(), nil, time.Time{}); e == nil {
		t.Fatal("缺少会话未拒绝")
	}
}

func TestLinkRecoveryDetail(t *testing.T) {
	envelope := readFixture(t, "link_recovery_ticket.json")
	var gotPath, gotAccept, gotCookie string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAccept, gotCookie = r.URL.Path, r.Header.Get("Accept"), r.Header.Get("Cookie")
		_, _ = w.Write(envelope)
	}))
	defer srv.Close()
	plain, e := upstream.NewSession(model.UpstreamAccount{BusinessBase: srv.URL}, "", srv.Client())
	if e != nil {
		t.Fatal(e)
	}
	plain.Jar.SetCookies(mustURL(t, srv.URL), []*http.Cookie{{Name: "ibn", Value: "v1"}})
	raw, e := LinkRecovery{}.Detail(context.Background(), plain, "3826377476")
	if e != nil {
		t.Fatal(e)
	}
	if gotPath != "/proxy/ics-ibn/api/v1/ticketcenter/dora/ticket_detail/3826377476" {
		t.Fatalf("path=%q", gotPath)
	}
	if gotAccept != "application/json" || !strings.Contains(gotCookie, "ibn=v1") {
		t.Fatalf("accept=%q cookie=%q", gotAccept, gotCookie)
	}
	if raw.ID != "3826377476" || len(raw.Data) == 0 {
		t.Fatalf("raw=%+v", raw)
	}
	// data 里存的是工单对象本身，不含外层 code/msg 包装。
	var probe map[string]json.RawMessage
	if e = json.Unmarshal(raw.Data, &probe); e != nil {
		t.Fatal(e)
	}
	if _, ok := probe["xflow_ins"]; !ok {
		t.Fatal("data 未解包")
	}
	if _, ok := probe["code"]; ok {
		t.Fatal("data 残留了外层包装")
	}
}

func TestLinkRecoveryDetailErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"会话失效", http.StatusUnauthorized, `{"code":0,"msg":"Unauthorized","data":"https://onenet.bytedance.net/login"}`, "上游会话已失效"},
		{"接口报错", http.StatusOK, `{"code":500,"msg":"内部错误","data":null}`, "上游接口错误：内部错误"},
		{"无数据", http.StatusOK, `{"code":0,"msg":"Success","data":null}`, "上游未返回工单数据"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			_, e := LinkRecovery{}.Detail(context.Background(), newSession(t, srv.URL), "1")
			if e == nil || !strings.Contains(e.Error(), tc.want) {
				t.Fatalf("错误=%v，期望包含 %q", e, tc.want)
			}
		})
	}
	if _, e := (LinkRecovery{}).Detail(context.Background(), nil, "1"); e == nil {
		t.Fatal("缺少会话未拒绝")
	}
	if _, e := (LinkRecovery{}).Detail(context.Background(), newSession(t, ""), "1"); e == nil || !strings.Contains(e.Error(), "business_base") {
		t.Fatalf("缺少 business_base 未拒绝：%v", e)
	}
	if _, e := (LinkRecovery{}).Detail(context.Background(), newSession(t, "https://x"), "  "); e == nil {
		t.Fatal("空工单号未拒绝")
	}
}
