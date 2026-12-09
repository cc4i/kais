package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gwebsocket "github.com/gorilla/websocket"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	pfconst "k8s.io/apimachinery/pkg/util/portforward"
	rconst "k8s.io/apimachinery/pkg/util/remotecommand"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/transport/spdy"
	"k8s.io/client-go/transport/websocket"
	k8sexec "k8s.io/client-go/util/exec"
	"k8s.io/streaming/pkg/httpstream"
	streamspdy "k8s.io/streaming/pkg/httpstream/spdy"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// Kubernetes streaming header and protocol constants (replaces k8s.io/api/core/v1
// string constants to avoid linking the ~6 MiB core/v1 protobuf/scheme init graph).
const (
	k8sStreamType                = "streamType"
	k8sStreamTypeStdin           = "stdin"
	k8sStreamTypeStdout          = "stdout"
	k8sStreamTypeStderr          = "stderr"
	k8sStreamTypeError           = "error"
	k8sStreamTypeResize          = "resize"
	k8sStreamTypeData            = "data"
	k8sPortHeader                = "port"
	k8sPortForwardRequestIDHdr   = "requestID"
	k8sPortForwardProtocolV1Name = "portforward.k8s.io"

	wsWriteDeadline    = 60 * time.Second
	wsPingPeriod       = 5 * time.Second
	wsPingReadDeadline = (wsPingPeriod * 12) + time.Second
	spdyTunnelPing     = 10 * time.Second
)

var wsStreamTypeToID = map[string]byte{
	k8sStreamTypeStdin:  rconst.StreamStdIn,
	k8sStreamTypeStdout: rconst.StreamStdOut,
	k8sStreamTypeStderr: rconst.StreamStdErr,
	k8sStreamTypeError:  rconst.StreamErr,
	k8sStreamTypeResize: rconst.StreamResize,
}

type execStreamOptions struct {
	Stdin             io.Reader
	Stdout            io.Writer
	Stderr            io.Writer
	Tty               bool
	TerminalSizeQueue engine.TTYSizeQueue
}

type remoteCommandExecutor interface {
	StreamWithContext(ctx context.Context, opts execStreamOptions) error
}

type streamCreator interface {
	CreateStream(headers http.Header) (httpstream.Stream, error)
}

type fallbackCommandExecutor struct {
	primary        remoteCommandExecutor
	secondary      remoteCommandExecutor
	shouldFallback func(error) bool
}

func (f *fallbackCommandExecutor) StreamWithContext(ctx context.Context, opts execStreamOptions) error {
	err := f.primary.StreamWithContext(ctx, opts)
	if err != nil && f.shouldFallback != nil && f.shouldFallback(err) {
		return f.secondary.StreamWithContext(ctx, opts)
	}
	return err
}

// spdyCommandExecutor runs exec/attach over Kubernetes SPDY streaming (v5..v1)
// using ctx-aware spdy.NegotiateStreaming + handshake socket cancellation so
// caller context cancellation immediately aborts hung tunnel dials or upgrades.
type spdyCommandExecutor struct {
	restCfg     *rest.Config
	endpointURL *url.URL
}

func newSPDYCommandExecutor(restCfg *rest.Config, endpointURL *url.URL) (remoteCommandExecutor, error) {
	if restCfg == nil {
		return nil, errors.New("rest config is nil")
	}
	cfgCopy := rest.CopyConfig(restCfg)
	return &spdyCommandExecutor{
		restCfg:     cfgCopy,
		endpointURL: endpointURL,
	}, nil
}

func (e *spdyCommandExecutor) StreamWithContext(ctx context.Context, opts execStreamOptions) error {
	baseDial := e.restCfg.Dial
	if baseDial == nil {
		baseDial = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}

	var (
		hsMu       sync.Mutex
		hsConns    []net.Conn
		hsFinished bool
	)
	cfgCopy := rest.CopyConfig(e.restCfg)
	cfgCopy.Dial = func(dCtx context.Context, network, addr string) (net.Conn, error) {
		c, err := baseDial(dCtx, network, addr)
		if err != nil {
			return nil, err
		}
		hsMu.Lock()
		if hsFinished {
			hsMu.Unlock()
			return c, nil
		}
		if ctx.Err() != nil {
			hsMu.Unlock()
			_ = c.Close()
			return nil, ctx.Err()
		}
		hsConns = append(hsConns, c)
		hsMu.Unlock()
		return c, nil
	}

	wrapper, upgrader, err := buildSPDYRoundTripperWithDial(cfgCopy)
	if err != nil {
		return err
	}

	hsDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			hsMu.Lock()
			if !hsFinished {
				hsFinished = true
				for _, c := range hsConns {
					_ = c.Close()
				}
			}
			hsMu.Unlock()
		case <-hsDone:
		}
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpointURL.String(), nil)
	if err != nil {
		close(hsDone)
		return err
	}
	conn, protocol, err := spdy.NegotiateStreaming(
		upgrader,
		&http.Client{Transport: wrapper},
		req,
		rconst.StreamProtocolV5Name,
		rconst.StreamProtocolV4Name,
		rconst.StreamProtocolV3Name,
		rconst.StreamProtocolV2Name,
		rconst.StreamProtocolV1Name,
	)
	hsMu.Lock()
	hsFinished = true
	hsMu.Unlock()
	close(hsDone)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	defer func() { _ = conn.Close() }()

	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stopWatch:
		}
	}()

	errCh := make(chan error, 1)
	go func() {
		errCh <- runCommandStreams(conn, protocol, opts, nil)
	}()

	select {
	case err := <-errCh:
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	case <-ctx.Done():
		_ = conn.Close()
		return ctx.Err()
	}
}

// wsCommandExecutor runs exec/attach over Kubernetes v5.channel.k8s.io WebSocket streaming.
type wsCommandExecutor struct {
	transport http.RoundTripper
	holder    websocket.ConnectionHolder
	url       string
}

func newWSCommandExecutor(restCfg *rest.Config, endpointURL *url.URL) (remoteCommandExecutor, error) {
	transport, holder, err := websocket.RoundTripperFor(restCfg)
	if err != nil {
		return nil, fmt.Errorf("create websocket transport: %w", err)
	}
	return &wsCommandExecutor{
		transport: transport,
		holder:    holder,
		url:       endpointURL.String(),
	}, nil
}

func (e *wsCommandExecutor) StreamWithContext(ctx context.Context, opts execStreamOptions) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.url, nil)
	if err != nil {
		return err
	}
	conn, err := websocket.Negotiate(e.transport, e.holder, req, rconst.StreamProtocolV5Name)
	if err != nil {
		return err
	}
	if conn == nil {
		return errors.New("negotiated websocket connection is nil")
	}
	defer func() { _ = conn.Close() }()

	protocol := conn.Subprotocol()
	if protocol == "" {
		protocol = rconst.StreamProtocolV1Name
	}

	creator := &wsStreamCreator{
		conn:    conn,
		streams: make(map[byte]*wsExecStream),
	}
	readyCh := make(chan struct{})

	bufSize := e.holder.DataBufferSize()
	if bufSize < 1024 {
		bufSize = 4096
	}

	go func() {
		select {
		case <-readyCh:
		case <-ctx.Done():
			creator.closeAllReaders(ctx.Err())
			return
		}
		creator.readDemuxLoop(bufSize)
	}()

	errCh := make(chan error, 1)
	go func() {
		errCh <- runCommandStreams(creator, protocol, opts, readyCh)
	}()

	select {
	case err := <-errCh:
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	case <-ctx.Done():
		_ = conn.Close()
		creator.closeAllReaders(ctx.Err())
		return ctx.Err()
	}
}

type wsStreamCreator struct {
	conn         *gwebsocket.Conn
	writeMu      sync.Mutex
	streamsMu    sync.Mutex
	streams      map[byte]*wsExecStream
	setStreamErr error
}

func (c *wsStreamCreator) getStream(id byte) *wsExecStream {
	c.streamsMu.Lock()
	defer c.streamsMu.Unlock()
	return c.streams[id]
}

func (c *wsStreamCreator) CreateStream(headers http.Header) (httpstream.Stream, error) {
	st := headers.Get(k8sStreamType)
	id, ok := wsStreamTypeToID[st]
	if !ok {
		return nil, fmt.Errorf("unknown stream type: %s", st)
	}
	c.streamsMu.Lock()
	defer c.streamsMu.Unlock()
	if c.setStreamErr != nil {
		return nil, c.setStreamErr
	}
	if _, exists := c.streams[id]; exists {
		return nil, fmt.Errorf("duplicate stream for type %s", st)
	}
	pr, pw := io.Pipe()
	s := &wsExecStream{
		headers:   headers,
		readPipe:  pr,
		writePipe: pw,
		conn:      c.conn,
		writeMu:   &c.writeMu,
		id:        id,
	}
	c.streams[id] = s
	return s, nil
}

func (c *wsStreamCreator) closeAllReaders(err error) {
	c.streamsMu.Lock()
	defer c.streamsMu.Unlock()
	for _, s := range c.streams {
		_ = s.writePipe.CloseWithError(err)
	}
	if err != nil {
		c.setStreamErr = err
	} else {
		c.setStreamErr = errors.New("closed all streams")
	}
}

func (c *wsStreamCreator) readDemuxLoop(bufSize int) {
	hbStop := make(chan struct{})
	var hbOnce sync.Once
	stopHB := func() { hbOnce.Do(func() { close(hbStop) }) }
	defer stopHB()

	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(wsPingReadDeadline))
	})
	prevClose := c.conn.CloseHandler()
	c.conn.SetCloseHandler(func(code int, text string) error {
		stopHB()
		return prevClose(code, text)
	})
	if err := c.conn.SetReadDeadline(time.Now().Add(wsPingReadDeadline)); err != nil {
		c.closeAllReaders(err)
		return
	}

	go func() {
		ticker := time.NewTicker(wsPingPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-hbStop:
				return
			case <-ticker.C:
				if err := c.conn.WriteControl(gwebsocket.PingMessage, nil, time.Now().Add(wsPingReadDeadline)); err != nil {
					if errors.Is(err, gwebsocket.ErrCloseSent) {
						continue
					}
					var netErr net.Error
					if errors.As(err, &netErr) && netErr.Timeout() {
						continue
					}
					return
				}
			}
		}
	}()

	buf := make([]byte, bufSize)
	for {
		msgType, r, err := c.conn.NextReader()
		if err != nil {
			var closeErr *gwebsocket.CloseError
			if errors.As(err, &closeErr) && closeErr.Code == gwebsocket.CloseNormalClosure {
				c.closeAllReaders(nil)
			} else {
				c.closeAllReaders(fmt.Errorf("next reader: %w", err))
			}
			return
		}
		if msgType != gwebsocket.BinaryMessage {
			c.closeAllReaders(fmt.Errorf("unexpected websocket message type: %d", msgType))
			return
		}
		if _, err := io.ReadFull(r, buf[:1]); err != nil {
			c.closeAllReaders(fmt.Errorf("read stream id: %w", err))
			return
		}
		s := c.getStream(buf[0])
		if s == nil {
			_, _ = io.Copy(io.Discard, r)
			continue
		}
		for {
			nr, readErr := r.Read(buf)
			if nr > 0 {
				if _, writeErr := s.writePipe.Write(buf[:nr]); writeErr != nil {
					break
				}
			}
			if readErr != nil {
				if errors.Is(readErr, io.EOF) {
					break
				}
				c.closeAllReaders(fmt.Errorf("read message: %w", readErr))
				return
			}
		}
	}
}

type wsExecStream struct {
	headers   http.Header
	readPipe  *io.PipeReader
	writePipe *io.PipeWriter
	conn      *gwebsocket.Conn
	writeMu   *sync.Mutex
	id        byte
}

func (s *wsExecStream) Read(p []byte) (int, error) { return s.readPipe.Read(p) }

func (s *wsExecStream) Write(p []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.conn == nil {
		return 0, fmt.Errorf("write on closed stream %d", s.id)
	}
	if err := s.conn.SetWriteDeadline(time.Now().Add(wsWriteDeadline)); err != nil {
		return 0, err
	}
	w, err := s.conn.NextWriter(gwebsocket.BinaryMessage)
	if err != nil {
		return 0, err
	}
	if _, err := w.Write([]byte{s.id}); err != nil {
		_ = w.Close()
		return 0, err
	}
	n, err := w.Write(p)
	if err != nil {
		_ = w.Close()
		return n, err
	}
	return n, w.Close()
}

func (s *wsExecStream) Close() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.conn == nil {
		return nil
	}
	err := s.conn.WriteMessage(gwebsocket.BinaryMessage, []byte{rconst.StreamClose, s.id})
	s.conn = nil
	return err
}

func (s *wsExecStream) Reset() error {
	_ = s.Close()
	return s.writePipe.Close()
}

func (s *wsExecStream) Headers() http.Header { return s.headers }
func (s *wsExecStream) Identifier() uint32   { return uint32(s.id) }

func runCommandStreams(creator streamCreator, protocol string, opts execStreamOptions, ready chan<- struct{}) error {
	var readyOnce sync.Once
	closeReady := func() {
		if ready != nil {
			readyOnce.Do(func() { close(ready) })
		}
	}
	defer closeReady()

	create := func(st string) (httpstream.Stream, error) {
		h := http.Header{}
		h.Set(k8sStreamType, st)
		return creator.CreateStream(h)
	}

	errStream, err := create(k8sStreamTypeError)
	if err != nil {
		return err
	}

	var stdinStream, stdoutStream, stderrStream, resizeStream httpstream.Stream
	if opts.Stdin != nil {
		if stdinStream, err = create(k8sStreamTypeStdin); err != nil {
			return err
		}
	}
	if opts.Stdout != nil {
		if stdoutStream, err = create(k8sStreamTypeStdout); err != nil {
			return err
		}
	}
	if opts.Stderr != nil && !opts.Tty {
		if stderrStream, err = create(k8sStreamTypeStderr); err != nil {
			return err
		}
	}
	supportsResize := protocol == rconst.StreamProtocolV5Name || protocol == rconst.StreamProtocolV4Name || protocol == rconst.StreamProtocolV3Name
	if opts.Tty && opts.TerminalSizeQueue != nil && supportsResize {
		if resizeStream, err = create(k8sStreamTypeResize); err != nil {
			return err
		}
	}

	closeReady()

	useV4Error := protocol == rconst.StreamProtocolV5Name || protocol == rconst.StreamProtocolV4Name
	errChan := make(chan error, 1)
	go func() {
		msg, rErr := io.ReadAll(errStream)
		if rErr != nil {
			errChan <- fmt.Errorf("error reading from error stream: %w", rErr)
			return
		}
		if len(msg) == 0 {
			errChan <- nil
			return
		}
		if useV4Error {
			errChan <- decodeV4ErrorStatus(msg)
			return
		}
		errChan <- errors.New(string(msg))
	}()

	if resizeStream != nil && opts.TerminalSizeQueue != nil {
		go func() {
			enc := json.NewEncoder(resizeStream)
			for {
				sz := opts.TerminalSizeQueue.Next()
				if sz == nil {
					return
				}
				if err := enc.Encode(sz); err != nil {
					return
				}
			}
		}()
	}

	if stdinStream != nil && opts.Stdin != nil {
		if protocol != rconst.StreamProtocolV1Name {
			// Watch for server-side close of the remote stdin stream (upstream v2.go:123-132).
			go func() {
				_, _ = io.Copy(io.Discard, stdinStream)
			}()
		}
		go func() {
			defer func() {
				if protocol != rconst.StreamProtocolV1Name {
					_ = stdinStream.Close()
				}
			}()
			_, _ = io.Copy(stdinStream, opts.Stdin)
		}()
	}

	var wg sync.WaitGroup
	if stdoutStream != nil && opts.Stdout != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Always drain remaining output if opts.Stdout.Write fails early so
			// unbuffered WebSocket io.Pipe writers never deadlock readDemuxLoop.
			defer func() { _, _ = io.Copy(io.Discard, stdoutStream) }()
			_, _ = io.Copy(opts.Stdout, stdoutStream)
		}()
	}
	if stderrStream != nil && opts.Stderr != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { _, _ = io.Copy(io.Discard, stderrStream) }()
			_, _ = io.Copy(opts.Stderr, stderrStream)
		}()
	}

	wg.Wait()
	if protocol == rconst.StreamProtocolV1Name {
		select {
		case err := <-errChan:
			return err
		default:
			return nil
		}
	}
	return <-errChan
}

func decodeV4ErrorStatus(msg []byte) error {
	var status metav1.Status
	if err := json.Unmarshal(msg, &status); err != nil {
		return fmt.Errorf("error stream protocol error: %v in %q", err, string(msg))
	}
	switch status.Status {
	case metav1.StatusSuccess:
		return nil
	case metav1.StatusFailure:
		if status.Reason == rconst.NonZeroExitCodeReason {
			if status.Details == nil {
				return errors.New("error stream protocol error: details must be set")
			}
			for i := range status.Details.Causes {
				c := &status.Details.Causes[i]
				if c.Type != rconst.ExitCodeCauseType {
					continue
				}
				rc, err := strconv.ParseUint(c.Message, 10, 8)
				if err != nil {
					return fmt.Errorf("error stream protocol error: invalid exit code value %q", c.Message)
				}
				return k8sexec.CodeExitError{
					Err:  fmt.Errorf("command terminated with exit code %d", rc),
					Code: int(rc),
				}
			}
			return fmt.Errorf("error stream protocol error: no %s cause given", rconst.ExitCodeCauseType)
		}
		return errors.New(status.Message)
	default:
		return errors.New("error stream protocol error: unknown error")
	}
}

// --- Port-forward WebSocket tunneling dialer, fallback dialer, and local listener ---

type spdyOverWSDialer struct {
	url       *url.URL
	transport http.RoundTripper
	holder    websocket.ConnectionHolder
}

func newSPDYOverWSDialer(u *url.URL, restCfg *rest.Config) (httpstream.Dialer, error) {
	transport, holder, err := websocket.RoundTripperFor(restCfg)
	if err != nil {
		return nil, err
	}
	return &spdyOverWSDialer{url: u, transport: transport, holder: holder}, nil
}

func (d *spdyOverWSDialer) Dial(protocols ...string) (httpstream.Connection, string, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, d.url.String(), nil)
	if err != nil {
		return nil, "", err
	}
	tunnelProtos := make([]string, 0, len(protocols))
	for _, p := range protocols {
		tunnelProtos = append(tunnelProtos, pfconst.WebsocketsSPDYTunnelingPrefix+p)
	}
	wsConn, err := websocket.Negotiate(d.transport, d.holder, req, tunnelProtos...)
	if err != nil {
		return nil, "", err
	}
	if wsConn == nil {
		return nil, "", errors.New("negotiated websocket connection is nil")
	}
	proto := strings.TrimPrefix(wsConn.Subprotocol(), pfconst.WebsocketsSPDYTunnelingPrefix)
	spdyConn, err := streamspdy.NewClientConnectionWithPings(&wsTunnelConn{conn: wsConn}, spdyTunnelPing)
	return spdyConn, proto, err
}

type wsTunnelConn struct {
	conn      *gwebsocket.Conn
	inProg    io.Reader
	closeOnce sync.Once
}

func (c *wsTunnelConn) Read(p []byte) (int, error) {
	for {
		if c.inProg == nil {
			msgType, nextReader, err := c.conn.NextReader()
			if err != nil {
				var closeErr *gwebsocket.CloseError
				if errors.As(err, &closeErr) && closeErr.Code == gwebsocket.CloseNormalClosure {
					return 0, io.EOF
				}
				return 0, err
			}
			if msgType != gwebsocket.BinaryMessage {
				return 0, errors.New("invalid websocket message type received")
			}
			c.inProg = nextReader
		}
		n, err := c.inProg.Read(p)
		if n == 0 && errors.Is(err, io.EOF) {
			c.inProg = nil
			continue
		}
		return n, err
	}
}

func (c *wsTunnelConn) Write(p []byte) (n int, err error) {
	w, err := c.conn.NextWriter(gwebsocket.BinaryMessage)
	if err != nil {
		return 0, err
	}
	defer func() {
		if closeErr := w.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	return w.Write(p)
}

func (c *wsTunnelConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		closeMsg := gwebsocket.FormatCloseMessage(gwebsocket.CloseNormalClosure, "")
		wErr := c.conn.WriteControl(gwebsocket.CloseMessage, closeMsg, time.Now().Add(time.Second))
		cErr := c.conn.Close()
		if cErr != nil {
			err = cErr
		} else {
			err = wErr
		}
	})
	return err
}

func (c *wsTunnelConn) LocalAddr() net.Addr  { return c.conn.LocalAddr() }
func (c *wsTunnelConn) RemoteAddr() net.Addr { return c.conn.RemoteAddr() }
func (c *wsTunnelConn) SetDeadline(t time.Time) error {
	return errors.Join(c.conn.SetReadDeadline(t), c.conn.SetWriteDeadline(t))
}
func (c *wsTunnelConn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *wsTunnelConn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }

type fallbackStreamDialer struct {
	primary        httpstream.Dialer
	secondary      httpstream.Dialer
	shouldFallback func(error) bool
}

func (d *fallbackStreamDialer) Dial(protocols ...string) (httpstream.Connection, string, error) {
	conn, proto, err := d.primary.Dial(protocols...)
	if err != nil && d.shouldFallback != nil && d.shouldFallback(err) {
		return d.secondary.Dial(protocols...)
	}
	return conn, proto, err
}

type localPortForwarder struct {
	dialer     httpstream.Dialer
	bindAddr   string
	localPort  int
	remotePort int
	stopCh     <-chan struct{}
	readyCh    chan struct{}

	boundPort  atomic.Int32
	reqSeq     atomic.Int64
	streamConn httpstream.Connection
}

func (pf *localPortForwarder) ForwardPorts() error {
	conn, proto, err := pf.dialer.Dial(k8sPortForwardProtocolV1Name)
	if err != nil {
		return fmt.Errorf("error upgrading connection: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if proto != k8sPortForwardProtocolV1Name {
		return fmt.Errorf("unable to negotiate protocol: client understood %q, server selected %q", k8sPortForwardProtocolV1Name, proto)
	}
	pf.streamConn = conn

	network := "tcp4"
	if strings.Contains(pf.bindAddr, ":") {
		network = "tcp6"
	}
	ln, err := net.Listen(network, net.JoinHostPort(pf.bindAddr, strconv.Itoa(pf.localPort)))
	if err != nil {
		return fmt.Errorf("unable to listen on %s:%d: %w", pf.bindAddr, pf.localPort, err)
	}
	defer func() { _ = ln.Close() }()

	_, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		return fmt.Errorf("resolve bound local port: %w", err)
	}
	bound, err := strconv.Atoi(portStr)
	if err != nil {
		return fmt.Errorf("parse bound local port %q: %w", portStr, err)
	}
	pf.boundPort.Store(int32(bound)) //nolint:gosec // OS TCP port in 1..65535
	close(pf.readyCh)

	go func() {
		for {
			select {
			case <-conn.CloseChan():
				return
			default:
			}
			localConn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go pf.handleConn(conn, localConn)
		}
	}()

	select {
	case <-pf.stopCh:
		_ = ln.Close()
		return nil
	case <-conn.CloseChan():
		_ = ln.Close()
		return errors.New("lost connection to pod")
	}
}

func (pf *localPortForwarder) handleConn(streamConn httpstream.Connection, localConn net.Conn) {
	defer func() { _ = localConn.Close() }()

	reqID := strconv.FormatInt(pf.reqSeq.Add(1)-1, 10)
	headers := http.Header{}
	headers.Set(k8sStreamType, k8sStreamTypeError)
	headers.Set(k8sPortHeader, strconv.Itoa(pf.remotePort))
	headers.Set(k8sPortForwardRequestIDHdr, reqID)

	errStream, err := streamConn.CreateStream(headers)
	if err != nil {
		return
	}
	_ = errStream.Close()
	defer streamConn.RemoveStreams(errStream)

	type errRead struct {
		msg []byte
		err error
	}
	errCh := make(chan errRead, 1)
	go func() {
		msg, rErr := io.ReadAll(errStream)
		errCh <- errRead{msg: msg, err: rErr}
	}()

	headers.Set(k8sStreamType, k8sStreamTypeData)
	dataStream, err := streamConn.CreateStream(headers)
	if err != nil {
		return
	}
	defer streamConn.RemoveStreams(dataStream)

	localErr := make(chan struct{})
	remoteDone := make(chan struct{})

	go func() {
		_, _ = io.Copy(localConn, dataStream)
		close(remoteDone)
	}()

	go func() {
		defer func() { _ = dataStream.Close() }()
		if _, copyErr := io.Copy(dataStream, localConn); copyErr != nil && !strings.Contains(strings.ToLower(copyErr.Error()), "use of closed network connection") {
			close(localErr)
		}
	}()

	select {
	case <-remoteDone:
	case <-localErr:
	}

	_ = dataStream.Reset()
	res := <-errCh
	if res.err != nil || len(res.msg) > 0 {
		_ = streamConn.Close()
	}
}
