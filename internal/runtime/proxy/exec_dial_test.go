package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The test binary doubles as the relay command.
func TestMain(m *testing.M) {
	if os.Getenv("CNT_TEST_EXEC_RELAY") == "1" {
		if RunExecRelay(os.Stdin, os.Stdout) != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func echoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }() //nolint:errcheck
		}
	}()
	return ln.Addr().String()
}

func TestDialViaExec(t *testing.T) {
	addr := echoServer(t)
	dial, stop, done, err := DialViaExec([]string{"env", "CNT_TEST_EXEC_RELAY=1", os.Args[0]})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Binary frames with no newline echo back promptly, request after request.
	c, err := dial(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		msg := make([]byte, 20)
		rand.Read(msg)                                 //nolint:errcheck
		c.SetDeadline(time.Now().Add(5 * time.Second)) //nolint:errcheck
		if _, err := c.Write(msg); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len(msg))
		if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, msg) {
			t.Fatalf("round trip %d: err=%v equal=%v", i, err, bytes.Equal(got, msg))
		}
	}
	c.Close()

	// Concurrent bulk transfers share the one relay.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := dial(ctx, "tcp", addr)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			data := make([]byte, 200000)
			rand.Read(data)  //nolint:errcheck
			go c.Write(data) //nolint:errcheck
			got := make([]byte, len(data))
			c.SetDeadline(time.Now().Add(15 * time.Second)) //nolint:errcheck
			if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, data) {
				t.Errorf("bulk echo: err=%v equal=%v", err, bytes.Equal(got, data))
			}
		}()
	}
	wg.Wait()

	// A port nothing listens on is refused, not hung.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := ln.Addr().String()
	ln.Close()
	if _, err := dial(ctx, "tcp", closed); err == nil {
		t.Fatal("dial to a closed port succeeded")
	}
	if _, err := dial(ctx, "tcp", "10.0.0.1:80"); err == nil {
		t.Fatal("dial to a non-loopback host succeeded")
	}

	stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("done not closed after stop")
	}
	if _, err := dial(ctx, "tcp", addr); err == nil {
		t.Fatal("dial after stop succeeded")
	}
}

// A Unix socket on the node is reached by its path, and the service sees the caller's end of the stream.
func TestDialViaExecReachesASocket(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "my app%20.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		c.Write([]byte("hi")) //nolint:errcheck
		b, _ := io.ReadAll(c)
		got <- string(b)
	}()

	dial, stop, _, err := DialViaExec([]string{"env", "CNT_TEST_EXEC_RELAY=1", os.Args[0]})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := dial(ctx, "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 2)
	if _, err := io.ReadFull(c, b); err != nil || string(b) != "hi" {
		t.Fatalf("read %q, %v", b, err)
	}
	c.Write([]byte("bye")) //nolint:errcheck
	c.Close()
	select {
	case s := <-got:
		if s != "bye" {
			t.Errorf("the service received %q", s)
		}
	case <-ctx.Done():
		t.Error("the service never saw the end of the stream")
	}

	if _, err := dial(ctx, "unix", socket+".missing"); err == nil {
		t.Error("dial to a missing socket succeeded")
	}
	if _, err := dial(ctx, "unix", "relative.sock"); err == nil {
		t.Error("dial to a relative path succeeded")
	}
}

// A relay that cannot start is reported with what the command printed.
func TestDialViaExecReportsRelayFailure(t *testing.T) {
	_, _, _, err := DialViaExec([]string{"sh", "-c", "echo boom >&2; exit 3"})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want the command's message", err)
	}
}

// Data frames carry any bytes, including newlines and NULs; a stray line surfaces as an unhandled op.
func TestExecFrameRoundTrip(t *testing.T) {
	payload := []byte("a\nb\x00\r\n\xff\n")
	var buf bytes.Buffer
	buf.WriteString("warning: not a frame\n")
	for _, f := range []frame{{op: "O", id: "1", arg: "8080"}, {op: "D", id: "1", data: payload}, {op: "C", id: "1"}} {
		if err := writeFrame(&buf, f); err != nil {
			t.Fatal(err)
		}
	}
	r := bufio.NewReader(&buf)
	f, _ := readFrame(r)
	if f.op != "warning:" { // a non-frame line parses as an unknown op and is ignored by callers
		t.Fatalf("first = %+v", f)
	}
	for _, want := range []frame{{op: "O", id: "1", arg: "8080"}, {op: "D", id: "1", arg: "8", data: payload}, {op: "C", id: "1"}} {
		got, err := readFrame(r)
		if err != nil || got.op != want.op || got.id != want.id || got.arg != want.arg || !bytes.Equal(got.data, want.data) {
			t.Fatalf("got %+v, %v; want %+v", got, err, want)
		}
	}
}

// setExecLimits shortens the liveness limits for one test.
func setExecLimits(t *testing.T, ping, dead, ack time.Duration) {
	t.Helper()
	p, d, a := execPingInterval, execDeadAfter, execAckTimeout
	execPingInterval, execDeadAfter, execAckTimeout = ping, dead, ack
	t.Cleanup(func() { execPingInterval, execDeadAfter, execAckTimeout = p, d, a })
}

// A relay that answers pings stays open while it carries no traffic.
func TestExecPingKeepsIdleRelayAlive(t *testing.T) {
	setExecLimits(t, 20*time.Millisecond, 200*time.Millisecond, time.Minute)
	_, stop, done, err := DialViaExec([]string{"env", "CNT_TEST_EXEC_RELAY=1", os.Args[0]})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	select {
	case <-done:
		t.Fatal("an idle relay that answers pings was closed")
	case <-time.After(800 * time.Millisecond):
	}
}

// A relay that stops sending frames is killed, and done closes.
func TestExecSilentRelayIsKilled(t *testing.T) {
	setExecLimits(t, 20*time.Millisecond, 100*time.Millisecond, time.Minute)
	_, stop, done, err := DialViaExec([]string{"sh", "-c", "echo R; sleep 30"})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a silent relay was not closed")
	}
}

// A dial the node never answers fails with a backend error, not a context error, and closes the relay.
func TestExecDialAckTimeout(t *testing.T) {
	setExecLimits(t, time.Hour, time.Hour, 100*time.Millisecond)
	dial, stop, done, err := DialViaExec([]string{"sh", "-c", "echo R; cat >/dev/null"})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err = dial(ctx, "tcp", "127.0.0.1:9")
	if !errors.Is(err, errExecAckTimeout) {
		t.Fatalf("err = %v, want the ack timeout", err)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v is a context error, which the proxy takes for a client that left", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("relay still open after a dial timed out")
	}
}

// A connection whose reader stops, on either side, holds up no other and does not end the relay. It goes on when it is read again.
func TestExecStalledConnectionHoldsUpNoOther(t *testing.T) {
	setExecLimits(t, 20*time.Millisecond, 300*time.Millisecond, 5*time.Second)
	const size = 3 * execWindow
	data := make([]byte, size)
	rand.Read(data) //nolint:errcheck
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	resume, uploaded := make(chan struct{}), make(chan []byte, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		sent := make(chan struct{})
		go func() { c.Write(data); close(sent) }() //nolint:errcheck
		defer func() { <-sent }()                  // closing earlier would cut the download
		<-resume
		got := make([]byte, size)
		io.ReadFull(c, got) //nolint:errcheck
		uploaded <- got
	}()

	dial, stop, done, err := DialViaExec([]string{"env", "CNT_TEST_EXEC_RELAY=1", os.Args[0]})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stalled, err := dial(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()
	go stalled.Write(data)             //nolint:errcheck
	time.Sleep(800 * time.Millisecond) // longer than a silent relay lives

	other, err := dial(ctx, "tcp", echoServer(t))
	if err != nil {
		t.Fatalf("dial beside a stalled connection: %v", err)
	}
	defer other.Close()
	other.SetDeadline(time.Now().Add(5 * time.Second)) //nolint:errcheck
	other.Write([]byte("hi"))                          //nolint:errcheck
	b := make([]byte, 2)
	if _, err := io.ReadFull(other, b); err != nil || string(b) != "hi" {
		t.Errorf("echo beside a stalled connection = %q, %v", b, err)
	}
	select {
	case <-done:
		t.Fatal("the relay ended")
	default:
	}

	close(resume)
	stalled.SetReadDeadline(time.Now().Add(10 * time.Second)) //nolint:errcheck
	got := make([]byte, size)
	if _, err := io.ReadFull(stalled, got); err != nil || !bytes.Equal(got, data) {
		t.Errorf("download after the stall: err=%v equal=%v", err, bytes.Equal(got, data))
	}
	select {
	case up := <-uploaded:
		if !bytes.Equal(up, data) {
			t.Error("the upload arrived changed")
		}
	case <-ctx.Done():
		t.Error("the upload never arrived")
	}
}
