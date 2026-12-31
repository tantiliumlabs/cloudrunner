package domain

import "time"

const (
	// ShrinkEvery is the least time between two shrinks of a pool, and
	// between adding nodes to it and shrinking it.
	ShrinkEvery = 30 * time.Minute
	// VerifyFor is how long after a shrink pods that can't be placed undo it.
	VerifyFor = 30 * time.Minute
	// ShrinkBlock: after an undone shrink the pool isn't shrunk this long.
	ShrinkBlock = 24 * time.Hour
)

// Drain is a node removal nodes-manager is carrying out.
type Drain struct {
	ID      string `json:"id"`
	Node    string `json:"node"`
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

// How a removal gives up: the node is back at work.
const (
	DrainPartial = "partial"
	DrainFailed  = "failed"
)

// ShrinkState is what the last day's changes say about shrinking a pool.
type ShrinkState struct {
	// LastTry is the latest shrink asked for, done or not.
	LastTry time.Time
	// LastAdded is when nodes were last added.
	LastAdded time.Time
	// BlockedUntil follows an undone shrink.
	BlockedUntil time.Time
	// Unverified is the latest shrink that was done and hasn't been undone.
	Unverified *Decision
}

// ShrinkStateOf reads a pool's changes, newest first.
func ShrinkStateOf(changes []Decision) ShrinkState {
	var s ShrinkState
	undone, seen := false, false
	for i := range changes {
		d := &changes[i]
		c := d.Change
		if c == nil {
			continue
		}
		if c.Rollback {
			if s.BlockedUntil.IsZero() {
				s.BlockedUntil = d.Plan.At.Add(ShrinkBlock)
			}
			undone = undone || c.Error == "" // a failed one is tried again
		}
		if c.Shrink {
			if s.LastTry.IsZero() {
				s.LastTry = d.Plan.At
			}
			if d.Applied && !seen {
				seen = true
				if !undone {
					s.Unverified = d
				}
			}
		}
		if d.Applied && c.NodesAdded > 0 && s.LastAdded.IsZero() {
			s.LastAdded = d.Plan.At
		}
	}
	return s
}
