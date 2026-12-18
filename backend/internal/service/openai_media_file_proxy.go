package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const OpenAIMediaUploadLimit = (100 + 1) << 20

var ErrOpenAIFilesUnavailable = infraerrors.ServiceUnavailable("files_endpoint_unsupported", "Upstream does not support Files")
var errMediaFileUpstream = infraerrors.New(502, "api_error", "Failed to process file upstream")

func checkOpenAIMediaFilePart(part *multipart.Part, limit int64) (int64, error) {
	size, err := io.Copy(io.Discard, io.LimitReader(part, limit+1))
	if err != nil {
		return 0, invalidFileRequest("Invalid multipart file upload")
	}
	if size > limit {
		return 0, infraerrors.New(413, "request_too_large", "File exceeds the OpenAI file size limit")
	}
	return size, nil
}

type openAIMediaUploadMetadata struct {
	purpose  string
	filename string
	bytes    int64
}

func parseOpenAIMediaUploadMetadata(body []byte, contentType string) (openAIMediaUploadMetadata, error) {
	meta := openAIMediaUploadMetadata{purpose: "user_data"}
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return meta, invalidFileRequest("File uploads require multipart/form-data with a boundary")
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	havePurpose, haveFile := false, false
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			if !haveFile || !havePurpose || meta.bytes == 0 || meta.filename == "" {
				return meta, invalidFileRequest("File upload requires exactly one file")
			}
			return meta, nil
		}
		if err != nil {
			return meta, invalidFileRequest("Invalid multipart file upload")
		}
		if part.Header.Get("Content-Transfer-Encoding") != "" || len(part.Header.Values("Content-Disposition")) != 1 {
			return meta, invalidFileRequest("Invalid file part headers")
		}
		switch part.FormName() {
		case "file":
			if haveFile {
				return meta, invalidFileRequest("File upload requires exactly one file")
			}
			haveFile = true
			meta.filename = part.FileName()
			if len(meta.filename) > 255 || strings.ContainsAny(meta.filename, "\r\n\x00") {
				return meta, invalidFileRequest("Invalid file name")
			}
			meta.bytes, err = checkOpenAIMediaFilePart(part, 100<<20)
			if err != nil {
				return meta, err
			}

		case "purpose":
			value, err := io.ReadAll(io.LimitReader(part, 65))
			if err != nil || len(value) > 64 || havePurpose {
				return meta, invalidFileRequest("Invalid or duplicate file purpose")
			}
			havePurpose = true
			meta.purpose = strings.TrimSpace(string(value))
			if meta.purpose != "user_data" {
				return meta, invalidFileRequest("File purpose must be user_data")
			}
		default:
			return meta, invalidFileRequest("Unknown upload field")
		}
	}
}

func openAIMediaFileTime(value gjson.Result) (time.Time, error) {
	if value.Type == gjson.Number {
		seconds, err := strconv.ParseInt(value.Raw, 10, 64)
		return time.Unix(seconds, 0).UTC(), err
	}
	t, err := time.Parse(time.RFC3339Nano, value.String())
	return t.UTC(), err
}

func openAIMediaUploadedFile(data []byte, accountID int64, upload openAIMediaUploadMetadata) (OpenAIMediaFile, error) {
	obj := gjson.ParseBytes(data)
	file := OpenAIMediaFile{ID: obj.Get("id").String(), AccountID: accountID, Filename: upload.filename,
		Purpose: upload.purpose, Bytes: upload.bytes}
	kind := obj.Get("object").String()
	if size := obj.Get("bytes"); size.Exists() && (size.Type != gjson.Number || size.Int() != file.Bytes) {
		return file, errors.New("file size mismatch")
	}
	if purpose := obj.Get("purpose"); purpose.Exists() && purpose.String() != file.Purpose {
		return file, errors.New("file purpose mismatch")
	}
	if !isValidOpenAIMediaFileID(file.ID) || kind != "file" {
		return file, errors.New("invalid uploaded file object")
	}
	if created := obj.Get("created_at"); created.Exists() {
		t, err := openAIMediaFileTime(created)
		if err != nil {
			return file, err
		}
		file.CreatedAt = t
	} else {
		file.CreatedAt = time.Now().UTC()
	}
	if exp := obj.Get("expires_at"); exp.Exists() && exp.Type != gjson.Null {
		t, err := openAIMediaFileTime(exp)
		if err != nil {
			return file, err
		}
		file.ExpiresAt = t.Unix()
		if file.ExpiresAt <= time.Now().Unix() {
			return file, errors.New("expired uploaded file")
		}
	}
	return file, nil
}

func (f OpenAIMediaFile) publicMetadata() map[string]any {
	obj := map[string]any{"id": f.ID, "object": "file", "filename": f.Filename,
		"bytes": f.Bytes, "created_at": f.CreatedAt.Unix(), "purpose": f.Purpose}
	if f.ExpiresAt != 0 {
		obj["expires_at"] = f.ExpiresAt
	}
	return obj
}

func (s *OpenAIGatewayService) ListOpenAIMediaFiles(ctx context.Context, userID int64, rawQuery string) (map[string]any, error) {
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return nil, invalidFileRequest("Invalid file list query")
	}
	limit := 1000
	desc := true
	cursor := q.Get("after")
	for k, values := range q {
		allowed := k == "limit" || k == "after" || k == "order" || k == "purpose"
		if !allowed || len(values) != 1 {
			return nil, invalidFileRequest("Unsupported or duplicate file list parameter")
		}
	}
	if q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 1000 {
			return nil, invalidFileRequest("limit must be between 1 and 1000")
		}
	}
	if q.Has("purpose") && q.Get("purpose") != "user_data" {
		return nil, invalidFileRequest("Unknown file purpose")
	}
	if q.Has("order") {
		switch q.Get("order") {
		case "asc", "desc":
			desc = q.Get("order") == "desc"
		default:
			return nil, invalidFileRequest("order must be asc or desc")
		}
	}
	if userID <= 0 {
		return nil, errOpenAIMediaFileNotFound
	}
	store, err := s.openAIMediaFileStore()
	if err != nil {
		return nil, err
	}
	if cursor != "" && !isValidOpenAIMediaFileID(cursor) {
		return nil, invalidFileRequest("Invalid file list cursor")
	}
	files, err := store.ListOpenAIMediaFiles(ctx, userID, OpenAIMediaFilePage{Limit: limit, Descending: desc, Cursor: cursor})
	if errors.Is(err, ErrOpenAIMediaFileCursor) {
		return nil, invalidFileRequest("File list cursor not found")
	}
	if err != nil {
		return nil, errOpenAIMediaFileStore.WithCause(err)
	}
	hasMore := len(files) > limit
	if hasMore {
		files = files[:limit]
	}
	data := make([]map[string]any, 0, len(files))
	for _, f := range files {
		data = append(data, f.publicMetadata())
	}
	page := map[string]any{"data": data, "has_more": hasMore, "first_id": nil, "last_id": nil}
	if len(files) > 0 {
		page["first_id"], page["last_id"] = files[0].ID, files[len(files)-1].ID
	}
	page["object"] = "list"
	return page, nil
}

func (s *OpenAIGatewayService) BindOpenAIMediaFileID(ctx context.Context, userID int64, id string) (context.Context, error) {
	owner, err := lookupOpenAIMediaFileBinding(ctx, s.cache, userID, []string{id})
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, openAIMediaBindingKey{}, owner), nil
}

func (s *OpenAIGatewayService) ForwardOpenAIMediaFile(ctx context.Context, c *gin.Context, userID int64, selected *Account, body []byte) error {
	store, err := s.openAIMediaFileStore()
	if err != nil {
		return err
	}
	group, enforce := openAITurnAdmissionGroupFromContext(c)
	a, err := s.latestOpenAITurnAccountForGroup(ctx, selected, group, enforce)
	if err != nil || !a.supportsOpenAIFiles() || a.GetOpenAIApiKey() == "" || openAIMediaOrigin(a) != openAIMediaOrigin(selected) {
		return errMediaFileUpstream
	}
	base, err := s.validateUpstreamBaseURL(a.GetOpenAIBaseURL())
	if err != nil {
		return errMediaFileUpstream
	}
	target, err := url.Parse(buildOpenAIEndpointURL(base, "/v1/files"))
	if err != nil || target.User != nil || target.RawQuery != "" {
		return errMediaFileUpstream
	}
	id := c.Param("file_id")
	create := c.Request.Method == http.MethodPost
	content := c.FullPath() == "/v1/files/:file_id/content"
	if !create {
		owner, err := lookupOpenAIMediaFileBinding(ctx, s.cache, userID, []string{id})
		if err != nil {
			return err
		}
		if !owner.matches(a) {
			return errOpenAIMediaFileNotFound
		}
		target.Path += "/" + id
		if content {
			target.Path += "/content"
		}
	}
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), c.Request.Method, target.String(), bytes.NewReader(body))
	if err != nil {
		return errMediaFileUpstream
	}
	req.Header.Set("Authorization", "Bearer "+a.GetOpenAIApiKey())
	proxy := ""
	if a.ProxyID != nil {
		if a.Proxy == nil {
			return errMediaFileUpstream
		}
		proxy = a.Proxy.URL()
	}
	var upload openAIMediaUploadMetadata
	var token string
	if create {
		ct := c.GetHeader("Content-Type")
		upload, err = parseOpenAIMediaUploadMetadata(body, ct)
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", ct)
		token, err = store.ReserveOpenAIMediaFileUpload(ctx, userID, upload.bytes, OpenAIMediaFileMaxCount, 1<<30)
		if errors.Is(err, ErrOpenAIMediaFileQuota) {
			return err
		}
		if err != nil {
			return errOpenAIMediaFileStore.WithCause(err)
		}
	}
	// A transport error or ambiguous write could already have created a file.
	// Never replay it or release the reservation on an unknown outcome.
	resp, err := s.httpUpstream.Do(req, proxy, a.ID, a.Concurrency)
	if err != nil {
		return errMediaFileUpstream
	}
	defer resp.Body.Close()
	if content && resp.StatusCode == http.StatusOK {
		c.Header("Content-Disposition", "attachment")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Content-Type", "application/octet-stream")
		_, err = io.Copy(c.Writer, io.LimitReader(resp.Body, 100<<20))
		return err
	}
	// A definitive refusal releases the reservation even if the diagnostic
	// body is truncated or oversized. Keep holds for ambiguous writes and 408.
	if create && (resp.StatusCode == http.StatusNotImplemented ||
		(resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout)) {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		err := store.ReleaseOpenAIMediaFileUpload(releaseCtx, userID, token)
		cancel()
		if err != nil {
			return errOpenAIMediaFileStore.WithCause(err)
		}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return errMediaFileUpstream
		}
		data = nil
	}
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		missing := resp.StatusCode == 404
		unsupported := missing || resp.StatusCode == 405 || resp.StatusCode == 501 ||
			(resp.StatusCode == 400 && gjson.GetBytes(data, "error.param").String() == "model" && strings.Contains(strings.ToLower(gjson.GetBytes(data, "error.message").String()), "required"))
		if create && unsupported {
			return ErrOpenAIFilesUnavailable
		}
		if !create && missing {
			return errOpenAIMediaFileNotFound
		}
		if resp.StatusCode == 400 || resp.StatusCode == 413 || resp.StatusCode == 422 {
			return infraerrors.New(resp.StatusCode, "invalid_request_error", "Upstream rejected the file request")
		}
		return errMediaFileUpstream
	}
	if !gjson.ValidBytes(data) || !openAIEncryptedJSONUnambiguous(data) || gjson.GetBytes(data, "error").Exists() {
		return errMediaFileUpstream
	}
	if create {
		f, err := openAIMediaUploadedFile(data, a.ID, upload)
		if err != nil {
			return errMediaFileUpstream
		}
		f.Origin = openAIMediaOrigin(a)
		if err := store.CommitOpenAIMediaFileUpload(finish, userID, f, token); err != nil {
			return errOpenAIMediaFileStore.WithCause(err)
		}
		c.JSON(http.StatusOK, f.publicMetadata())
		return nil
	}
	if gjson.GetBytes(data, "id").String() != id {
		return errMediaFileUpstream
	}
	if c.Request.Method == http.MethodDelete {
		if gjson.GetBytes(data, "deleted").Type != gjson.True {
			return errMediaFileUpstream
		}
		if err := store.DeleteOpenAIMediaFile(finish, userID, a.ID, id); err != nil {
			return errOpenAIMediaFileStore.WithCause(err)
		}
		c.JSON(http.StatusOK, gin.H{"id": id, "object": "file", "deleted": true})
		return nil
	}
	if gjson.GetBytes(data, "object").String() != "file" {
		return errMediaFileUpstream
	}
	files, err := store.LookupOpenAIMediaFiles(ctx, userID, []string{id})
	if err != nil {
		return errOpenAIMediaFileStore.WithCause(err)
	}
	if files[id].ID != id {
		return errOpenAIMediaFileNotFound
	}
	c.JSON(http.StatusOK, files[id].publicMetadata())
	return nil
}
