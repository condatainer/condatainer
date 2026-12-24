package archive

import "testing"

func TestReadName(t *testing.T) {
	for file, want := range map[string]Name{
		"code-server-4.151.0-linux-amd64.tar.gz":          {App: "code-server", Version: "4.151.0", Arch: "amd64", Linux: true},
		"ripgrep-14.1.0-x86_64-unknown-linux-musl.tar.gz": {App: "ripgrep", Version: "14.1.0", Arch: "amd64", Linux: true, Musl: true},
		"nvim-linux-x86_64.tar.gz":                        {App: "nvim", Arch: "amd64", Linux: true},
		"nvim-linux-arm64.tar.gz":                         {App: "nvim", Arch: "arm64", Linux: true},
		"uv-aarch64-unknown-linux-gnu.tar.gz":             {App: "uv", Arch: "arm64", Linux: true},
		"jq-linux-amd64":                                  {App: "jq", Arch: "amd64", Linux: true},
		"rpvg-v1.0_linux.tar.gz":                          {App: "rpvg", Version: "1.0", Linux: true},
		"gh_2.50.0-rc.1_linux_amd64.tar.gz":               {App: "gh", Version: "2.50.0-rc.1", Arch: "amd64", Linux: true},
		"App-1.2_Linux_x86-64.tgz":                        {App: "App", Version: "1.2", Arch: "amd64", Linux: true},
		"app-linux64.tar.gz":                              {App: "app", Arch: "amd64", WeakArch: true, Linux: true},
		"app-linux64-arm64.tar.gz":                        {App: "app", Arch: "arm64", Linux: true},
		"app-1.2.3-linux-armv7l.tar.gz":                   {App: "app", Version: "1.2.3", OtherCPU: "armv7l", Linux: true},
		"app-linux-arm.tar.gz":                            {App: "app", OtherCPU: "arm", Linux: true},
		"app-linux-i686.tar.gz":                           {App: "app", OtherCPU: "i686", Linux: true},
		"ripgrep-14.1.0-aarch64-apple-darwin.tar.gz":      {App: "ripgrep", Version: "14.1.0", Arch: "arm64", OtherSystem: "darwin"},
		"app-1.2.3-aarch64-linux-android.tar.gz":          {App: "app", Version: "1.2.3", Arch: "arm64", OtherSystem: "android", Linux: true},
		"app-1.2.3-win32-x64.zip":                         {App: "app", Version: "1.2.3", Arch: "amd64", OtherSystem: "win32"},
		"app-1.2.3-wasm32.tar.gz":                         {App: "app", Version: "1.2.3", OtherSystem: "wasm32"},
		"win-tool-1.2.3-linux-x64.tar.gz":                 {App: "win-tool", Version: "1.2.3", Arch: "amd64", Linux: true},
		"darwinia-1.2.3.tar.xz":                           {App: "darwinia", Version: "1.2.3"},
		"agent-cli-package.tar.gz":                        {App: "agent-cli-package"},
	} {
		if got := ReadName(file); got != want {
			t.Errorf("ReadName(%q)\n got %+v\nwant %+v", file, got, want)
		}
	}
}

func TestVersionOf(t *testing.T) {
	for text, want := range map[string]string{
		"v4.151.0": "4.151.0", "jq-1.8.2": "1.8.2", "rust-v0.180.0": "0.180.0", "2.7.11b": "2.7.11b", "nightly": "", "b1234": "",
	} {
		if got := VersionOf(text); got != want {
			t.Errorf("VersionOf(%q) = %q, want %q", text, got, want)
		}
	}
}
