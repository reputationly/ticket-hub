package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/reputationly/ticket-hub/internal/model"
)

func TestDeviceEditAudit(t *testing.T) {
	f := setup(t)
	admin := loginAs(t, f.router, "admin", testPassword)
	create(t, f, admin, "devuser", "user")
	user := loginAs(t, f.router, "devuser", testPassword)

	data := `{"id":1,"name":"dev1","type":"CPU 计算刀片","cabinet":"A-04","u":"14","sn":"OLD-SN",` +
		`"ips":[{"label":"业务面（正式）","addr":"10.0.0.1","src":"x"}],` +
		`"macs":[{"label":"SLOT1-1 MAC","raw":"aa:bb:cc:dd:ee:ff","norm":"aabbccddeeff"}],` +
		`"account":{"user":"Administrator","pass":"Admin@9000","hint":"h"}}`
	if e := f.db.Create(&model.Device{ID: 1, Name: "dev1", Data: data}).Error; e != nil {
		t.Fatal(e)
	}
	if e := f.db.Create(&model.DeviceMeta{ID: 1, Data: `{"generated":"2026-12-08"}`}).Error; e != nil {
		t.Fatal(e)
	}

	// 未登录不可访问
	status(t, request(t, f.router, "GET", "/api/devices", "", nil), 401)
	// 普通登录用户可读
	w := request(t, f.router, "GET", "/api/devices", "", user)
	status(t, w, 200)
	if !strings.Contains(w.Body.String(), `"generated":"2026-12-08"`) || !strings.Contains(w.Body.String(), `"dev1"`) {
		t.Fatal(w.Body.String())
	}

	// 普通用户也可以改；修改人取登录用户；before/after 写进审计
	w = request(t, f.router, "PUT", "/api/devices/1", `{"op":"sn","value":"NEW-SN","reason":"资产核对"}`, user)
	status(t, w, 200)
	var row model.Device
	f.db.First(&row, 1)
	if !strings.Contains(row.Data, `"sn":"NEW-SN"`) {
		t.Fatalf("SN 未更新：%s", row.Data)
	}
	var al model.AuditLog
	if e := f.db.Where("action = ?", "设备修改").First(&al).Error; e != nil {
		t.Fatal(e)
	}
	if al.Username != "devuser" || al.Target != "dev1" || al.Field != "设备 SN" || al.BeforeValue != "OLD-SN" || al.AfterValue != "NEW-SN" || al.Reason != "资产核对" {
		t.Fatalf("审计不对：%+v", al)
	}

	// 修改原因必填
	status(t, request(t, f.router, "PUT", "/api/devices/1", `{"op":"sn","value":"X","reason":"  "}`, user), 400)

	// IP 清空
	w = request(t, f.router, "PUT", "/api/devices/1", `{"op":"ip","label":"业务面（正式）","value":"","reason":"地址重规划"}`, user)
	status(t, w, 200)
	// MAC 修改（norm 重新计算）
	w = request(t, f.router, "PUT", "/api/devices/1", `{"op":"mac","label":"SLOT1-1 MAC","value":"AA-BB-CC-DD-EE-FF","reason":"标签重打"}`, user)
	status(t, w, 200)
	if !strings.Contains(w.Body.String(), `"norm":"aabbccddeeff"`) {
		t.Fatal(w.Body.String())
	}
	// 账号：密码留空 = 不改原密码
	w = request(t, f.router, "PUT", "/api/devices/1", `{"op":"account","user":"root","pass":"","reason":"账号调整"}`, user)
	status(t, w, 200)
	if !strings.Contains(w.Body.String(), `"pass":"Admin@9000"`) {
		t.Fatal("密码留空应保持原密码：", w.Body.String())
	}
	// 账号留空 = 清除账号密码
	w = request(t, f.router, "PUT", "/api/devices/1", `{"op":"account","user":"","reason":"清除"}`, user)
	status(t, w, 200)
	f.db.First(&row, 1)
	if strings.Contains(row.Data, `"account"`) {
		t.Fatalf("账号未清除：%s", row.Data)
	}

	// 修改日志：按设备过滤，含前后值
	w = request(t, f.router, "GET", "/api/devices/changes?device=dev1", "", user)
	status(t, w, 200)
	if !strings.Contains(w.Body.String(), `"before":"10.0.0.1"`) || !strings.Contains(w.Body.String(), `"after":"（清除）"`) {
		t.Fatal(w.Body.String())
	}
	var total struct {
		Data struct {
			Total int   `json:"total"`
			Items []any `json:"items"`
		} `json:"data"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &total); e != nil || total.Data.Total != 5 {
		t.Fatalf("修改日志条数：%s", w.Body.String())
	}
}
