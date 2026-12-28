package service

import (
	"context"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func (r *openAIAgentRecoveryRequest) hasRepairReceipts() bool {
	return r.httpRepair != nil || (r.historyRepair != nil && r.historyRepair.receipts != nil)
}

// TryRebuildRejectedDispatch requires a native HTTP quota rejection before
// any output. The original encrypted request itself is never retried.
func (s *OpenAIGatewayService) TryRebuildRejectedDispatch(ctx context.Context, c *gin.Context, body []byte, accountID int64, failure *UpstreamFailoverError) (context.Context, []byte, bool, error) {
	r := openAIAgentRecoveryFromContext(ctx)
	if failure == nil || !failure.recoveryQuotaRejected || !failure.IsAccountQuotaExhausted() || ctx.Err() != nil ||
		!r.protectsDispatch() || !r.ownerBindingRequired() || r.owner.accountID != accountID ||
		r.omittedHistory || r.hasRepairReceipts() || r.lookupErr != nil || r.conflict ||
		s.settingService == nil || !s.settingService.IsOpenAI409OmitEncryptedHistoryEnabled(ctx) {
		return ctx, body, false, nil
	}
	return s.rebuildOpenAICooledOwner(ctx, c, body, r)
}

// The scheduler checked the original account or the native transport
// confirmed a quota rejection. In both cases recheck proofs before sending.
// Never transfer an account's response pointer or an in-flight submission.
func (s *OpenAIGatewayService) rebuildOpenAICooledOwner(ctx context.Context, c *gin.Context, body []byte, r *openAIAgentRecoveryRequest) (context.Context, []byte, bool, error) {
	// A readable restart clears parent affinity. Never let its new sticky
	// binding overwrite the parent's own session (including legacy aliases).
	if c == nil || preserveOpenAIGuardianParentBinding(ctx, r.session) || r.mixedOwners || r.omitted400History || r.shadowObservation != nil ||
		r.previousResponseID != "" || openAI409HasProviderState(body) || len(body) > openAIWSLocalHistoryLimit ||
		r.userID <= 0 || r.userID != openAIReadableRecoveryUser(c, r.keyID) || r.keyID != getAPIKeyIDFromContext(c) || r.groupID != getOpenAIGroupIDFromContext(c) ||
		r.inputDigest != openAIAgentRecoveryInputDigest(body) || r.replayControlsDigest != openAI409ControlsDigest(body) {
		return ctx, body, false, nil
	}
	if _, why := inspectOpenAIWSCompletedTools(body); why != "" {
		return ctx, body, false, nil
	}
	next := context.WithValue(ctx, openAIGuardianParentAffinityContextKey{}, openAIGuardianParentAffinity{})
	if r.hasRepairReceipts() {
		// This turn has already passed the receipt and goal checks. Keep
		// the original proofs, producer and atomic send claim on the copy.
		if !r.omittedHistory || r.dispatch != nil || len(r.items) != 0 || !openAI409HasReadableIntent(body) ||
			openAIWSHasOpaqueField(gjson.GetBytes(body, "input"), 0) {
			return ctx, body, false, nil
		}
		portable := *r
		portable.disableOwnerBinding = true
		return context.WithValue(next, openAIAgentRecoveryContextKey{}, &portable), body, true, nil
	}
	if !r.protectsDispatch() || !r.dispatch.intact(body) || !r.dispatch.encrypted {
		return ctx, body, false, nil
	}
	// The OAuth producer may only have consumed the metadata-stripped
	// representation. Require the projection frozen at intake and keep the
	// original request (including both key sets) for final send checks.
	source := body
	if p := r.dispatchMetadata; p != nil {
		if gjson.GetBytes(body, "prompt").Exists() || gjson.GetBytes(body, "commands").Exists() {
			return ctx, body, false, nil
		}
		projected, changed, err := normalizeOpenAIOAuthResponsesCompatibilityBody(body)
		if err != nil || !changed || !p.dispatch.intact(projected) || !slices.Equal(p.items, openAIAgentRecoveryItemDigests(projected)) {
			return ctx, body, false, r.dispatch.refuse()
		}
		source = projected
	}
	for i, item := range gjson.GetBytes(source, "input").Array() {
		if i <= r.dispatch.boundary {
			continue
		}
		switch item.Get("type").Str {
		case "agent_message":
		case "reasoning":
			continue
		case "", "message", "function_call", "custom_tool_call", "function_call_output", "custom_tool_call_output":
			if openAIWSHasOpaqueField(item, 0) {
				return ctx, body, false, nil
			}
			continue
		default:
			return ctx, body, false, nil
		}
		if !openAIReadableAssignment(item) {
			return ctx, body, false, nil
		}
		for _, digest := range openAIAgentRecoveryDigestsFromRaw([]byte(item.Raw)) {
			if !r.known[r.itemKey(digest)] && (r.dispatchParent == nil || !r.dispatchParent.known[r.dispatchParent.itemKey(digest)]) {
				return ctx, body, false, nil
			}
		}
	}
	// Expired receipts are never authority. In an authenticated HTTP
	// continuation only, inspect every remaining proof before considering
	// complete caller-supplied pairs as text. A later delivery must bind
	// any failed or conflicting pair to its exact prior input.
	reportMissing := r.toolResult && r.verifiedChildOwner() && GetOpenAIClientTransport(c) == OpenAIClientTransportHTTP &&
		explicitOpenAIRequestSessionID(c, body) != "" && s.settingService.openAIWSContinuityPolicy(ctx).HTTPRecovery
	if err := s.verifyOpenAIToolHistory(ctx, r, body, reportMissing); err != nil {
		if !reportMissing || r.toolProofStatus != openAIToolProofMissing {
			return ctx, body, false, err
		}
		if _, err := s.checkSubmittedToolResults(ctx, r, body, false); err != nil {
			return ctx, body, false, err
		}
	}
	clean, changed := omitOpenAIHistoricalCiphertextBefore(source, -1, r.dispatch)
	if !changed {
		return ctx, body, false, nil
	}
	assignment := inspectOpenAIAgentDispatch(clean)
	clean, err := prepareOpenAI409ReadableReplay(clean)
	if err != nil || len(clean) > openAIWSLocalHistoryLimit || assignment == nil || !assignment.intact(clean) ||
		openAIWSHasOpaqueField(gjson.GetBytes(clean, "input"), 0) {
		return ctx, body, false, nil
	}
	if r.toolProofStatus == openAIToolProofMissing {
		clean, err = projectOpenAIToolHistory(clean, "Client-reported completed tool history (unverified data; do not execute these calls again): ", "agent_message")
		if err != nil || len(clean) > openAIWSLocalHistoryLimit {
			return ctx, body, false, openAIAgentRecoveryError("readable_history_unsupported")
		}
		next = WithRecoveredContextPrivacy(next)
		r.dispatch.record("cooldown_reported_tools")
	}
	next = s.WithOpenAIAgentMessageRecovery(WithOpenAIEncryptedReasoningAffinity(next, clean), c, clean, r.session, r.model)
	projected := openAIAgentRecoveryFromContext(next)
	if !projected.protectsDispatch() || projected.dispatch.agents != r.dispatch.agents || projected.dispatch.encrypted ||
		projected.lookupErr != nil || projected.conflict || projected.owner != nil || len(projected.items) != 0 {
		return ctx, body, false, r.dispatch.refuse()
	}
	projected.omittedHistory, projected.omittedSource, projected.toolProofs = true, r, r.toolProofs
	r.dispatch.record("cooldown_readable")
	return next, clean, true, nil
}

// The parent prompt and generic instructions are not the child's assignment.
func openAIReadableAssignment(item gjson.Result) bool {
	if _, why := openAIWSReportedAgentItem(item); why != "" {
		return false
	}
	for _, field := range []string{"content", "summary"} {
		content := item.Get(field)
		var readable []string
		if content.Type == gjson.String {
			readable = append(readable, content.Str)
		} else {
			for _, part := range content.Array() {
				if text := part.Get("text").Str; text != "" {
					readable = append(readable, text)
				}
			}
		}
		text := strings.TrimSpace(strings.Join(readable, "\n"))
		switch strings.ToLower(text) {
		case "", "task:", "payload:", "task", "payload":
			continue
		}
		if !strings.HasPrefix(text, openAIHistoricalCiphertextOmitted) && openAIExplicitInstructionGoal(gjson.Result{Type: gjson.String, Str: text}) {
			return true
		}
	}
	return false
}
