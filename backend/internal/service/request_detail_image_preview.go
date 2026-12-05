package service

import (
	"bytes"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

const requestDetailImagePlaceholder = "[图片已省略]"

var (
	// Match image data URIs (including JSON-escaped slashes), Anthropic source
	// objects and Gemini inlineData objects. Ordinary URLs and files stay visible.
	liveImageStart     = regexp.MustCompile(`(?i:data:image(?:/|\\/)[a-z0-9.+-]+(?:;[a-z0-9._=-]+)*;base64,)|"(?:source|inlineData|inline_data)"\s*:\s*\{`)
	liveImageDataField = regexp.MustCompile(`"data"\s*:\s*"`)
)

type RequestDetailImagePreview struct {
	Body      string
	Truncated bool
}

// PreviewRequestDetailImages copies at most limit bytes of display text. Image
// payloads are skipped in place, before they can consume the subscriber limit.
// It returns nil for an ordinary body and never decodes the image.
func PreviewRequestDetailImages(body []byte, limit int) *RequestDetailImagePreview {
	var out strings.Builder
	last, pos := 0, 0
	for pos < len(body) && pos-last < limit-out.Len() {
		end := min(len(body), last+limit-out.Len())
		match := liveImageStart.FindIndex(body[pos:end])
		if match == nil {
			break
		}
		start, after := pos+match[0], pos+match[1]
		pos = after
		if body[start] == '"' {
			fieldStart, fieldEnd, ok := liveImageObjectData(body[after-1:])
			if !ok {
				continue
			}
			start, after = after-1+fieldStart, after-1+fieldEnd
		} else {
			// Keep surrounding prose, including text after a Markdown image.
			after += liveWrappedBase64Length(body[after:])
		}
		if start >= end {
			break
		}
		_, _ = out.Write(body[last:start])
		_, _ = out.WriteString(requestDetailImagePlaceholder)
		last, pos = after, after
	}
	if last == 0 {
		return nil
	}
	remaining := limit - out.Len()
	if remaining < 0 {
		return &RequestDetailImagePreview{Body: livePreviewPrefix(out.String(), limit), Truncated: true}
	}
	truncated := len(body)-last > remaining
	end := last + min(remaining, len(body)-last)
	if truncated {
		for end > last && !utf8.RuneStart(body[end]) {
			end--
		}
	}
	_, _ = out.Write(body[last:end])
	return &RequestDetailImagePreview{Body: out.String(), Truncated: truncated}
}

// Both wire formats store the image and MIME type in the same flat object.
// Read the MIME even when it follows the image. Never copy the data value.
func liveImageObjectData(body []byte) (int, int, bool) {
	if i := bytes.IndexAny(body[1:], "{}"); i >= 0 {
		body = body[:i+2]
	}
	mime := gjson.GetBytes(body, "media_type").Str
	if mime == "" {
		mime = gjson.GetBytes(body, "mimeType").Str
	}
	if mime == "" {
		mime = gjson.GetBytes(body, "mime_type").Str
	}
	if !strings.HasPrefix(strings.ToLower(mime), "image/") {
		return 0, 0, false
	}
	field := liveImageDataField.FindIndex(body)
	if field == nil {
		return 0, 0, false
	}
	start := field[1]
	end := start + liveWrappedBase64Length(body[start:])
	return start, end, end > start && (end == len(body) || body[end] == '"')
}

// Some clients line-wrap image data inside JSON strings. Preserve line breaks
// in ordinary prose following an inline Markdown image.
func liveWrappedBase64Length(data []byte) int {
	first := liveBase64Length(data)
	end := first
	for end+1 < len(data) && data[end] == '\\' && (data[end+1] == 'n' || data[end+1] == 'r') {
		end += 2
		end += liveBase64Length(data[end:])
	}
	if end == len(data) || data[end] == '"' {
		return end
	}
	return first
}

func liveBase64Length(data []byte) int {
	i := 0
	for i < len(data) {
		c := data[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '+', c == '/', c == '=', c == '-', c == '_':
			i++
		case c == '\\' && i+1 < len(data) && data[i+1] == '/':
			i += 2
		default:
			return i
		}
	}
	return i
}

// livePreviewPrefix avoids splitting a UTF-8 character when subscribers use
// different byte limits.
func livePreviewPrefix(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}
