package model

import "time"

// EmailField 是超级管理员配置的「自定义邮箱字段」：字段名 + 内容。
// 按 ID 顺序附加到通知邮件正文末尾（邮箱渠道专用）。
type EmailField struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	Name      string    `json:"name" gorm:"size:128;not null"`
	Value     string    `json:"value" gorm:"type:text;not null"`
	UpdatedAt time.Time `json:"updated_at"`
}
