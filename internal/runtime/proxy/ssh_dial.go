package proxy

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sync"
	"time"

	"log/slog"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/condatainer/condatainer/internal/utils"
)

// rsaSHA2Signer wraps an ssh.AlgorithmSigner to advertise and sign with
// rsa-sha2-256. Go crypto/ssh v0.50.0 offers "ssh-rsa" (SHA-1) but signs with
// SHA-256, causing a server-side mismatch. This wrapper fixes it.
type rsaSHA2Signer struct{ ssh.AlgorithmSigner }

func (r *rsaSHA2Signer) PublicKey() ssh.PublicKey {
	return &rsaSHA2PublicKey{r.AlgorithmSigner.PublicKey()}
}

func (r *rsaSHA2Signer) Sign(rand io.Reader, data []byte) (*ssh.Signature, error) {
	return r.AlgorithmSigner.SignWithAlgorithm(rand, data, ssh.KeyAlgoRSASHA256)
}

type rsaSHA2PublicKey struct{ ssh.PublicKey }

func (k *rsaSHA2PublicKey) Type() string { return ssh.KeyAlgoRSASHA256 }

// findHostKey reads the first available host public key from /etc/ssh/.
//   - Certificates are preferred over plain keys (many clusters require cert-based hostbased auth).
//   - Within each group: ed25519 > ecdsa > rsa.
func findHostKey() (ssh.PublicKey, error) {
	for _, path := range []string{
		"/etc/ssh/ssh_host_ed25519_key-cert.pub",
		"/etc/ssh/ssh_host_ecdsa_key-cert.pub",
		"/etc/ssh/ssh_host_rsa_key-cert.pub",
		"/etc/ssh/ssh_host_ed25519_key.pub",
		"/etc/ssh/ssh_host_ecdsa_key.pub",
		"/etc/ssh/ssh_host_rsa_key.pub",
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey(data)
		if err != nil {
			continue
		}
		return key, nil
	}
	return nil, fmt.Errorf("no readable host public key in /etc/ssh/")
}

// findSSHKeysign returns the path to the setuid ssh-keysign binary.
func findSSHKeysign() (string, error) {
	for _, p := range []string{
		"/usr/libexec/openssh/ssh-keysign",
		"/usr/lib/openssh/ssh-keysign",
		"/usr/libexec/ssh-keysign",
		"/usr/local/libexec/ssh-keysign",
	} {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	if p, err := exec.LookPath("ssh-keysign"); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("ssh-keysign not found")
}

// buildAuthMethods returns all non-interactive ssh.AuthMethod values available
// on this machine (hostbased, agent publickey, file publickey). Never prompts.
func buildAuthMethods() []ssh.AuthMethod {
	var methods []ssh.AuthMethod

	// Hostbased: requires ssh-keysign + a local host key in /etc/ssh/
	if keysign, err := findSSHKeysign(); err == nil {
		if hostKey, err := findHostKey(); err == nil {
			methods = append(methods, ssh.Hostbased(hostKey, keysign))
			slog.Default().Debug("proxy go-ssh auth: hostbased", "type", hostKey.Type(), "keysign", keysign)
		} else {
			slog.Default().Debug("proxy go-ssh auth: hostbased skip", "err", err)
		}
	} else {
		slog.Default().Debug("proxy go-ssh auth: hostbased skip", "err", err)
	}

	// SSH agent: handles RSA sha-256 correctly on its own
	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
		if conn, err := net.Dial("unix", sock); err == nil {
			methods = append(methods, ssh.PublicKeysCallback(agent.NewClient(conn).Signers))
			slog.Default().Debug("proxy go-ssh auth: agent", "sock", sock)
		} else {
			slog.Default().Debug("proxy go-ssh auth: agent skip", "sock", sock, "err", err)
		}
	} else {
		slog.Default().Debug("proxy go-ssh auth: agent skip, SSH_AUTH_SOCK not set")
	}

	// Key files: ed25519/ecdsa (no algorithm negotiation issues)
	var signers []ssh.Signer
	home := sshHomeDir()
	for _, name := range []string{"id_ed25519", "id_ecdsa", "id_ecdsa_sk", "id_ed25519_sk"} {
		path := filepath.Join(home, ".ssh", name)
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		s, err := ssh.ParsePrivateKey(data)
		if err != nil {
			slog.Default().Debug("proxy go-ssh auth: key skip, encrypted or unreadable", "name", name)
			continue
		}
		signers = append(signers, s)
		slog.Default().Debug("proxy go-ssh auth: key file", "path", path)
	}
	// RSA with sha2-256 wrapper to fix Go crypto/ssh algorithm mismatch
	if data, err := os.ReadFile(filepath.Join(home, ".ssh", "id_rsa")); err == nil {
		if s, err := ssh.ParsePrivateKey(data); err == nil {
			if alg, ok := s.(ssh.AlgorithmSigner); ok {
				signers = append(signers, &rsaSHA2Signer{alg})
				slog.Default().Debug("proxy go-ssh auth: key file id_rsa (rsa-sha2-256 wrapper)")
			}
		} else {
			slog.Default().Debug("proxy go-ssh auth: id_rsa skip, encrypted or unreadable", "err", err)
		}
	}
	if len(signers) > 0 {
		methods = append(methods, ssh.PublicKeys(signers...))
	}

	return methods
}

// The keepalive interval and the wait for its reply. They are variables so tests can shorten them.
var (
	sshKeepAliveInterval = 60 * time.Second
	sshKeepAliveTimeout  = 30 * time.Second
)

// keepAliver is the part of an SSH client that keepAlive uses.
type keepAliver interface {
	SendRequest(name string, wantReply bool, payload []byte) (bool, []byte, error)
	Close() error
}

// keepAlive sends a keepalive every interval until done closes.
//   - Traffic keeps a firewall from dropping the idle connection.
//   - A request that fails, or gets no reply within timeout, closes the client, so done closes. The cause is recorded in why first.
func keepAlive(c keepAliver, interval, timeout time.Duration, why *cause, done <-chan struct{}) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
		}
		res := make(chan error, 1)
		go func() {
			_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
			res <- err
		}()
		select {
		case err := <-res:
			if err != nil {
				slog.Default().Debug("proxy go-ssh: keepalive failed, closing", "err", err)
				why.set(fmt.Errorf("keepalive failed: %w", err))
				c.Close() //nolint:errcheck
				return
			}
		case <-time.After(timeout):
			slog.Default().Warn("proxy go-ssh: keepalive got no reply, closing", "after", timeout)
			why.set(fmt.Errorf("keepalive got no reply in %s", timeout))
			c.Close() //nolint:errcheck
			return
		case <-done:
			return
		}
	}
}

// DialGoSSH dials sshDest using the Go SSH library with all available
// non-interactive auth methods. The tunnel's Done channel is closed when the connection drops.
func DialGoSSH(sshDest string) (*Tunnel, error) {
	auths := buildAuthMethods()
	if len(auths) == 0 {
		slog.Default().Debug("proxy go-ssh: no non-interactive auth methods available, skipping")
		return nil, fmt.Errorf("no non-interactive SSH auth methods available")
	}
	slog.Default().Debug("proxy go-ssh: dialing", "dest", sshDest, "authMethods", len(auths))

	addr := sshDest
	if _, _, err := net.SplitHostPort(sshDest); err != nil {
		addr = sshDest + ":22"
	}

	username := sshUsername()
	cfg := &ssh.ClientConfig{
		User:            username,
		Auth:            auths,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), //nolint:gosec
		HostKeyAlgorithms: []string{
			ssh.KeyAlgoED25519,
			ssh.KeyAlgoRSASHA256,
			ssh.KeyAlgoRSASHA512,
		},
		Timeout: 15 * time.Second,
	}

	client, err := ssh.Dial("tcp", addr, cfg)
	if err != nil {
		slog.Default().Debug("proxy go-ssh: dial failed", "dest", sshDest, "err", err)
		return nil, fmt.Errorf("go-ssh dial %s: %w", sshDest, err)
	}
	slog.Default().Debug("proxy go-ssh: connected", "dest", sshDest, "user", username)

	done := make(chan struct{})
	why := &cause{}
	go func() {
		err := client.Wait()
		why.set(fmt.Errorf("connection to %s lost: %v", sshDest, err))
		close(done)
	}()

	go keepAlive(client, sshKeepAliveInterval, sshKeepAliveTimeout, why, done)

	dial := func(ctx context.Context, network, tgt string) (net.Conn, error) {
		type result struct {
			conn net.Conn
			err  error
		}
		ch := make(chan result, 1)
		go func() {
			c, e := client.Dial(network, tgt)
			ch <- result{c, e}
		}()
		select {
		case r := <-ch:
			return r.conn, r.err
		case <-ctx.Done():
			// The channel open cannot be cancelled, so a connection that arrives late is closed.
			go func() {
				if r := <-ch; r.conn != nil {
					r.conn.Close() //nolint:errcheck
				}
			}()
			return nil, ctx.Err()
		}
	}

	var once sync.Once
	stop := func() {
		once.Do(func() { client.Close() }) //nolint:errcheck
	}
	return &Tunnel{Dial: dial, Stop: stop, Done: done, why: why}, nil
}

func sshUsername() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return os.Getenv("USER")
}

func sshHomeDir() string {
	if u, err := user.Current(); err == nil {
		return u.HomeDir
	}
	home, _ := utils.RealHome()
	return home
}
