package api

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/reputationly/ticket-hub/internal/model"
)

// 工单详情接口返回 Bullbat 系统链接（来自 tickethub 采集器绑定的上游账号地址）。
func TestTicketDetailUpstreamLink(t *testing.T) {
	f := setup(t)
	admin := loginAs(t, f.router, "admin", testPassword)
	acc := model.UpstreamAccount{Name: "Bullbat", Type: "token", BusinessBase: "http://10.0.0.9:65301"}
	if e := f.db.Create(&acc).Error; e != nil {
		t.Fatal(e)
	}
	if e := f.db.Create(&model.Collector{Kind: "tickethub", Name: "代维工单", Enabled: true, UpstreamAccountID: acc.ID}).Error; e != nil {
		t.Fatal(e)
	}
	tk := model.Ticket{Kind: "tickethub", UpstreamID: "5", Title: "测试工单", Status: "待维修", Raw: json.RawMessage(`{"sn":"SN5","source":"Manual","creator":"alto","operator":"alto","fault_points":[{"type":"NIC","detail":"err"}],"repair_records":[],"ticket_logs":[]}`)}
	if e := f.db.Create(&tk).Error; e != nil {
		t.Fatal(e)
	}
	w := request(t, f.router, "GET", "/api/tickets/"+strconv.FormatUint(uint64(tk.ID), 10), "", admin)
	status(t, w, 200)
	if !strings.Contains(w.Body.String(), `"upstream_link":"http://10.0.0.9:65301/ticket-hub/detail/5"`) {
		t.Fatalf("详情没有 Bullbat 链接：%s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"sn":"SN5"`) {
		t.Fatalf("原始字段没带出来：%s", w.Body.String())
	}
}
