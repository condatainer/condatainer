package container

import (
	"errors"
	"slices"
	"testing"
)

func TestCredentialEnvMatchesSecretNames(t *testing.T) {
	environ := []string{
		"GITHUB_TOKEN=a", "github_token=b", "MY_SECRET=c", "DB_PASSWORD=d", "OPENAI_API_KEY=e",
		"AWS_ACCESS_KEY_ID=f", "SSH_AUTH_SOCK=/run/agent",
		"LANG=C.UTF-8", "PATH=/usr/bin", "http_proxy=http://u:p@proxy:3128", "TOKENIZER=x", "SSH_CONNECTION=1",
	}
	want := []string{"GITHUB_TOKEN", "github_token", "MY_SECRET", "DB_PASSWORD", "OPENAI_API_KEY", "AWS_ACCESS_KEY_ID", "SSH_AUTH_SOCK"}
	if got := CredentialEnv(environ); !slices.Equal(got, want) {
		t.Errorf("CredentialEnv = %v, want %v", got, want)
	}
}

func TestSetupIsolatedBindsOnlyWhatIsGiven(t *testing.T) {
	t.Setenv("CNT_TEST_TOKEN", "x")
	t.Chdir(t.TempDir())
	work := t.TempDir()
	bind := t.TempDir() + ":/data:ro"

	res, err := Setup(SetupConfig{Isolated: true, Workdir: work, BindPaths: []string{bind}, ApptainerFlags: []string{"--writable-tmpfs"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.BindPaths, []string{bind}) {
		t.Errorf("BindPaths = %v, want only %v", res.BindPaths, bind)
	}
	for _, flag := range []string{"--contain", "--workdir", work, "--writable-tmpfs"} {
		if !slices.Contains(res.ApptainerFlags, flag) {
			t.Errorf("ApptainerFlags = %v, want %s", res.ApptainerFlags, flag)
		}
	}
	if !slices.Contains(res.UnsetEnv, "CNT_TEST_TOKEN") {
		t.Errorf("UnsetEnv = %v, want the credential variable", res.UnsetEnv)
	}
	if !slices.Contains(res.UnsetEnv, "PYTHONPATH") {
		t.Errorf("UnsetEnv = %v, want the host install variables kept", res.UnsetEnv)
	}
}

func TestSetupSharedLaunchKeepsCredentialVariables(t *testing.T) {
	t.Setenv("CNT_TEST_TOKEN", "x")
	res, err := Setup(SetupConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(res.UnsetEnv, "APPTAINER_NO_EVAL") || !slices.Contains(res.UnsetEnv, "SINGULARITY_COMPAT") {
		t.Errorf("UnsetEnv = %v, want the variables that turn evaluation off", res.UnsetEnv)
	}
	if slices.Contains(res.UnsetEnv, "CNT_TEST_TOKEN") || slices.Contains(res.ApptainerFlags, "--contain") {
		t.Errorf("a launch that is not isolated changed: unset %v, flags %v", res.UnsetEnv, res.ApptainerFlags)
	}
}

func TestSetupIsolatedNeedsAWorkdir(t *testing.T) {
	if _, err := Setup(SetupConfig{Isolated: true}); !errors.Is(err, ErrNoWorkdir) {
		t.Errorf("err = %v, want ErrNoWorkdir", err)
	}
}
