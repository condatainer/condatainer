package cmd

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/helper"
)

func TestHelperAddNamesTheFlagThatReplaces(t *testing.T) {
	other := errors.New("no such helper")
	for _, held := range []error{helper.ErrAlreadyAdded, helper.ErrUnrecorded} {
		err := withForceHint(errors.Join(other, fmt.Errorf("igv: %w", held)))
		if !errors.Is(err, held) || strings.Count(err.Error(), "--force") != 1 {
			t.Errorf("%v", err)
		}
	}
	if err := withForceHint(other); err != other {
		t.Errorf("another error got the hint: %v", err)
	}
	if withForceHint(nil) != nil {
		t.Error("no error became one")
	}
}
