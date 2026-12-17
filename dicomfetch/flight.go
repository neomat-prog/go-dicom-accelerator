package dicomfetch

import (
	"context"
	"sync"

	"github.com/neomat-prog/go-dicom-gateway/source"
)

// flightGroup is like singleflight, but a download is canceled once every
// caller waiting for it has left.
type flightGroup struct {
	mu      sync.Mutex
	flights map[source.InstanceRef]*flight
}

type flight struct {
	waiters int
	cancel  context.CancelFunc
	done    chan struct{}

	instance FetchedInstance
	err      error
}

func (g *flightGroup) do(ctx context.Context, ref source.InstanceRef, fn func(context.Context) (FetchedInstance, error)) (FetchedInstance, error) {
	if err := ctx.Err(); err != nil {
		return FetchedInstance{}, err
	}

	g.mu.Lock()
	fl, ok := g.flights[ref]
	if !ok {
		flightCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		fl = &flight{cancel: cancel, done: make(chan struct{})}
		if g.flights == nil {
			g.flights = make(map[source.InstanceRef]*flight)
		}
		g.flights[ref] = fl

		go func() {
			defer cancel()
			fl.instance, fl.err = fn(flightCtx)
			g.mu.Lock()
			g.forgetLocked(ref, fl)
			g.mu.Unlock()
			close(fl.done)
		}()
	}
	fl.waiters++
	g.mu.Unlock()

	select {
	case <-fl.done:
		return fl.instance, fl.err
	case <-ctx.Done():
		g.mu.Lock()
		defer g.mu.Unlock()
		fl.waiters--
		if fl.waiters == 0 {
			// New callers must not join a canceled download.
			fl.cancel()
			g.forgetLocked(ref, fl)
		}
		return FetchedInstance{}, ctx.Err()
	}
}

func (g *flightGroup) forgetLocked(ref source.InstanceRef, fl *flight) {
	if g.flights[ref] == fl {
		delete(g.flights, ref)
	}
}
