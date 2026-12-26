package logging

import (
	"log/slog"
	"testing"
)

func TestProgressText(t *testing.T) {
	for want, attrs := range map[string][]slog.Attr{
		"Uploading: 1.25 GiB of 2.00 GiB, 45.2 MiB/s, part 4/11": {
			slog.String("kind", "progress"), slog.String("done", "1.25 GiB"), slog.String("total", "2.00 GiB"),
			slog.String("speed", "45.2 MiB/s"), slog.String("layer", "4/11"), slog.Bool("final", false)},
		"Uploading: 1.25 GiB": {slog.String("done", "1.25 GiB")},
		"Uploading":           nil,
	} {
		if got := ProgressText("Uploading", attrs); got != want {
			t.Errorf("ProgressText = %q, want %q", got, want)
		}
	}
}
