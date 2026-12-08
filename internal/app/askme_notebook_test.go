package app

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const notebookA = "951040bc-6ce0-49f1-be41-bce0b6d92f93"
const notebookB = "b0a2881a-fc17-4bb2-9c04-c1b7e3895110"
const notebookToken = "CjJ6MAoubm90ZWJvb2tzLzk1MTA0MGJjLTZjZTAtNDlmMS1iZTQxLWJjZTBiNmQ5MmY5MxAUGg1Bc2tNZSBLQjogR0VPSA5iAA=="

func TestAskMeNotebookWire(t *testing.T) {
	if got := encodeNotebookProtoB64(notebookA, "AskMe KB: GEO"); got != notebookToken {
		t.Fatalf("token = %q, want Chrome's %q", got, notebookToken)
	}
	n := AskMeNotebookRequest{
		Notebooks:    []AskMeNotebookItem{{notebookA, "AskMe KB: GEO"}, {notebookB, "Second"}},
		Conversation: &AskMeNotebookConversation{"c_123", "r_456", "rc_789"},
	}
	inner := make([]interface{}, innerSlots)
	inner[0] = []interface{}{"prompt", 0, nil, []interface{}{"file"}}
	n.applyTo(inner)
	want := []interface{}{"file",
		[]interface{}{[]interface{}{nil, 20, 14, ""}, "AskMe KB: GEO", notebookToken},
		[]interface{}{[]interface{}{nil, 20, 14, ""}, "Second", encodeNotebookProtoB64(notebookB, "Second")},
	}
	if !reflect.DeepEqual(jsonIndex(inner[0], 3), want) ||
		!reflect.DeepEqual(inner[2], []interface{}{"c_123", "r_456", "rc_789"}) ||
		!reflect.DeepEqual(inner[30], []interface{}{4, 27, 28, 16, 19, 12}) {
		t.Fatalf("invalid notebook request wire slots: %v", inner)
	}
}

func TestAskMeNotebookGate(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef"
	validItem := `{"notebook_id":"` + notebookA + `","title":"Geo"}`
	valid := `{"notebooks":[` + validItem + `]}`
	file := filepath.Join(t.TempDir(), "notebook-key")
	if err := os.WriteFile(file, []byte(" \t"+key+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	short := filepath.Join(t.TempDir(), "short-key")
	if err := os.WriteFile(short, []byte("short"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, file, header, notebook, extra, message string
		status                                       int
	}{
		{"missing file", file + ".missing", key, valid, "", "forbidden", 403},
		{"short key", short, "short", valid, "", "forbidden", 403},
		{"missing header", file, "", valid, "", "forbidden", 403},
		{"wrong key", file, strings.Repeat("x", len(key)), valid, "", "forbidden", 403},
		{"stream", file, key, valid, `,"stream":true`, "notebook requests must not stream", 400},
		{"empty notebooks", file, key, `{"notebooks":[]}`, "", "require 1 to 10", 400},
		{"too many", file, key, `{"notebooks":[` + strings.Repeat(validItem+",", 10) + validItem + `]}`, "", "require 1 to 10", 400},
		{"bad uuid", file, key, strings.ReplaceAll(valid, notebookA, strings.ToUpper(notebookA)), "", "invalid or duplicate notebook_id", 400},
		{"duplicate", file, key, `{"notebooks":[` + validItem + "," + validItem + `]}`, "", "invalid or duplicate notebook_id", 400},
		{"missing title", file, key, strings.ReplaceAll(valid, "Geo", ""), "", "invalid notebook title", 400},
		{"title byte limit", file, key, strings.ReplaceAll(valid, "Geo", strings.Repeat("é", 129)), "", "invalid notebook title", 400},
		{"invalid UTF-8", file, key, strings.ReplaceAll(valid, "Geo", "\xff"), "", "invalid askme_notebook", 400},
		{"title control", file, key, strings.ReplaceAll(valid, "Geo", `Geo\u007f`), "", "invalid notebook title", 400},
		{"conversation prefix", file, key, strings.TrimSuffix(valid, "}") + `,"conversation":{"cid":"c_good","rid":"rc_wrong","rcid":"rc_good"}}`, "", "invalid notebook conversation", 400},
		{"conversation injection", file, key, strings.TrimSuffix(valid, "}") + `,"conversation":{"cid":"c_bad\n","rid":"r_good","rcid":"rc_good"}}`, "", "invalid notebook conversation", 400},
		{"incomplete conversation", file, key, strings.TrimSuffix(valid, "}") + `,"conversation":{"cid":"c_good","rid":"r_good"}}`, "", "invalid notebook conversation", 400},
		// A valid notebook proceeds to ordinary model validation without contacting Google.
		{"success", file, key, valid, "", "unknown model", 400},
		{"plain request", file + ".missing", "", "null", "", "unknown model", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GEMINI_NOTEBOOK_KEY_FILE", tc.file)
			r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(
				`{"model":"askme-unknown-model","askme_notebook":`+tc.notebook+tc.extra+"}"))
			r.Header.Set("X-AskMe-Notebook-Key", tc.header)
			w := httptest.NewRecorder()
			handleChatCompletions(w, r)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.message) {
				t.Fatalf("got HTTP %d %s", w.Code, w.Body.String())
			}
			if tc.status == 403 && strings.TrimSpace(w.Body.String()) != `{"error":{"message":"forbidden","type":"permission_error"}}` {
				t.Fatalf("unexpected forbidden response: %s", w.Body.String())
			}
		})
	}
}

func TestAskMeNotebookResponse(t *testing.T) {
	group := func(uri, title string) interface{} {
		return []interface{}{nil, []interface{}{[]interface{}{nil, 20, title, nil, nil, uri, nil, nil, nil, nil, nil, "application/pdf"}}}
	}
	first := group("notebook://notebooks/"+notebookA+"/sources/shared", "First")
	second := group("notebook://notebooks/"+notebookB+"/sources/shared", "Second")
	web := group("https://example.org/sources/web", "Web")
	entries := []interface{}{
		[]interface{}{[]interface{}{"[cite: 1, 2]", 0}, []interface{}{first, second, first, web}, []interface{}{"claim", 0}},
		[]interface{}{[]interface{}{"[cite: 3]", 0}, []interface{}{web}},
	}
	candidate := make([]interface{}, 13)
	candidate[0] = "rc_789"
	candidate[1] = []interface{}{"Answer [cite: 1, 2]"}
	candidate[12] = []interface{}{map[string]interface{}{"44": entries}}
	payload := []interface{}{nil, []interface{}{"c_123", "r_456"}, nil, nil, []interface{}{candidate}}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	frame := testFrame(t, string(raw))
	n := AskMeNotebookRequest{Notebooks: []AskMeNotebookItem{{notebookA, "First"}, {notebookB, "Second"}}}
	got := n.responseMetadata(frame)
	want := AskMeResponseMetadata{
		NotebookIDs:  []string{notebookA, notebookB},
		Conversation: &AskMeNotebookConversation{"c_123", "r_456", "rc_789"},
		Citations: []AskMeNotebookCitation{{Marker: "[cite: 1, 2]", Ordinal: 0, Claim: "claim", Sources: []AskMeNotebookSource{
			{notebookA, "shared", "First", "application/pdf"}, {notebookB, "shared", "Second", "application/pdf"},
		}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("metadata = %+v, want %+v", got, want)
	}
	if text := extractResponseTextWithCitations(frame, true); text != "Answer [cite: 1, 2]" {
		t.Fatalf("notebook text = %q", text)
	}
	if text := extractResponseText(frame); text != "Answer" {
		t.Fatalf("plain chat text = %q", text)
	}
	if got := n.responseMetadata(strings.ReplaceAll(frame, "r_456", "wrong")); got.Conversation != nil {
		t.Fatalf("invalid conversation was returned: %+v", got.Conversation)
	}
}
