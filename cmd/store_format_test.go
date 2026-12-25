package cmd

import (
	"strings"
	"testing"
)

// Splitting on the first @ is what lets a full scheme-backed key, which carries
// its own @, be given inline.
func TestSplitStoreAddress(t *testing.T) {
	digest := strings.Repeat("b", 64)
	for _, tc := range []struct {
		name, arg, flag, wantName string
		wantErr                   bool
	}{
		{name: "inline prefix", arg: "star/2.7.11b@bbbbbbbbbbbb", wantName: "star/2.7.11b"},
		{name: "flag only", arg: "star/2.7.11b", flag: "bbbbbbbbbbbb", wantName: "star/2.7.11b"},
		{name: "complete key inline", arg: "star/2.7.11b@identity-v1@sha256:" + digest, wantName: "star/2.7.11b"},
		{name: "agreeing duplicate", arg: "star/2.7.11b@bbbbbbbbbbbb", flag: "bbbbbbbbbbbb", wantName: "star/2.7.11b"},
		{name: "conflict", arg: "star/2.7.11b@bbbbbbbbbbbb", flag: "cccccccccccc", wantErr: true},
		{name: "neither", arg: "star/2.7.11b", wantErr: true},
		{name: "empty inline", arg: "star/2.7.11b@", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name, query, err := splitStoreAddress(tc.arg, tc.flag)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("accepted %q with --identity %q", tc.arg, tc.flag)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if name != tc.wantName {
				t.Errorf("name = %q, want %q", name, tc.wantName)
			}
			if query.SHA256 == "" {
				t.Error("no digest parsed")
			}
		})
	}
}
