package proxy

import (
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// proxyVariables are the variables that name a proxy for a client. One of them set is the user's choice of proxy.
var proxyVariables = []string{
	"http_proxy", "HTTP_PROXY", "https_proxy", "HTTPS_PROXY", "all_proxy", "ALL_PROXY",
}

// ApplyJobEnv puts the job's proxy into this process's environment, so every client the process makes and every program it starts uses it.
//   - It does nothing outside a scheduler job, with no active proxy, or when the user set a proxy variable.
//   - A variable already set, such as no_proxy, is never replaced.
//   - It runs before any client is made, since net/http reads the environment once.
func ApplyJobEnv() {
	for _, name := range proxyVariables {
		if os.Getenv(name) != "" {
			return
		}
	}
	url, ok := GetJobProxy()
	if !ok {
		return
	}
	for _, kv := range ProxyEnvList(url) {
		if name, value, ok := strings.Cut(kv, "="); ok && os.Getenv(name) == "" {
			os.Setenv(name, value) //nolint:errcheck — a name from ProxyEnvList is valid
		}
	}
}

// tokenForm is the form of a token that newToken makes.
var tokenForm = regexp.MustCompile(`^[0-9a-f]{32}$`)

// JobLogin returns the port and token of the per-job proxy that http_proxy names, whether or not it still runs.
//   - A shared proxy, and any proxy that is not CondaTainer's, is not one.
func JobLogin() (port int, token string, ok bool) {
	u, err := url.Parse(os.Getenv("http_proxy"))
	if err != nil || u.User.Username() != loginUser || u.Hostname() != "127.0.0.1" {
		return 0, "", false
	}
	token, _ = u.User.Password()
	port, err = strconv.Atoi(u.Port())
	if err != nil || port < 1 || !tokenForm.MatchString(token) {
		return 0, "", false
	}
	return port, token, true
}
