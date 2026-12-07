package utils

import "testing"

func TestIsName(t *testing.T) {
	for s, want := range map[string]bool{
		"genome": true, "star_version": true, "r2": true, "Genome": true, "PASSWORD": true,
		"": false, "2bit": false, "_x": false, "kmer-length": false, "a.b": false,
	} {
		if IsName(s) != want {
			t.Errorf("IsName(%q) = %v, want %v", s, !want, want)
		}
	}
}

func TestIsVariableName(t *testing.T) {
	for s, want := range map[string]bool{
		"GOPATH": true, "_x": true, "star_Index2": true,
		"": false, "2X": false, "A-B": false, "A.B": false, "A B": false,
	} {
		if IsVariableName(s) != want {
			t.Errorf("IsVariableName(%q) = %v, want %v", s, !want, want)
		}
	}
}
