package bot

import "sync/atomic"

// runtimePhase decides whether the router starts new work for an interaction.
type runtimePhase int32

const (
	phaseStarting runtimePhase = iota
	phaseReady
	phaseDraining
)

// atomicPhase holds the runtimePhase that Bot advances while the router reads
// it from interaction goroutines.
type atomicPhase struct {
	v atomic.Int32
}

// Load returns the current phase.
func (p *atomicPhase) Load() runtimePhase {
	return runtimePhase(p.v.Load())
}

// Store sets the current phase.
func (p *atomicPhase) Store(phase runtimePhase) {
	p.v.Store(int32(phase))
}

// CompareAndSwap moves the phase from old to next only while it is still old.
func (p *atomicPhase) CompareAndSwap(old, next runtimePhase) bool {
	return p.v.CompareAndSwap(int32(old), int32(next))
}
