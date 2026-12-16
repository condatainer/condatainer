package server

import (
	"net/http"
	"sync"
	"time"

	"github.com/condatainer/condatainer/internal/logging"
)

// idleCheckEvery is how often the worker compares its idle time with the limit.
var idleCheckEvery = 10 * time.Second

// idleTracker times how long the server has had no request in flight.
//   - A request counts from the start of its handler to its return. A WebSocket handler returns when the socket closes.
//   - An open connection with no request does not count.
type idleTracker struct {
	mu     sync.Mutex
	active int
	last   time.Time // when the count last fell to zero, or when the tracker started
}

func newIdleTracker() *idleTracker { return &idleTracker{last: time.Now()} }

// wrap counts every request that next serves.
func (t *idleTracker) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.mu.Lock()
		t.active++
		t.mu.Unlock()
		defer func() {
			t.mu.Lock()
			t.active--
			t.last = time.Now()
			t.mu.Unlock()
		}()
		next.ServeHTTP(w, r)
	})
}

// touch restarts the idle time, for work that is not a request.
func (t *idleTracker) touch() {
	t.mu.Lock()
	t.last = time.Now()
	t.mu.Unlock()
}

// idleFor is how long no request has been in flight, or 0 while one is.
func (t *idleTracker) idleFor() time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.active > 0 {
		return 0
	}
	return time.Since(t.last)
}

// watchIdle shuts the server down once it has been idle for limit() and no task runs. A limit of 0 never does.
func (s *srv) watchIdle(t *idleTracker, limit func() time.Duration, shutdown func()) {
	tick := time.NewTicker(idleCheckEvery)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
			if s.tasksRunning() {
				t.touch()
				continue
			}
			if d := limit(); d > 0 && t.idleFor() >= d {
				logging.FromContext(s.ctx).Debug("server: idle, shutting down", "idle", d.String())
				shutdown()
				return
			}
		}
	}
}

// tasksRunning reports whether a background task has not finished.
func (s *srv) tasksRunning() bool {
	running := false
	s.tasks.Range(func(_, v any) bool {
		if !v.(*taskEntry).finished.Load() {
			running = true
		}
		return !running
	})
	return running
}
