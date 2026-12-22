package api

import (
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/reputationly/ticket-hub/internal/model"
	"gorm.io/gorm"
)

// emailFieldRoutes 正则配置：仅管理员分组（admin）可访问。
func (s *Server) emailFieldRoutes(admin *gin.RouterGroup) {
	admin.GET("/email-fields", s.listEmailFields)
	admin.POST("/email-fields", s.createEmailField)
	admin.PUT("/email-fields/:id", s.updateEmailField)
	admin.DELETE("/email-fields/:id", s.deleteEmailField)
}

type emailFieldInput struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func (in *emailFieldInput) validate() string {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return "字段名不能为空"
	}
	if len([]rune(in.Name)) > 100 {
		return "字段名不能超过 100 个字符"
	}
	if len([]rune(in.Value)) > 2000 {
		return "内容不能超过 2000 个字符"
	}
	return ""
}

func (s *Server) listEmailFields(c *gin.Context) {
	var rows []model.EmailField
	if e := s.db.WithContext(c.Request.Context()).Order("id").Find(&rows).Error; e != nil {
		internal(c)
		return
	}
	ok(c, gin.H{"items": rows, "total": len(rows)})
}

func (s *Server) createEmailField(c *gin.Context) {
	var req emailFieldInput
	if e := c.ShouldBindJSON(&req); e != nil {
		fail(c, 400, "invalid_request", "请求参数不正确")
		return
	}
	if msg := req.validate(); msg != "" {
		fail(c, 400, "invalid_request", msg)
		return
	}
	row := model.EmailField{Name: req.Name, Value: req.Value}
	e := s.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if e := tx.Create(&row).Error; e != nil {
			return e
		}
		return audit(tx, c, "新增自定义邮箱字段", row.Name)
	})
	if e != nil {
		internal(c)
		return
	}
	ok(c, row)
}

func (s *Server) updateEmailField(c *gin.Context) {
	id, e := strconv.ParseUint(c.Param("id"), 10, 64)
	if e != nil {
		fail(c, 400, "invalid_request", "字段 ID 不正确")
		return
	}
	var req emailFieldInput
	if e := c.ShouldBindJSON(&req); e != nil {
		fail(c, 400, "invalid_request", "请求参数不正确")
		return
	}
	if msg := req.validate(); msg != "" {
		fail(c, 400, "invalid_request", msg)
		return
	}
	var row model.EmailField
	if e := s.db.WithContext(c.Request.Context()).First(&row, uint(id)).Error; e != nil {
		if e == gorm.ErrRecordNotFound {
			fail(c, 404, "not_found", "字段不存在")
			return
		}
		internal(c)
		return
	}
	oldName := row.Name
	row.Name, row.Value = req.Name, req.Value
	e = s.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if e := tx.Save(&row).Error; e != nil {
			return e
		}
		target := oldName
		if req.Name != oldName {
			target = oldName + " → " + req.Name
		}
		return audit(tx, c, "修改自定义邮箱字段", target)
	})
	if e != nil {
		internal(c)
		return
	}
	ok(c, row)
}

func (s *Server) deleteEmailField(c *gin.Context) {
	id, e := strconv.ParseUint(c.Param("id"), 10, 64)
	if e != nil {
		fail(c, 400, "invalid_request", "字段 ID 不正确")
		return
	}
	var row model.EmailField
	if e := s.db.WithContext(c.Request.Context()).First(&row, uint(id)).Error; e != nil {
		if e == gorm.ErrRecordNotFound {
			fail(c, 404, "not_found", "字段不存在")
			return
		}
		internal(c)
		return
	}
	e = s.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if e := tx.Delete(&row).Error; e != nil {
			return e
		}
		return audit(tx, c, "删除自定义邮箱字段", row.Name)
	})
	if e != nil {
		internal(c)
		return
	}
	ok(c, nil)
}
