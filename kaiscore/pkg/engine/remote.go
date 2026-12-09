package engine

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// LocalSecretEntry holds a single decoded Secret key strictly for ephemeral local TUI display.
// Value is a mutable []byte (nil when Binary is true) so LocalSecretDecode.Zero wipes it in place.
type LocalSecretEntry struct {
	Key        string
	Value      []byte
	Binary     bool
	ByteLength int
	SHA256Hex  string
}

// LocalSecretDecode carries decoded Secret entries strictly outside ViewSpec, WorkspaceState,
// audit logs, session logs, and LLM egress paths.
type LocalSecretDecode struct {
	Ref     ResourceRef
	Type    string
	Entries []LocalSecretEntry
}

// Zero wipes every mutable decoded []byte slice in place via clear and clears Entries.
func (d *LocalSecretDecode) Zero() {
	if d == nil {
		return
	}
	for i := range d.Entries {
		clear(d.Entries[i].Value)
		d.Entries[i].Value = nil
		d.Entries[i].Key = ""
		d.Entries[i].SHA256Hex = ""
	}
	clear(d.Entries)
	d.Entries = nil
}

// LocalSecretDecoder is optionally implemented by orchestrators to perform isolated local-only
// Secret decoding bypassing Dispatch, ViewSpec, WorkspaceState, and LLM state.
type LocalSecretDecoder interface {
	DecodeSecretLocal(ctx context.Context, ns, name string) (*LocalSecretDecode, error)
}

// ExecRequest describes an interactive or non-interactive container exec/attach session.
type ExecRequest struct {
	ContextName string
	Namespace   string
	Pod         string
	Container   string
	Command     []string
	TTY         bool
	AttachOnly  bool
}

// DebugRequest describes an ephemeral debug container injection and attach session.
type DebugRequest struct {
	ContextName     string
	Namespace       string
	Pod             string
	TargetContainer string
	Image           string
	Profile         string // "restricted" (default) | "general" | "netadmin"
	Command         []string
}

// TTYSize represents terminal dimensions for remotecommand resize queues.
type TTYSize struct {
	Width  uint16
	Height uint16
}

// TTYSizeQueue delivers terminal resize events to interactive remotecommand sessions.
type TTYSizeQueue interface {
	Next() *TTYSize
}

// TTYStreams connects standard I/O streams and an optional resize queue to a remote session.
type TTYStreams struct {
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
	SizeQueue TTYSizeQueue
}

// RemoteExecutor abstracts native in-process Kubernetes exec/attach/debug sessions.
type RemoteExecutor interface {
	Exec(ctx context.Context, req ExecRequest, streams TTYStreams) error
	Debug(ctx context.Context, req DebugRequest, streams TTYStreams) (ephemeralName string, err error)
}

// PortForwardRequest configures a supervised loopback-only (127.0.0.1) port-forward tunnel.
type PortForwardRequest struct {
	ContextName string
	Namespace   string
	TargetKind  string // "pods" | "services"
	TargetName  string
	BindAddress string // empty or "127.0.0.1" / "::1" / "localhost"; non-loopback rejected
	LocalPort   int    // 0 = OS ephemeral port on 127.0.0.1
	RemotePort  int
	Internal    bool // true for automatic Hubble Relay tunnel
}

// PortForwardInfo describes an active or reconnecting supervised loopback port-forward.
type PortForwardInfo struct {
	ID          string    `json:"id"`
	Context     string    `json:"context"`
	Namespace   string    `json:"namespace"`
	Target      string    `json:"target"`
	ResolvedPod string    `json:"resolvedPod,omitempty"`
	LocalAddr   string    `json:"localAddr"` // always 127.0.0.1:<port>
	RemotePort  int       `json:"remotePort"`
	Status      string    `json:"status"` // "Active" | "Reconnecting" | "Stopped" | "Error"
	Reconnects  int       `json:"reconnects"`
	StartedAt   time.Time `json:"startedAt"`
	LastError   string    `json:"lastError,omitempty"`
	Internal    bool      `json:"internal,omitempty"`
}

// PortForwardManager supervises auto-reconnecting loopback port-forward tunnels per kube context.
type PortForwardManager interface {
	Start(ctx context.Context, req PortForwardRequest) (PortForwardInfo, error)
	Stop(id string) error
	List(contextName string) []PortForwardInfo
	CloseContext(contextName string)
	CloseAll()
}

// FormatPortForwardsView renders active supervised loopback port-forwards as a DynamicTableView.
func FormatPortForwardsView(forwards []PortForwardInfo, ctxName string, tier RoutingTier, routerMode string) *ViewSpec {
	now := time.Now().UTC()
	rows := make([]TableRow, 0, len(forwards))
	for _, pf := range forwards {
		age := "-"
		if !pf.StartedAt.IsZero() {
			if disp, _, ok := formatAgeSince(pf.StartedAt, now); ok {
				age = disp
			}
		}
		var sev Severity
		switch strings.ToLower(strings.TrimSpace(pf.Status)) {
		case "error":
			sev = SeverityCritical
		case "reconnecting":
			sev = SeverityWarning
		}
		targetDisplay := pf.Target
		if pf.ResolvedPod != "" && !strings.Contains(pf.Target, pf.ResolvedPod) {
			targetDisplay = fmt.Sprintf("%s (%s)", pf.Target, pf.ResolvedPod)
		}
		rows = append(rows, TableRow{
			ID: pf.ID,
			Cells: []string{
				pf.ID,
				nonEmptyDash(pf.Namespace),
				nonEmptyDash(targetDisplay),
				nonEmptyDash(pf.LocalAddr),
				strconv.Itoa(pf.RemotePort),
				nonEmptyDash(pf.Status),
				strconv.Itoa(pf.Reconnects),
				age,
			},
			Severity: sev,
		})
	}
	sub := fmt.Sprintf("%d active tunnel(s) (127.0.0.1 loopback only) | D stop | Esc back", len(rows))
	if strings.TrimSpace(ctxName) != "" {
		sub = fmt.Sprintf("context=%s | %s", ctxName, sub)
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModePortForwardList,
		Title:      "Port Forwards",
		Subtitle:   sub,
		Tier:       tier,
		RouterMode: routerMode,
		Columns:    tableColumns("ID", "NAMESPACE", "TARGET", "LOCAL", "REMOTE", "STATUS", "RECONNECTS", "AGE"),
		Rows:       rows,
		TableMeta: &TableMetadata{
			ViewKey:      "port-forwards",
			Customizable: false,
		},
	}
}
