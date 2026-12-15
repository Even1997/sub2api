package handler

import (
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/campaign"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *CampaignHandler) Ranch(c *gin.Context) {
	uid, ok := campaignActor(c)
	if !ok {
		return
	}
	role, _ := middleware.GetUserRoleFromContext(c)
	var a *campaign.RanchAction
	if c.Request.Method == http.MethodPost {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
		a = &campaign.RanchAction{}
		if c.ShouldBindJSON(a) != nil || a.Action == "" {
			response.BadRequest(c, "牧场操作无效")
			return
		}
	}
	v, err := h.service.Ranch(c.Request.Context(), uid, role == service.RoleAdmin, a)
	campaignResult(c, v, err)
}
func (h *CampaignHandler) RanchAdmin(c *gin.Context) {
	uid, ok := campaignActor(c)
	if !ok {
		return
	}
	var a *campaign.RanchShop
	if c.Request.Method == http.MethodPut {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
		a = &campaign.RanchShop{}
		if c.ShouldBindJSON(a) != nil {
			response.BadRequest(c, "请检查牧场设置")
			return
		}
	}
	v, err := h.service.RanchAdmin(c.Request.Context(), uid, a)
	campaignResult(c, v, err)
}
