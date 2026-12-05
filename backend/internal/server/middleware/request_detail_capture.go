package middleware

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/topicsummary"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
)

type requestDetailBody struct {
	io.ReadCloser
	buf       bytes.Buffer
	limit     int
	total     int
	liveLimit int
	preview   *service.RequestDetailImagePreview
}

const liveRequestDetailBodyKey = "request_detail_live_body"

// Read the original, decoded bytes before composite routing may rewrite them.
// Keep only the bounded preview across the handler's lifetime.
func prepareRequestDetailPreview(c *gin.Context, decoded []byte) {
	value, _ := c.Get(liveRequestDetailBodyKey)
	if body, ok := value.(*requestDetailBody); ok && body.liveLimit > 0 {
		body.preview = service.PreviewRequestDetailImages(decoded, body.liveLimit)
		body.liveLimit = 0
	}
}

func (b *requestDetailBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.total += n
	if b.buf.Len() < b.limit && n > 0 {
		remain := b.limit - b.buf.Len()
		if n < remain {
			remain = n
		}
		_, _ = b.buf.Write(p[:remain])
	}
	return n, err
}

func readLimitedBody(reader io.Reader, limit int) (string, bool, error) {
	data, err := io.ReadAll(io.LimitReader(reader, int64(limit+1)))
	if err != nil {
		return "", false, err
	}
	truncated := len(data) > limit
	if truncated {
		data = data[:limit]
	}
	return string(data), truncated, nil
}

func decodeCapturedBody(raw []byte, encoding string, limit int) (string, bool, error) {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "", "identity":
		return readLimitedBody(bytes.NewReader(raw), limit)
	case "gzip", "x-gzip":
		reader, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return "", false, err
		}
		defer func() { _ = reader.Close() }()
		return readLimitedBody(reader, limit)
	case "deflate":
		reader, err := zlib.NewReader(bytes.NewReader(raw))
		if err != nil {
			return "", false, err
		}
		defer func() { _ = reader.Close() }()
		return readLimitedBody(reader, limit)
	case "zstd":
		reader, err := zstd.NewReader(bytes.NewReader(raw))
		if err != nil {
			return "", false, err
		}
		defer reader.Close()
		return readLimitedBody(reader, limit)
	default:
		return "", false, io.ErrUnexpectedEOF
	}
}

// RequestDetailCapture observes gateway requests without eagerly reading or
// replacing their body, preserving compression and streaming request semantics.
func RequestDetailCapture(details *service.RequestDetailService) gin.HandlerFunc {
	return func(c *gin.Context) {
		started := time.Now()
		var body *requestDetailBody
		bodyLimit := 0
		if details != nil {
			bodyLimit = details.CaptureBodyLimit()
		}
		captureActive := bodyLimit > 0 && !topicsummary.IsInternalRequest(c.Request.Header)
		if captureActive && details.ConversationCaptureEnabled() {
			service.EnableRequestConversationCapture(c)
		}
		originalEncoding := c.GetHeader("Content-Encoding")
		if captureActive && c.Request.Body != nil && c.Request.Method != http.MethodGet {
			body = &requestDetailBody{ReadCloser: c.Request.Body, limit: bodyLimit}
			if body.liveLimit = details.LiveBodyLimit(); body.liveLimit > 0 {
				c.Set(liveRequestDetailBodyKey, body)
			}
			c.Request.Body = body
		}
		c.Next()
		if details == nil || !captureActive {
			return
		}
		key, authenticated := GetAPIKeyFromContext(c)
		if !authenticated || key == nil {
			return
		}
		localID, _ := c.Request.Context().Value(ctxkey.RequestID).(string)
		clientID, _ := c.Request.Context().Value(ctxkey.ClientRequestID).(string)
		item := service.RequestDetail{
			ID: strings.TrimSpace(localID), CreatedAt: started.UTC(), Method: c.Request.Method, Path: c.Request.URL.Path,
			StatusCode: c.Writer.Status(), DurationMs: time.Since(started).Milliseconds(), BodyState: service.RequestBodyNotApplicable,
			SessionID: service.ExtractClientSessionID(c), LocalID: strings.TrimSpace(localID), ClientID: strings.TrimSpace(clientID),
			UpstreamID: strings.TrimSpace(c.Writer.Header().Get("X-Request-Id")),
		}
		if item.ID == "" {
			item.ID = strings.TrimSpace(c.GetHeader("X-Request-Id"))
		}
		if item.ID == "" {
			item.ID = time.Now().UTC().Format("20060102T150405.000000000")
		}
		if subject, ok := GetAuthSubjectFromContext(c); ok {
			item.UserID = subject.UserID
		}
		item.APIKeyID = key.ID
		item.APIKeyName = key.Name
		if key.User != nil {
			item.UserEmail = key.User.Email
			item.Username = key.User.Username
		}
		item.GroupID = key.GroupID
		if c.Request.Method != http.MethodGet {
			item.BodyState = service.RequestBodyEmpty
			if body != nil && body.total > 0 {
				item.RequestSize = body.total
				if body.total > body.limit && strings.TrimSpace(originalEncoding) != "" {
					item.BodyState = service.RequestBodyTruncated
				} else if decoded, truncated, err := decodeCapturedBody(body.buf.Bytes(), originalEncoding, body.limit); err != nil {
					item.BodyState = service.RequestBodyDecodeFailed
				} else {
					item.RequestBody = decoded
					item.Model = service.RequestDetailModel([]byte(decoded))
					if truncated || body.total > body.limit {
						item.BodyState = service.RequestBodyTruncated
					} else {
						item.BodyState = service.RequestBodyCaptured
					}
				}
			}
		}
		if observation, ok := service.RequestConversationObservationFromContext(c); ok {
			item.ConversationExtractState = observation.ExtractState
			if observation.ExtractState == service.RequestConversationExtractCaptured {
				item.ConversationVersion = 1
				item.CurrentUserText = observation.CurrentUserText
				item.PreviousAssistantText = observation.PreviousAssistantText
				item.CurrentUserBytes = observation.CurrentUserBytes
				item.PreviousAssistantBytes = observation.PreviousAssistantBytes
				item.ConversationTextState = observation.TextState
				if observation.PreviousAssistantBytes > 0 {
					item.AssistantSource = "client_request_history"
					item.AssistantLag = 1
				}
			}
		}
		var preview *service.RequestDetailImagePreview
		if body != nil {
			preview = body.preview
		}
		details.PublishWithLivePreview(item, preview)
	}
}
