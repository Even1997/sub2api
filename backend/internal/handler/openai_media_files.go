package handler

import (
	"net/http"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

func (h *OpenAIGatewayHandler) mediaFileError(c *gin.Context, err error) {
	h.errorResponse(c, infraerrors.Code(err), infraerrors.Reason(err), infraerrors.Message(err))
}

func (h *OpenAIGatewayHandler) MediaFiles(c *gin.Context) {
	key, ok := middleware2.GetAPIKeyFromContext(c)
	subject, auth := middleware2.GetAuthSubjectFromContext(c)
	if !ok || !auth || key == nil || subject.UserID <= 0 || subject.UserID != key.UserID {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	id := c.Param("file_id")
	stagedDelete := c.Request.Method == http.MethodDelete && strings.HasPrefix(id, "file-cvx-")
	if stagedDelete {
		h.DeleteVideoFile(c)
		return
	}
	explicit := middleware2.IsExplicitVideoUpload(c)
	if key.Group == nil || (key.Group.Platform != service.PlatformOpenAI && !(explicit && key.Group.Platform == service.PlatformComposite)) {
		openaivideo.RejectUnread(c)
		h.errorResponse(c, http.StatusNotFound, "not_found_error", "Files API is not enabled")
		return
	}
	log := requestLogger(c, "handler.openai_gateway.files", zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", key.ID))
	started := false
	release, ok := h.acquireResponsesUserSlot(c, subject.UserID, subject.Concurrency, key.ID, key.ConcurrencyLimit, false, &started, log)
	if !ok {
		return
	}
	if release != nil {
		defer release()
	}
	ctx := c.Request.Context()
	subscription, _ := middleware2.GetSubscriptionFromContext(c)
	if err := h.checkRegionalBillingEligibility(ctx, key, subscription); err != nil {
		status, code, message, _ := billingErrorDetails(err)
		h.errorResponse(c, status, code, message)
		return
	}
	if explicit {
		h.UploadVideoFile(c)
		return
	}
	if strings.HasPrefix(id, "file-cvx-") {
		h.errorResponse(c, http.StatusNotFound, "not_found_error", "Video file not found")
		return
	}
	if c.Request.Method == http.MethodGet && id == "" {
		page, err := h.gatewayService.ListOpenAIMediaFiles(ctx, subject.UserID, c.Request.URL.RawQuery)
		if err != nil {
			h.mediaFileError(c, err)
			return
		}
		c.JSON(http.StatusOK, page)
		return
	}

	var body []byte
	var err error
	if c.Request.Method == http.MethodPost {
		// This dedicated OAuth-only group has no native Files provider.
		// Stream directly into a bounded reservation instead of retaining a
		// second 100 MiB multipart buffer. Explicit native routing is unchanged.
		if c.GetHeader(videoBackendHeader) == "" {
			if store := h.gatewayService.LargeVideoStoreForKey(ctx, key); store != nil &&
				h.gatewayService.IsDedicatedCodexVideoGroup(ctx, key) {
				owner, valid := videoCallerOwner(subject, key)
				store.Upload(c, owner, valid)
				return
			}
		}
		controller := http.NewResponseController(c.Writer)
		if controller.SetReadDeadline(time.Now().Add(openaivideo.DefaultUploadTimeout)) == nil {
			defer controller.SetReadDeadline(time.Time{})
		}
		if _, preread := c.Request.Body.(*httputil.PrereadBody); !preread {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, service.OpenAIMediaUploadLimit)
		}
		body, err = httputil.ReadRequestBodyWithPreallocLimit(c.Request, service.OpenAIMediaUploadLimit)
		if err != nil {
			if !middleware2.RejectRequestBodyReadError(c, err) {
				middleware2.AbortWithRequestBodyReadFailure(c, "handler.openai_gateway.files", err)
			}
			return
		}
		if len(body) > service.OpenAIMediaUploadLimit {
			h.errorResponse(c, http.StatusRequestEntityTooLarge, "request_too_large", "File upload is too large")
			return
		}
		if h.maybeStageVideoUpload(c, key, body) {
			return
		}
	} else {
		ctx, err = h.gatewayService.BindOpenAIMediaFileID(ctx, subject.UserID, id)
		if err != nil {
			h.mediaFileError(c, err)
			return
		}
		c.Request = c.Request.WithContext(ctx)
	}
	excluded := make(map[int64]struct{})
	for {
		selection, _, err := h.gatewayService.SelectAccountWithSchedulerForCapability(ctx, key.GroupID, "", "", "", excluded, service.OpenAIUpstreamTransportHTTPSSE, service.OpenAIEndpointCapabilityFiles, false, false, false, service.PlatformOpenAI)
		if err != nil || selection == nil || selection.Account == nil {
			h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "No eligible Files account")
			return
		}
		a := selection.Account
		setOpsSelectedAccount(c, a.ID, a.Platform)
		done, result := h.acquireResponsesAccountSlot(c, key.GroupID, "", selection, false, &started, log)
		if result == openAISlotAcquireProfitVetoed {
			excluded[a.ID] = struct{}{}
			continue
		}
		if result != openAISlotAcquireOK {
			return
		}
		err = func() error {
			if done != nil {
				defer done()
			}
			return h.gatewayService.ForwardOpenAIMediaFile(ctx, c, subject.UserID, a, body)
		}()
		if err == service.ErrOpenAIFilesUnavailable && ctx.Err() == nil && len(excluded) < h.maxAccountSwitches {
			excluded[a.ID] = struct{}{}
			continue
		}
		if err != nil && !c.Writer.Written() {
			h.mediaFileError(c, err)
		}
		return
	}
}
