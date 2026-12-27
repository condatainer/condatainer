package proxy

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/utils"
)

// logKeep is how many lines of the shared proxy's log are kept.
const logKeep = 50

// LogPath is the shared proxy's event log, in the state directory.
func LogPath() string {
	return filepath.Join(config.GetUserStateDir(), "proxy.log")
}

// logMu lets one event at a time rewrite the log. A reconnect and a stop can come together.
var logMu sync.Mutex

// appendLog adds a line of event to the log at path, stamped with the time, and keeps the last logKeep lines.
func appendLog(path, event string) error {
	logMu.Lock()
	defer logMu.Unlock()
	if err := utils.MkdirAllShared(filepath.Dir(path)); err != nil {
		return err
	}
	var lines []string
	if data, err := os.ReadFile(path); err == nil {
		lines = strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	}
	lines = append(lines, time.Now().Format("2006-01-02 15:04:05")+" "+event)
	if len(lines) > logKeep {
		lines = lines[len(lines)-logKeep:]
	}
	f, err := utils.CreateFileWritable(path)
	if err != nil {
		return err
	}
	_, err = f.WriteString(strings.Join(lines, "\n") + "\n")
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// LastLogEvent is the last line of the shared proxy's log, or "" when there is none.
// ended is false when the line is an event of a running proxy, which a kill or a restart of the node leaves as the last.
func LastLogEvent() (line string, ended bool) {
	data, err := os.ReadFile(LogPath())
	if err != nil {
		return "", true
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	line = lines[len(lines)-1]
	// The line is a date, a time and the event.
	parts := strings.SplitN(line, " ", 3)
	return line, len(parts) == 3 && (strings.HasPrefix(parts[2], "stopped") || strings.HasPrefix(parts[2], "start failed"))
}
