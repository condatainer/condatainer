package helper

import (
	"errors"
	"net/url"
	"strings"

	"github.com/condatainer/condatainer/internal/settings"
)

// How a service on a compute node is reached.
const (
	ConnectAuto      = "auto"      // SSH, then the scheduler's own way into the job
	ConnectSSH       = "ssh"       // SSH tunnel only
	ConnectScheduler = "scheduler" // the scheduler's own way into the job only
	ConnectDirect    = "direct"    // service binds all interfaces; connect to node:port
)

// How a helper's link is served, the values of server.helper_url.
const (
	HelperURLAuto      = "auto"      // a helper that declares a path mode is served under /h/{id}/, any other at {id}.localhost
	HelperURLPath      = "path"      // as auto, and a helper with no path mode is refused
	HelperURLSubdomain = "subdomain" // every helper is served at {id}.localhost
)

var (
	keyConnect = settings.Enum("helper.connect",
		settings.Values(ConnectAuto, ConnectSSH, ConnectScheduler, ConnectDirect),
		settings.Default(ConnectAuto), settings.Order(1),
		settings.Help("How the dashboard reaches a helper on a compute node. Only direct makes the service bind to all interfaces."))

	keyNotification = settings.Enum("helper.notification",
		settings.Values("none", "terminal", "web", "both"),
		settings.AllowEmpty(),
		settings.Normalize(func(s string) string {
			if s == "" {
				return "none"
			}
			return s
		}),
		settings.Default("web"), settings.Order(2),
		settings.Help("How a helper tells you it is ready: a terminal bell, a browser notification in the dashboard, both, or none."))

	keyHistoryLimit = settings.Int("helper.history_limit",
		settings.Default(100), settings.Min(0), settings.Order(3),
		settings.Help("The most finished helper runs that history keeps. When a run finishes, older ones are removed with their state folders. Running jobs never count. 0 keeps all."),
		settings.Suggest("20", "100", "500", "0"))

	keyHelperURL = settings.Enum("server.helper_url",
		settings.Values(HelperURLAuto, HelperURLPath, HelperURLSubdomain),
		settings.Default(HelperURLAuto), settings.Order(5),
		settings.Help("How a helper's link is served. auto serves a helper that declares a path mode under /h/{id}/ and any other at {id}.localhost. path does the same and refuses a helper with no path mode. subdomain serves every helper at {id}.localhost. A run keeps the mode it started with."))

	keySiteURL = settings.String("server.site_url",
		settings.Order(6),
		settings.Normalize(func(s string) string { return strings.TrimRight(s, "/") }),
		settings.Validate(validateSiteURL), settings.Accepts("a web address, such as https://cnt.example.org"),
		settings.Help("The address of the site's dashboard. When set, the helper commands print its links and start no server of the user's own."))
)

func init() {
	keyHistoryLimit.SetShow(func(stored string) string {
		if stored == "0" {
			return "0 (keep all)"
		}
		return stored
	})
}

// Connect is how the dashboard reaches a helper service.
func Connect() string { return keyConnect.Get() }

// helperURLOverride is the mode ForceHelperURL set, or empty.
var helperURLOverride string

// ForceHelperURL makes this process serve every helper as mode, whatever server.helper_url says.
// Call it once at start, before any run is submitted.
func ForceHelperURL(mode string) { helperURLOverride = mode }

// PathOnly reports whether every link is served under /h/{id}/, so a helper with no path mode cannot be opened.
func PathOnly() bool { return HelperURL() == HelperURLPath }

// HelperURL is how a helper's link is served: one of the HelperURL values.
func HelperURL() string {
	if helperURLOverride != "" {
		return helperURLOverride
	}
	return keyHelperURL.Get()
}

// SiteURL is the address of the site's dashboard with no slash at the end, or empty when the site has none.
func SiteURL() string { return keySiteURL.Get() }

// validateSiteURL accepts the root of a web address, since the site's dashboard is served at the root.
func validateSiteURL(text string) error {
	u, err := url.Parse(text)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return errors.New("it must be a web address with no path, such as https://cnt.example.org")
	}
	return nil
}

// Notification is how a helper reports that it is ready.
func Notification() string { return keyNotification.Get() }

// HistoryLimit is the most finished runs that history keeps. 0 keeps all.
func HistoryLimit() int { return keyHistoryLimit.Get() }
