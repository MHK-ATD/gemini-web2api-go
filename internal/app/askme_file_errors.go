package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

type askMeFileError string

const (
	fileUnsupportedType askMeFileError = "unsupported_file_type"
	fileTooLarge        askMeFileError = "file_too_large"
	fileInvalid         askMeFileError = "invalid_file"
	fileUnavailable     askMeFileError = "file_unavailable"
	fileUploadFailed    askMeFileError = "upload_failed"
	fileUpstreamTimeout askMeFileError = "upstream_timeout"
	fileUpstreamFailed  askMeFileError = "upstream_failure"
)

func (e askMeFileError) Error() string { return string(e) }

func (e askMeFileError) status() int {
	switch e {
	case fileUnsupportedType:
		return http.StatusUnsupportedMediaType
	case fileTooLarge:
		return http.StatusRequestEntityTooLarge
	case fileInvalid:
		return http.StatusBadRequest
	case fileUnavailable:
		return http.StatusForbidden
	case fileUpstreamTimeout:
		return http.StatusGatewayTimeout
	default:
		return http.StatusBadGateway
	}
}

func fileFailure(err error, fallback askMeFileError) askMeFileError {
	var fileErr askMeFileError
	if errors.As(err, &fileErr) {
		return fileErr
	}
	if isUpstreamTimeout(err) || errors.Is(err, errIdleTimeout) {
		return fileUpstreamTimeout
	}
	return fallback
}

func writeAskMeFileError(w http.ResponseWriter, stream bool, code askMeFileError) {
	const event = "askme_file_error"
	type detail struct {
		Type string         `json:"type"`
		Code askMeFileError `json:"code"`
	}
	body := struct {
		Error detail `json:"error"`
	}{Error: detail{Type: event, Code: code}}
	if !stream {
		writeJSON(w, code.status(), body)
		return
	}
	payload, _ := json.Marshal(body)
	setSSEHeaders(w)
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, payload)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func attachmentPartType(part map[string]interface{}) bool {
	switch getStr(part, "type") {
	case "file", "input_file", "image_url", "input_image", "video_url", "input_video", "input_audio":
		return true
	default:
		return false
	}
}

func hasFileFields(part map[string]interface{}) bool {
	for _, key := range []string{"file", "input_file", "filename", "file_data", "mime_type", "file_id", "file_url"} {
		if _, ok := part[key]; ok {
			return true
		}
	}
	return false
}

// Validate the MIME types AskMe can forward as native file or image attachments.
func checkAskMeMediaType(mt string) error {
	if strings.HasPrefix(mt, "text/") {
		return nil
	}
	switch mt {
	case "image/png", "image/jpeg", "image/jpg", "image/webp", "image/gif", "image/heic", "image/heif",
		"video/mp4", "video/webm", "video/quicktime",
		"audio/wav", "audio/x-wav", "audio/mpeg", "audio/mp4", "audio/aac", "audio/flac", "audio/ogg", "audio/aiff",
		"application/pdf", "application/json", "application/zip", "application/yaml", "application/x-yaml",
		"application/msword", "application/vnd.ms-word",
		"application/vnd.ms-excel", "application/msexcel",
		"application/vnd.ms-powerpoint", "application/mspowerpoint",
		"application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		"application/vnd.openxmlformats-officedocument.presentationml.presentation":
		return nil
	default:
		return fileUnsupportedType
	}
}
