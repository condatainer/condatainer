package jobrequest

import "testing"

func TestParseGPU(t *testing.T) {
	for in, want := range map[string]GPU{
		"2":       {Count: 2},
		"a100":    {Type: "a100", Count: 1},
		"A100:2":  {Type: "a100", Count: 2},
		" h100 ":  {Type: "h100", Count: 1},
		"a100: 4": {Type: "a100", Count: 4},
	} {
		got, err := ParseGPU(in)
		if err != nil || got != want {
			t.Errorf("ParseGPU(%q) = %+v, %v; want %+v", in, got, err, want)
		}
		if back, _ := ParseGPU(got.String()); back != got {
			t.Errorf("%+v does not read back from %q", got, got.String())
		}
	}
	for _, bad := range []string{"", "0", "-1", "a100:0", "a100:x", "a100:", ":2"} {
		if _, err := ParseGPU(bad); err == nil {
			t.Errorf("ParseGPU(%q) was accepted", bad)
		}
	}
}

func TestParseName(t *testing.T) {
	for _, ok := range []string{"quant", "cnt-b-star-2.7.11b", " trimmed ", "a_b"} {
		if _, err := ParseName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "two words", "a/b", "q'x", "a[1-3]"} {
		if _, err := ParseName(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
