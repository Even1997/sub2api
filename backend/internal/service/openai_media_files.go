package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	"github.com/tidwall/gjson"
)

// OpenAIMediaFile is the gateway's upload record. AccountID and Origin stay internal.
type OpenAIMediaFile struct {
	ID        string
	AccountID int64 `json:"account_id,string"`
	Origin    string
	Filename  string
	Bytes     int64
	CreatedAt time.Time
	Purpose   string
	ExpiresAt int64
}

type OpenAIMediaFileStore interface {
	ReserveOpenAIMediaFileUpload(ctx context.Context, userID, size int64, maxFiles int, maxBytes int64) (string, error)
	CommitOpenAIMediaFileUpload(ctx context.Context, userID int64, file OpenAIMediaFile, token string) error
	ReleaseOpenAIMediaFileUpload(ctx context.Context, userID int64, token string) error
	LookupOpenAIMediaFiles(ctx context.Context, userID int64, ids []string) (map[string]OpenAIMediaFile, error)
	ListOpenAIMediaFiles(ctx context.Context, userID int64, page OpenAIMediaFilePage) ([]OpenAIMediaFile, error)
	DeleteOpenAIMediaFile(ctx context.Context, userID, accountID int64, id string) error
}

var (
	errOpenAIMediaFileStore    = infraerrors.ServiceUnavailable("api_error", "File ownership store is temporarily unavailable")
	errOpenAIMediaFileNotFound = infraerrors.NotFound("not_found_error", "File not found")
)

func (s *OpenAIGatewayService) openAIMediaFileStore() (OpenAIMediaFileStore, error) {
	if s != nil {
		if store, ok := s.cache.(OpenAIMediaFileStore); ok {
			return store, nil
		}
	}
	return nil, errOpenAIMediaFileStore
}

// Inspect every matching field, including repeated or escaped JSON keys. Upstream
// decoders can otherwise interpret a different occurrence from the gateway.
func eachFileField(object gjson.Result, name string, visit func(gjson.Result)) {
	object.ForEach(func(key, value gjson.Result) bool {
		if strings.EqualFold(key.String(), name) {
			visit(value)
		}
		return true
	})
}

func openAIMediaFileBlockType(block gjson.Result, types ...string) bool {
	matches := false
	block.ForEach(func(key, value gjson.Result) bool {
		matches = strings.EqualFold(key.String(), "type") && slices.Contains(types, value.String())
		return !matches
	})
	return matches
}

// Only rule out references. A possible match still needs the full traversal and
// ownership checks. Ordinary escaped tool output cannot hide file_id or the
// optional, case-sensitive ASCII block types. Escaped letters and '_' can.
func openAIMediaMayHaveFileID(body []byte, blockTypes ...string) bool {
	if jsonfast.HasASCIIIdentUnicodeEscape(body) {
		return true
	}
	if !containsLiteralFileID(body) {
		return false
	}
	return len(blockTypes) == 0 || slices.ContainsFunc(blockTypes, func(kind string) bool {
		return bytes.Contains(body, []byte(kind))
	})
}

// Match every ASCII case variant without lowercasing the whole body.
func containsLiteralFileID(body []byte) bool {
	for offset := 0; offset < len(body); {
		i := bytes.IndexByte(body[offset:], '_')
		if i < 0 {
			return false
		}
		i += offset
		if i >= 4 && i+2 < len(body) &&
			body[i-4]|0x20 == 'f' && body[i-3]|0x20 == 'i' &&
			body[i-2]|0x20 == 'l' && body[i-1]|0x20 == 'e' &&
			body[i+1]|0x20 == 'i' && body[i+2]|0x20 == 'd' {
			return true
		}
		offset = i + 1
	}
	return false
}

type openAIMediaFileBinding struct {
	accountID int64
	origin    string
}

func lookupOpenAIMediaFileBinding(ctx context.Context, cache GatewayCache, userID int64, ids []string) (openAIMediaFileBinding, error) {
	var owner openAIMediaFileBinding
	for _, id := range ids {
		if userID <= 0 || len(ids) > OpenAIMediaFileMaxCount || !isValidOpenAIMediaFileID(id) {
			return owner, errOpenAIMediaFileNotFound
		}
	}
	store, ok := cache.(OpenAIMediaFileStore)
	if !ok {
		return owner, errOpenAIMediaFileStore
	}
	files, err := store.LookupOpenAIMediaFiles(ctx, userID, ids)
	if err != nil {
		return owner, errOpenAIMediaFileStore.WithCause(err)
	}
	for _, id := range ids {
		f := files[id]
		if f.ID != id || f.AccountID <= 0 || f.Origin == "" || (f.ExpiresAt != 0 && f.ExpiresAt <= time.Now().Unix()) {
			return openAIMediaFileBinding{}, errOpenAIMediaFileNotFound
		}
	}
	for _, id := range ids {
		f := files[id]
		binding := openAIMediaFileBinding{f.AccountID, f.Origin}
		if owner.accountID != 0 && owner != binding {
			return openAIMediaFileBinding{}, invalidFileRequest("Referenced files belong to different upstreams")
		}
		owner = binding
	}
	return owner, nil
}

type OpenAIMediaFilePage struct {
	Limit      int
	Descending bool
	Cursor     string
}

var ErrOpenAIMediaFileCursor = errors.New("file list cursor not found")

const OpenAIEndpointCapabilityFiles OpenAIEndpointCapability = "openai_files"
const OpenAIMediaFileMaxCount = 100

var ErrOpenAIMediaFileQuota = infraerrors.New(429, "quota_exceeded", "File storage quota exceeded")
var openAIMediaIDPattern = regexp.MustCompile("^file[-_][a-zA-Z0-9_-]{1,180}$")

func isValidOpenAIMediaFileID(id string) bool {
	return !strings.HasPrefix(id, "file-cvx-") && openAIMediaIDPattern.MatchString(id)
}

func invalidFileRequest(message string) error {
	return infraerrors.BadRequest("invalid_request_error", message)
}

type openAIMediaBindingKey struct{}

// Bind to the configured Responses destination without storing the URL or its query string.
func openAIMediaOrigin(a *Account) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(buildOpenAIResponsesURL(a.GetOpenAIBaseURL()))))
}

func (b openAIMediaFileBinding) matches(a *Account) bool {
	return a.supportsOpenAIFiles() && a.ID == b.accountID && openAIMediaOrigin(a) == b.origin
}
func (a *Account) supportsOpenAIFiles() bool {
	return a != nil && a.IsOpenAIApiKey() && a.AuthConnectionID == "" && !a.HasManagedOpenAIConnections() && !a.IsSIWCEnabled() && !a.OpenAIRequestProxyEnabled() && !a.UsesOpenAICodexProtocol() &&
		!a.routesByModel() && !a.IsAdaptiveAPIProtocol() && !isDeepSeekAPIHost(a.GetOpenAIBaseURL()) &&
		a.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityResponses)
}

// Use the same type list for the negative probe and the decoded block check.
var openAIHostedMediaTypes = []string{"input_audio", "input_video_reference", "video_read_call", "video_metadata_call"}
var openAIMediaFileTypes = append(openAIHostedMediaTypes, "input_file", "input_image")

// Scan message, tool and replay items both at selection and immediately before sending.
func openAIMediaFileIDs(body []byte, types []string) []string {
	if !openAIMediaMayHaveFileID(body, types...) {
		return nil
	}
	var ids []string
	visit := func(part gjson.Result) {
		if openAIMediaFileBlockType(part, types...) {
			eachFileField(part, "file_id", func(id gjson.Result) {
				if id.Type == gjson.Null {
					return
				}
				// Legacy attachments have provider-specific IDs. Only Files IDs
				// must resolve to their original account for these two part types.
				if id.Type == gjson.String && !strings.HasPrefix(id.Str, "file-") && !strings.HasPrefix(id.Str, "file_") &&
					!openAIMediaFileBlockType(part, openAIHostedMediaTypes...) {
					return
				}
				ids = append(ids, id.Str)
			})
		}
	}
	eachFileField(parseRawJSONView(body), "input", func(input gjson.Result) {
		eachFilePart(input, func(item gjson.Result) {
			visit(item)
			for _, key := range []string{"content", "output"} {
				eachFileField(item, key, func(parts gjson.Result) {
					if parts.IsObject() {
						visit(parts)
					} else {
						eachFilePart(parts, visit)
					}
				})
			}
		})
	})
	return ids
}

func (s *OpenAIGatewayService) BindOpenAIMediaFiles(ctx context.Context, userID int64, body []byte) (context.Context, error) {
	if openaivideo.HasBridgeFileReference(body) {
		return ctx, invalidFileRequest("Staged video requires non-streaming POST /v1/responses")
	}
	ids := openAIMediaFileIDs(body, openAIMediaFileTypes)
	if len(ids) == 0 {
		if ctx.Value(openAIMediaBindingKey{}) != nil {
			ctx = context.WithValue(ctx, openAIMediaBindingKey{}, nil)
		}
		return ctx, nil
	}
	owner, err := lookupOpenAIMediaFileBinding(ctx, s.cache, userID, ids)
	if err != nil {
		return ctx, err
	}
	// A 307/308 would replay the reference and conversation to an unbound destination.
	return context.WithValue(WithHTTPUpstreamRedirectsDisabled(ctx), openAIMediaBindingKey{}, owner), nil
}

func (s *OpenAIGatewayService) CheckOpenAIMediaFiles(ctx context.Context, key *APIKey, account *Account, body []byte) error {
	if openaivideo.HasBridgeFileReference(body) {
		return invalidFileRequest("Staged video requires non-streaming POST /v1/responses")
	}
	// Internal adapter calls without a Files principal may contain their own
	// attachments (e.g. Excel BPS). Gateway requests and bound retries must
	// always revalidate Files ownership. Hosted audio/video always require it.
	types := openAIMediaFileTypes
	if key == nil && s.cache == nil && ctx.Value(openAIMediaBindingKey{}) == nil {
		types = openAIHostedMediaTypes
	}
	ids := openAIMediaFileIDs(body, types)
	if len(ids) == 0 {
		return nil
	}
	if key == nil || !account.supportsOpenAIFiles() {
		return invalidFileRequest("Media files require their original Responses account")
	}
	owner, err := lookupOpenAIMediaFileBinding(ctx, s.cache, key.UserID, ids)
	if err != nil {
		return err
	}
	if !owner.matches(account) {
		return invalidFileRequest("Referenced media file belongs to a different upstream")
	}
	return nil
}
