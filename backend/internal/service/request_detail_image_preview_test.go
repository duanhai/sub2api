package service

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestRequestDetailImagePreviewFormats(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"responses", `{"type":"input_image","image_url":"data:image/png;base64,QUJD"}`, `{"type":"input_image","image_url":"[图片已省略]"}`},
		{"chat", `{"image_url":{"url":"data:image\/jpeg;base64,abcd\/def="}}`, `{"image_url":{"url":"[图片已省略]"}}`},
		{"anthropic", `{"source":{"type":"base64","media_type":"image/png","data":"QUJD\r\nQUJD"}}`, `{"source":{"type":"base64","media_type":"image/png","data":"[图片已省略]"}}`},
		{"gemini", `{"inlineData":{"data":"QUJD","mimeType":"image/png"}}`, `{"inlineData":{"data":"[图片已省略]","mimeType":"image/png"}}`},
		{"gemini snake case", `{"inline_data":{"data":"QUJD","mime_type":"image/png"}}`, `{"inline_data":{"data":"[图片已省略]","mime_type":"image/png"}}`},
		{"markdown", `before ![](data:image/png;base64,QUJD) 另一张 ![](data:image/gif;base64,R0lG) after`, `before ![]([图片已省略]) 另一张 ![]([图片已省略]) after`},
		{"captured prefix", `{"source":{"media_type":"image/png","data":"QUJD`, `{"source":{"media_type":"image/png","data":"[图片已省略]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := PreviewRequestDetailImages([]byte(tc.body), 256*1024)
			require.NotNil(t, got)
			require.Equal(t, tc.want, got.Body)
			require.False(t, got.Truncated)
		})
	}
	for _, plain := range []string{
		`{"text":"不变 QUJD","url":"https://example.org/image.jpg"}`,
		`{"inlineData":{"mimeType":"audio/wav","data":"QUJD"}}`,
		`{"source":{"media_type":"application/pdf","type":"base64","data":"QUJD"}}`,
	} {
		require.Nil(t, PreviewRequestDetailImages([]byte(plain), 256*1024))
	}
}

func TestRequestDetailImagePreviewLimit(t *testing.T) {
	raw := []byte("前 data:image/png;base64," + strings.Repeat("A", 2<<20) + " 后")
	for _, limit := range []int{9, 26, 32, 256 * 1024} {
		got := PreviewRequestDetailImages(raw, limit)
		if limit == 9 { // The URI header itself is past the cutoff.
			require.Nil(t, got)
			continue
		}
		require.NotNil(t, got)
		require.True(t, utf8.ValidString(got.Body))
		require.LessOrEqual(t, len(got.Body), limit)
		require.Equal(t, "前 [图片已省略] 后", got.Body)
		require.False(t, got.Truncated)
	}
	body := []byte("data:image/png;base64,QUJD " + strings.Repeat("界", 100))
	got := PreviewRequestDetailImages(body, 35)
	require.NotNil(t, got)
	require.True(t, got.Truncated)
	require.True(t, utf8.ValidString(got.Body))
	require.LessOrEqual(t, len(got.Body), 35)
}
