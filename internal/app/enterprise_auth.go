package app

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
)

const (
	defaultEnterpriseOrigin   = "https://vertexaisearch.cloud.google.com"
	defaultEnterpriseLocation = "global"
	enterpriseAPIBase         = "https://discoveryengine.clients6.google.com/v1alpha"
	enterpriseAPIClientHeader = "gemini-enterprise-classic/1.0.0"

	enterpriseCfgTTL          = 20 * time.Minute
	enterpriseCfgRefreshAhead = 15 * time.Minute
)

var (
	enterpriseCfgMu    sync.Mutex
	enterpriseCfgCache = map[string]enterprisePageConfig{}

	enterpriseErrNotSignedIn  = errors.New("gemini enterprise session not signed in (redirected to login)")
	enterpriseErrUnauthorized = errors.New("gemini enterprise account is not authorized for this configId (HTTP 403)")

	// fetchEnterprisePageConfigFn is replaceable in unit tests.
	fetchEnterprisePageConfigFn = fetchEnterprisePageConfig

	// discoveryEngineBaseURL is replaceable in unit tests.
	discoveryEngineBaseURL = enterpriseAPIBase

	wizWybhlcRe = regexp.MustCompile(`"Wybhlc":"([^"]{10,120})"`)
	wizEbu6GcRe = regexp.MustCompile(`"ebu6Gc":"([^"]{4,200})"`)
	wizLqbZsdRe = regexp.MustCompile(`"LqbZsd":("(?:\\.|[^"\\])*")`)
)

type enterpriseResolvedModel struct {
	ModelID     string `json:"modelId"`
	DisplayName string `json:"displayName"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Promoted    bool   `json:"promoted"`
	IsPreview   bool   `json:"isPreview"`
}

type enterprisePageConfig struct {
	APIKey         string
	ServerToken    string
	AuthUser       int
	ConfigID       string
	EngineName     string // collections/{collection}/engines/{engineId}
	ProjectNumber  string
	ResolvedModels []enterpriseResolvedModel
	ModelConfigs   map[string]string
	Fetched        time.Time
	refreshing     bool
}

type enterpriseLqbZsdPayload struct {
	AnonymousWidgetConfig struct {
		ConfigID         string `json:"configId"`
		SubscriptionTier string `json:"subscriptionTier"`
		UISettings       struct {
			ModelConfigInfo struct {
				ResolvedModels []enterpriseResolvedModel `json:"resolvedModels"`
			} `json:"modelConfigInfo"`
			ModelConfigs map[string]string `json:"modelConfigs"`
		} `json:"uiSettings"`
	} `json:"anonymousWidgetConfig"`
	EngineResourceDetails struct {
		ProjectNumber     string `json:"projectNumber"`
		Location          string `json:"location"`
		CollectionID      string `json:"collectionId"`
		EngineID          string `json:"engineId"`
		EngineDisplayName string `json:"engineDisplayName"`
	} `json:"engineResourceDetails"`
}

func enterpriseOrigin() string {
	o := strings.TrimRight(strings.TrimSpace(cfg.EnterpriseOrigin), "/")
	if o == "" {
		return defaultEnterpriseOrigin
	}
	return o
}

func enterpriseLocation() string {
	loc := strings.TrimSpace(cfg.EnterpriseLocation)
	if loc == "" {
		return defaultEnterpriseLocation
	}
	return loc
}

func enterpriseHomeURL(configID string, authuser int) string {
	origin := enterpriseOrigin()
	if authuser > 0 {
		return fmt.Sprintf("%s/u/%d/home/cid/%s?hl=en_US", origin, authuser, configID)
	}
	return fmt.Sprintf("%s/home/cid/%s?hl=en_US", origin, configID)
}

func enterpriseCacheKey(cookie string, authuser int, configID string) string {
	return cookieKey(cookie) + "/" + strconv.Itoa(authuser) + "/" + configID
}

func invalidateEnterpriseConfig(cookie string) {
	if cookie == "" {
		return
	}
	prefix := cookieKey(cookie) + "/"
	enterpriseCfgMu.Lock()
	for k := range enterpriseCfgCache {
		if strings.HasPrefix(k, prefix) {
			delete(enterpriseCfgCache, k)
		}
	}
	enterpriseCfgMu.Unlock()
}

// makeEnterpriseSAPISIDAuth builds the multi-scheme Authorization header expected by
// discoveryengine.clients6.google.com: SAPISIDHASH, SAPISID1PHASH, and SAPISID3PHASH.
func makeEnterpriseSAPISIDAuth(cookie, origin string, now time.Time) string {
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	if origin == "" {
		origin = defaultEnterpriseOrigin
	}
	ts := now.Unix()
	hashOne := func(scheme, secret string) string {
		if secret == "" {
			return ""
		}
		sum := sha1.Sum([]byte(fmt.Sprintf("%d %s %s", ts, secret, origin)))
		return fmt.Sprintf("%s %d_%s", scheme, ts, hex.EncodeToString(sum[:]))
	}
	var parts []string
	if v := hashOne("SAPISIDHASH", cookieValue(cookie, "SAPISID")); v != "" {
		parts = append(parts, v)
	}
	if v := hashOne("SAPISID1PHASH", cookieValue(cookie, "__Secure-1PAPISID")); v != "" {
		parts = append(parts, v)
	}
	if v := hashOne("SAPISID3PHASH", cookieValue(cookie, "__Secure-3PAPISID")); v != "" {
		parts = append(parts, v)
	}
	return strings.Join(parts, " ")
}

// parseEnterpriseHTML extracts API key, optional server token, authuser, engine metadata,
// and dynamically resolved models from WIZ_global_data in the Gemini Enterprise HTML shell.
func parseEnterpriseHTML(html, configID string, fallbackAuthUser int) (enterprisePageConfig, error) {
	out := enterprisePageConfig{
		ConfigID: configID,
		AuthUser: fallbackAuthUser,
		Fetched:  time.Now(),
	}
	if m := wizWybhlcRe.FindStringSubmatch(html); len(m) == 2 {
		out.APIKey = m[1]
	}
	if m := wizEbu6GcRe.FindStringSubmatch(html); len(m) == 2 {
		out.ServerToken = m[1]
	}
	// Keep out.AuthUser from fallbackAuthUser (the account's configured authuser).
	// WIZ_global_data.HiPsbb is a session state flag (commonly 1 even for /u/0),
	// not the Google multi-login authuser index; sending X-Goog-AuthUser: 1 for a
	// single-account (/u/0) cookie causes widgetStreamAssist to return HTTP 401.
	if m := wizLqbZsdRe.FindStringSubmatch(html); len(m) == 2 {
		var rawJSON string
		if err := json.Unmarshal([]byte(m[1]), &rawJSON); err == nil {
			var parsed enterpriseLqbZsdPayload
			if err := json.Unmarshal([]byte(rawJSON), &parsed); err == nil {
				out.ProjectNumber = parsed.EngineResourceDetails.ProjectNumber
				if parsed.EngineResourceDetails.CollectionID != "" && parsed.EngineResourceDetails.EngineID != "" {
					out.EngineName = fmt.Sprintf("collections/%s/engines/%s",
						parsed.EngineResourceDetails.CollectionID, parsed.EngineResourceDetails.EngineID)
				}
				out.ResolvedModels = parsed.AnonymousWidgetConfig.UISettings.ModelConfigInfo.ResolvedModels
				out.ModelConfigs = parsed.AnonymousWidgetConfig.UISettings.ModelConfigs
			}
		}
	}
	if out.APIKey == "" {
		if strings.Contains(html, "accounts.google.com") || strings.Contains(html, "ServiceLogin") {
			return enterprisePageConfig{}, enterpriseErrNotSignedIn
		}
		return enterprisePageConfig{}, errors.New("no Discovery Engine API key (Wybhlc) found in Gemini Enterprise page")
	}
	if out.EngineName == "" && strings.Contains(html, "LookupWidgetConfig") && strings.Contains(html, "does not have permission") {
		return enterprisePageConfig{}, enterpriseErrUnauthorized
	}
	return out, nil
}

func getEnterpriseConfig(cookie string, authuser int, configID, proxyURL string) (enterprisePageConfig, error) {
	if cookie == "" {
		return enterprisePageConfig{}, errors.New("gemini enterprise requires a signed-in Google Workspace cookie")
	}
	if configID == "" {
		return enterprisePageConfig{}, errors.New("enterprise_config_id is not configured")
	}
	key := enterpriseCacheKey(cookie, authuser, configID)

	enterpriseCfgMu.Lock()
	if e, ok := enterpriseCfgCache[key]; ok && time.Since(e.Fetched) < enterpriseCfgTTL {
		if time.Since(e.Fetched) >= enterpriseCfgRefreshAhead && !e.refreshing {
			e.refreshing = true
			enterpriseCfgCache[key] = e
			go refreshEnterpriseConfig(key, cookie, authuser, configID, proxyURL)
		}
		enterpriseCfgMu.Unlock()
		return e, nil
	}
	enterpriseCfgMu.Unlock()

	fresh, err := fetchEnterprisePageConfigFn(cookie, authuser, configID, proxyURL)
	if err != nil {
		return enterprisePageConfig{}, err
	}
	enterpriseCfgMu.Lock()
	enterpriseCfgCache[key] = fresh
	enterpriseCfgMu.Unlock()
	updateEnterpriseDynamicModels(fresh.ResolvedModels)
	return fresh, nil
}

func refreshEnterpriseConfig(key, cookie string, authuser int, configID, proxyURL string) {
	fresh, err := fetchEnterprisePageConfigFn(cookie, authuser, configID, proxyURL)
	enterpriseCfgMu.Lock()
	defer enterpriseCfgMu.Unlock()
	if err != nil {
		if cur, ok := enterpriseCfgCache[key]; ok {
			cur.refreshing = false
			enterpriseCfgCache[key] = cur
		}
		logf("[enterprise] background bootstrap refresh failed, keeping cached config")
		return
	}
	enterpriseCfgCache[key] = fresh
	updateEnterpriseDynamicModels(fresh.ResolvedModels)
}

func fetchEnterprisePageConfig(cookie string, authuser int, configID, proxyURL string) (enterprisePageConfig, error) {
	pageURL := enterpriseHomeURL(configID, authuser)
	var status int
	var location string
	var body []byte
	var err error

	if proxyURL != "" {
		req, rerr := http.NewRequest("GET", pageURL, nil)
		if rerr != nil {
			return enterprisePageConfig{}, rerr
		}
		applyBrowserHeaders(req)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		req.Header.Set("Cookie", cookie)
		resp, derr := getStdlibClient(proxyURL).Do(req)
		if derr != nil {
			return enterprisePageConfig{}, derr
		}
		defer resp.Body.Close()
		status = resp.StatusCode
		location = resp.Header.Get("Location")
		body, err = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	} else {
		req, rerr := fhttp.NewRequest("GET", pageURL, nil)
		if rerr != nil {
			return enterprisePageConfig{}, rerr
		}
		applyBrowserFHeaders(req)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		req.Header.Set("Cookie", cookie)
		resp, derr := getTLSClient().Do(req)
		if derr != nil {
			return enterprisePageConfig{}, derr
		}
		defer resp.Body.Close()
		status = resp.StatusCode
		location = resp.Header.Get("Location")
		body, err = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	}
	if err != nil {
		return enterprisePageConfig{}, err
	}
	if status == http.StatusFound || status == http.StatusMovedPermanently || status == http.StatusSeeOther {
		if strings.Contains(location, "accounts.google.com") || strings.Contains(location, "ServiceLogin") {
			return enterprisePageConfig{}, enterpriseErrNotSignedIn
		}
		return enterprisePageConfig{}, fmt.Errorf("unexpected redirect HTTP %d fetching Gemini Enterprise page", status)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return enterprisePageConfig{}, enterpriseErrUnauthorized
	}
	if status != http.StatusOK {
		return enterprisePageConfig{}, fmt.Errorf("Gemini Enterprise page returned HTTP %d", status)
	}
	return parseEnterpriseHTML(string(body), configID, authuser)
}

func enterpriseErrBlamesCookie(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, enterpriseErrNotSignedIn) || errors.Is(err, enterpriseErrUnauthorized) {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "unauthenticated") ||
		strings.Contains(s, "permission_denied") ||
		strings.Contains(s, "http 401") ||
		strings.Contains(s, "http 403")
}
