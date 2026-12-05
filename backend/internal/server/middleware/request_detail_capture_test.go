package middleware

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/topicsummary"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestDecodeCapturedBodyGzip(t *testing.T) {
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, _ = writer.Write([]byte(`{"model":"gpt-test","input":"hello"}`))
	_ = writer.Close()

	decoded, truncated, err := decodeCapturedBody(compressed.Bytes(), "gzip", 256*1024)
	if err != nil {
		t.Fatalf("decodeCapturedBody() error = %v", err)
	}
	if truncated {
		t.Fatal("decodeCapturedBody() unexpectedly truncated")
	}
	if decoded != `{"model":"gpt-test","input":"hello"}` {
		t.Fatalf("decoded = %q", decoded)
	}
}

func TestRequestDetailCaptureSkipsInternalTopicSummaryRequest(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-key")
	details := service.NewRequestDetailService()
	t.Cleanup(details.Stop)
	events, unsubscribe := details.SubscribeLive(256)
	defer unsubscribe()

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(RequestDetailCapture(details))
	router.Use(func(c *gin.Context) {
		c.Set(string(ContextKeyAPIKey), &service.APIKey{ID: 7, Name: "test"})
		c.Next()
	})
	router.POST("/v1/responses", func(c *gin.Context) {
		_, _ = io.Copy(io.Discard, c.Request.Body)
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"internal"}`))
	req.Header.Set(topicsummary.HeaderName, topicsummary.InternalToken("test-key"))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	select {
	case event := <-events:
		t.Fatalf("internal topic request was captured: %+v", event)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestRequestDetailCapturePersistsWithoutLiveSubscriber(t *testing.T) {
	logPath := t.TempDir() + "/request-details.jsonl"
	t.Setenv("SUB2API_REQUEST_DETAIL_LOG_PATH", logPath)
	t.Setenv("SUB2API_REQUEST_DETAIL_LOG_SOURCE", "test-server")
	details := service.NewRequestDetailService()
	t.Cleanup(details.Stop)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(RequestLogger())
	router.Use(RequestDetailCapture(details))
	router.Use(func(c *gin.Context) {
		c.Set(string(ContextKeyAPIKey), &service.APIKey{ID: 7, Name: "test"})
		c.Next()
	})
	router.POST("/v1/responses", func(c *gin.Context) {
		_, _ = io.Copy(io.Discard, c.Request.Body)
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-test","input":"hello"}`))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	var detail service.RequestDetail
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(logPath)
		if err == nil && len(data) > 0 && json.Unmarshal(data, &detail) == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if detail.APIKeyID != 7 || detail.Model != "gpt-test" || detail.Source != "test-server" {
		t.Fatalf("persisted detail = %+v", detail)
	}
	if detail.LocalID == "" || detail.RequestBody == "" {
		t.Fatalf("missing correlation or request body: %+v", detail)
	}
}

func TestDecodeCapturedBodyHonorsDecodedLimit(t *testing.T) {
	decoded, truncated, err := decodeCapturedBody([]byte(strings.Repeat("x", 20)), "identity", 10)
	if err != nil {
		t.Fatalf("decodeCapturedBody() error = %v", err)
	}
	if !truncated {
		t.Fatal("decodeCapturedBody() should report truncation")
	}
	if decoded != strings.Repeat("x", 10) {
		t.Fatalf("decoded length = %d, want 10", len(decoded))
	}
}

func TestRequestDetailCaptureIncludesBoundConversationObservation(t *testing.T) {
	details := service.NewRequestDetailService()
	t.Cleanup(details.Stop)
	events, unsubscribe := details.SubscribeLive(256)
	defer unsubscribe()

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(RequestLogger())
	router.Use(RequestDetailCapture(details))
	router.Use(func(c *gin.Context) {
		c.Set(string(ContextKeyAPIKey), &service.APIKey{ID: 7, Name: "test"})
		c.Next()
	})
	router.POST("/v1/responses", func(c *gin.Context) {
		_, _ = io.Copy(io.Discard, c.Request.Body)
		service.EnableRequestConversationCapture(c)
		service.BindRequestConversationObservation(c, "current user", "previous assistant")
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-test","input":"hello"}`))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	select {
	case detail := <-events:
		if detail.ConversationExtractState != service.RequestConversationExtractCaptured {
			t.Fatalf("conversation extract state missing: %+v", detail)
		}
		if detail.CurrentUserText != "current user" || detail.PreviousAssistantText != "previous assistant" {
			t.Fatalf("structured conversation missing: %+v", detail)
		}
		if detail.AssistantSource != "client_request_history" || detail.AssistantLag != 1 {
			t.Fatalf("assistant provenance missing: %+v", detail)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for request detail")
	}
}

func TestRequestDetailLiveImageDoesNotDisplaceTextOrChangeRawLog(t *testing.T) {
	// The image exceeds even the largest live body limit. The handler and
	// JSONL still receive the raw bytes under their original policies.
	image := strings.Repeat("QUJD", 300*1024)
	original := `{"model":"demo","messages":[{"role":"user","content":[{"type":"text","text":"图前文字"},{"type":"image","source":{"type":"base64","data":"` + image + `","media_type":"image/png"}},{"type":"text","text":"图后文字"}]}]}`
	logPath := t.TempDir() + "/requests.jsonl"
	t.Setenv("SUB2API_REQUEST_DETAIL_LOG_PATH", logPath)
	t.Setenv("SUB2API_REQUEST_DETAIL_LOG_MODE", "raw")
	t.Setenv("SUB2API_REQUEST_DETAIL_LOG_BODY_LIMIT_KB", "256")
	details := service.NewRequestDetailService()
	t.Cleanup(details.Stop)
	events, unsub := details.SubscribeLive(256)
	defer unsub()
	router := gin.New()
	router.Use(RequestDetailCapture(details), func(c *gin.Context) {
		c.Set(string(ContextKeyAPIKey), &service.APIKey{ID: 7})
	}, RejectConflictingRequestFields())
	router.POST("/v1/messages", func(c *gin.Context) {
		got, err := io.ReadAll(c.Request.Body)
		if err != nil || string(got) != original {
			t.Fatal("gateway received a modified body")
		}
		c.Status(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(original))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("request failed with status %d", rec.Code)
	}
	select {
	case item := <-events:
		if item.RequestBody != strings.Replace(original, image, "[图片已省略]", 1) ||
			item.BodyState != service.RequestBodyCaptured || item.RequestSize != len(original) {
			t.Fatalf("incorrect live preview (state %s, length %d, wire size %d)", item.BodyState, len(item.RequestBody), item.RequestSize)
		}
	case <-time.After(time.Second):
		t.Fatal("missing live preview")
	}
	details.Stop()
	record, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var logged service.RequestDetail
	if err := json.Unmarshal(record, &logged); err != nil {
		t.Fatal(err)
	}
	if logged.RequestBody != original[:256*1024] || logged.BodyState != service.RequestBodyTruncated {
		t.Fatal("raw logging lost its original body or truncation policy")
	}
}
