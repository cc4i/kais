package agent

import (
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// ScrubValueForTest exposes recursive payload scrubbing for typed-slice/struct/key coverage.
func ScrubValueForTest(v any, s *redact.Scrubber) any { return scrubValue(v, s) }

// ScrubMapForTest exposes in-place map scrubbing (including sensitive key names).
func ScrubMapForTest(m map[string]any, s *redact.Scrubber) { scrubMapInPlace(m, s) }

// ScrubViewSpecForTest exposes CapturedView scrubbing.
func ScrubViewSpecForTest(v *engine.ViewSpec, s *redact.Scrubber) { scrubViewSpec(v, s) }
