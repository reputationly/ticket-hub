package api

import (
	"strconv"
	"strings"
	"testing"
)

func TestEmailRecipientAdminCRUD(t *testing.T) {
	f := setup(t)
	admin := loginAs(t, f.router, "admin", testPassword)
	create(t, f, admin, "recipientuser", "user")
	member := loginAs(t, f.router, "recipientuser", testPassword)

	// 仅管理员
	status(t, request(t, f.router, "GET", "/api/admin/email-recipients", "", member), 403)
	status(t, request(t, f.router, "GET", "/api/admin/email-recipients", "", admin), 200)

	// 新增主送
	w := request(t, f.router, "POST", "/api/admin/email-recipients", `{"email":"ops@example.com","kind":"to"}`, admin)
	status(t, w, 200)
	id := responseID(t, w)
	// 校验
	status(t, request(t, f.router, "POST", "/api/admin/email-recipients", `{"email":"bad-email","kind":"cc"}`, admin), 400)
	status(t, request(t, f.router, "POST", "/api/admin/email-recipients", `{"email":"a@example.com","kind":"bcc"}`, admin), 400)
	// 重复邮箱
	status(t, request(t, f.router, "POST", "/api/admin/email-recipients", `{"email":"OPS@example.com","kind":"cc"}`, admin), 409)

	// 新增抄送
	w = request(t, f.router, "POST", "/api/admin/email-recipients", `{"email":"cc-one@example.com","kind":"cc"}`, admin)
	status(t, w, 200)
	cid := responseID(t, w)
	// 修改类型与地址
	w = request(t, f.router, "PUT", "/api/admin/email-recipients/"+strconv.FormatUint(uint64(cid), 10), `{"email":"cc-one@example.com","kind":"to"}`, admin)
	status(t, w, 200)
	if !strings.Contains(w.Body.String(), `"kind":"to"`) {
		t.Fatal(w.Body.String())
	}
	// 设置为与已有邮箱重复 → 409
	status(t, request(t, f.router, "PUT", "/api/admin/email-recipients/"+strconv.FormatUint(uint64(id), 10), `{"email":"cc-one@example.com","kind":"to"}`, admin), 409)
	// 删除
	status(t, request(t, f.router, "DELETE", "/api/admin/email-recipients/"+strconv.FormatUint(uint64(cid), 10), "", admin), 200)
	w = request(t, f.router, "GET", "/api/admin/email-recipients", "", admin)
	status(t, w, 200)
	if strings.Contains(w.Body.String(), "cc-one@example.com") || !strings.Contains(w.Body.String(), "ops@example.com") {
		t.Fatal(w.Body.String())
	}
	var auditCount int64
	if e := f.db.Table("audit_logs").Where("action LIKE ?", "%邮件收件人%").Count(&auditCount).Error; e != nil || auditCount == 0 {
		t.Fatalf("缺少邮件收件人审计：%v %d", e, auditCount)
	}
}
