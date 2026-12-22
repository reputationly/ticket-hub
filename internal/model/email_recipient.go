package model

import "time"

// EmailRecipient 是超级管理员配置的「邮件收件人」：
// Kind = "to" 永久追加到邮件主送末尾；Kind = "cc" 放入抄送（Cc）。
type EmailRecipient struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	Email     string    `json:"email" gorm:"size:254;uniqueIndex;not null"`
	Kind      string    `json:"kind" gorm:"size:8;not null"`
	UpdatedAt time.Time `json:"updated_at"`
}
