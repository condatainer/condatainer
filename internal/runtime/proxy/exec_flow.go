package proxy

import (
	"strconv"
	"sync"
)

// execWindow is how many bytes one side sends on a connection before the other side has passed any on.
// So a connection nobody reads holds this much, and never the relay.
const execWindow = 4 << 20

// byteQueue holds the data of one connection between the frame loop and the goroutine that writes it.
// Its size is bounded by the window of the sender, so put never blocks.
type byteQueue struct {
	mu     sync.Mutex
	ready  *sync.Cond
	bufs   [][]byte
	closed bool
}

func newByteQueue() *byteQueue {
	q := &byteQueue{}
	q.ready = sync.NewCond(&q.mu)
	return q
}

// put adds b. Data that comes after close is dropped.
func (q *byteQueue) put(b []byte) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed {
		q.bufs = append(q.bufs, b)
		q.ready.Signal()
	}
}

// next waits for data. It returns false once the queue is closed and empty.
func (q *byteQueue) next() ([]byte, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.bufs) == 0 && !q.closed {
		q.ready.Wait()
	}
	if len(q.bufs) == 0 {
		return nil, false
	}
	b := q.bufs[0]
	q.bufs = q.bufs[1:]
	return b, true
}

// close ends the queue after what it holds. It is safe to call more than once.
func (q *byteQueue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.ready.Broadcast()
}

// window is how many bytes may still be sent on one connection.
type window struct {
	mu     sync.Mutex
	opened *sync.Cond
	left   int
	closed bool
}

func newWindow() *window {
	w := &window{left: execWindow}
	w.opened = sync.NewCond(&w.mu)
	return w
}

// wait blocks until something may be sent, and returns how much, up to limit. It returns 0 once the window is closed.
func (w *window) wait(limit int) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	for w.left == 0 && !w.closed {
		w.opened.Wait()
	}
	if w.closed {
		return 0
	}
	return min(w.left, limit)
}

// used takes n bytes out of the window.
func (w *window) used(n int) {
	w.mu.Lock()
	w.left -= n
	w.mu.Unlock()
}

// grant gives back the bytes of a "W" frame.
func (w *window) grant(arg string) {
	n, err := strconv.Atoi(arg)
	if err != nil || n <= 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.left = min(w.left+n, execWindow)
	w.opened.Signal()
}

// close releases a sender that waits. It is safe to call more than once.
func (w *window) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	w.opened.Broadcast()
}

// copyOut writes what q holds with write until q ends, and grants the sender what was passed on.
//   - After a failed write the rest is dropped and still granted, so the sender reaches its end.
//   - Grants go out a quarter window at a time.
func copyOut(id string, q *byteQueue, write func([]byte) (int, error), send func(frame)) {
	passed, failed := 0, false
	for {
		b, ok := q.next()
		if !ok {
			return
		}
		if !failed {
			_, err := write(b)
			failed = err != nil
		}
		if passed += len(b); passed >= execWindow/4 {
			send(frame{op: "W", id: id, arg: strconv.Itoa(passed)})
			passed = 0
		}
	}
}

// copyIn sends what read gives as data frames, no faster than w allows, until read or the window ends.
func copyIn(id string, w *window, read func([]byte) (int, error), send func(frame)) {
	buf := make([]byte, execChunk)
	for {
		limit := w.wait(len(buf))
		if limit == 0 {
			return
		}
		n, err := read(buf[:limit])
		if n > 0 {
			w.used(n)
			send(frame{op: "D", id: id, data: buf[:n]})
		}
		if err != nil {
			return
		}
	}
}
