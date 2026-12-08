package lifecycle

import (
	"errors"
	"testing"
)

func TestCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		rec  Record
		want error
	}{
		"empty":                    {Record{}, nil},
		"added only":               {Record{AddedIn: "1.0.0"}, nil},
		"whole lifecycle":          {Record{AddedIn: "1.0.0", DeprecatedIn: "1.3.0", RetiredIn: "2.0.0"}, nil},
		"added and deprecated now": {Record{AddedIn: "1.3.0", DeprecatedIn: "1.3.0"}, nil},
		"retired without a warn":   {Record{RetiredIn: "2.0.0"}, nil},
		"pre-release":              {Record{DeprecatedIn: "1.3.0-rc1", RetiredIn: "1.3.0"}, nil},
		"not a version":            {Record{DeprecatedIn: "soon"}, ErrVersion},
		"empty label":              {Record{RetiredIn: "2.0-"}, ErrVersion},
		"deprecated before added":  {Record{AddedIn: "1.3.0", DeprecatedIn: "1.2.0"}, ErrOrder},
		"retired with the warning": {Record{DeprecatedIn: "1.3.0", RetiredIn: "1.3.0"}, ErrOrder},
		"retired before the warn":  {Record{DeprecatedIn: "1.3.0", RetiredIn: "1.2.0"}, ErrOrder},
	} {
		if err := tc.rec.Check(); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
}

func TestRetired(t *testing.T) {
	r := Record{DeprecatedIn: "1.3.0", RetiredIn: "2.0.0"}
	for v, want := range map[string]bool{"1.9.9": false, "2.0.0": true, "2.1.0": true} {
		if got := r.Retired(v); got != want {
			t.Errorf("Retired(%s) = %v, want %v", v, got, want)
		}
	}
	if (Record{DeprecatedIn: "1.0.0"}).Retired("99.0.0") {
		t.Error("a record with no RetiredIn never retires")
	}
}
