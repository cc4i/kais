package agent

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/session/compaction"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const (
	compactionTokenThreshold     = 24000
	compactionEventRetentionSize = 12
	compactionSummarizerTimeout  = 30 * time.Second
)

type scrubbingSummarizer struct {
	inner          compaction.Summarizer
	scrubber       *redact.Scrubber
	hasSecretCheck func(string) bool
}

func newScrubbingSummarizer(llm model.LLM, scrubber *redact.Scrubber) compaction.Summarizer {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	inner, err := compaction.NewLLMSummarizer(compaction.LLMSummarizerConfig{
		Model:   llm,
		Timeout: compactionSummarizerTimeout,
	})
	if err != nil {
		// Fail closed without breaking runtime construction; SummarizeEvents returns the init error.
		return &scrubbingSummarizer{scrubber: scrubber}
	}
	return &scrubbingSummarizer{
		inner:    inner,
		scrubber: scrubber,
	}
}

func (s *scrubbingSummarizer) hasSecret(text string) bool {
	if s.hasSecretCheck != nil {
		return s.hasSecretCheck(text)
	}
	return s.scrubber.HasUnredactedSecret(text)
}

// SummarizeEvents deep-clones and scrubs input events, verifies zero unredacted secrets prior to
// LLM egress, scrubs returned errors, and scrubs + re-checks CompactedContent (declining compaction
// on surviving secrets so ADK preserves raw history intact).
func (s *scrubbingSummarizer) SummarizeEvents(ctx context.Context, events []*session.Event) (compaction.SummarizeResult, error) {
	if s.inner == nil {
		return compaction.SummarizeResult{}, errors.New("compaction summarizer unavailable")
	}
	scrubber := s.scrubber
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}

	cloned := make([]*session.Event, 0, len(events))
	var preLeaves []string
	for _, ev := range events {
		if ev == nil {
			continue
		}
		cp, err := deepCloneSessionEvent(ev)
		if err != nil {
			return compaction.SummarizeResult{}, errors.New("compaction aborted: failed to clone event for redaction")
		}
		if cp.Author != "" {
			cp.Author = scrubTextFull(cp.Author, scrubber)
			preLeaves = append(preLeaves, cp.Author)
		}
		scrubEventInPlace(cp, scrubber)
		if cp.Content != nil {
			collectInspectableStrings([]*genai.Content{cp.Content}, &preLeaves)
		}
		if cp.Actions.Compaction != nil && cp.Actions.Compaction.CompactedContent != nil {
			collectInspectableStrings([]*genai.Content{cp.Actions.Compaction.CompactedContent}, &preLeaves)
		}
		cloned = append(cloned, cp)
	}

	for _, leaf := range preLeaves {
		if s.hasSecret(leaf) {
			return compaction.SummarizeResult{}, errors.New("compaction safety gate blocked outbound summarization containing unredacted secret")
		}
	}

	res, err := s.inner.SummarizeEvents(ctx, cloned)
	if err != nil {
		return compaction.SummarizeResult{Usage: res.Usage}, errors.New(scrubTextFull(err.Error(), scrubber))
	}
	if res.Content == nil {
		return res, nil
	}

	scrubContentInPlace(res.Content, scrubber)
	var postLeaves []string
	collectInspectableStrings([]*genai.Content{res.Content}, &postLeaves)
	for _, leaf := range postLeaves {
		if s.hasSecret(leaf) {
			return compaction.SummarizeResult{Usage: res.Usage}, errors.New("compaction declined: summary contained unredacted secret")
		}
	}
	return res, nil
}

func deepCloneSessionEvent(ev *session.Event) (*session.Event, error) {
	raw, err := json.Marshal(ev)
	if err != nil {
		return nil, err
	}
	var cp session.Event
	if err := json.Unmarshal(raw, &cp); err != nil {
		return nil, err
	}
	return &cp, nil
}

var _ compaction.Summarizer = (*scrubbingSummarizer)(nil)
