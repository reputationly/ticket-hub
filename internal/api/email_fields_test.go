package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestEmailFieldAdminCRUD(t *testing.T) {
	f := setup(t)
	admin := loginAs(t, f.router, "admin", testPassword)
	create(t, f, admin, "fielduser", "user")
	member := loginAs(t, f.router, "fielduser", testPassword)

	// 仅管理员可用
	status(t, request(t, f.router, "GET", "/api/admin/email-fields", "", member), 403)
	status(t, request(t, f.router, "GET", "/api/admin/email-fields", "", admin), 200)

	// 新增
	w := request(t, f.router, "POST", "/api/admin/email-fields", `{"name":"自定义字段A","value":"值A"}`, admin)
	status(t, w, 200)
	id := responseID(t, w)
	if !strings.Contains(w.Body.String(), `"自定义字段A"`) {
		t.Fatal(w.Body.String())
	}
	// 字段名不能为空；内容超长拒绝
	status(t, request(t, f.router, "POST", "/api/admin/email-fields", `{"name":" ","value":"x"}`, admin), 400)
	status(t, request(t, f.router, "POST", "/api/admin/email-fields", `{"name":"x","value":"`+strings.Repeat("字", 2001)+`"}`, admin), 400)

	// 修改字段名和内容
	w = request(t, f.router, "PUT", fmt.Sprintf("/api/admin/email-fields/%d", id), `{"name":"自定义字段A改","value":"现场值A"}`, admin)
	status(t, w, 200)
	if !strings.Contains(w.Body.String(), `"自定义字段A改"`) || !strings.Contains(w.Body.String(), `"现场值A"`) {
		t.Fatal(w.Body.String())
	}

	// 列表里是修改后的值
	w = request(t, f.router, "GET", "/api/admin/email-fields", "", admin)
	status(t, w, 200)
	var got struct {
		Data struct {
			Items []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"items"`
		} `json:"data"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &got); e != nil || len(got.Data.Items) != 1 || got.Data.Items[0].Name != "自定义字段A改" || got.Data.Items[0].Value != "现场值A" {
		t.Fatalf("列表不对：%s", w.Body.String())
	}

	// 审计有记录
	if !strings.Contains(mustAuditText(t, f), "自定义邮箱字段") {
		t.Fatal("缺少自定义邮箱字段审计")
	}
	// 删除
	status(t, request(t, f.router, "DELETE", fmt.Sprintf("/api/admin/email-fields/%d", id), "", admin), 200)
	status(t, request(t, f.router, "PUT", fmt.Sprintf("/api/admin/email-fields/%d", id), `{"name":"x","value":"y"}`, admin), 404)
}

func mustAuditText(t *testing.T, f *fixture) string {
	t.Helper()
	var n int64
	if e := f.db.Table("audit_logs").Where("action LIKE ?", "%自定义邮箱字段%").Count(&n).Error; e != nil {
		t.Fatal(e)
	}
	if n == 0 {
		return ""
	}
	return "自定义邮箱字段"
}
