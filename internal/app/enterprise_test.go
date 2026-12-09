package app

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMakeEnterpriseSAPISIDAuth(t *testing.T) {
	cookie := "SID=abc; SAPISID=sapi_val; __Secure-1PAPISID=p1_val; __Secure-3PAPISID=p3_val"
	now := time.Unix(1796746000, 0)
	origin := "https://vertexaisearch.cloud.google.com"

	got := makeEnterpriseSAPISIDAuth(cookie, origin, now)
	hashOf := func(secret string) string {
		sum := sha1.Sum([]byte(fmt.Sprintf("%d %s %s", now.Unix(), secret, origin)))
		return hex.EncodeToString(sum[:])
	}
	want := fmt.Sprintf("SAPISIDHASH %d_%s SAPISID1PHASH %d_%s SAPISID3PHASH %d_%s",
		now.Unix(), hashOf("sapi_val"),
		now.Unix(), hashOf("p1_val"),
		now.Unix(), hashOf("p3_val"))
	if got != want {
		t.Fatalf("SAPISID auth mismatch:\n got: %s\nwant: %s", got, want)
	}
}

func TestParseEnterpriseHTML(t *testing.T) {
	lqb := `{
		"anonymousWidgetConfig": {
			"configId": "736d2c32-ce1f-4126-bdf7-d2582a4780f8",
			"subscriptionTier": "SUBSCRIPTION_TIER_ENTERPRISE",
			"uiSettings": {
				"modelConfigInfo": {
					"resolvedModels": [
						{"displayName": "Auto"},
						{"modelId": "gemini-4-neon", "displayName": "Gemini 4 Neon", "description": "Gemini 4 Neon model"},
						{"modelId": "claude-opus-5-5", "displayName": "Claude Opus 5.5", "description": "Enabled via Vertex"}
					]
				},
				"modelConfigs": {"gemini-4-neon": "MODEL_ENABLED", "claude-opus-5-5": "MODEL_ENABLED"}
			}
		},
		"engineResourceDetails": {
			"projectNumber": "702672489322",
			"location": "global",
			"collectionId": "default_collection",
			"engineId": "meinhardt_1796635520048"
		}
	}`
	lqbEncoded, _ := json.Marshal(lqb)
	html := fmt.Sprintf(`<script>window.WIZ_global_data = {"Wybhlc":"AIzaSyTestKey1234567890abcdef","ebu6Gc":"srv_tok_12345","HiPsbb":1,"LqbZsd":%s};</script>`, string(lqbEncoded))

	parsed, err := parseEnterpriseHTML(html, "736d2c32-ce1f-4126-bdf7-d2582a4780f8", 0)
	if err != nil {
		t.Fatalf("parseEnterpriseHTML error: %v", err)
	}
	if parsed.APIKey != "AIzaSyTestKey1234567890abcdef" {
		t.Fatalf("unexpected APIKey: %q", parsed.APIKey)
	}
	if parsed.ServerToken != "srv_tok_12345" {
		t.Fatalf("unexpected ServerToken: %q", parsed.ServerToken)
	}
	if parsed.AuthUser != 0 {
		t.Fatalf("unexpected AuthUser (HiPsbb must not override fallbackAuthUser=0): %d", parsed.AuthUser)
	}
	parsedMulti, err := parseEnterpriseHTML(html, "736d2c32-ce1f-4126-bdf7-d2582a4780f8", 2)
	if err != nil {
		t.Fatalf("parseEnterpriseHTML multi-account error: %v", err)
	}
	if parsedMulti.AuthUser != 2 {
		t.Fatalf("expected fallbackAuthUser=2 to be preserved, got %d", parsedMulti.AuthUser)
	}
	if parsed.EngineName != "collections/default_collection/engines/meinhardt_1796635520048" {
		t.Fatalf("unexpected EngineName: %q", parsed.EngineName)
	}
	if parsed.ProjectNumber != "702672489322" {
		t.Fatalf("unexpected ProjectNumber: %q", parsed.ProjectNumber)
	}
	if len(parsed.ResolvedModels) != 3 {
		t.Fatalf("expected 3 resolved models, got %d", len(parsed.ResolvedModels))
	}

	updateEnterpriseDynamicModels(parsed.ResolvedModels)
	cat := enterpriseCatalog()
	if _, ok := cat["claude-opus-5-5"]; !ok {
		t.Fatalf("expected dynamically discovered model claude-opus-5-5 in enterprise catalog")
	}
}

func TestDecodeEnterpriseStream(t *testing.T) {
	raw := `[
	  {
	    "uToken": "tok1",
	    "streamAssistResponse": {
	      "answer": {
	        "state": "IN_PROGRESS",
	        "replies": [{
	          "groundedContent": {
	            "content": {"role": "model", "text": "Thinking step 1.", "thought": true}
	          }
	        }]
	      },
	      "sessionInfo": {"session": "collections/default_collection/engines/meinhardt_1796635520048/sessions/12345"}
	    }
	  },
	  {
	    "streamAssistResponse": {
	      "answer": {
	        "state": "IN_PROGRESS",
	        "replies": [{
	          "groundedContent": {
	            "content": {"role": "model", "text": "Hello [[section:Reading uploaded file]] world"}
	          }
	        }]
	      }
	    }
	  },
	  {
	    "streamAssistResponse": {
	      "answer": {"state": "SUCCEEDED"},
	      "modelInfo": {"model": "gemini-4-hydrogen", "requestedModel": "gemini-4-hydrogen"}
	    }
	  }
	]`

	var deltas, thoughts []string
	firstSeen := false
	parsed, err := decodeEnterpriseStream(
		strings.NewReader(raw),
		func(s string) { deltas = append(deltas, s) },
		func(s string) { thoughts = append(thoughts, s) },
		func() { firstSeen = true },
	)
	if err != nil {
		t.Fatalf("decodeEnterpriseStream error: %v", err)
	}
	if !firstSeen {
		t.Fatalf("expected onFirstByte to fire")
	}
	if parsed.Session != "collections/default_collection/engines/meinhardt_1796635520048/sessions/12345" {
		t.Fatalf("unexpected session: %q", parsed.Session)
	}
	if parsed.UpstreamModel != "gemini-4-hydrogen" {
		t.Fatalf("unexpected upstream model: %q", parsed.UpstreamModel)
	}
	if parsed.Reasoning != "Thinking step 1." || strings.Join(thoughts, "") != "Thinking step 1." {
		t.Fatalf("unexpected reasoning: %q / %v", parsed.Reasoning, thoughts)
	}
	if strings.Contains(parsed.Text, "[[section:") || !strings.Contains(parsed.Text, "Hello") || !strings.Contains(parsed.Text, "world") {
		t.Fatalf("unexpected cleaned text: %q", parsed.Text)
	}
}

func TestEnterpriseEndToEndUploadStreamDelete(t *testing.T) {
	// Spin up a local mock Discovery Engine server.
	var mu sync.Mutex
	var gotUpload, gotStream, gotDelete bool
	var gotAuthHeader, gotModelID string
	var gotFileIDs []string
	deleteDone := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if auth := r.Header.Get("Authorization"); auth != "" {
			gotAuthHeader = auth
		}
		mu.Unlock()

		switch {
		case strings.Contains(r.URL.Path, "widgetAddContextFile"):
			var req enterpriseAddContextFileReq
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode upload req: %v", err)
				w.WriteHeader(400)
				return
			}
			mu.Lock()
			gotUpload = true
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"addContextFileResponse":{"session":"collections/default_collection/engines/test/sessions/999","fileId":"file-777","fileName":"probe.txt","mimeType":"text/plain","byteCount":"4"}}`))

		case strings.Contains(r.URL.Path, "widgetStreamAssist"):
			var req enterpriseStreamAssistEnvelope
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode stream req: %v", err)
				w.WriteHeader(400)
				return
			}
			mu.Lock()
			gotStream = true
			gotFileIDs = req.StreamAssistRequest.FileIDs
			if req.StreamAssistRequest.AssistGenerationConfig != nil {
				gotModelID = req.StreamAssistRequest.AssistGenerationConfig.ModelID
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"streamAssistResponse":{"answer":{"state":"IN_PROGRESS","replies":[{"groundedContent":{"content":{"role":"model","text":"Checking probe.txt","thought":true}}}]},"sessionInfo":{"session":"collections/default_collection/engines/test/sessions/999"}}},
				{"streamAssistResponse":{"answer":{"state":"IN_PROGRESS","replies":[{"groundedContent":{"content":{"role":"model","text":"7391"}}}]}}},
				{"streamAssistResponse":{"answer":{"state":"SUCCEEDED"},"modelInfo":{"model":"gemini-4-hydrogen"}}}
			]`))

		case strings.Contains(r.URL.Path, "widgetDeleteSession"):
			mu.Lock()
			gotDelete = true
			mu.Unlock()
			select {
			case deleteDone <- struct{}{}:
			default:
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))

		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	// Save & restore globals cleanly.
	origCfg := cfg
	origBase := discoveryEngineBaseURL
	origFetch := fetchEnterprisePageConfigFn
	defer func() {
		cfg = origCfg
		discoveryEngineBaseURL = origBase
		fetchEnterprisePageConfigFn = origFetch
		enterpriseCfgMu.Lock()
		enterpriseCfgCache = map[string]enterprisePageConfig{}
		enterpriseCfgMu.Unlock()
	}()

	cfg = defaultConfig()
	cfg.UpstreamBackend = backendEnterprise
	cfg.EnterpriseConfigID = "736d2c32-ce1f-4126-bdf7-d2582a4780f8"
	cfg.EnterpriseDeleteSession = true
	cfg.EnterpriseDataStores = []string{"projects/702672489322/locations/global/collections/default_collection/dataStores/askme-kb"}
	initRuntimeConfig()
	discoveryEngineBaseURL = srv.URL + "/v1alpha"
	fetchEnterprisePageConfigFn = func(cookie string, authuser int, configID, proxyURL string) (enterprisePageConfig, error) {
		return enterprisePageConfig{
			APIKey:        "AIzaSyMockKey1234567890",
			ServerToken:   "mock-srv-token",
			AuthUser:      1,
			ConfigID:      configID,
			EngineName:    "collections/default_collection/engines/test",
			ProjectNumber: "702672489322",
			Fetched:       time.Now(),
		}, nil
	}

	// Ensure a signed-in account exists in the test DB.
	acctID, err := accountAdd("ws-test", "SID=sid1; SAPISID=sapi1; __Secure-1PAPISID=p1; __Secure-3PAPISID=p3; __Secure-1PSID=ps1; OSID=os1", "")
	if err != nil {
		t.Fatalf("accountAdd: %v", err)
	}
	defer func() { _ = accountDelete(acctID) }()

	_, mc, err := resolveModel("gemini-4-hydrogen")
	if err != nil {
		t.Fatalf("resolveModel: %v", err)
	}
	mc.PinAccountID = acctID

	var streamedText, streamedReason strings.Builder
	pending := []pendingUpload{{Name: "probe.txt", Mime: "text/plain", Data: []byte("7391")}}
	text, _, res, err := callGemini(
		"What number is in probe.txt?",
		"What number is in probe.txt?",
		mc,
		nil,
		pending,
		func(s string) { streamedText.WriteString(s) },
		func(s string) { streamedReason.WriteString(s) },
	)
	if err != nil {
		t.Fatalf("callGemini enterprise error: %v", err)
	}
	if text != "7391" || streamedText.String() != "7391" {
		t.Fatalf("unexpected text=%q streamed=%q", text, streamedText.String())
	}
	if res.Reasoning != "Checking probe.txt" || streamedReason.String() != "Checking probe.txt" {
		t.Fatalf("unexpected reasoning=%q streamed=%q", res.Reasoning, streamedReason.String())
	}
	if res.UpstreamModel != "gemini-4-hydrogen" {
		t.Fatalf("unexpected UpstreamModel=%q", res.UpstreamModel)
	}

	select {
	case <-deleteDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for async widgetDeleteSession")
	}

	mu.Lock()
	defer mu.Unlock()
	if !gotUpload || !gotStream || !gotDelete {
		t.Fatalf("expected upload=%v stream=%v delete=%v all true", gotUpload, gotStream, gotDelete)
	}
	if gotModelID != "gemini-4-hydrogen" {
		t.Fatalf("expected modelId=gemini-4-hydrogen, got %q", gotModelID)
	}
	if len(gotFileIDs) != 1 || gotFileIDs[0] != "file-777" {
		t.Fatalf("unexpected fileIds: %v", gotFileIDs)
	}
	if !strings.Contains(gotAuthHeader, "SAPISIDHASH ") || !strings.Contains(gotAuthHeader, "SAPISID1PHASH ") || !strings.Contains(gotAuthHeader, "SAPISID3PHASH ") {
		t.Fatalf("expected 3-scheme SAPISID Authorization header, got %q", gotAuthHeader)
	}
}

func TestHybridModePreservesAskMeNotebookRoute(t *testing.T) {
	origCfg := cfg
	defer func() { cfg = origCfg }()

	cfg = defaultConfig()
	cfg.UpstreamBackend = backendHybrid
	cfg.EnterpriseConfigID = "736d2c32-ce1f-4126-bdf7-d2582a4780f8"

	mc := ModelConfig{EnterpriseBackend: true, EnterpriseModelID: "gemini-4-hydrogen"}
	if !shouldUseEnterprise(mc) {
		t.Fatalf("expected hybrid mode to route regular request to Gemini Enterprise")
	}
	mc.AskMeNotebook = &AskMeNotebookRequest{Notebooks: []AskMeNotebookItem{{NotebookID: "nb-1"}}}
	if shouldUseEnterprise(mc) {
		t.Fatalf("expected hybrid mode to keep AskMeNotebook request on gemini.google.com")
	}
}
