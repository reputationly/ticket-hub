package api

import (
	"net/mail"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/reputationly/ticket-hub/internal/model"
	"gorm.io/gorm"
)

// emailRecipientRoutes 邮件收件人配置：仅管理员可访问。
func (s *Server) emailRecipientRoutes(admin *gin.RouterGroup) {
	admin.GET("/email-recipients", s.listEmailRecipients)
	admin.POST("/email-recipients", s.createEmailRecipient)
	admin.PUT("/email-recipients/:id", s.updateEmailRecipient)
	admin.DELETE("/email-recipients/:id", s.deleteEmailRecipient)
}

type emailRecipientInput struct {
	Email string `json:"email"`
	Kind  string `json:"kind"` // to 主送 / cc 抄送
}

func (in *emailRecipientInput) validate() string {
	in.Email = strings.TrimSpace(in.Email)
	if in.Email == "" {
		return "邮箱地址不能为空"
	}
	addr, e := mail.ParseAddress(in.Email)
	if e != nil || addr.Address != in.Email {
		return "邮箱格式不正确"
	}
	if in.Kind != "to" && in.Kind != "cc" {
		return "类型必须为主送或抄送"
	}
	return ""
}

func (s *Server) emailRecipientTaken(c *gin.Context, email string, excludeID uint) (bool, error) {
	q := s.db.WithContext(c.Request.Context()).Model(&model.EmailRecipient{}).Where("LOWER(email) = LOWER(?)", email)
	if excludeID != 0 {
		q = q.Where("id <> ?", excludeID)
	}
	var n int64
	e := q.Count(&n).Error
	return n > 0, e
}

func (s *Server) listEmailRecipients(c *gin.Context) {
	var rows []model.EmailRecipient
	if e := s.db.WithContext(c.Request.Context()).Order("id").Find(&rows).Error; e != nil {
		internal(c)
		return
	}
	ok(c, gin.H{"items": rows, "total": len(rows)})
}

func (s *Server) createEmailRecipient(c *gin.Context) {
	var req emailRecipientInput
	if e := c.ShouldBindJSON(&req); e != nil {
		fail(c, 400, "invalid_request", "请求参数不正确")
		return
	}
	if msg := req.validate(); msg != "" {
		fail(c, 400, "invalid_request", msg)
		return
	}
	if taken, e := s.emailRecipientTaken(c, req.Email, 0); e != nil {
		internal(c)
		return
	} else if taken {
		fail(c, 409, "conflict", "该邮箱已在列表中")
		return
	}
	row := model.EmailRecipient{Email: req.Email, Kind: req.Kind}
	e := s.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if e := tx.Create(&row).Error; e != nil {
			return e
		}
		return audit(tx, c, "新增邮件收件人", row.Email)
	})
	if e != nil {
		internal(c)
		return
	}
	ok(c, row)
}

func (s *Server) updateEmailRecipient(c *gin.Context) {
	id, e := strconv.ParseUint(c.Param("id"), 10, 64)
	if e != nil {
		fail(c, 400, "invalid_request", "收件人 ID 不正确")
		return
	}
	var req emailRecipientInput
	if e := c.ShouldBindJSON(&req); e != nil {
		fail(c, 400, "invalid_request", "请求参数不正确")
		return
	}
	if msg := req.validate(); msg != "" {
		fail(c, 400, "invalid_request", msg)
		return
	}
	var row model.EmailRecipient
	if e := s.db.WithContext(c.Request.Context()).First(&row, uint(id)).Error; e != nil {
		if e == gorm.ErrRecordNotFound {
			fail(c, 404, "not_found", "收件人不存在")
			return
		}
		internal(c)
		return
	}
	if taken, e := s.emailRecipientTaken(c, req.Email, row.ID); e != nil {
		internal(c)
		return
	} else if taken {
		fail(c, 409, "conflict", "该邮箱已在列表中")
		return
	}
	oldEmail, oldKind := row.Email, row.Kind
	row.Email, row.Kind = req.Email, req.Kind
	e = s.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if e := tx.Save(&row).Error; e != nil {
			return e
		}
		target := row.Email
		if oldEmail != row.Email || oldKind != row.Kind {
			target = oldEmail + "（" + oldKind + ") → " + row.Email + "（" + row.Kind + "）"
		}
		return audit(tx, c, "修改邮件收件人", target)
	})
	if e != nil {
		internal(c)
		return
	}
	ok(c, row)
}

func (s *Server) deleteEmailRecipient(c *gin.Context) {
	id, e := strconv.ParseUint(c.Param("id"), 10, 64)
	if e != nil {
		fail(c, 400, "invalid_request", "收件人 ID 不正确")
		return
	}
	var row model.EmailRecipient
	if e := s.db.WithContext(c.Request.Context()).First(&row, uint(id)).Error; e != nil {
		if e == gorm.ErrRecordNotFound {
			fail(c, 404, "not_found", "收件人不存在")
			return
		}
		internal(c)
		return
	}
	e = s.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if e := tx.Delete(&row).Error; e != nil {
			return e
		}
		return audit(tx, c, "删除邮件收件人", row.Email)
	})
	if e != nil {
		internal(c)
		return
	}
	ok(c, nil)
}
