package logging

import (
	"context"
	"sync/atomic"
)

// Interrupt tracks who tells the user that a run was interrupted, so it is told once.
//   - A step that can say how far it got holds it while it runs, and marks it told after saying so.
//   - Every method works on nil, which a run nobody watches has.
type Interrupt struct{ held, told atomic.Bool }

type interruptKey struct{}

// WithInterrupt returns ctx carrying a new Interrupt, and the Interrupt.
func WithInterrupt(ctx context.Context) (context.Context, *Interrupt) {
	i := &Interrupt{}
	return context.WithValue(ctx, interruptKey{}, i), i
}

// InterruptFrom returns the Interrupt ctx carries, or nil.
func InterruptFrom(ctx context.Context) *Interrupt {
	i, _ := ctx.Value(interruptKey{}).(*Interrupt)
	return i
}

// Hold claims the telling until the returned release is called.
func (i *Interrupt) Hold() (release func()) {
	if i == nil {
		return func() {}
	}
	i.held.Store(true)
	return func() { i.held.Store(false) }
}

// Tell records that the user has been told.
func (i *Interrupt) Tell() {
	if i != nil {
		i.told.Store(true)
	}
}

// Claimed reports whether a step holds the telling, or has told.
func (i *Interrupt) Claimed() bool { return i != nil && (i.held.Load() || i.told.Load()) }

// Told reports whether the user has been told.
func (i *Interrupt) Told() bool { return i != nil && i.told.Load() }
