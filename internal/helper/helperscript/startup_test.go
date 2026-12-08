package helperscript

import "github.com/condatainer/condatainer/internal/notation"

// Declaring a table panics when its struct was already examined, so nothing in the package may examine the header struct at start.
// A real table of this struct takes the place of this one.
var _ = notation.Declare[header](nil)
