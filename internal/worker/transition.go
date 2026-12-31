package worker

import (
	"context"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
)

// A transition can spend seconds waiting for a model or a platform command.
// Serialize changes while leaving status and observe free to take snapshots.
func (c *control) lockChange() {
	c.mu.Lock()
	for c.changing != nil {
		done := c.changing
		c.mu.Unlock()
		<-done
		c.mu.Lock()
	}
}

// lockChangeCtx acquires the change lock or returns ctx.Err() if ctx ends while waiting
// or before the lock is held.
func (c *control) lockChangeCtx(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	for c.changing != nil {
		done := c.changing
		c.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
		c.mu.Lock()
	}
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return err
	}
	return nil
}

func (c *control) outside(fn func()) {
	c.changing = make(chan struct{})
	c.mu.Unlock()
	fn()
	c.mu.Lock()
	close(c.changing)
	c.changing = nil
}

// A request after sleep needs fresh data even if the monotonic clock stopped.
// Direct local commands always take a reading before applying a decision.
func (c *control) readSupply(force bool) Supply {
	now := time.Now().Round(0)
	if elapsed := now.Sub(c.lastRead); !force && elapsed >= 0 && elapsed < time.Second {
		return c.lastSupply
	}
	known := c.power.HasBattery
	var s Supply
	c.outside(func() { s = c.worker.ReadPower(c.ctx, known) })
	c.lastSupply, c.lastRead = s, now
	return s
}

func (c *control) currentPowerSettings() config.Power {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.power.Settings
}

func (c *control) linkEnded() bool {
	if c.linkDone == nil {
		return false
	}
	select {
	case <-c.linkDone:
		return true
	default:
		return false
	}
}
