package tui

import (
	"crypto/sha256"
	"strings"
	"sync"

	"charm.land/glamour/v2"
)

const (
	defaultMarkdownStyle = "dark"
	minMarkdownWrapWidth = 20
	maxMarkdownEntries   = 256
)

type markdownCacheKey struct {
	entryID string
	hash    [sha256.Size]byte
	width   int
}

// MarkdownCache renders Markdown into SGR-styled terminal output using Glamour v2's
// static dark style (zero environment/terminal color probing), strips non-SGR sequences
// such as OSC 8 hyperlinks, and caches outputs by (entryID, sha256(content), width).
type MarkdownCache struct {
	mu          sync.Mutex
	entries     map[markdownCacheKey]string
	order       []markdownCacheKey
	renderers   map[int]*glamour.TermRenderer
	hits        int
	renderCount int
}

// NewMarkdownCache initializes a bounded thread-safe Glamour v2 Markdown cache.
func NewMarkdownCache() *MarkdownCache {
	return &MarkdownCache{
		entries:   make(map[markdownCacheKey]string),
		renderers: make(map[int]*glamour.TermRenderer),
	}
}

// Render converts Markdown content to stripped SGR output wrapped at width, returning cached
// output on repeated identical calls.
func (c *MarkdownCache) Render(entryID, content string, width int) string {
	if c == nil {
		return SanitizeMultiline(content)
	}
	wrapWidth := max(width, minMarkdownWrapWidth)
	key := markdownCacheKey{
		entryID: entryID,
		hash:    sha256.Sum256([]byte(content)),
		width:   wrapWidth,
	}

	c.mu.Lock()
	if cached, ok := c.entries[key]; ok {
		c.hits++
		c.mu.Unlock()
		return cached
	}
	renderer, err := c.rendererForWidthLocked(wrapWidth)
	c.renderCount++
	c.mu.Unlock()

	var out string
	if err != nil {
		out = SanitizeMultiline(content)
	} else {
		rendered, renderErr := renderer.Render(content)
		if renderErr != nil {
			out = SanitizeMultiline(content)
		} else {
			out = strings.TrimRight(StripNonSGR(rendered), "\n")
		}
	}

	c.mu.Lock()
	if _, exists := c.entries[key]; !exists {
		if len(c.order) >= maxMarkdownEntries {
			evict := c.order[0]
			c.order = c.order[1:]
			delete(c.entries, evict)
		}
		c.entries[key] = out
		c.order = append(c.order, key)
	}
	c.mu.Unlock()

	return out
}

// CacheHits returns the cumulative count of cached render hits.
func (c *MarkdownCache) CacheHits() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits
}

// RenderCount returns the cumulative count of uncached Glamour renders attempted.
func (c *MarkdownCache) RenderCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.renderCount
}

func (c *MarkdownCache) rendererForWidthLocked(wrapWidth int) (*glamour.TermRenderer, error) {
	if r, ok := c.renderers[wrapWidth]; ok {
		return r, nil
	}
	// Static built-in style only: WithAutoStyle and WithEnvironmentConfig are banned
	// because terminal background queries / env styles violate SSH & SGR safety invariants.
	r, err := glamour.NewTermRenderer(
		glamour.WithStandardStyle(defaultMarkdownStyle),
		glamour.WithWordWrap(wrapWidth),
	)
	if err != nil {
		return nil, err
	}
	c.renderers[wrapWidth] = r
	return r, nil
}
