package logging

import "log/slog"

// ProgressText is the line for a record of kind "progress": its message, then how much of the total has moved, the speed and the part.
// It reads "Uploading: 1.25 GiB of 2.00 GiB, 45.2 MiB/s, part 4/11".
func ProgressText(message string, attrs []slog.Attr) string {
	values := map[string]string{}
	for _, a := range attrs {
		values[a.Key] = a.Value.String()
	}
	if done := values["done"]; done != "" {
		message += ": " + done
	}
	if total := values["total"]; total != "" {
		message += " of " + total
	}
	if speed := values["speed"]; speed != "" {
		message += ", " + speed
	}
	if layer := values["layer"]; layer != "" {
		message += ", part " + layer
	}
	return message
}
