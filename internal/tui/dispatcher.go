// Package tui implements the clean-sheet Bubble Tea v2 generative terminal UI
// shell over kaiscore's orchestrator and typed engine contracts.
package tui

import (
	"context"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// Dispatcher is the narrow interface decoupling internal/tui from concrete
// Kubernetes clients and ADK/GenAI runtime implementations.
type Dispatcher interface {
	Dispatch(ctx context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error)
	EnrichView(ctx context.Context, view *engine.ViewSpec) (*engine.EnrichmentResult, error)
	Workspace() engine.WorkspaceState
	PopView() (engine.ViewKind, bool)
	SetActiveResource(ref *engine.ResourceRef)
	SetNamespace(ns string)
}
