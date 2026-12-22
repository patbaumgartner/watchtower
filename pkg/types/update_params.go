package types

import (
	"time"
)

// UpdateParams contains all different options available to alter the behavior of the Update func
type UpdateParams struct {
	Filter          Filter
	Cleanup         bool
	NoRestart       bool
	Timeout         time.Duration
	MonitorOnly     bool
	NoPull          bool
	LifecycleHooks  bool
	RollingRestart  bool
	LabelPrecedence bool
	// UpdateWithinLine resolves versioned image tags to the newest patch
	// release within the same major.minor line before pulling. When false,
	// only digest changes of the configured tag are detected.
	UpdateWithinLine bool
}
