package notifier

import (
	"strings"

	"github.com/reputationly/ticket-hub/internal/model"
)

// AppendEmailFields 把超级管理员配置的「自定义邮箱字段」追加到邮件正文末尾。
// 只用于邮件渠道（dispatch 的 email 聚合分支调用）；没有字段时原样返回。
func AppendEmailFields(content string, fields []model.EmailField) string {
	var b strings.Builder
	for _, f := range fields {
		name := strings.TrimSpace(f.Name)
		if name == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(name)
		b.WriteString("：")
		b.WriteString(f.Value)
	}
	if b.Len() == 0 {
		return content
	}
	return strings.TrimRight(content, "\n") + "\n\n" + b.String() + "\n"
}
