// Package autoupdate holds the #AUTOUPDATE: header, which says where the new versions a file lists come from.
package autoupdate

// Key is the header key.
const Key = "#AUTOUPDATE"

// UpdateHeader is the headers only the updater reads. The struct of a file's reader embeds it tagged `notation:"ignore"`.
type UpdateHeader struct {
	Updates []Update `key:"#AUTOUPDATE"`
}

// Update is one #AUTOUPDATE: line.
type Update struct {
	Target        string   `part:",value"` // what the line rewrites, such as ph.version
	Source        string   `part:"source"`
	Query         string   `part:"query"`
	Regex         string   `part:"regex"`
	Path          string   `part:"path"`
	Filter        []string `part:"filter"`
	Min           string   `part:"min"`
	Max           string   `part:"max"`
	Mode          string   `part:"mode"`
	UpdateDefault bool     `part:"update_default"`
	Line          int      `part:",line"`
}
