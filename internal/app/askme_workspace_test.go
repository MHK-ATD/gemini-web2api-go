package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAskMeWorkspaceChatSlots(t *testing.T) {
	before := rtCfg()
	for _, name := range []string{"gemini-4-hydrogen", "gemini-4-hydrogen-thinking"} {
		for _, tc := range []struct {
			name    string
			headers []string
			want    interface{}
		}{
			{"header", []string{"1"}, 1},
			{"missing", nil, nil},
			{"other", []string{"true"}, nil},
			{"duplicate", []string{"1", "0"}, nil},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader("{\"askme_temporary\":true}"))
				for _, header := range tc.headers {
					r.Header.Add("X-AskMe-Temporary", header)
				}
				mc := Models[name]
				if mc.HexID == "" {
					t.Fatalf("missing model %s", name)
				}
				mc.askMeChat = true
				mc.askMeTemporary = askMeTemporaryRequested(r)
				inner := make([]interface{}, innerSlots)
				applyRequestSlots(inner, mc, true, func() bool {
					t.Fatal("Workspace chat queried the consumer account tier")
					return true
				})
				if inner[45] != tc.want || inner[49] != nil {
					t.Fatalf("temporary=%v, consumer override=%v", inner[45], inner[49])
				}
			})
		}
	}
	after := rtCfg()
	if after.TemporaryChat != before.TemporaryChat || after.MultiTurn != before.MultiTurn {
		t.Fatal("per-request header changed global config")
	}
}

func TestAskMeSecretFiles(t *testing.T) {
	const key = "1234567890abcdef"
	base := t.TempDir()
	file := filepath.Join(base, "secret")
	short := filepath.Join(base, "short")
	if err := os.WriteFile(file, []byte("\t "+key+" \n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(short, []byte("    short   \n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, env := range []string{"API_KEY_FILE", "ADMIN_TOKEN_FILE"} {
		t.Run(env, func(t *testing.T) {
			t.Setenv(env, file)
			if got, err := loadSecretFile("", env); err != nil || got != key {
				t.Fatalf("expected trimmed secret from %s, err=%v", env, err)
			}
			for _, path := range []string{short, file + ".missing"} {
				if got, err := loadSecretFile(path, env); err == nil || got != "" ||
					strings.Contains(err.Error(), base) || strings.Contains(err.Error(), key) {
					t.Fatalf("%s did not fail closed with a sanitized error", env)
				}
			}
			t.Setenv(env, "")
			if got, err := loadSecretFile(file, env); err != nil || got != key {
				t.Fatalf("expected trimmed secret from flag, err=%v", err)
			}
		})
	}
}

func TestAskMeV1RequiresBearer(t *testing.T) {
	saved := getAPIKey()
	const key = "test-key-0123456789abcdef"
	apiKeyRuntime.Store(key)
	defer apiKeyRuntime.Store(saved)
	h := requireAPIKey(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	for _, tc := range []struct {
		bearer string
		want   int
	}{{"", 401}, {"wrong", 401}, {key, 204}} {
		r := httptest.NewRequest("POST", "/v1/chat/completions?key="+key, nil)
		r.Header.Set("x-api-key", key)
		r.Header.Set("x-goog-api-key", key)
		r.Header.Set("Authorization", "Bearer "+tc.bearer)
		w := httptest.NewRecorder()
		h(w, r)
		if w.Code != tc.want {
			t.Fatalf("status %d, want %d", w.Code, tc.want)
		}
	}
}
