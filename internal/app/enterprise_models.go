package app

import (
	"strings"
	"sync"
)

const (
	backendGemini     = "gemini"
	backendEnterprise = "enterprise"
	backendHybrid     = "hybrid"
)

var (
	enterpriseDynMu     sync.RWMutex
	enterpriseDynModels = map[string]ModelConfig{}
)

// EnterpriseModels lists the verified Gemini Enterprise model catalog observed on
// vertexaisearch.cloud.google.com (SUBSCRIPTION_TIER_ENTERPRISE). Additional models
// enabled in GCP (e.g. claude-opus-5-5, claude-sonnet-5-5) are merged dynamically from
// WIZ_global_data.LqbZsd on first bootstrap.
var EnterpriseModels = map[string]ModelConfig{
	"gemini-enterprise-auto": {
		EnterpriseBackend: true,
		EnterpriseModelID: "",
		Desc:              "Gemini Enterprise Auto (server picks the best model)",
	},
	"gemini-4-neon": {
		EnterpriseBackend: true,
		EnterpriseModelID: "gemini-4-neon",
		Upstream:          "gemini-4-neon",
		Desc:              "Gemini 4 Neon via Gemini Enterprise",
	},
	"gemini-4-neon-thinking": {
		EnterpriseBackend: true,
		EnterpriseModelID: "gemini-4-neon",
		Thinking:          true,
		Upstream:          "gemini-4-neon",
		Desc:              "Gemini 4 Neon (thinking enabled) via Gemini Enterprise",
	},
	"gemini-4-hydrogen": {
		EnterpriseBackend: true,
		EnterpriseModelID: "gemini-4-hydrogen",
		Upstream:          "gemini-4-hydrogen",
		Desc:              "Gemini 4 Hydrogen via Gemini Enterprise",
	},
	"gemini-4-hydrogen-thinking": {
		EnterpriseBackend: true,
		EnterpriseModelID: "gemini-4-hydrogen",
		Thinking:          true,
		Upstream:          "gemini-4-hydrogen",
		Desc:              "Gemini 4 Hydrogen (thinking enabled) via Gemini Enterprise",
	},
	"gemini-4-carbon": {
		EnterpriseBackend: true,
		EnterpriseModelID: "gemini-4-carbon",
		Upstream:          "gemini-4-carbon",
		Desc:              "Gemini 4 Carbon via Gemini Enterprise",
	},
	"gemini-4-carbon-thinking": {
		EnterpriseBackend: true,
		EnterpriseModelID: "gemini-4-carbon",
		Thinking:          true,
		Upstream:          "gemini-4-carbon",
		Desc:              "Gemini 4 Carbon (thinking enabled) via Gemini Enterprise",
	},
	"gemini-4-argon": {
		EnterpriseBackend: true,
		EnterpriseModelID: "gemini-4-argon",
		Upstream:          "gemini-4-argon",
		Desc:              "Gemini 4 Argon via Gemini Enterprise",
	},
	"gemini-4-argon-thinking": {
		EnterpriseBackend: true,
		EnterpriseModelID: "gemini-4-argon",
		Thinking:          true,
		Upstream:          "gemini-4-argon",
		Desc:              "Gemini 4 Argon (thinking enabled) via Gemini Enterprise",
	},
	"gemini-3.8-flash": {
		EnterpriseBackend: true,
		EnterpriseModelID: "gemini-3.8-flash",
		Upstream:          "gemini-3.8-flash",
		Desc:              "Gemini 3.8 Flash via Gemini Enterprise",
	},
	"gemini-3.7-flash": {
		EnterpriseBackend: true,
		EnterpriseModelID: "gemini-3.7-flash",
		Upstream:          "gemini-3.7-flash",
		Desc:              "Gemini 3.7 Flash via Gemini Enterprise",
	},
	"gemini-3.5-flash": {
		EnterpriseBackend: true,
		EnterpriseModelID: "gemini-3.5-flash",
		Upstream:          "gemini-3.5-flash",
		Desc:              "Gemini 3.5 Flash via Gemini Enterprise",
	},
	"gemini-3.1-pro-preview": {
		EnterpriseBackend: true,
		EnterpriseModelID: "gemini-3.1-pro-preview",
		Upstream:          "gemini-3.1-pro-preview",
		Desc:              "Gemini 3.1 Pro Preview via Gemini Enterprise",
	},
	"gemini-3.1-pro": {
		EnterpriseBackend: true,
		EnterpriseModelID: "gemini-3.1-pro-preview",
		Upstream:          "gemini-3.1-pro-preview",
		Desc:              "Alias of gemini-3.1-pro-preview via Gemini Enterprise",
	},
	"gemini-2.5-pro": {
		EnterpriseBackend: true,
		EnterpriseModelID: "gemini-2.5-pro",
		Upstream:          "gemini-2.5-pro",
		Desc:              "Gemini 2.5 Pro via Gemini Enterprise",
	},
	"gemini-enterprise-deep-research": {
		EnterpriseBackend: true,
		EnterpriseModelID: "",
		EnterpriseAgent:   "deep_research",
		Desc:              "Gemini Enterprise Deep Research managed agent",
	},
}

func activeBackend() string {
	b := strings.ToLower(strings.TrimSpace(cfg.UpstreamBackend))
	switch b {
	case backendEnterprise, backendHybrid, backendGemini:
		return b
	case "":
		if strings.TrimSpace(cfg.EnterpriseConfigID) != "" {
			return backendEnterprise
		}
		return backendGemini
	default:
		return backendGemini
	}
}

func enterpriseEnabled() bool {
	b := activeBackend()
	return (b == backendEnterprise || b == backendHybrid) && strings.TrimSpace(cfg.EnterpriseConfigID) != ""
}

// updateEnterpriseDynamicModels registers any additional models reported by the live
// Gemini Enterprise instance (for example newly enabled Vertex/Anthropic models).
func updateEnterpriseDynamicModels(resolved []enterpriseResolvedModel) {
	if len(resolved) == 0 {
		return
	}
	enterpriseDynMu.Lock()
	defer enterpriseDynMu.Unlock()
	for _, rm := range resolved {
		id := strings.TrimSpace(rm.ModelID)
		if id == "" {
			continue
		}
		desc := strings.TrimSpace(rm.DisplayName)
		if rm.Description != "" {
			if desc != "" {
				desc += " — " + rm.Description
			} else {
				desc = rm.Description
			}
		}
		if desc == "" {
			desc = id + " via Gemini Enterprise"
		}
		enterpriseDynModels[id] = ModelConfig{
			EnterpriseBackend: true,
			EnterpriseModelID: id,
			Upstream:          id,
			Desc:              desc,
		}
	}
}

func enterpriseCatalog() map[string]ModelConfig {
	out := make(map[string]ModelConfig, len(EnterpriseModels)+4)
	for k, v := range EnterpriseModels {
		out[k] = v
	}
	enterpriseDynMu.RLock()
	for k, v := range enterpriseDynModels {
		if _, exists := out[k]; !exists {
			out[k] = v
		}
	}
	enterpriseDynMu.RUnlock()
	return out
}

// shouldUseEnterprise decides whether a request should execute against Gemini Enterprise.
// In hybrid mode, requests carrying AskMeNotebook stay on gemini.google.com because
// NotebookLM multi-notebook attachment uses gemini.google.com's inner[70] wire format.
func shouldUseEnterprise(mc ModelConfig) bool {
	if !enterpriseEnabled() {
		return false
	}
	switch activeBackend() {
	case backendEnterprise:
		return true
	case backendHybrid:
		if mc.AskMeNotebook != nil {
			return false
		}
		return mc.EnterpriseBackend
	default:
		return false
	}
}

func splitCSVNonEmpty(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
