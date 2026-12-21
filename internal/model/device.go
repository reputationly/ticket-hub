package model

import "time"

// Device 是「设备定位工具」的一台设备台账（来源：KT 项目设备 SN/MAC 收集表 + LLD）。
// Data 存原始工具的设备对象 JSON（name/type/ips/macs/conns/account… 全量字段）。
type Device struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Name      string    `gorm:"size:255;uniqueIndex;not null" json:"name"`
	Data      string    `gorm:"type:text;not null" json:"data"`
	UpdatedAt time.Time `json:"updated_at"`
}

// DeviceMeta 存设备定位工具的整体元数据（generated/sources/stats/racks/rackDevices）。
type DeviceMeta struct {
	ID        uint   `gorm:"primaryKey"`
	Data      string `gorm:"type:text;not null"`
	UpdatedAt time.Time
}
