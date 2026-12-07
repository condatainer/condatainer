package units

import (
	"testing"
	"time"
)

// Size and Duration read what ParseSizeInput and ParseTimeInput read, and refuse an empty value.
func TestSizeAndDurationReadTypedValues(t *testing.T) {
	var s Size
	if err := s.UnmarshalText([]byte("8")); err != nil || s != 8192 {
		t.Errorf("Size(8) = %d, %v; want 8192 MB", s, err)
	}
	var d Duration
	if err := d.UnmarshalText([]byte("8")); err != nil || time.Duration(d) != 8*time.Hour {
		t.Errorf("Duration(8) = %v, %v; want 8h", time.Duration(d), err)
	}
	if s.String() != "8G" || d.String() != "08:00:00" {
		t.Errorf("String = %s, %s; want what UnmarshalText reads back", s, d)
	}
	for _, bad := range []string{"", "0", "8X"} {
		if err := s.UnmarshalText([]byte(bad)); err == nil {
			t.Errorf("Size(%q) is read", bad)
		}
		if err := d.UnmarshalText([]byte(bad)); err == nil {
			t.Errorf("Duration(%q) is read", bad)
		}
	}
}
