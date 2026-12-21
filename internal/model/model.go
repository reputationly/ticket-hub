package model

import "time"

type User struct {
	ID           uint       `json:"id" gorm:"primaryKey"`
	Username     string     `json:"username" gorm:"uniqueIndex;size:64;not null"`
	PasswordHash string     `json:"-" gorm:"not null"`
	DisplayName  string     `json:"display_name"`
	Role         string     `json:"role" gorm:"size:16;not null"`
	Phone        string     `json:"phone"`
	Email        string     `json:"email"`
	FeishuOpenID string     `json:"feishu_open_id"`
	Enabled      bool       `json:"enabled"`
	AuthVersion  uint       `json:"-"`
	LastLoginAt  *time.Time `json:"last_login_at"`
	LastLoginIP  string     `json:"last_login_ip" gorm:"size:64"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

type Setting struct {
	Key       string    `json:"key" gorm:"primaryKey;size:64"`
	Value     string    `json:"value" gorm:"type:text;not null"`
	UpdatedAt time.Time `json:"updated_at"`
}

type AuditLog struct {
	ID     uint `json:"id" gorm:"primaryKey"`
	UserID uint `json:"user_id" gorm:"index"`
	// Username 直接落库：登录失败时还没有可信的用户记录，靠它追溯尝试的账号。
	Username  string `json:"username" gorm:"size:64;index"`
	Action    string `json:"action" gorm:"size:64;index"`
	Target    string `json:"target"`
	IP        string `json:"ip" gorm:"size:64;index"`
	UserAgent string `json:"user_agent" gorm:"size:256"`
	// 设备定位工具「设备修改」审计的前后值（Field/BeforeValue/AfterValue/Reason），其它审计留空。
	Field       string    `json:"field,omitempty" gorm:"size:128"`
	BeforeValue string    `json:"before,omitempty" gorm:"type:text"`
	AfterValue  string    `json:"after,omitempty" gorm:"type:text"`
	Reason      string    `json:"reason,omitempty" gorm:"type:text"`
	CreatedAt   time.Time `json:"created_at" gorm:"index"`
}
