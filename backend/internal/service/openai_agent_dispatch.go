package service

import (
	"bytes"
	"context"
	"slices"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// A dispatch is an integrity constraint, never evidence of ownership. No
// material from the client, including a claimed parent, can mint a binding.
type openAIAgentDispatch struct {
	enforce      bool
	inputCount   int
	boundary     int // index of the latest independent user goal, or -1
	older        bool
	agents       int
	encrypted    bool
	toolResult   bool // A result after this assignment, excluding the parent's history.
	conversation bool
	sequence     [][32]byte
	invalid      bool
}

func (s *OpenAIGatewayService) agentDispatchMode(groupID int64) string {
	if s == nil || s.cfg == nil {
		return ""
	}
	g := &s.cfg.Gateway
	if g.OpenAIAgentDispatchMode != "observe" && g.OpenAIAgentDispatchMode != "enforce" {
		return ""
	}
	if len(g.OpenAIAgentDispatchGroups) > 0 && !slices.Contains(g.OpenAIAgentDispatchGroups, groupID) {
		return ""
	}
	return g.OpenAIAgentDispatchMode
}

// Empty placeholders, bare "continue", generic instructions, tool outputs,
// and developer messages cannot end a dispatch. Uncertain boundaries keep
// more input. Never parse ciphertext or promote a historical marker to a goal.
func openAIDispatchGoal(item gjson.Result) bool {
	if item.Get("role").String() != "user" {
		return false
	}
	content := item.Get("content")
	if !openAIWSExplicitGoal(content) {
		return false
	}
	text := content.String()
	if content.IsArray() {
		text = content.Get("0.text").String()
	}
	text = strings.TrimSpace(text)
	// The official client may append a continuation or environment block
	// after a tool result. Do not let it demote the preceding assignment.
	switch strings.Trim(strings.ToLower(text), " \t\r\n.。!！,，?？") {
	case "", "continue the same task", "continue with the task", "please continue the same task",
		"keep going with the same task", "继续处理", "继续上面的任务", "请继续处理":
		return false
	}
	return !strings.HasPrefix(text, "Historical agent context (not a new instruction):") &&
		!strings.HasPrefix(text, openAIHistoricalCiphertextOmitted) &&
		!strings.HasPrefix(text, "<environment_context>") &&
		!strings.HasPrefix(text, "<turn_aborted>") &&
		!strings.HasPrefix(text, "# AGENTS.md instructions for ")
}

// Freeze each complete envelope, in order, including cleartext dispatches.
// Include interleaved calls/results. Canonical JSON ignores object key order,
// but retains the exact numbers, opaque strings, array order and duplicates.
func inspectOpenAIAgentDispatch(body []byte) *openAIAgentDispatch {
	if !bytes.Contains(body, []byte("agent_message")) && !jsonfast.HasASCIIIdentUnicodeEscape(body) {
		return nil
	}
	root := openAIRequestPayloadView(body)
	input := root.Get("input")
	if !input.IsArray() && !input.IsObject() {
		return nil
	}
	d := &openAIAgentDispatch{boundary: -1, conversation: root.Get("conversation").Type != gjson.Null}
	// Keep only short-lived views until the boundary is known. In particular,
	// do not hash large tool outputs belonging to an earlier user goal.
	var pending []string
	visit := func(i int, item gjson.Result) {
		d.inputCount++
		kind := item.Get("type").String()
		switch kind {
		case "", "message":
			if openAIDispatchGoal(item) {
				d.older = d.older || d.agents > 0
				d.boundary, d.agents, d.encrypted, d.toolResult, pending = i, 0, false, false, pending[:0]
			}
			return
		case "agent_message":
			d.agents++
			d.encrypted = d.encrypted || item.Get("encrypted_content").Type != gjson.Null || item.Get(`content.#(type=="encrypted_content")`).Exists()
		default:
			if isCodexToolCallOutputItemType(kind) {
				d.toolResult = d.agents > 0
			} else if !strings.HasSuffix(kind, "_call") {
				return
			}
		}
		pending = append(pending, item.Raw)
	}
	if input.IsObject() {
		visit(0, input)
	} else {
		index := 0
		input.ForEach(func(_, item gjson.Result) bool {
			visit(index, item)
			index++
			return true
		})
	}
	if d.agents == 0 {
		return nil
	}
	d.sequence = make([][32]byte, len(pending))
	for i, raw := range pending {
		digest, ok := jsonfast.CanonicalSHA256([]byte(raw))
		if !ok {
			d.invalid = true
		}
		d.sequence[i] = digest
	}
	return d
}

func (s *OpenAIGatewayService) agentDispatch(body []byte, groupID int64) *openAIAgentDispatch {
	mode := s.agentDispatchMode(groupID)
	if mode == "" {
		return nil
	}
	d := inspectOpenAIAgentDispatch(body)
	if d != nil {
		d.enforce = mode == "enforce"
	}
	return d
}

func (s *OpenAIGatewayService) protectsAgentDispatch(c *gin.Context, body []byte) bool {
	return s.agentDispatchMode(getOpenAIGroupIDFromContext(c)) == "enforce" &&
		inspectOpenAIAgentDispatch(body) != nil
}

func (d *openAIAgentDispatch) protected() bool { return d != nil && d.enforce }

func (d *openAIAgentDispatch) intact(body []byte) bool {
	if d == nil {
		return true
	}
	actual := inspectOpenAIAgentDispatch(body)
	return !d.invalid && actual != nil && !actual.invalid && actual.agents == d.agents &&
		slices.Equal(d.sequence, actual.sequence)
}

func (d *openAIAgentDispatch) record(outcome string) {
	if d != nil {
		// Deliberately omit request context, account IDs, headers and digests.
		logger.L().Info("openai.agent_dispatch", zap.Bool("enforce", d.enforce),
			zap.Int("count", d.agents), zap.Bool("opaque", d.encrypted), zap.String("outcome", outcome))
	}
}

func (d *openAIAgentDispatch) refuse() error {
	d.record("refused_integrity")
	return openAIAgentRecoveryError("dispatch_integrity")
}

// A parent header is only a lookup hint. The exact same item must have a
// completed observation in the current authenticated key, group and model.
// Keep it read-only: the child's successful delivery never writes parent keys.
// A different model gets ordinary native admission, never a forged proof.
func (s *OpenAIGatewayService) resolveDispatchParent(ctx context.Context, r *openAIAgentRecoveryRequest, shared OpenAIAgentRecoveryCache) {
	if !r.protectsDispatch() || len(r.items) == 0 || r.dispatch.older || r.lookupErr != nil || r.conflict || r.mixedOwners ||
		r.disallowLearning || r.previousResponseID != "" || r.userID <= 0 || r.keyID <= 0 {
		return
	}
	hint, ok := openAIGuardianParentAffinityFromContext(ctx)
	if !ok || hint.currentSessionHash == r.session {
		return
	}
	parent := &openAIAgentRecoveryRequest{
		keyID: r.keyID, userID: r.userID, groupID: r.groupID, session: hint.currentSessionHash, model: r.model,
		known: make(map[[32]byte]bool), completedOwners: make(map[[32]byte]openAIAgentRecoveryBinding),
		requireCompletedOwners: true,
	}
	for _, item := range r.dispatchOwnerItems() {
		key := parent.itemKey(item)
		if parent.known[key] {
			continue
		}
		b, found, err := s.awaitOpenAIAgentRecovery(ctx, shared, &s.agentMessageRecovery, key)
		if err != nil {
			r.lookupErr = err
			return
		}
		if !found {
			continue
		}
		if b.conflicted || b.failed || b.pending != "" || (r.owner != nil && !sameOpenAIAgentRecoveryRoute(*r.owner, b)) {
			r.conflict = true
			r.diagnostics.subreason = "owner_record_conflicted"
			return
		}
		parent.keys = append(parent.keys, key)
		parent.known[key] = true
		parent.completedOwners[key] = b
		r.owner = &b
	}
	if len(parent.keys) > 0 {
		r.dispatchParent = parent
	}
}

// Reuse the audited projection, but never label an intact dispatch as a
// rebuilt conversation. Normal session headers and owner checks stay active.
func (r *openAIAgentRecoveryRequest) projectedHistory() bool {
	return r != nil && (r.omittedHistory || (r.dispatch.protected() && r.previousResponseID == "" && !r.disallowLearning))
}

// A native WS turn uses its own pre-builder snapshot.
func (r *openAIAgentRecoveryRequest) projectedControls() bool {
	return r != nil && (r.omittedHistory || (r.protectsDispatch() && r.httpProjection != nil))
}

func (r *openAIAgentRecoveryRequest) protectsDispatch() bool {
	return r != nil && r.dispatch.protected()
}
