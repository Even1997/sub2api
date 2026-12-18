package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *SettingHandler) GetOpenAIWSContinuity(c *gin.Context) {
	p, err := h.settingService.GetOpenAIWSContinuity(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	h.wsContinuityResponse(c, p)
}

func (h *SettingHandler) UpdateOpenAIWSContinuity(c *gin.Context) {
	var p service.OpenAIWSContinuitySettings
	if err := c.ShouldBindJSON(&p); err != nil || p.GroupIDs == nil || p.APIKeyIDs == nil {
		response.BadRequest(c, "Expected group_ids and api_key_ids arrays and boolean recovery settings")
		return
	}
	if err := p.Validate(); err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	if err := h.settingService.SetOpenAIWSContinuity(c.Request.Context(), p); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	h.wsContinuityResponse(c, p)
}

func (h *SettingHandler) wsContinuityResponse(c *gin.Context, p service.OpenAIWSContinuitySettings) {
	httpReady, pool, history := h.settingService.OpenAIWSContinuityPrerequisites(c.Request.Context())
	response.Success(c, struct {
		service.OpenAIWSContinuitySettings
		HTTPReady    bool `json:"http_ready"`
		PoolReady    bool `json:"pool_ready"`
		HistoryReady bool `json:"history_ready"`
	}{p, httpReady, pool, history})
}
