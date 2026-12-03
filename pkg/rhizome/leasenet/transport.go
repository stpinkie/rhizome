package leasenet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/stpinkie/rhizome/pkg/rhizome/p2putil"
	"github.com/stpinkie/rhizome/pkg/rhizome/stream"
)

const (
	// serverReadTimeout bounds request handling; lease ops are all fast
	// (record writes, chain reads) so a short deadline is correct — unlike
	// agenttask there is no long-poll.
	serverReadTimeout = 30 * time.Second

	// gossipWriteTimeout bounds a single event push; subscribers that
	// can't keep up are dropped rather than buffered indefinitely.
	gossipWriteTimeout = 10 * time.Second
)

// Transport provides libp2p stream handling for the lease protocol.
type Transport struct {
	host host.Host
	mgr  *Manager
	ctx  context.Context // daemon-lifetime ctx from Start; request handlers derive from it

	// wg tracks in-flight stream handlers and subscribe readers — the
	// goroutines that can write lease records/chains. closed (under mu)
	// gates new Adds so Shutdown's Wait cannot race a late Add.
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

// NewTransport creates a lease protocol transport bound to mgr and
// attaches it — without this, peer notifications and ForwardWrite have
// no transport and replication silently never starts.
func NewTransport(h host.Host, mgr *Manager) *Transport {
	t := &Transport{host: h, mgr: mgr}
	mgr.AttachTransport(t)
	return t
}

// Start registers the stream handler and peer notifications, blocking
// until ctx is done.
func (t *Transport) Start(ctx context.Context) error {
	t.ctx = ctx
	t.host.SetStreamHandler(ProtocolID, func(s network.Stream) {
		t.mu.Lock()
		if t.closed {
			t.mu.Unlock()
			_ = s.Close()
			return
		}
		t.wg.Add(1)
		t.mu.Unlock()
		defer t.wg.Done()
		t.handleStream(s)
	})
	notify := &network.NotifyBundle{
		ConnectedF: func(_ network.Network, c network.Conn) {
			t.mgr.OnPeerConnected(ctx, c.RemotePeer())
		},
		DisconnectedF: func(_ network.Network, c network.Conn) {
			t.mgr.OnPeerDisconnected(c.RemotePeer())
		},
	}
	t.host.Network().Notify(notify)
	defer t.host.Network().StopNotify(notify)
	// Peers connected before we registered won't fire ConnectedF —
	// subscribe to them explicitly.
	for _, p := range t.host.Network().Peers() {
		t.mgr.OnPeerConnected(ctx, p)
	}
	<-ctx.Done()
	t.host.RemoveStreamHandler(ProtocolID)
	return ctx.Err()
}

// Shutdown stops accepting new stream work and blocks until all
// in-flight handlers and subscribe readers have exited — the
// deterministic drain tests need before removing TempDir state (no
// sleep-based race). Production never calls it; ctx cancellation plus
// process exit is the lifecycle there.
func (t *Transport) Shutdown() {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	t.wg.Wait()
}

// Call sends one request/response op to a peer.
func (t *Transport) Call(ctx context.Context, pid peer.ID, req Request) (Response, error) {
	s, err := p2putil.OpenProtocolStream(ctx, t.host, pid, ProtocolID, 15*time.Second)
	if err != nil {
		return Response{}, fmt.Errorf("open lease stream: %w", err)
	}
	rc := stream.NewReliableConn(s,
		stream.WithReadTimeout(30*time.Second),
		stream.WithWriteTimeout(30*time.Second))
	defer func() { _ = rc.Close() }()

	payload, err := json.Marshal(req)
	if err != nil {
		return Response{}, fmt.Errorf("encode request: %w", err)
	}
	if err = rc.WriteFrame(frameRequest, payload); err != nil {
		return Response{}, fmt.Errorf("write request: %w", err)
	}
	typ, payload, err := rc.ReadFrame()
	if err != nil {
		return Response{}, fmt.Errorf("read response: %w", err)
	}
	if typ != frameResponse {
		return Response{}, fmt.Errorf("unexpected lease frame type: %d", typ)
	}
	var resp Response
	if err = json.Unmarshal(payload, &resp); err != nil {
		return Response{}, fmt.Errorf("decode response: %w", err)
	}
	return resp, nil
}

// Subscribe opens a gossip stream to pid and invokes onEvent for each
// pushed Event until the stream closes or cancel is called. The returned
// cancel func also closes the stream.
func (t *Transport) Subscribe(
	ctx context.Context,
	pid peer.ID,
	hello GossipHello,
	onEvent func(Event),
) (cancel func(), err error) {
	s, err := p2putil.OpenProtocolStream(ctx, t.host, pid, ProtocolID, 15*time.Second)
	if err != nil {
		return nil, fmt.Errorf("open gossip stream: %w", err)
	}
	rc := stream.NewReliableConn(s,
		stream.WithReadTimeout(0), // events are server-paced; no read deadline
		stream.WithWriteTimeout(30*time.Second))

	payload, err := json.Marshal(hello)
	if err != nil {
		_ = rc.Close()
		return nil, fmt.Errorf("encode hello: %w", err)
	}
	if err = rc.WriteFrame(frameSubscribe, payload); err != nil {
		_ = rc.Close()
		return nil, fmt.Errorf("write subscribe: %w", err)
	}

	ctx, cancelCtx := context.WithCancel(ctx)
	done := make(chan struct{})
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		cancelCtx()
		_ = rc.Close()
		return nil, errors.New("leasenet: transport closed")
	}
	t.wg.Add(2) // ctx-watch + event reader
	t.mu.Unlock()
	// Canceling ctx must tear down the stream — callers (OnPeerConnected)
	// only hold the context cancel func.
	go func() {
		defer t.wg.Done()
		select {
		case <-ctx.Done():
			_ = rc.Close()
		case <-done:
		}
	}()
	go func() {
		defer t.wg.Done()
		defer close(done)
		for {
			typ, payload, err := rc.ReadFrame()
			if err != nil {
				return
			}
			if typ != frameGossipEvent {
				continue
			}
			var ev Event
			if err := json.Unmarshal(payload, &ev); err == nil {
				onEvent(ev)
			}
		}
	}()

	return func() {
		cancelCtx()
		_ = rc.Close()
		<-done
	}, nil
}

func (t *Transport) handleStream(s network.Stream) {
	rc := stream.NewReliableConn(s,
		stream.WithReadTimeout(serverReadTimeout),
		stream.WithWriteTimeout(gossipWriteTimeout))
	from := s.Conn().RemotePeer()

	typ, payload, err := rc.ReadFrame()
	if err != nil {
		_ = rc.Close()
		return
	}

	switch typ {
	case frameRequest:
		defer func() { _ = rc.Close() }()
		var req Request
		if err := json.Unmarshal(payload, &req); err != nil {
			return
		}
		reqCtx := t.ctx
		if reqCtx == nil {
			reqCtx = context.Background()
		}
		resp := t.mgr.HandleRequest(reqCtx, from, req)
		data, err := json.Marshal(resp)
		if err != nil {
			return
		}
		_ = rc.WriteFrame(frameResponse, data)

	case frameSubscribe:
		var hello GossipHello
		if err := json.Unmarshal(payload, &hello); err != nil {
			_ = rc.Close()
			return
		}
		t.mgr.Subscribe(from, hello, rc)
		// Block until the subscriber disconnects; events are written by
		// the manager under the subscription's own write lock.
		for {
			if _, _, err := rc.ReadFrame(); err != nil {
				break
			}
		}
		t.mgr.Unsubscribe(from)
		_ = rc.Close()

	default:
		_ = rc.Close()
	}
}

// sub is a registered gossip subscriber.
type sub struct {
	peer peer.ID
	rc   *stream.ReliableConn
	mu   sync.Mutex
}

func (s *sub) write(ev Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	payload, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	return s.rc.WriteFrame(frameGossipEvent, payload)
}
