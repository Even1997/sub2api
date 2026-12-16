package handler

import (
	"database/sql"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/campaign"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
)

type CampaignHandler struct{ service *campaign.Service }

func NewCampaignHandler(db *sql.DB) *CampaignHandler {
	return &CampaignHandler{&campaign.Service{DB: db}}
}

func (h *CampaignHandler) SignupInvite(c *gin.Context) {
	code, _ := c.Cookie("campaign_invite")
	c.Request = c.Request.WithContext(h.service.WithSignupInvite(c.Request.Context(), code))
	c.Next()
}

func campaignActor(c *gin.Context) (int64, bool) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "请登录后重试")
		return 0, false
	}
	return subject.UserID, true
}
func campaignResult(c *gin.Context, v any, err error) {
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, v)
}
func (h *CampaignHandler) User(c *gin.Context) {
	uid, ok := campaignActor(c)
	if !ok {
		return
	}
	data, err := h.service.User(c.Request.Context(), uid)
	campaignResult(c, data, err)
}
func (h *CampaignHandler) Admin(c *gin.Context) {
	var query campaign.AdminQuery
	if c.ShouldBindQuery(&query) != nil {
		response.BadRequest(c, "活动查询条件无效")
		return
	}
	data, err := h.service.Admin(c.Request.Context(), query)
	campaignResult(c, data, err)
}
func (h *CampaignHandler) Save(c *gin.Context) {
	var a campaign.Activity
	if c.ShouldBindJSON(&a) != nil {
		response.BadRequest(c, "活动参数有误")
		return
	}
	id, err := h.service.Save(c.Request.Context(), a)
	campaignResult(c, gin.H{"id": id}, err)
}
func (h *CampaignHandler) SpendAdmin(c *gin.Context) {
	data, err := h.service.SpendAdmin(c.Request.Context())
	campaignResult(c, data, err)
}

func (h *CampaignHandler) SaveSpend(c *gin.Context) {
	var a campaign.SpendCampaign
	if c.ShouldBindJSON(&a) != nil {
		response.BadRequest(c, "消费活动参数有误")
		return
	}
	id, err := h.service.SaveSpend(c.Request.Context(), a)
	campaignResult(c, gin.H{"id": id}, err)
}
func campaignWrite[T any](c *gin.Context, fn func(int64, int64, T) error) {
	uid, ok := campaignActor(c)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	var body T
	if err != nil || id < 1 || c.ShouldBindJSON(&body) != nil {
		response.BadRequest(c, "请求参数有误")
		return
	}
	campaignResult(c, gin.H{"ok": true}, fn(uid, id, body))
}
func (h *CampaignHandler) Code(c *gin.Context) {
	uid, ok := campaignActor(c)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id < 1 {
		response.BadRequest(c, "请求参数有误")
		return
	}
	code, err := h.service.Code(c.Request.Context(), uid, id)
	campaignResult(c, gin.H{"ok": true, "code": code}, err)
}
func (h *CampaignHandler) Bind(c *gin.Context) {
	campaignWrite(c, func(uid, id int64, input struct {
		Code string `json:"code"`
	}) error {
		return h.service.Bind(c.Request.Context(), uid, id, input.Code)
	})
}
func (h *CampaignHandler) Submit(c *gin.Context) {
	campaignWrite(c, func(uid, id int64, input struct {
		QQ string `json:"qq"`
	}) error {
		return h.service.Submit(c.Request.Context(), uid, id, input.QQ)
	})
}
func (h *CampaignHandler) Activate(c *gin.Context) {
	campaignWrite(c, func(uid, id int64, _ struct{}) error { return h.service.Activate(c.Request.Context(), uid, id) })
}
func (h *CampaignHandler) Review(c *gin.Context) {
	campaignWrite(c, func(uid, id int64, body campaign.Review) error {
		return h.service.Review(c.Request.Context(), uid, id, body)
	})
}
func (h *CampaignHandler) GrantDirect(c *gin.Context) {
	uid, ok := campaignActor(c)
	if !ok {
		return
	}
	var body campaign.Grant
	if c.ShouldBindJSON(&body) != nil {
		response.BadRequest(c, "发卡参数有误")
		return
	}
	campaignResult(c, gin.H{"ok": true}, h.service.Grant(c.Request.Context(), uid, 0, c.GetHeader("Idempotency-Key"), body))
}

func (h *CampaignHandler) Grant(c *gin.Context) {
	campaignWrite(c, func(uid, id int64, body campaign.Grant) error {
		return h.service.Grant(c.Request.Context(), uid, id, c.GetHeader("Idempotency-Key"), body)
	})
}
