package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
)

var (
	enterpriseSectionMarkerRe = regexp.MustCompile(`(?m)\s*\[\[section:[^\]]*\]\]\s*`)
	enterpriseEmptyDataStore  = struct{}{}
)

type enterpriseAdditionalParams struct {
	Token  string `json:"token"`
	Origin string `json:"origin"`
}

type enterpriseAddContextFileReq struct {
	ConfigID              string                     `json:"configId"`
	AdditionalParams      enterpriseAdditionalParams `json:"additionalParams"`
	AddContextFileRequest struct {
		Name         string `json:"name"`
		FileName     string `json:"fileName"`
		MimeType     string `json:"mimeType"`
		FileContents string `json:"fileContents"`
	} `json:"addContextFileRequest"`
}

type enterpriseAddContextFileResp struct {
	AddContextFileResponse *struct {
		Session   string `json:"session"`
		FileID    string `json:"fileId"`
		FileName  string `json:"fileName"`
		MimeType  string `json:"mimeType"`
		ByteCount string `json:"byteCount"`
	} `json:"addContextFileResponse"`
	Error *enterpriseAPIError `json:"error"`
}

type enterpriseStreamAssistEnvelope struct {
	ConfigID            string                     `json:"configId"`
	AdditionalParams    enterpriseAdditionalParams `json:"additionalParams"`
	StreamAssistRequest enterpriseStreamAssistReq  `json:"streamAssistRequest"`
}

type enterpriseStreamAssistReq struct {
	Session                string                            `json:"session"`
	Query                  enterpriseQuery                   `json:"query"`
	Filter                 string                            `json:"filter"`
	FileIDs                []string                          `json:"fileIds"`
	AnswerGenerationMode   string                            `json:"answerGenerationMode"`
	AgentsSpec             map[string]interface{}            `json:"agentsSpec"`
	AgentsConfig           map[string]interface{}            `json:"agentsConfig,omitempty"`
	ToolsSpec              map[string]interface{}            `json:"toolsSpec"`
	LanguageCode           string                            `json:"languageCode"`
	UserMetadata           *enterpriseUserMetadata           `json:"userMetadata,omitempty"`
	AssistSkippingMode     string                            `json:"assistSkippingMode"`
	AssistGenerationConfig *enterpriseAssistGenerationConfig `json:"assistGenerationConfig,omitempty"`
}

type enterpriseQuery struct {
	Parts []enterpriseQueryPart `json:"parts"`
}

type enterpriseQueryPart struct {
	Text string `json:"text"`
}

type enterpriseUserMetadata struct {
	TimeZone string `json:"timeZone"`
}

type enterpriseAssistGenerationConfig struct {
	ModelID string `json:"modelId,omitempty"`
}

type enterpriseDeleteSessionEnvelope struct {
	ConfigID             string                     `json:"configId"`
	AdditionalParams     enterpriseAdditionalParams `json:"additionalParams"`
	DeleteSessionRequest struct {
		Name string `json:"name"`
	} `json:"deleteSessionRequest"`
}

type enterpriseAPIError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Status  string `json:"status"`
}

func (e *enterpriseAPIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Status != "" {
		return fmt.Sprintf("enterprise API error %d (%s): %s", e.Code, e.Status, e.Message)
	}
	return fmt.Sprintf("enterprise API error %d: %s", e.Code, e.Message)
}

type enterpriseStreamChunk struct {
	UToken               string              `json:"uToken"`
	Error                *enterpriseAPIError `json:"error"`
	StreamAssistResponse *struct {
		Answer *struct {
			Name      string `json:"name"`
			State     string `json:"state"`
			ADKAuthor string `json:"adkAuthor"`
			Replies   []struct {
				ReplyID         string `json:"replyId"`
				Agent           string `json:"agent"`
				GroundedContent *struct {
					Content *struct {
						Role       string `json:"role"`
						Text       string `json:"text"`
						Thought    bool   `json:"thought"`
						InlineData *struct {
							MimeType string `json:"mimeType"`
							Data     string `json:"data"`
						} `json:"inlineData"`
						File *struct {
							FileID   string `json:"fileId"`
							MimeType string `json:"mimeType"`
						} `json:"file"`
					} `json:"content"`
					TextGroundingMetadata *struct {
						References []struct {
							Title string `json:"title"`
							URI   string `json:"uri"`
						} `json:"references"`
					} `json:"textGroundingMetadata"`
				} `json:"groundedContent"`
			} `json:"replies"`
		} `json:"answer"`
		SessionInfo *struct {
			Session string `json:"session"`
			QueryID string `json:"queryId"`
			TurnID  string `json:"turnId"`
		} `json:"sessionInfo"`
		ModelInfo *struct {
			Model              string `json:"model"`
			RequestedModel     string `json:"requestedModel"`
			ModelSelectionMode string `json:"modelSelectionMode"`
		} `json:"modelInfo"`
	} `json:"streamAssistResponse"`
}

type enterpriseGeneratedFile struct {
	FileID   string
	MimeType string
}

type enterpriseStreamParsed struct {
	Text           string
	Reasoning      string
	Session        string
	UpstreamModel  string
	FinalState     string
	InlineMedia    []MediaArtifact
	GeneratedFiles []enterpriseGeneratedFile
	Citations      [][2]string // [title, uri]
}

func cleanEnterpriseDelta(s string) string {
	if s == "" {
		return ""
	}
	if strings.Contains(s, "[[section:") {
		s = enterpriseSectionMarkerRe.ReplaceAllString(s, "\n")
	}
	return s
}

// decodeEnterpriseStream incrementally parses a Google JSON array stream (`[ {...}, {...} ]`),
// invoking onDelta / onReasoning as each chunk arrives.
func decodeEnterpriseStream(r io.Reader, onDelta, onReasoning func(string), onFirstByte func()) (*enterpriseStreamParsed, error) {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("failed to read enterprise stream start: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return nil, fmt.Errorf("unexpected enterprise stream token: %v", tok)
	}

	out := &enterpriseStreamParsed{}
	var textBuf, reasonBuf strings.Builder
	seenFiles := map[string]bool{}
	seenCites := map[string]bool{}
	gotFirst := false

	for dec.More() {
		var chunk enterpriseStreamChunk
		if err := dec.Decode(&chunk); err != nil {
			return out, fmt.Errorf("failed to decode enterprise stream chunk: %w", err)
		}
		if !gotFirst {
			gotFirst = true
			if onFirstByte != nil {
				onFirstByte()
			}
		}
		if chunk.Error != nil {
			return out, chunk.Error
		}
		resp := chunk.StreamAssistResponse
		if resp == nil {
			continue
		}
		if resp.SessionInfo != nil && resp.SessionInfo.Session != "" {
			out.Session = resp.SessionInfo.Session
		}
		if resp.ModelInfo != nil && resp.ModelInfo.Model != "" {
			out.UpstreamModel = resp.ModelInfo.Model
		}
		if resp.Answer == nil {
			continue
		}
		if resp.Answer.State != "" {
			out.FinalState = resp.Answer.State
		}
		for _, rep := range resp.Answer.Replies {
			gc := rep.GroundedContent
			if gc == nil {
				continue
			}
			if gc.TextGroundingMetadata != nil {
				for _, ref := range gc.TextGroundingMetadata.References {
					if ref.URI != "" && !seenCites[ref.URI] {
						seenCites[ref.URI] = true
						out.Citations = append(out.Citations, [2]string{ref.Title, ref.URI})
					}
				}
			}
			c := gc.Content
			if c == nil {
				continue
			}
			if c.InlineData != nil && c.InlineData.Data != "" && c.InlineData.MimeType != "application/json+a2ui" {
				if rawBytes, derr := base64.StdEncoding.DecodeString(c.InlineData.Data); derr == nil && len(rawBytes) > 0 {
					out.InlineMedia = append(out.InlineMedia, MediaArtifact{
						Mime: c.InlineData.MimeType,
						Data: rawBytes,
					})
				}
			}
			if c.File != nil && c.File.FileID != "" && !seenFiles[c.File.FileID] {
				seenFiles[c.File.FileID] = true
				out.GeneratedFiles = append(out.GeneratedFiles, enterpriseGeneratedFile{
					FileID:   c.File.FileID,
					MimeType: c.File.MimeType,
				})
			}
			if c.Text == "" {
				continue
			}
			if c.Thought {
				reasonBuf.WriteString(c.Text)
				if onReasoning != nil {
					onReasoning(c.Text)
				}
				continue
			}
			cleaned := cleanEnterpriseDelta(c.Text)
			if cleaned == "" {
				continue
			}
			textBuf.WriteString(cleaned)
			if onDelta != nil {
				onDelta(cleaned)
			}
		}
	}

	// Consume closing ']'.
	_, _ = dec.Token()

	out.Text = strings.TrimSpace(textBuf.String())
	out.Reasoning = strings.TrimSpace(reasonBuf.String())
	return out, nil
}

func enterpriseRPCURL(method, apiKey string) string {
	base := strings.TrimRight(discoveryEngineBaseURL, "/")
	loc := enterpriseLocation()
	return fmt.Sprintf("%s/locations/%s/%s?key=%s", base, url.PathEscape(loc), method, url.QueryEscape(apiKey))
}

func applyEnterpriseHeaders(set func(k, v string), cookie string, pageCfg enterprisePageConfig) {
	origin := enterpriseOrigin()
	set("Content-Type", "application/json")
	set("Origin", origin)
	set("Referer", origin+"/")
	set("Cookie", cookie)
	if auth := makeEnterpriseSAPISIDAuth(cookie, origin, time.Now()); auth != "" {
		set("Authorization", auth)
	}
	set("X-Goog-Api-Client", enterpriseAPIClientHeader)
	set("X-Goog-AuthUser", strconv.Itoa(pageCfg.AuthUser))
	if pageCfg.ServerToken != "" {
		set("X-Server-Token", pageCfg.ServerToken)
	}
}

func doEnterpriseHTTP(method, targetURL string, payload []byte, cookie string, pageCfg enterprisePageConfig, proxyURL string, timeoutSec int) (int, io.ReadCloser, error) {
	if proxyURL != "" {
		var bodyReader io.Reader
		if payload != nil {
			bodyReader = bytes.NewReader(payload)
		}
		req, err := http.NewRequest(method, targetURL, bodyReader)
		if err != nil {
			return 0, nil, err
		}
		applyBrowserHeaders(req)
		applyEnterpriseHeaders(req.Header.Set, cookie, pageCfg)
		if timeoutSec > 0 {
			req.Header.Set("X-Server-Timeout", strconv.Itoa(timeoutSec))
		}
		resp, err := getStdlibClient(proxyURL).Do(req)
		if err != nil {
			return 0, nil, err
		}
		return resp.StatusCode, resp.Body, nil
	}

	var bodyReader io.Reader
	if payload != nil {
		bodyReader = bytes.NewReader(payload)
	}
	req, err := fhttp.NewRequest(method, targetURL, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	applyBrowserFHeaders(req)
	applyEnterpriseHeaders(req.Header.Set, cookie, pageCfg)
	if timeoutSec > 0 {
		req.Header.Set("X-Server-Timeout", strconv.Itoa(timeoutSec))
	}
	resp, err := getTLSClient().Do(req)
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, resp.Body, nil
}

func enterpriseUploadFile(sessionName string, u pendingUpload, cookie string, pageCfg enterprisePageConfig, proxyURL string) (session string, fileID string, err error) {
	if sessionName == "" {
		sessionName = "-"
	}
	var env enterpriseAddContextFileReq
	env.ConfigID = pageCfg.ConfigID
	env.AdditionalParams = enterpriseAdditionalParams{Token: "-", Origin: "ORIGIN_UNSPECIFIED"}
	env.AddContextFileRequest.Name = sessionName
	env.AddContextFileRequest.FileName = u.Name
	env.AddContextFileRequest.MimeType = u.Mime
	env.AddContextFileRequest.FileContents = base64.StdEncoding.EncodeToString(u.Data)

	body, err := json.Marshal(env)
	if err != nil {
		return "", "", err
	}
	status, rc, err := doEnterpriseHTTP("POST", enterpriseRPCURL("widgetAddContextFile", pageCfg.APIKey), body, cookie, pageCfg, proxyURL, 120)
	if err != nil {
		return "", "", err
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, 2<<20))
	if err != nil {
		return "", "", err
	}
	if status != http.StatusOK {
		return "", "", fmt.Errorf("widgetAddContextFile HTTP %d: %s", status, truncate(string(raw), 240))
	}
	var resp enterpriseAddContextFileResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", "", fmt.Errorf("invalid widgetAddContextFile JSON: %w", err)
	}
	if resp.Error != nil {
		return "", "", resp.Error
	}
	if resp.AddContextFileResponse == nil || resp.AddContextFileResponse.FileID == "" {
		return "", "", errors.New("widgetAddContextFile returned empty fileId")
	}
	return resp.AddContextFileResponse.Session, resp.AddContextFileResponse.FileID, nil
}

func enterpriseDeleteSession(sessionName, cookie string, pageCfg enterprisePageConfig, proxyURL string) {
	if sessionName == "" || sessionName == "-" || cookie == "" {
		return
	}
	var env enterpriseDeleteSessionEnvelope
	env.ConfigID = pageCfg.ConfigID
	env.AdditionalParams = enterpriseAdditionalParams{Token: "-", Origin: "ORIGIN_UNSPECIFIED"}
	env.DeleteSessionRequest.Name = sessionName
	body, err := json.Marshal(env)
	if err != nil {
		return
	}
	status, rc, err := doEnterpriseHTTP("POST", enterpriseRPCURL("widgetDeleteSession", pageCfg.APIKey), body, cookie, pageCfg, proxyURL, 30)
	if err != nil {
		logf("[enterprise] widgetDeleteSession failed: %v", err)
		return
	}
	defer rc.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(rc, 64<<10))
	if status != http.StatusOK {
		logf("[enterprise] widgetDeleteSession HTTP %d", status)
	}
}

func enterpriseDownloadFile(sessionName, fileID, mimeType, cookie string, pageCfg enterprisePageConfig, proxyURL string) (MediaArtifact, error) {
	if sessionName == "" || fileID == "" {
		return MediaArtifact{}, errors.New("missing session or fileId for enterprise download")
	}
	base := strings.TrimRight(discoveryEngineBaseURL, "/")
	loc := enterpriseLocation()
	// sessionName is "collections/.../engines/.../sessions/<id>"; downloadFile needs project path if known.
	pathPrefix := sessionName
	if pageCfg.ProjectNumber != "" && !strings.HasPrefix(sessionName, "projects/") {
		pathPrefix = fmt.Sprintf("projects/%s/locations/%s/%s", pageCfg.ProjectNumber, loc, sessionName)
	}
	target := fmt.Sprintf("%s/%s:downloadFile?fileId=%s&alt=media&key=%s",
		base, pathPrefix, url.QueryEscape(fileID), url.QueryEscape(pageCfg.APIKey))

	status, rc, err := doEnterpriseHTTP("GET", target, nil, cookie, pageCfg, proxyURL, 120)
	if err != nil {
		return MediaArtifact{}, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, 32<<20))
	if err != nil {
		return MediaArtifact{}, err
	}
	if status != http.StatusOK {
		return MediaArtifact{}, fmt.Errorf("enterprise downloadFile HTTP %d", status)
	}
	if mimeType == "" {
		mimeType = http.DetectContentType(data)
	}
	return MediaArtifact{Mime: mimeType, Data: data}, nil
}

func buildEnterpriseToolsSpec(mc ModelConfig) map[string]interface{} {
	toolsSpec := map[string]interface{}{
		"toolRegistry": "default_tool_registry",
	}
	if cfg.EnterpriseWebSearch && !mc.EnterpriseNoSearch {
		toolsSpec["webGroundingSpec"] = map[string]interface{}{}
	}
	if len(cfg.EnterpriseDataStores) > 0 {
		specs := make([]map[string]string, 0, len(cfg.EnterpriseDataStores))
		for _, ds := range cfg.EnterpriseDataStores {
			if ds = strings.TrimSpace(ds); ds != "" {
				specs = append(specs, map[string]string{"dataStore": ds})
			}
		}
		if len(specs) > 0 {
			toolsSpec["vertexAiSearchSpec"] = map[string]interface{}{
				"dataStoreSpecs": specs,
			}
		}
	}
	switch mc.Tool {
	case toolImage:
		toolsSpec["imageGenerationSpec"] = map[string]interface{}{}
	case toolVideo:
		toolsSpec["videoGenerationSpec"] = map[string]interface{}{}
	case toolCanvas:
		toolsSpec["canvasSpec"] = map[string]interface{}{}
	}
	return toolsSpec
}

func buildEnterpriseStreamEnvelope(configID, sessionName, prompt string, fileIDs []string, mc ModelConfig) enterpriseStreamAssistEnvelope {
	if sessionName == "" {
		sessionName = "-"
	}
	if fileIDs == nil {
		fileIDs = []string{}
	}
	req := enterpriseStreamAssistReq{
		Session: sessionName,
		Query: enterpriseQuery{
			Parts: []enterpriseQueryPart{{Text: prompt}},
		},
		Filter:               "",
		FileIDs:              fileIDs,
		AnswerGenerationMode: "NORMAL",
		AgentsSpec:           map[string]interface{}{},
		ToolsSpec:            buildEnterpriseToolsSpec(mc),
		LanguageCode:         "en-US",
		UserMetadata:         &enterpriseUserMetadata{TimeZone: "Asia/Singapore"},
		AssistSkippingMode:   "REQUEST_ASSIST",
	}
	if mc.EnterpriseAgent != "" {
		req.AnswerGenerationMode = "AGENT"
		req.AgentsConfig = map[string]interface{}{"agent": mc.EnterpriseAgent}
		req.AgentsSpec = map[string]interface{}{
			"agentSpecs": []map[string]string{{"agentId": mc.EnterpriseAgent}},
		}
	}
	if mc.EnterpriseModelID != "" {
		req.AssistGenerationConfig = &enterpriseAssistGenerationConfig{
			ModelID: mc.EnterpriseModelID,
		}
	}
	return enterpriseStreamAssistEnvelope{
		ConfigID: configID,
		AdditionalParams: enterpriseAdditionalParams{
			Token:  "-",
			Origin: "ORIGIN_UNSPECIFIED",
		},
		StreamAssistRequest: req,
	}
}

// enterpriseStreamOnce executes one request against Gemini Enterprise using the shared
// cookie pool, proxy pool, rate limiter, and streaming callback contract.
func enterpriseStreamOnce(prompt, latest string, mc ModelConfig, pending []pendingUpload,
	onDelta, onReasoning func(string), exclude map[int64]bool) (*StreamResult, error) {
	if mc.AskMeNotebook != nil {
		return &StreamResult{}, errors.New("AskMe NotebookLM requests require gemini.google.com backend (use --backend hybrid)")
	}
	configID := strings.TrimSpace(cfg.EnterpriseConfigID)
	if configID == "" {
		return &StreamResult{}, errors.New("enterprise_config_id is required for enterprise backend")
	}

	var acct *CookieAccount
	skip := exclude
	if mc.PinAccountID > 0 {
		a := accountByID(mc.PinAccountID)
		if a == nil || a.Status != "enabled" {
			return &StreamResult{}, &pinnedAccountError{ID: mc.PinAccountID}
		}
		acct = a
	} else {
		a, s, err := pickAccountForModel(mc, exclude)
		if err != nil {
			return &StreamResult{}, err
		}
		acct, skip = a, s
	}
	if acct == nil {
		return &StreamResult{}, errors.New("gemini enterprise requires a signed-in Google Workspace account in the cookie pool")
	}

	picked, pickedOK, err := acquireSlot(acct.ProxyID)
	if err != nil {
		return &StreamResult{AccountID: acct.ID, AccountLabel: acct.Label}, err
	}
	defer releaseSlot(picked.ID)

	proxyURL := picked.URL
	proxyID := picked.ID
	proxyName := picked.Name
	if !pickedOK {
		proxyName = "direct"
	}

	attrib := func(e error) (*StreamResult, error) {
		return &StreamResult{
			ProxyID:      proxyID,
			ProxyName:    proxyName,
			AccountID:    acct.ID,
			AccountLabel: acct.Label,
		}, e
	}

	// Bootstrap page config (API key, optional server token, authuser) on up to maxCookieTries accounts.
	var pageCfg enterprisePageConfig
	var lastCookieErr error
	cookieStr := ""
	for try := 0; try < maxCookieTries && acct != nil; try++ {
		if try > 0 {
			if mc.PinAccountID > 0 {
				break
			}
			next, s, perr := pickAccountForModel(mc, skip)
			if perr != nil || next == nil {
				break
			}
			acct, skip = next, s
		}
		if acct.ID > 0 && proxyID > 0 && acct.ProxyID != proxyID {
			bindAccountProxy(acct.ID, proxyID)
		}
		pc, perr := getEnterpriseConfig(acct.Cookie, acct.AuthUser, configID, proxyURL)
		if perr == nil {
			pageCfg = pc
			cookieStr = acct.Cookie
			break
		}
		if enterpriseErrBlamesCookie(perr) {
			markCookieByStatus(acct.ID, 401, perr.Error())
		}
		lastCookieErr = perr
		skip = copyExcluded(skip, acct.ID)
		if mc.PinAccountID > 0 {
			break
		}
	}
	if cookieStr == "" {
		if lastCookieErr != nil {
			if len(pending) > 0 {
				return attrib(fileFailure(lastCookieErr, fileUnavailable))
			}
			return attrib(lastCookieErr)
		}
		return attrib(errors.New("no valid Google Workspace cookie available for Gemini Enterprise"))
	}

	// Upload attachments if present. First upload uses name="-" to auto-create a session.
	sessionName := "-"
	var fileIDs []string
	for _, u := range pending {
		sess, fid, uerr := enterpriseUploadFile(sessionName, u, cookieStr, pageCfg, proxyURL)
		if uerr != nil {
			if enterpriseErrBlamesCookie(uerr) {
				invalidateEnterpriseConfig(cookieStr)
				markCookieByStatus(acct.ID, 401, uerr.Error())
			}
			return attrib(fileFailure(uerr, fileUploadFailed))
		}
		if sess != "" {
			sessionName = sess
		}
		fileIDs = append(fileIDs, fid)
	}

	env := buildEnterpriseStreamEnvelope(configID, sessionName, prompt, fileIDs, mc)
	payload, err := json.Marshal(env)
	if err != nil {
		return attrib(err)
	}

	start := time.Now()
	var ttfbMs int64
	var parsed *enterpriseStreamParsed
	var emittedText, emittedReason strings.Builder
	var lastErr error

	maxAttempts := rtCfg().RetryAttempts
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(rtCfg().RetryDelaySec) * time.Second)
		}
		status, rc, derr := doEnterpriseHTTP(
			"POST",
			enterpriseRPCURL("widgetStreamAssist", pageCfg.APIKey),
			payload,
			cookieStr,
			pageCfg,
			proxyURL,
			rtCfg().RequestTimeout,
		)
		if derr != nil {
			lastErr = derr
			if pickedOK {
				recordProxyResult(picked.ID, false, derr.Error())
			}
			if !retryAfterTimeout(derr) {
				break
			}
			continue
		}
		if status != http.StatusOK {
			errBody, _ := io.ReadAll(io.LimitReader(rc, 64<<10))
			rc.Close()
			lastErr = fmt.Errorf("enterprise widgetStreamAssist HTTP %d: %s", status, truncate(string(errBody), 240))
			if status == http.StatusUnauthorized || status == http.StatusForbidden {
				invalidateEnterpriseConfig(cookieStr)
				markCookieByStatus(acct.ID, status, lastErr.Error())
				break
			}
			if status >= 400 && status < 500 && status != http.StatusTooManyRequests {
				break
			}
			continue
		}

		wrappedDelta := func(s string) {
			emittedText.WriteString(s)
			if onDelta != nil {
				onDelta(s)
			}
		}
		wrappedReason := func(s string) {
			emittedReason.WriteString(s)
			if onReasoning != nil {
				onReasoning(s)
			}
		}
		p, perr := decodeEnterpriseStream(rc, wrappedDelta, wrappedReason, func() {
			ttfbMs = time.Since(start).Milliseconds()
		})
		rc.Close()
		if perr != nil {
			lastErr = perr
			if enterpriseErrBlamesCookie(perr) {
				invalidateEnterpriseConfig(cookieStr)
				markCookieByStatus(acct.ID, 401, perr.Error())
				break
			}
			if emittedText.Len() > 0 || emittedReason.Len() > 0 {
				break
			}
			continue
		}
		parsed = p
		lastErr = nil
		break
	}

	if lastErr != nil {
		return attrib(lastErr)
	}
	if parsed == nil {
		return attrib(errors.New("enterprise stream returned nil result"))
	}

	if acct.ID > 0 {
		markCookieByStatus(acct.ID, 200, "")
	}
	if pickedOK {
		recordProxyResult(picked.ID, true, "")
	}

	finalSession := parsed.Session
	if finalSession == "" && sessionName != "-" {
		finalSession = sessionName
	}

	// Download any generated files before deleting the session.
	artifacts := append([]MediaArtifact(nil), parsed.InlineMedia...)
	var mediaErr error
	for _, gf := range parsed.GeneratedFiles {
		art, derr := enterpriseDownloadFile(finalSession, gf.FileID, gf.MimeType, cookieStr, pageCfg, proxyURL)
		if derr != nil {
			mediaErr = derr
			logf("[enterprise] downloadFile %s failed: %v", gf.FileID, derr)
			continue
		}
		artifacts = append(artifacts, art)
	}

	if cfg.EnterpriseDeleteSession && finalSession != "" {
		go enterpriseDeleteSession(finalSession, cookieStr, pageCfg, proxyURL)
	}

	res := &StreamResult{
		Emitted:          emittedText.String(),
		Text:             parsed.Text,
		Raw:              parsed.Text,
		Reasoning:        parsed.Reasoning,
		EmittedReasoning: emittedReason.String(),
		UpstreamModel:    parsed.UpstreamModel,
		ProxyID:          proxyID,
		ProxyName:        proxyName,
		AccountID:        acct.ID,
		AccountLabel:     acct.Label,
		ConvCID:          finalSession,
		TTFBMs:           ttfbMs,
		TotalMs:          time.Since(start).Milliseconds(),
		Artifacts:        artifacts,
		MediaErr:         mediaErr,
	}

	if rtCfg().StrictModel && mc.EnterpriseModelID != "" && res.UpstreamModel != "" &&
		!strings.EqualFold(res.UpstreamModel, mc.EnterpriseModelID) {
		return res, &ModelDowngradedError{
			Requested: mc.EnterpriseModelID,
			Reported:  res.UpstreamModel,
		}
	}
	return res, nil
}

func copyExcluded(src map[int64]bool, add int64) map[int64]bool {
	dst := make(map[int64]bool, len(src)+1)
	for k, v := range src {
		dst[k] = v
	}
	dst[add] = true
	return dst
}
