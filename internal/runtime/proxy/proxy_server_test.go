package proxy

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// shortDialLimit shortens how long the proxy waits for its onward connection.
func shortDialLimit(t *testing.T, d time.Duration) {
	t.Helper()
	old := dialLimit
	dialLimit = d
	t.Cleanup(func() { dialLimit = old })
}

// hangingDial never connects, and ends when its context does.
func hangingDial(ended chan<- error) DialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		<-ctx.Done()
		if ended != nil {
			ended <- ctx.Err()
		}
		return nil, ctx.Err()
	}
}

// serve runs the proxy's side of a connection and returns the client's side.
func serve(t *testing.T, dial DialFunc) net.Conn {
	t.Helper()
	client, server := net.Pipe()
	go serveConn(context.Background(), server, dial)
	t.Cleanup(func() { client.Close() })
	return client
}

const connectRequest = "CONNECT far.example:443 HTTP/1.1\r\nHost: far.example:443\r\n\r\n"

func TestHTTPConnectAnswers502WhenTheDialPassesTheLimit(t *testing.T) {
	shortDialLimit(t, 100*time.Millisecond)
	client := serve(t, hangingDial(nil))
	go client.Write([]byte(connectRequest)) //nolint:errcheck
	client.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(client).ReadString('\n')
	if err != nil || !strings.Contains(line, "502") {
		t.Fatalf("answer = %q, %v; want a 502", line, err)
	}
}

func TestSOCKS5AnswersAFailureWhenTheDialPassesTheLimit(t *testing.T) {
	shortDialLimit(t, 100*time.Millisecond)
	client := serve(t, hangingDial(nil))
	client.SetDeadline(time.Now().Add(5 * time.Second))
	go func() {
		client.Write([]byte{0x05, 0x01, 0x00}) //nolint:errcheck
		io.ReadFull(client, make([]byte, 2))   //nolint:errcheck
	}()
	// The greeting's answer is read above, so the request follows it.
	time.Sleep(50 * time.Millisecond)
	req := append([]byte{0x05, 0x01, 0x00, 0x03, byte(len("far.example"))}, "far.example"...)
	req = append(req, 0x01, 0xbb)
	go client.Write(req) //nolint:errcheck
	reply := make([]byte, 10)
	if _, err := io.ReadFull(client, reply); err != nil || reply[1] != 0x04 {
		t.Fatalf("reply = %v, %v; want the host-unreachable code 4", reply, err)
	}
}

func TestADialEndsWhenItsClientCloses(t *testing.T) {
	shortDialLimit(t, time.Minute)
	ended := make(chan error, 1)
	client := serve(t, hangingDial(ended))
	go client.Write([]byte(connectRequest)) //nolint:errcheck
	time.Sleep(100 * time.Millisecond)
	client.Close()
	select {
	case err := <-ended:
		if err == nil {
			t.Error("the dial ended without an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the dial kept waiting after its client closed")
	}
}

func TestADialThatConnectsStillRelays(t *testing.T) {
	shortDialLimit(t, time.Minute)
	far, farEnd := net.Pipe()
	go func() {
		defer farEnd.Close()
		io.Copy(farEnd, farEnd) //nolint:errcheck — echoes
	}()
	client := serve(t, func(ctx context.Context, network, addr string) (net.Conn, error) { return far, nil })
	client.SetDeadline(time.Now().Add(5 * time.Second))
	go client.Write([]byte(connectRequest)) //nolint:errcheck
	br := bufio.NewReader(client)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("reading the answer: %v", err)
		}
		if line == "\r\n" {
			break
		}
	}
	go client.Write([]byte("hello")) //nolint:errcheck
	got := make([]byte, 5)
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "hello" {
		t.Fatalf("echo = %q, %v; want hello", got, err)
	}
}
