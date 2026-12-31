package utils

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"time"
)

// killSetting is what the system says about ending a user's processes at full logout.
type killSetting int

const (
	killUnknown killSetting = iota
	killNo
	killYes
)

// logindTimeout bounds each question to logind, which may wait on the system's message bus.
const logindTimeout = 10 * time.Second

// KeepAfterLogout makes a background process of the user's, named what, survive a full logout where it can.
//   - Nothing happens without loginctl, with KillUserProcesses found `no`, or with linger on.
//   - Otherwise it enables linger, and says so.
//   - When that fails it says what to ask the site for. It claims the setting is `yes` only when it was found.
func KeepAfterLogout(what string) {
	if _, err := exec.LookPath("loginctl"); err != nil {
		return
	}
	name := CurrentUsername()
	if name == "" {
		return
	}
	setting := readKillUserProcesses()
	if setting == killNo || lingerOn(name) {
		return
	}
	if err := enableLinger(name); err == nil {
		PrintMessage("Enabled linger for %s — the %s will survive logout.", name, what)
		return
	}
	if setting == killYes {
		PrintWarning("The %s may be killed on full logout (KillUserProcesses=yes, linger off, enable-linger failed).", what)
		PrintMessage("It survives SSH disconnects but not a full logout.")
	} else {
		PrintMessage("Could not enable linger, so the %s may stop at full logout.", what)
	}
	PrintMessage("Ask your sysadmin to run: loginctl enable-linger %s", name)
}

// readKillUserProcesses asks logind for the value it runs with, which includes the default the system was built with. No file holds that.
//   - The property is read over the system bus with busctl, which needs no privilege.
//   - Any failure answers unknown. The answer is never assumed.
func readKillUserProcesses() killSetting {
	ctx, cancel := context.WithTimeout(context.Background(), logindTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "busctl", "get-property", "org.freedesktop.login1", "/org/freedesktop/login1",
		"org.freedesktop.login1.Manager", "KillUserProcesses").Output()
	if err != nil {
		return killUnknown
	}
	if kind, value, ok := strings.Cut(strings.TrimSpace(string(out)), " "); ok && kind == "b" {
		return parseSystemdBool(value)
	}
	return killUnknown
}

// parseSystemdBool reads a boolean as systemd writes one. Anything else is unknown.
func parseSystemdBool(s string) killSetting {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "yes", "y", "true", "t", "on":
		return killYes
	case "0", "no", "n", "false", "f", "off":
		return killNo
	}
	return killUnknown
}

// CurrentUsername is the login name of the current user.
func CurrentUsername() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return os.Getenv("USER")
}

// lingerOn reports whether linger is enabled for name.
func lingerOn(name string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), logindTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "loginctl", "show-user", name, "--property=Linger", "--value").Output()
	return err == nil && strings.TrimSpace(string(out)) == "yes"
}

// enableLinger turns linger on for name.
func enableLinger(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), logindTimeout)
	defer cancel()
	return exec.CommandContext(ctx, "loginctl", "enable-linger", name).Run()
}
