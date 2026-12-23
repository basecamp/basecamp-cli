package harness

import (
	"context"
	"sync"
)

// AgentInfo describes a coding agent integration.
type AgentInfo struct {
	Name   string                // "Claude Code"
	ID     string                // "claude"
	Detect func() bool           // returns true if the agent is installed
	Checks func() []*StatusCheck // cheap health checks gating setup wizard behavior

	// FindBinary returns the agent's executable path, or "" when it is not on
	// disk. Setup reads it to decide whether a "binary not found" remediation
	// applies; nil means the agent has no executable to look for.
	FindBinary func() string

	// NeedsBinary says setup cannot connect the agent without its executable:
	// a plugin agent installs through its own CLI. Such an agent whose home
	// directory outlived its binary is not reported as detected, so setup,
	// doctor and the login nudge leave it alone rather than fail on it. A
	// shared-skill agent needs only the skill and leaves this false.
	NeedsBinary bool

	// Diagnostics returns the full doctor check suite, including checks that
	// are too slow or noisy for the wizard (e.g. version comparisons).
	// When nil, doctor falls back to Checks.
	Diagnostics func(ctx context.Context) []*StatusCheck
}

var (
	registryMu sync.RWMutex
	registry   []AgentInfo
)

// RegisterAgent adds an agent to the global registry.
// Typically called from init() in agent-specific files.
// Panics on empty or duplicate IDs to keep registry state well-defined.
func RegisterAgent(info AgentInfo) {
	registryMu.Lock()
	defer registryMu.Unlock()
	if info.ID == "" {
		panic("harness: RegisterAgent called with empty agent ID")
	}
	for i := range registry {
		if registry[i].ID == info.ID {
			panic("harness: RegisterAgent called with duplicate agent ID: " + info.ID)
		}
	}
	registry = append(registry, info)
}

// DetectedAgents returns all agents whose Detect function returns true, less
// any that needs its executable (NeedsBinary) and has none on disk.
// Copies the registry under the lock before calling Detect callbacks
// to avoid holding the lock during potentially slow I/O.
func DetectedAgents() []AgentInfo {
	registryMu.RLock()
	snapshot := make([]AgentInfo, len(registry))
	copy(snapshot, registry)
	registryMu.RUnlock()

	var detected []AgentInfo
	for _, a := range snapshot {
		if a.Detect != nil && a.Detect() && (!a.NeedsBinary || a.FindBinary == nil || a.FindBinary() != "") {
			detected = append(detected, a)
		}
	}
	return detected
}

// AllAgents returns every registered agent.
func AllAgents() []AgentInfo {
	registryMu.RLock()
	defer registryMu.RUnlock()
	out := make([]AgentInfo, len(registry))
	copy(out, registry)
	return out
}

// FindAgent returns the agent with the given ID, or nil.
func FindAgent(id string) *AgentInfo {
	registryMu.RLock()
	defer registryMu.RUnlock()
	for i := range registry {
		if registry[i].ID == id {
			info := registry[i]
			return &info
		}
	}
	return nil
}

// resetRegistry clears the registry (for testing only).
func resetRegistry() {
	registryMu.Lock()
	defer registryMu.Unlock()
	registry = nil
}
