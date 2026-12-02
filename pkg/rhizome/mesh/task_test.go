package mesh

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stpinkie/rhizome/pkg/config"
	"github.com/stpinkie/rhizome/pkg/rhizome/agentrpc"
	"github.com/stpinkie/rhizome/pkg/rhizome/agenttask"
	"github.com/stpinkie/rhizome/pkg/rhizome/leasegate"
	"github.com/stpinkie/rhizome/pkg/rhizome/network"
	"github.com/stpinkie/rhizome/pkg/rhizome/p2putil"
	"github.com/stpinkie/rhizome/pkg/rhizome/testutil"
	toolshared "github.com/stpinkie/rhizome/pkg/tools/shared"
)

// nilUsageRun adapts a test runFunc that reports no usage to the mesh run
// signature. Tests that exercise usage reporting pass the full signature
// directly.
func nilUsageRun(
	fn func(ctx context.Context, req agentrpc.Request) (*toolshared.ToolResult, error),
) func(ctx context.Context, req agentrpc.Request) (*toolshared.ToolResult, *toolshared.RemoteUsage, error) {
	return func(ctx context.Context, req agentrpc.Request) (*toolshared.ToolResult, *toolshared.RemoteUsage, error) {
		res, err := fn(ctx, req)
		return res, nil, err
	}
}

// newTaskTestMeshes starts two meshed nodes that trust each other. The
// returned cleanup stops both meshes and nodes.
func newTaskTestMeshes(
	t *testing.T,
	runFunc func(ctx context.Context, req agentrpc.Request) (*toolshared.ToolResult, error),
	cfg config.MeshConfig,
) (*Mesh, *Mesh) {
	t.Helper()
	ctx := context.Background()

	idA := testutil.NewIdentity(t)
	idB := testutil.NewIdentity(t)

	nodeA, err := network.NewNode(ctx, idA.Libp2pPrivKey, network.Config{
		ListenAddrs:       []string{"/ip4/127.0.0.1/tcp/0"},
		DisableNATPortMap: true,
		DisableMDNS:       true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = nodeA.Close() })

	addrsA := nodeA.BootstrapAddrs()
	require.NotEmpty(t, addrsA)

	nodeB, err := network.NewNode(ctx, idB.Libp2pPrivKey, network.Config{
		ListenAddrs:       []string{"/ip4/127.0.0.1/tcp/0"},
		BootstrapPeers:    []string{addrsA[0]},
		DisableNATPortMap: true,
		DisableMDNS:       true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = nodeB.Close() })

	// Wait for the bootstrap connection to come up.
	require.Eventually(t, func() bool {
		return network.IsConnectednessUp(nodeA.Connectedness(nodeB.ID()))
	}, 10*time.Second, 50*time.Millisecond, "nodeB should connect to nodeA")

	meshA := NewMesh(nodeA, nil, idA, cfg, nilUsageRun(runFunc))
	require.NoError(t, meshA.Start(ctx))
	t.Cleanup(func() { _ = meshA.Stop() })

	meshB := NewMesh(nodeB, nil, idB, cfg, nilUsageRun(runFunc))
	require.NoError(t, meshB.Start(ctx))
	t.Cleanup(func() { _ = meshB.Stop() })

	meshA.TrustPeer(nodeB.ID())
	meshB.TrustPeer(nodeA.ID())

	return meshA, meshB
}

// waitForTaskProtocol waits for both peers to be able to open a stream on
// the async task protocol. A single OpenProtocolStream probe retries on
// "protocol not supported" until the peer's handler registers, avoiding both
// identify/peerstore lag and busy-polling stream churn.
func waitForTaskProtocol(t *testing.T, meshA, meshB *Mesh) {
	t.Helper()
	const timeout = 15 * time.Second

	probe := func(h host.Host, pid peer.ID) {
		s, err := p2putil.OpenProtocolStream(context.Background(), h, pid, agenttask.ProtocolID, timeout)
		require.NoError(t, err, "task protocol should be advertised")
		_ = s.Close()
	}
	probe(meshA.host, meshB.node.ID())
	probe(meshB.host, meshA.node.ID())
}

func TestMeshRemoteTaskAsync(t *testing.T) {
	ctx := context.Background()

	var gotReq agentrpc.Request
	runFunc := func(_ context.Context, req agentrpc.Request) (*toolshared.ToolResult, error) {
		gotReq = req
		return toolshared.NewToolResult("async result"), nil
	}
	cfg := config.MeshConfig{
		Enabled:          true,
		AllowRemoteSpawn: true,
		RemoteTimeout:    30 * time.Second,
	}
	meshA, meshB := newTaskTestMeshes(t, runFunc, cfg)
	waitForTaskProtocol(t, meshA, meshB)

	result, err := meshA.CallRemote(ctx, meshB.node.ID(), RemoteCall{
		TargetAgentID: "main",
		Model:         "gpt-test",
		SystemPrompt:  "do async work",
		Tools:         []string{"read_file"},
		Async:         true,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "async result", result.ForLLM)

	// The task protocol must forward the full dispatch fields.
	assert.Equal(t, "main", gotReq.TargetAgentID)
	assert.Equal(t, "gpt-test", gotReq.Model)
	assert.Equal(t, "do async work", gotReq.SystemPrompt)
	require.Len(t, gotReq.Tools, 1)
	assert.Equal(t, "read_file", gotReq.Tools[0].Name)
	assert.True(t, gotReq.Async)
}

func TestMeshTaskLifecycle(t *testing.T) {
	ctx := context.Background()

	release := make(chan struct{})
	runFunc := func(_ context.Context, _ agentrpc.Request) (*toolshared.ToolResult, error) {
		<-release
		return toolshared.NewToolResult("finished"), nil
	}
	cfg := config.MeshConfig{
		Enabled:          true,
		AllowRemoteSpawn: true,
		RemoteTimeout:    30 * time.Second,
	}
	meshA, meshB := newTaskTestMeshes(t, runFunc, cfg)
	waitForTaskProtocol(t, meshA, meshB)

	taskID, err := meshA.SubmitRemoteTask(ctx, meshB.node.ID(), RemoteCall{
		TargetAgentID: "main",
		SystemPrompt:  "long task",
	})
	require.NoError(t, err)
	require.NotEmpty(t, taskID)

	// Status should reflect a live task.
	status, err := meshA.RemoteTaskStatus(ctx, meshB.node.ID(), taskID)
	require.NoError(t, err)
	assert.Contains(t, []agenttask.TaskStatus{
		agenttask.StatusAccepted, agenttask.StatusRunning,
	}, status.Status)

	// The task should be visible in the peer's list.
	tasks, err := meshA.ListRemoteTasks(ctx, meshB.node.ID())
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	assert.Equal(t, taskID, tasks[0].TaskID)

	// Let the task finish and fetch the result.
	close(release)
	resp, err := meshA.RemoteTaskResult(ctx, meshB.node.ID(), taskID, 10*time.Second)
	require.NoError(t, err)
	assert.Equal(t, agenttask.StatusDone, resp.Status)
	require.NotNil(t, resp.Result)
	assert.Equal(t, "finished", resp.Result.ForLLM)
}

func TestMeshTaskCancel(t *testing.T) {
	ctx := context.Background()

	started := make(chan struct{})
	runFunc := func(ctx context.Context, _ agentrpc.Request) (*toolshared.ToolResult, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	cfg := config.MeshConfig{
		Enabled:          true,
		AllowRemoteSpawn: true,
		RemoteTimeout:    30 * time.Second,
	}
	meshA, meshB := newTaskTestMeshes(t, runFunc, cfg)
	waitForTaskProtocol(t, meshA, meshB)

	taskID, err := meshA.SubmitRemoteTask(ctx, meshB.node.ID(), RemoteCall{
		TargetAgentID: "main",
		SystemPrompt:  "cancellable task",
	})
	require.NoError(t, err)

	<-started
	resp, err := meshA.CancelRemoteTask(ctx, meshB.node.ID(), taskID)
	require.NoError(t, err)
	assert.Equal(t, agenttask.StatusCancelled, resp.Status)

	// A cancelled task reports cancelled to later status queries.
	status, err := meshA.RemoteTaskStatus(ctx, meshB.node.ID(), taskID)
	require.NoError(t, err)
	assert.Equal(t, agenttask.StatusCancelled, status.Status)
}

func TestMeshTaskUntrusted(t *testing.T) {
	ctx := context.Background()

	runFunc := func(_ context.Context, _ agentrpc.Request) (*toolshared.ToolResult, error) {
		return toolshared.NewToolResult("nope"), nil
	}
	cfg := config.MeshConfig{
		Enabled:          true,
		AllowRemoteSpawn: true,
		RemoteTimeout:    30 * time.Second,
	}
	meshA, meshB := newTaskTestMeshes(t, runFunc, cfg)
	waitForTaskProtocol(t, meshA, meshB)

	// B stops trusting A, so A's submission is rejected callee-side. (A still
	// trusts B, so the caller-side trust check does not fire first.)
	meshB.UntrustPeer(meshA.node.ID())

	_, err := meshA.SubmitRemoteTask(ctx, meshB.node.ID(), RemoteCall{
		TargetAgentID: "main",
		SystemPrompt:  "untrusted task",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not trusted")
}

func TestMeshTaskSpawnDisabled(t *testing.T) {
	ctx := context.Background()

	runFunc := func(_ context.Context, _ agentrpc.Request) (*toolshared.ToolResult, error) {
		return toolshared.NewToolResult("nope"), nil
	}
	cfg := config.MeshConfig{
		Enabled:       true,
		RemoteTimeout: 30 * time.Second,
		// AllowRemoteSpawn intentionally false.
	}
	meshA, meshB := newTaskTestMeshes(t, runFunc, cfg)
	waitForTaskProtocol(t, meshA, meshB)

	_, err := meshA.SubmitRemoteTask(ctx, meshB.node.ID(), RemoteCall{
		TargetAgentID: "main",
		SystemPrompt:  "rejected task",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disabled")
}

func TestMeshTaskOwnershipIsolation(t *testing.T) {
	ctx := context.Background()

	runFunc := func(_ context.Context, _ agentrpc.Request) (*toolshared.ToolResult, error) {
		return toolshared.NewToolResult("ok"), nil
	}
	cfg := config.MeshConfig{
		Enabled:          true,
		AllowRemoteSpawn: true,
		RemoteTimeout:    30 * time.Second,
	}
	meshA, meshB := newTaskTestMeshes(t, runFunc, cfg)
	waitForTaskProtocol(t, meshA, meshB)

	taskID, err := meshA.SubmitRemoteTask(ctx, meshB.node.ID(), RemoteCall{
		TargetAgentID: "main",
		SystemPrompt:  "owned task",
	})
	require.NoError(t, err)

	// The task on B is owned by A: looking it up as another peer must fail.
	_, ok := meshB.tasks.getOwned(taskID, meshB.node.ID())
	assert.False(t, ok)
	_, ok = meshB.tasks.getOwned(taskID, meshA.node.ID())
	assert.True(t, ok)

	// A nonexistent task id reports not_found over the wire.
	resp, err := meshA.RemoteTaskStatus(ctx, meshB.node.ID(), "task-nonexistent")
	require.NoError(t, err)
	assert.Equal(t, agenttask.StatusNotFound, resp.Status)
}

func TestMeshSubmitRemoteTaskFailover(t *testing.T) {
	ctx := context.Background()

	runFunc := func(_ context.Context, req agentrpc.Request) (*toolshared.ToolResult, error) {
		return toolshared.NewToolResult("ok from " + req.CorrelationID), nil
	}
	cfg := config.MeshConfig{
		Enabled:          true,
		AllowRemoteSpawn: true,
		RemoteTimeout:    30 * time.Second,
		TaskFailover:     true,
		TaskRetries:      1,
	}
	meshA, meshB := newTaskTestMeshes(t, runFunc, cfg)
	waitForTaskProtocol(t, meshA, meshB)

	// Bring up a third node C connected to A.
	idC := testutil.NewIdentity(t)
	nodeC, err := network.NewNode(ctx, idC.Libp2pPrivKey, network.Config{
		ListenAddrs:       []string{"/ip4/127.0.0.1/tcp/0"},
		DisableNATPortMap: true,
		DisableMDNS:       true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = nodeC.Close() })
	meshC := NewMesh(nodeC, nil, idC, cfg, nilUsageRun(runFunc))
	require.NoError(t, meshC.Start(ctx))
	t.Cleanup(func() { _ = meshC.Stop() })

	addrsC := nodeC.BootstrapAddrs()
	require.NotEmpty(t, addrsC)
	require.NoError(t, meshA.Connect(ctx, addrsC[0]))
	require.Eventually(t, func() bool {
		return network.IsConnectednessUp(meshA.node.Connectedness(nodeC.ID()))
	}, 10*time.Second, 50*time.Millisecond)
	meshA.TrustPeer(nodeC.ID())
	meshC.TrustPeer(meshA.node.ID())

	// Wait for the task protocol to be advertised between A and C.
	require.Eventually(t, func() bool {
		protos, _ := meshA.host.Peerstore().SupportsProtocols(nodeC.ID(), agenttask.ProtocolID)
		return len(protos) > 0
	}, 60*time.Second, 100*time.Millisecond, "task protocol should be advertised by C")

	// Advertise B and C as capable.
	meshA.SetCapability(meshB.node.ID(), Capability{
		PeerID: meshB.node.PeerID(), Agents: []string{"main"},
		Allows: map[string]bool{"spawn": true}, ActiveTasks: 0,
	})
	meshA.SetCapability(nodeC.ID(), Capability{
		PeerID: nodeC.PeerID(), Agents: []string{"main"},
		Allows: map[string]bool{"spawn": true}, ActiveTasks: 0,
	})

	// Ask for B as preferred. B rejects because we disabled spawn on it, so the
	// request should failover to C.
	meshB.cfg.AllowRemoteSpawn = false

	usedPeer, taskID, err := meshA.SubmitRemoteTaskWithPeer(ctx, meshB.node.ID(), RemoteCall{
		TargetAgentID: "main",
		SystemPrompt:  "failover task",
		Async:         true,
	})
	require.NoError(t, err)
	assert.Equal(t, nodeC.ID(), usedPeer)
	assert.NotEmpty(t, taskID)
}

func TestTaskSubmitNoLeaseRejection(t *testing.T) {
	runFunc := func(_ context.Context, req agentrpc.Request) (*toolshared.ToolResult, error) {
		return toolshared.NewToolResult("unused"), nil
	}
	cfg := config.MeshConfig{
		Enabled:          true,
		AllowRemoteSpawn: true,
		RemoteTimeout:    30 * time.Second,
	}
	_, meshB := newTaskTestMeshes(t, runFunc, cfg)

	// Simulate a daemon without the tasks lease: every fenced write is
	// rejected, so remote submissions must bounce with no_lease:.
	leasegate.Install(func(scope, op string, payload []byte) (json.RawMessage, error) {
		return nil, leasegate.ErrNoLease
	})
	t.Cleanup(func() { leasegate.Install(nil) })

	resp := meshB.handleTaskSubmit(peer.ID(""), agenttask.Request{
		Op:            agenttask.OpSubmit,
		CorrelationID: "corr-no-lease",
		TargetAgentID: "main",
		SystemPrompt:  "do work",
	}, time.Now())
	require.Equal(t, agenttask.StatusRejected, resp.Status)
	require.Contains(t, resp.Error, "no_lease:")

	require.True(t, isNoLeaseRejection(fmt.Errorf("task rejected: no_lease: no valid lease")))
	require.False(t, isNoLeaseRejection(nil))
}
