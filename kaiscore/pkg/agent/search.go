package agent

import (
	"context"
	"sort"

	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/agenttool"
	"google.golang.org/adk/v2/tool/geminitool"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const googleSearchSubAgentInstruction = `You are Kopilot's Google Search grounding helper.
Use the google_search tool to answer general technology, Kubernetes, Google Cloud, and current web queries concisely with verified facts and sources.
Never expose credentials or invent cluster data.`

func buildGoogleSearchTool(
	ctx context.Context,
	cfg RuntimeConfig,
	activeProfile engine.ModelProfile,
	primaryLLM model.LLM,
	scrubber *redact.Scrubber,
) (tool.Tool, error) {
	if cfg.Airgapped || !cfg.AIConfig.GoogleSearch {
		return nil, nil
	}

	var searchLLM model.LLM
	if (activeProfile.Provider == engine.ProviderGemini || activeProfile.Provider == engine.ProviderVertex) && primaryLLM != nil {
		searchLLM = primaryLLM
	} else {
		names := make([]string, 0, len(cfg.AIConfig.Profiles))
		for name := range cfg.AIConfig.Profiles {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			prof := cfg.AIConfig.Profiles[name]
			if prof.Name == "" {
				prof.Name = name
			}
			switch prof.Provider {
			case engine.ProviderGemini:
				key := resolveProfileAPIKey(prof, cfg.APIKeys, cfg.FallbackSecrets)
				if key == "" {
					continue
				}
				m, err := buildModelWithOptions(ctx, prof, key, cfg.HTTPClient, cfg.Airgapped, cfg.gcpAuthOverride, scrubber)
				if err == nil {
					searchLLM = m
				}
			case engine.ProviderVertex:
				m, err := buildModelWithOptions(ctx, prof, "", cfg.HTTPClient, cfg.Airgapped, cfg.gcpAuthOverride, scrubber)
				if err == nil {
					searchLLM = m
				}
			}
			if searchLLM != nil {
				break
			}
		}
	}
	if searchLLM == nil {
		return nil, nil
	}

	searchAgent, err := llmagent.New(llmagent.Config{
		Name:        "google_search",
		Description: "Search Google web results for general questions, current releases, error messages, and topics outside live cluster state or official GCP docs.",
		Model:       searchLLM,
		Instruction: googleSearchSubAgentInstruction,
		Tools:       []tool.Tool{geminitool.GoogleSearch{}},
		BeforeModelCallbacks: []llmagent.BeforeModelCallback{
			secretOnlyBeforeModelCallback(scrubber),
		},
	})
	if err != nil {
		return nil, err
	}
	return agenttool.New(searchAgent, nil), nil
}
