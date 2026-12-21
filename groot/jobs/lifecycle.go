package jobs

import "slices"

// State is where a job is in its lifecycle:
// created → active → completed | failed | cancelled.
type State string

const (
	StateCreated   State = "created"
	StateActive    State = "active"
	StateCompleted State = "completed"
	StateFailed    State = "failed"
	StateCancelled State = "cancelled"
)

// States lists every state, in lifecycle order.
var States = []State{StateCreated, StateActive, StateCompleted, StateFailed, StateCancelled}

// ValidState reports whether s names a state.
func ValidState(s string) bool { return slices.Contains(States, State(s)) }

// IsTerminal reports whether the tick never moves a job out of s.
func IsTerminal(s State) bool {
	return s == StateCompleted || s == StateFailed || s == StateCancelled
}

// Action is an operator action on one job.
type Action string

const (
	ActionRetry  Action = "retry"  // failed/cancelled → created, error cleared
	ActionRerun  Action = "rerun"  // queue a fresh copy of a finished job
	ActionResume Action = "resume" // cancelled → created
	ActionCancel Action = "cancel" // created/active → cancelled
	ActionDelete Action = "delete" // any state: remove the row
)

// Actions lists every action, in display order.
var Actions = []Action{ActionRetry, ActionRerun, ActionResume, ActionCancel, ActionDelete}

// AllowedFrom holds the states each action is allowed from, in display order.
var AllowedFrom = map[Action][]State{
	ActionRetry:  {StateFailed, StateCancelled},
	ActionRerun:  {StateCompleted, StateFailed},
	ActionResume: {StateCancelled},
	ActionCancel: {StateCreated, StateActive},
	ActionDelete: States,
}

// CanApply reports whether action is allowed for a job in state.
func CanApply(action Action, state State) bool {
	return slices.Contains(AllowedFrom[action], state)
}

// AllowedActions returns the actions allowed for a job in state, in display order.
func AllowedActions(state State) []Action {
	var out []Action
	for _, a := range Actions {
		if CanApply(a, state) {
			out = append(out, a)
		}
	}
	return out
}
