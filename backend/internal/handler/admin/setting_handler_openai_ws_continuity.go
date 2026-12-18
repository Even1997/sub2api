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
	var input struct {
		HTTP    *bool `json:"http_recovery"`
		Turn    *bool `json:"turn_recovery"`
		History *bool `json:"history_recovery"`
	}
	if err := c.ShouldBindJSON(&input); err != nil || (input.HTTP == nil && input.Turn == nil && input.History == nil) {
		response.BadRequest(c, "Expected at least one boolean recovery setting")
		return
	}
	p := service.OpenAIWSContinuitySettings{
		HTTPRecovery:    input.HTTP != nil && *input.HTTP,
		TurnRecovery:    input.Turn != nil && *input.Turn,
		HistoryRecovery: input.History != nil && *input.History,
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
