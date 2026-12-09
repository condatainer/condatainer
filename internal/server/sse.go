package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/condatainer/condatainer/internal/helper"
)

// SSEBroker fan-outs SSE messages to subscribed HTTP clients.
// One broker per helper ID; the watcher pushes messages into it.
// finished/finalMsg cache the terminal "done" event (see publishFinal) so
// a client that connects after the task finished still gets the result.
type SSEBroker struct {
	mu       sync.Mutex
	clients  map[chan []byte]struct{}
	lagged   map[chan []byte]struct{} // clients that lost a message to a full channel
	finished bool
	finalMsg []byte
	doneCh   chan struct{} // closed when the final message is published
}

func newSSEBroker() *SSEBroker {
	return &SSEBroker{
		clients: make(map[chan []byte]struct{}),
		lagged:  make(map[chan []byte]struct{}),
		doneCh:  make(chan struct{}),
	}
}

// subscribe registers ch and, atomically with that registration, reports
// whether the task already finished along with its cached final message.
func (b *SSEBroker) subscribe() (ch chan []byte, finalMsg []byte, finished bool) {
	ch = make(chan []byte, 32)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.clients[ch] = struct{}{}
	return ch, b.finalMsg, b.finished
}

func (b *SSEBroker) unsubscribe(ch chan []byte) {
	b.mu.Lock()
	delete(b.clients, ch)
	delete(b.lagged, ch)
	b.mu.Unlock()
}

// takeLagged reports whether publish dropped a message for ch since the last
// call, and clears the mark.
func (b *SSEBroker) takeLagged(ch chan []byte) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, lagged := b.lagged[ch]
	delete(b.lagged, ch)
	return lagged
}

func (b *SSEBroker) publish(data []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.clients {
		select {
		case ch <- data:
		default: // drop if client is slow
			b.lagged[ch] = struct{}{}
		}
	}
}

// publishFinal is like publish, but also caches data as the terminal
// message so later subscribers immediately learn the task is done.
func (b *SSEBroker) publishFinal(data []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.finished {
		close(b.doneCh)
	}
	b.finished = true
	b.finalMsg = data
	for ch := range b.clients {
		select {
		case ch <- data:
		default:
		}
	}
}

// ServeSSE writes SSE events to the client until r.Context() is done or the
// task's final event has been sent, so the response ends there and a proxy
// that waits for the end of a response passes the result on. It writes the
// cached final event and returns at once if the task had already finished
// before this client connected.
func (b *SSEBroker) ServeSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, finalMsg, finished := b.subscribe()
	defer b.unsubscribe(ch)

	if finished {
		fmt.Fprintf(w, "data: %s\n\n", finalMsg) //nolint:errcheck
		flusher.Flush()
		return
	}

	send := func(data []byte) {
		fmt.Fprintf(w, "data: %s\n\n", data) //nolint:errcheck
		flusher.Flush()
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case data := <-ch:
			send(data)
			if bytes.Contains(data, doneEventMarker) {
				return
			}
		case <-b.doneCh:
			// A slow client's full channel drops what is published to it,
			// the final event included. Send what is queued, then the final.
			for {
				select {
				case data := <-ch:
					send(data)
					if bytes.Contains(data, doneEventMarker) {
						return
					}
					continue
				default:
				}
				break
			}
			b.mu.Lock()
			final := b.finalMsg
			b.mu.Unlock()
			send(final)
			return
		}
	}
}

// doneEventMarker is in the terminal event broadcastDone and broadcastCancelled send.
var doneEventMarker = []byte(`"t":"done"`)

// brokerRegistry holds one SSEBroker per helper ID.
type brokerRegistry struct {
	mu      sync.Mutex
	brokers map[string]*SSEBroker
}

func newBrokerRegistry() *brokerRegistry {
	return &brokerRegistry{brokers: make(map[string]*SSEBroker)}
}

func (r *brokerRegistry) get(id string) *SSEBroker {
	r.mu.Lock()
	defer r.mu.Unlock()
	if b, ok := r.brokers[id]; ok {
		return b
	}
	b := newSSEBroker()
	r.brokers[id] = b
	return b
}

// publish sends a helper's message to the subscribers of its broker, in the form
// the logs stream backfills it.
func (r *brokerRegistry) publish(id string, m helper.MessageLine) {
	data, _ := json.Marshal(m)
	r.get(id).publish(data)
}

// brokerWriter wraps an SSEBroker as an io.Writer.
// Each Write call broadcasts the raw chunk as a JSON task output message.
type brokerWriter struct{ b *SSEBroker }

func (w *brokerWriter) Write(p []byte) (int, error) {
	data, _ := json.Marshal(map[string]string{"t": "out", "d": string(p)})
	w.b.publish(data)
	return len(p), nil
}

// broadcastDone sends a terminal "done" event to all SSE subscribers of b.
func broadcastDone(b *SSEBroker, err error) {
	msg := map[string]interface{}{"t": "done", "ok": err == nil}
	if err != nil {
		msg["err"] = err.Error()
	}
	data, _ := json.Marshal(msg)
	b.publishFinal(data)
}

// broadcastCancelled sends a terminal "done" event marked cancelled:true,
// so the client can show "Cancelled" rather than an error.
func broadcastCancelled(b *SSEBroker) {
	data, _ := json.Marshal(map[string]interface{}{"t": "done", "ok": false, "cancelled": true})
	b.publishFinal(data)
}

// broadcastResult sends a task's terminal "done" event, reporting it as a
// cancellation rather than an error when the failure came from ctx being
// cancelled.
func broadcastResult(b *SSEBroker, ctx context.Context, err error) {
	if err != nil && ctx.Err() != nil {
		broadcastCancelled(b)
		return
	}
	broadcastDone(b, err)
}

// broadcastProgress sends a {"t":"progress","current":n,"total":n} event
// to all SSE subscribers of b.
func broadcastProgress(b *SSEBroker, current, total int) {
	data, _ := json.Marshal(map[string]interface{}{"t": "progress", "current": current, "total": total})
	b.publish(data)
}
