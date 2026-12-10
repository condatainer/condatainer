// Package autoupdate holds the #AUTOUPDATE: header, which says where the new versions a file lists come from.
package autoupdate

// Key is the header key.
const Key = "#AUTOUPDATE"

// UpdateHeader is the headers only the updater reads. The struct of a file's reader embeds it tagged `notation:"ignore"`.
type UpdateHeader struct {
	Updates []Update `key:"#AUTOUPDATE" doc:"Where 'source update' finds new versions for a list or a '#DEP:' in the file. 'create' and the helper commands ignore it."`
}

// Update is one #AUTOUPDATE: line.
type Update struct {
	Target        string   `part:",value" doc:"the target to update: 'ph.<name>' in a build recipe; 'slot.<name>' or 'param.<name>' in a helper; 'dep.<name>.version' or 'dep.<name>.max' in either"`
	Source        string   `part:"source" doc:"Required. 'conda', 'pypi', 'npm', 'github', 'git', 'docker', 'listing', 'json', 'xml' or 'dep'. 'dep' reads the recipes of the source, for a 'ph' or 'slot' target. A slot with a line per distro takes 'dep' only."`
	Query         string   `part:"query" doc:"Required except for 'dep'. 'channel::name' for 'conda', a name for 'pypi' and 'npm', 'owner/repo' for 'github', an image for 'docker', and a URL for the others."`
	Filter        []string `part:"filter" doc:"Docker Hub only: take the tags whose names contain one of these."`
	Path          string   `part:"path" doc:"Required for 'json' and 'xml': where the versions are, such as 'releases[].version' or 'versioning/versions/version'."`
	Regex         string   `part:"regex" doc:"Which names are versions: '@int', '@version', '@semver', '@semver-pre', or a regular expression whose first group is the version. Required for 'listing'."`
	Min           string   `part:"min" doc:"The oldest version to take. A list drops what is older."`
	Max           string   `part:"max" doc:"The newest version to take: '3.10' includes '3.10.5'. A list drops what is newer."`
	Mode          string   `part:"mode" doc:"'latest', for a source that gives only the current version: the listed versions stay."`
	UpdateDefault bool     `part:"update_default" doc:"'true' sets 'default=' to the newest version of the list."`
	Line          int      `part:",line"`
}
