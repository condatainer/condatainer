package cmd

import (
	"cmp"
	"fmt"
	"net"
	"os"

	"github.com/spf13/cobra"
)

// helperJobCmd groups the commands a helper job calls. It stays out of the top-level help.
var helperJobCmd = &cobra.Command{
	Use:    "_helper",
	Hidden: true,
	Short:  "Commands a helper script calls while it runs",
	Long: `Commands a helper script calls while it runs.

- An app that can listen on a socket: start it with ` + "`gate`" + `.
- Any other app: start it with ` + "`&`" + `, call ` + "`ready`" + `, then ` + "`wait`" + ` for it.
- A flag they do not know is ignored, so check the spelling.`,
}

func init() {
	// A helper job script written by one build can run against a newer binary, so these
	// commands ignore flags they do not know.
	for _, c := range []*cobra.Command{serverReadyCmd, helperGateCmd, serverMessageCmd, serverDoneCmd, serverStartedCmd, pickPortCmd, helperHoldCmd, helperStateDirCmd, helperConfigSetCmd, helperEnvAddCmd} {
		c.FParseErrWhitelist.UnknownFlags = true
		helperJobCmd.AddCommand(c)
	}
	rootCmd.AddCommand(helperJobCmd)
}

// linkPath returns what to add to the link: the --url-path value, else $CNT_HELPER_URL_PATH.
func linkPath(flag string) string {
	return cmp.Or(flag, os.Getenv("CNT_HELPER_URL_PATH"))
}

func pickFreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("finding free port: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port, nil
}
