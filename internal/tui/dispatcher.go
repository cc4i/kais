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

// DrillDownProvider is optionally implemented by Dispatchers supporting contextual
// k9s-style Enter drill-downs (Deploy/STS/DS/RS/Job->Pods, Pod->Containers, Node->Pods, etc.).
type DrillDownProvider interface {
	DrillDown(ctx context.Context, target engine.ResourceRef) (*engine.ViewSpec, error)
}

// RemoteSessionPreparer is optionally implemented by Dispatchers supporting policy- and RBAC-gated
// pre-flight preparation for in-process exec/attach/debug sessions.
type RemoteSessionPreparer interface {
	PrepareRemoteExec(ctx context.Context, req engine.ExecRequest) (engine.ExecRequest, error)
	PrepareRemoteDebug(ctx context.Context, req engine.DebugRequest) (engine.DebugRequest, error)
}

// RemoteExecutorProvider is optionally implemented by Dispatchers exposing a native RemoteExecutor.
type RemoteExecutorProvider interface {
	RemoteExecutor() engine.RemoteExecutor
}

// PortForwardProvider is optionally implemented by Dispatchers exposing a supervised PortForwardManager.
type PortForwardProvider interface {
	PortForwardManager() engine.PortForwardManager
}

// KopilotConnector is optionally implemented by Dispatchers supporting live
// Ollama tag probing and zero-restart in-TUI Kopilot provider connection.
type KopilotConnector interface {
	ProbeOllamaModels(ctx context.Context) ([]string, error)
	ConnectKopilot(ctx context.Context, req engine.ConnectRequest) (engine.ConnectResult, error)
}
