package agent

import (
	runtimeevents "github.com/stpinkie/rhizome/pkg/events"
	"github.com/stpinkie/rhizome/pkg/sessionhome"
	"github.com/stpinkie/rhizome/pkg/tools"
)

// AgentLoopOption configures an AgentLoop at construction time.
type AgentLoopOption func(*AgentLoop)

// WithRuntimeEvents injects the runtime event bus used for new observation APIs.
//
// The injected bus is treated as externally owned and will not be closed by
// AgentLoop.Close. Passing nil leaves the default owned runtime bus enabled.
func WithRuntimeEvents(bus runtimeevents.Bus) AgentLoopOption {
	return func(al *AgentLoop) {
		if bus == nil {
			return
		}
		al.runtimeEvents = bus
		al.ownsRuntimeEvents = false
	}
}

// WithSubTurnSpawner injects a custom SubTurnSpawner for spawn/delegate/subagent
// tools. This is used by the daemon to route sub-turns to remote Rhizome peers.
func WithSubTurnSpawner(spawner tools.SubTurnSpawner) AgentLoopOption {
	return func(al *AgentLoop) {
		al.spawner = spawner
	}
}

// WithSessionHome installs the session-home service that decorates every
// agent's SessionStore (docs/design/lease-resume.md §14). Writes route to
// the pinned home peer; reads serve fresh local replicas. Passing nil or a
// disabled service leaves stores undecorated.
func WithSessionHome(svc *sessionhome.Service) AgentLoopOption {
	return func(al *AgentLoop) {
		al.sessionHome = svc
	}
}
