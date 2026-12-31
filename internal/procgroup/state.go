package procgroup

// State is what can be told of a process from its ID.
type State int

const (
	Gone   State = iota // there is none by that ID
	Hidden              // there is one, and this user may not look at it
	There
)
