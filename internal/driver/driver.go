package driver

import (
	"context"
	"time"
)

// State represents the lifecycle state of an inference backend.
type State string

const (
	StateStopped  State = "stopped"
	StateStarting State = "starting"
	StateRunning  State = "running"
	StateStopping State = "stopping"
	StateUnknown  State = "unknown"
)

// Status summarizes the live state and cost context of a managed deployment.
type Status struct {
	Driver      string
	State       State
	Endpoint    string
	ActiveModel string
	LastActive  time.Time
	Detail      string
}

// Driver is the cloud-agnostic lifecycle interface implemented by
// local/ssh (M4) and aws-spot wake-on-request (M5).
type Driver interface {
	Name() string
	Status(ctx context.Context) (Status, error)
	Up(ctx context.Context) error
	Down(ctx context.Context) error
}
