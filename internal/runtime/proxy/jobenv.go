package proxy

import (
	"os"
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
