package app

import (
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"
)

type AskMeNotebookItem struct {
	NotebookID string `json:"notebook_id"`
	Title      string `json:"title"`
}

type AskMeNotebookConversation struct {
	CID  string `json:"cid"`
	RID  string `json:"rid"`
	RCID string `json:"rcid"`
}

type AskMeNotebookRequest struct {
	Notebooks    []AskMeNotebookItem        `json:"notebooks"`
	Conversation *AskMeNotebookConversation `json:"conversation,omitempty"`
}

type askMeChatRequest struct {
	AskMeNotebook *AskMeNotebookRequest `json:"askme_notebook,omitempty"`
}

type AskMeNotebookSource struct {
	NotebookID string `json:"notebook_id"`
	SourceID   string `json:"source_id"`
	Title      string `json:"title,omitempty"`
	MimeType   string `json:"mime,omitempty"`
}

type AskMeNotebookCitation struct {
	Marker  string                `json:"marker"`
	Ordinal int                   `json:"ordinal"`
	Claim   string                `json:"claim,omitempty"`
	Sources []AskMeNotebookSource `json:"sources"`
}

type AskMeResponseMetadata struct {
	NotebookIDs  []string                   `json:"notebook_ids"`
	Citations    []AskMeNotebookCitation    `json:"citations"`
	Conversation *AskMeNotebookConversation `json:"conversation,omitempty"`
}

var (
	askMeNotebookID     = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	askMeGeminiIDSuffix = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	askMeSourceID       = regexp.MustCompile(`^[A-Za-z0-9_.~-]{1,256}$`)
)

func (c AskMeNotebookConversation) valid() bool {
	validID := func(id, prefix string) bool {
		suffix, ok := strings.CutPrefix(id, prefix)
		return ok && askMeGeminiIDSuffix.MatchString(suffix)
	}
	return validID(c.CID, "c_") && validID(c.RID, "r_") && validID(c.RCID, "rc_")
}

func askMeNotebookKeyOK(presented string) bool {
	path := os.Getenv("GEMINI_NOTEBOOK_KEY_FILE")
	if path == "" {
		path = "/run/secrets/gemini_notebook_key"
	}
	raw, err := os.ReadFile(path)
	key := bytes.TrimSpace(raw)
	return err == nil && len(key) >= 32 && subtle.ConstantTimeCompare(key, []byte(presented)) == 1
}

func askMeNotebookForRequest(r *http.Request, body []byte, req map[string]interface{}) (*AskMeNotebookRequest, int, map[string]string) {
	if req["askme_notebook"] == nil {
		return nil, 0, nil
	}
	if !askMeNotebookKeyOK(r.Header.Get("X-AskMe-Notebook-Key")) {
		return nil, http.StatusForbidden, map[string]string{"message": "forbidden", "type": "permission_error"}
	}
	invalid := func(message string) (*AskMeNotebookRequest, int, map[string]string) {
		return nil, http.StatusBadRequest, map[string]string{"message": message, "type": "invalid_request_error"}
	}
	if req["stream"] == true {
		return invalid("notebook requests must not stream")
	}
	var input askMeChatRequest
	if !utf8.Valid(body) || json.Unmarshal(body, &input) != nil || input.AskMeNotebook == nil {
		return invalid("invalid askme_notebook")
	}
	notebook := input.AskMeNotebook
	if len(notebook.Notebooks) < 1 || len(notebook.Notebooks) > 10 {
		return invalid("notebook requests require 1 to 10 notebooks")
	}
	seen := make(map[string]bool, len(notebook.Notebooks))
	for _, item := range notebook.Notebooks {
		if !askMeNotebookID.MatchString(item.NotebookID) || seen[item.NotebookID] {
			return invalid("invalid or duplicate notebook_id")
		}
		if strings.TrimSpace(item.Title) == "" || len(item.Title) > 256 ||
			strings.ContainsFunc(item.Title, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return invalid("invalid notebook title")
		}
		seen[item.NotebookID] = true
	}
	if notebook.Conversation != nil && !notebook.Conversation.valid() {
		return invalid("invalid notebook conversation")
	}
	return notebook, 0, nil
}

func encodeNotebookProtoB64(notebookID, title string) string {
	appendString := func(b []byte, field byte, value string) []byte {
		b = append(b, field<<3|2)
		b = binary.AppendUvarint(b, uint64(len(value)))
		return append(b, value...)
	}
	b := appendString(nil, 1, "z0\n.notebooks/"+notebookID)
	b = append(b, 2<<3, 20)
	b = appendString(b, 3, title)
	b = append(b, 9<<3, 14)
	b = appendString(b, 12, "")
	return base64.StdEncoding.EncodeToString(b)
}

func (n AskMeNotebookRequest) applyTo(inner []interface{}) {
	message := inner[0].([]interface{})
	attachments, _ := message[3].([]interface{})
	for _, item := range n.Notebooks {
		attachments = append(attachments, []interface{}{
			[]interface{}{nil, 20, 14, ""}, item.Title, encodeNotebookProtoB64(item.NotebookID, item.Title),
		})
	}
	message[3] = attachments
	inner[30] = []interface{}{4, 27, 28, 16, 19, 12}
	if c := n.Conversation; c != nil {
		inner[2] = []interface{}{c.CID, c.RID, c.RCID}
	}
}

func (n AskMeNotebookRequest) responseMetadata(raw string) AskMeResponseMetadata {
	metadata := AskMeResponseMetadata{
		NotebookIDs: make([]string, 0, len(n.Notebooks)),
		Citations:   []AskMeNotebookCitation{},
	}
	for _, item := range n.Notebooks {
		metadata.NotebookIDs = append(metadata.NotebookIDs, item.NotebookID)
	}
	for line := range strings.Lines(raw) {
		payload := innerOfLine(line)
		candidate := jsonIndex(jsonIndex(payload, 4), 0)
		if citations := extractAskMeNotebookCitations(candidate); len(citations) != 0 {
			metadata.Citations = citations
		}
	}
	cid, rid, rcid, _ := parseConvIDs(raw)
	conversation := AskMeNotebookConversation{CID: cid, RID: rid, RCID: rcid}
	if conversation.valid() {
		metadata.Conversation = &conversation
	}
	return metadata
}

func extractAskMeNotebookCitations(candidate interface{}) []AskMeNotebookCitation {
	fields, _ := jsonIndex(jsonIndex(candidate, 12), 0).(map[string]interface{})
	entries, _ := fields["44"].([]interface{})
	var citations []AskMeNotebookCitation
	for _, entry := range entries {
		head := jsonIndex(entry, 0)
		marker, _ := jsonIndex(head, 0).(string)
		ordinal, ok := jsonIndex(head, 1).(float64)
		if marker == "" || !ok || ordinal < 0 || ordinal > 1<<31-1 || ordinal != float64(int(ordinal)) {
			continue
		}
		citation := AskMeNotebookCitation{Marker: marker, Ordinal: int(ordinal)}
		citation.Claim, _ = jsonIndex(jsonIndex(entry, 2), 0).(string)
		groups, _ := jsonIndex(entry, 1).([]interface{})
		seen := make(map[string]bool)
		for _, group := range groups {
			description := jsonIndex(jsonIndex(group, 1), 0)
			uri, _ := jsonIndex(description, 5).(string)
			path, ok := strings.CutPrefix(uri, "notebook://notebooks/")
			if !ok {
				continue
			}
			notebookID, sourceID, ok := strings.Cut(path, "/sources/")
			if !ok || !askMeNotebookID.MatchString(notebookID) || !askMeSourceID.MatchString(sourceID) {
				continue
			}
			key := notebookID + "/" + sourceID
			if seen[key] {
				continue
			}
			seen[key] = true
			source := AskMeNotebookSource{NotebookID: notebookID, SourceID: sourceID}
			source.Title, _ = jsonIndex(description, 2).(string)
			source.MimeType, _ = jsonIndex(description, 11).(string)
			citation.Sources = append(citation.Sources, source)
		}
		if len(citation.Sources) != 0 {
			citations = append(citations, citation)
		}
	}
	return citations
}
