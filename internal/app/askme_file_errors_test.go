package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestAskMeFileErrorsMatchFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/gemini_real_files_errors.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			ID          string
			Origin      string
			Kind        string
			Mode        string
			Status      int
			ContentType string `json:"content_type"`
			Code        askMeFileError
			Body        string
		}
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	const name = "raw-filename-sentinel.pdf"
	const content = "raw-content-sentinel"
	const email = "raw-account-sentinel@example.invalid"
	sensitive := strings.Join([]string{name, content, email}, " ")
	encodedContent := base64.StdEncoding.EncodeToString([]byte(content))

	var exercised int
	for _, tc := range fixture.Cases {
		// Intermediary and tools responses are produced outside this gateway.
		if tc.Origin != "bridge" || tc.Mode != "chat" {
			continue
		}
		exercised++
		t.Run(tc.ID, func(t *testing.T) {
			part := documentPart(name, content)
			switch tc.Code {
			case fileUnavailable:
				if hasCookie() {
					t.Fatal("fixture requires an empty cookie pool")
				}
			case fileInvalid:
				withPoolCookie(t)
				part["file"].(map[string]interface{})["file_data"] = sensitive
			case fileUnsupportedType:
				withPoolCookie(t)
				part["file"].(map[string]interface{})["mime_type"] = "application/x-unsupported"
			case fileTooLarge:
				withPoolCookie(t)
				// Oversize the image within the overall HTTP request-body limit.
				part = map[string]interface{}{
					"type": "image_url",
					"image_url": map[string]interface{}{"url": "data:image/png;base64," +
						base64.StdEncoding.EncodeToString(make([]byte, maxImageBytes+1))},
				}
			case fileUploadFailed, fileUpstreamTimeout, fileUpstreamFailed:
				withPoolCookie(t)
				invalidateXSRF("SAPISID=dummy; SID=x")
				withUploadTransport(t, func(r *http.Request) (*http.Response, error) {
					status := http.StatusOK
					header := make(http.Header)
					body := ""
					switch {
					case r.URL.Path == "/app":
						body = `{"SNlM0e":"fake-token:0123456789","qKIAYe":"fake-push-id"}`
					case r.URL.Host == "push.clients6.google.com":
						if tc.Code == fileUploadFailed {
							status, body = http.StatusBadGateway, sensitive
						} else if r.Header.Get("X-Goog-Upload-Command") == "start" {
							header.Set("X-Goog-Upload-URL", "https://push.clients6.google.com/upload/finalize")
						} else {
							body = "/contrib_service/test"
						}
					case strings.HasSuffix(r.URL.Path, "/StreamGenerate"):
						if tc.Code == fileUpstreamTimeout {
							return nil, fmt.Errorf("%s: %w", sensitive, context.DeadlineExceeded)
						}
						status, body = http.StatusBadGateway, sensitive
					default:
						t.Errorf("unexpected mock request path %s", r.URL.Path)
						status = 500
					}
					return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
				})
				rtMu.Lock()
				rtVal.RetryAttempts = 2
				rtMu.Unlock()
			default:
				t.Fatalf("unhandled fixture code %q", tc.Code)
			}
			body, err := json.Marshal(map[string]interface{}{
				"model":    "gemini-4-hydrogen",
				"stream":   tc.Kind == "sse",
				"messages": []interface{}{map[string]interface{}{"role": "user", "content": []interface{}{part}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			handleChatCompletions(w, httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body)))
			if got := w.Header().Get("Content-Type"); got != tc.ContentType {
				t.Errorf("content type %q, want %q", got, tc.ContentType)
			}
			if w.Code != tc.Status || w.Body.String() != tc.Body {
				t.Errorf("got HTTP %d %q, want HTTP %d %q", w.Code, w.Body.String(), tc.Status, tc.Body)
			}
			logs, err := json.Marshal(globalLogBuffer.Query(LogFilter{Tail: 100}))
			if err != nil {
				t.Fatal(err)
			}
			for _, sentinel := range []string{name, content, email, encodedContent} {
				if strings.Contains(w.Body.String(), sentinel) || bytes.Contains(logs, []byte(sentinel)) {
					t.Fatal("attachment or account details leaked into the error or logs")
				}
			}
		})
	}
	if exercised != 14 {
		t.Fatalf("expected all 14 bridge chat fixture cases, got %d", exercised)
	}
}
