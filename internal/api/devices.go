package api

import (
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/reputationly/ticket-hub/internal/model"
	"gorm.io/gorm"
)

func (s *Server) deviceRoutes(secured *gin.RouterGroup) {
	secured.GET("/devices", s.listDevices)
	secured.GET("/devices/changes", s.deviceChanges)
	secured.PUT("/devices/:id", s.updateDevice)
}

// listDevices 返回全部设备台账 + 元数据（初始快照）。登录用户均可查看。
func (s *Server) listDevices(c *gin.Context) {
	ctx := c.Request.Context()
	var rows []model.Device
	if e := s.db.WithContext(ctx).Order("id").Find(&rows).Error; e != nil {
		internal(c)
		return
	}
	devices := make([]json.RawMessage, 0, len(rows))
	for _, row := range rows {
		devices = append(devices, json.RawMessage(row.Data))
	}
	meta := json.RawMessage(`{}`)
	var dm model.DeviceMeta
	e := s.db.WithContext(ctx).First(&dm, 1).Error
	if e == nil {
		meta = json.RawMessage(dm.Data)
	} else if !errors.Is(e, gorm.ErrRecordNotFound) {
		internal(c)
		return
	}
	ok(c, gin.H{"devices": devices, "meta": meta})
}

// deviceChanges 返回设备修改的审计日志（设备定位页的「变更日志」/ CSV 用）。
func (s *Server) deviceChanges(c *gin.Context) {
	ctx := c.Request.Context()
	device := strings.TrimSpace(c.Query("device"))
	filter := func(db *gorm.DB) *gorm.DB {
		db = db.Model(&model.AuditLog{}).Where("action = ?", "设备修改")
		if device != "" {
			db = db.Where("target = ?", device)
		}
		return db
	}
	var total int64
	if e := filter(s.db.WithContext(ctx)).Count(&total).Error; e != nil {
		internal(c)
		return
	}
	var rows []model.AuditLog
	if e := filter(s.db.WithContext(ctx)).Order("id DESC").Limit(500).Find(&rows).Error; e != nil {
		internal(c)
		return
	}
	ok(c, gin.H{"items": rows, "total": total})
}

type deviceEditReq struct {
	Op     string `json:"op"`    // sn | ip | mac | account
	Label  string `json:"label"` // IP/MAC 的条目标签
	Value  string `json:"value"` // SN / IP / MAC 新值（空 = 清除）
	User   string `json:"user"`  // 账号（账号修改）
	Pass   string `json:"pass"`  // 密码（空 = 不改动原密码；账号留空 = 清除账号密码）
	Reason string `json:"reason"`
}

// updateDevice 修改一台设备的一个字段，并在同一事务里写一条「设备修改」审计
// （修改人 = 当前登录用户，含修改前值/修改后值/修改原因）。
func (s *Server) updateDevice(c *gin.Context) {
	u := currentUser(c)
	id, e := strconv.ParseUint(c.Param("id"), 10, 64)
	if e != nil {
		fail(c, 400, "invalid_request", "设备 ID 不正确")
		return
	}
	var req deviceEditReq
	if e := c.ShouldBindJSON(&req); e != nil {
		fail(c, 400, "invalid_request", "请求参数不正确")
		return
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if req.Reason == "" {
		fail(c, 400, "invalid_request", "请填写修改原因")
		return
	}
	ctx := c.Request.Context()
	var row model.Device
	if e := s.db.WithContext(ctx).First(&row, uint(id)).Error; e != nil {
		if errors.Is(e, gorm.ErrRecordNotFound) {
			fail(c, 404, "not_found", "设备不存在")
			return
		}
		internal(c)
		return
	}
	var data map[string]any
	if e := json.Unmarshal([]byte(row.Data), &data); e != nil {
		internal(c)
		return
	}
	field, before, after, e := applyDeviceEdit(data, &req)
	if e != nil {
		fail(c, 400, "invalid_request", e.Error())
		return
	}
	raw, e := json.Marshal(data)
	if e != nil {
		internal(c)
		return
	}
	change := auditEntry(c, u.ID, u.Username, "设备修改", row.Name)
	change.Field = field
	change.BeforeValue = before
	change.AfterValue = after
	change.Reason = req.Reason
	e = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if e := tx.Model(&model.Device{}).Where("id = ?", row.ID).Updates(map[string]any{"data": string(raw), "updated_at": time.Now()}).Error; e != nil {
			return e
		}
		return tx.Create(&change).Error
	})
	if e != nil {
		internal(c)
		return
	}
	ok(c, gin.H{"device": json.RawMessage(raw), "change": change})
}

var nonHex = regexp.MustCompile(`[^0-9a-fA-F]`)

func deviceStr(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func accountText(a map[string]any) string {
	if a == nil {
		return "（空）"
	}
	user, pass := deviceStr(a["user"]), deviceStr(a["pass"])
	if user == "" && pass == "" {
		return "（空）"
	}
	return user + " / " + pass
}

// applyDeviceEdit 按原工具语义修改设备 JSON 的一个字段，并返回 (字段名, 修改前, 修改后)。
func applyDeviceEdit(data map[string]any, req *deviceEditReq) (field, before, after string, err error) {
	switch req.Op {
	case "sn":
		before = deviceStr(data["sn"])
		val := strings.TrimSpace(req.Value)
		if val == "" {
			delete(data, "sn")
			after = "（清除）"
		} else {
			data["sn"] = val
			after = val
		}
		data["snEdited"] = val != ""
		return "设备 SN", before, after, nil
	case "ip":
		items, _ := data["ips"].([]any)
		for _, it := range items {
			m, ok := it.(map[string]any)
			if !ok || deviceStr(m["label"]) != req.Label {
				continue
			}
			before = deviceStr(m["addr"])
			val := strings.TrimSpace(req.Value)
			m["prevAddr"] = before
			m["addr"] = val
			m["edited"] = true
			after = val
			if val == "" {
				after = "（清除）"
			}
			return "IP · " + req.Label, before, after, nil
		}
		return "", "", "", errors.New("找不到要修改的 IP 记录")
	case "mac":
		items, _ := data["macs"].([]any)
		for _, it := range items {
			m, ok := it.(map[string]any)
			if !ok || deviceStr(m["label"]) != req.Label {
				continue
			}
			before = deviceStr(m["raw"])
			val := strings.TrimSpace(req.Value)
			m["prevRaw"] = before
			m["raw"] = val
			m["norm"] = strings.ToLower(nonHex.ReplaceAllString(val, ""))
			m["edited"] = true
			after = val
			if val == "" {
				after = "（清除）"
			}
			return "MAC · " + req.Label, before, after, nil
		}
		return "", "", "", errors.New("找不到要修改的 MAC 记录")
	case "account":
		var prev map[string]any
		if a, ok := data["account"].(map[string]any); ok {
			prev = a
		}
		before = accountText(prev)
		user := strings.TrimSpace(req.User)
		if user == "" {
			delete(data, "account")
			after = "（清除）"
			return "账号密码", before, after, nil
		}
		pass := req.Pass
		if pass == "" && prev != nil {
			pass = deviceStr(prev["pass"]) // 留空 = 不改动原密码
		}
		hint := "现场录入，非 LLD 开局账户"
		if prev != nil && deviceStr(prev["hint"]) != "" {
			hint = deviceStr(prev["hint"])
		}
		data["account"] = map[string]any{"user": user, "pass": pass, "hint": hint, "edited": true, "prevUser": deviceStr(prev["user"])}
		return "账号密码", before, user + " / " + pass, nil
	default:
		return "", "", "", errors.New("不支持的修改类型")
	}
}
