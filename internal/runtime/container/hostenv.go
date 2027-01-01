package container

import (
	"os"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
)

// hostEnvUnset names host variables removed before launch.
//   - Each names a host install or path.
//   - It breaks a tool, or changes where packages are downloaded, installed or found.
//   - A user can still set any of them with --env.
var hostEnvUnset = []string{
	// TLS certificate files
	"CURL_CA_BUNDLE", "SSL_CERT_FILE", "SSL_CERT_DIR", "REQUESTS_CA_BUNDLE",
	"GIT_SSL_CAINFO", "PIP_CERT", "NODE_EXTRA_CA_CERTS", "AWS_CA_BUNDLE",

	// R
	"R_HOME", "R_LIBS", "R_LIBS_SITE",

	// Python
	"PYTHONPATH", "PYTHONHOME",

	// Perl
	"PERL5LIB", "PERL_LOCAL_LIB_ROOT", "PERL_MB_OPT", "PERL_MM_OPT",

	// Java
	"JAVA_HOME",

	// Ruby
	"GEM_HOME", "GEM_PATH",

	// Node
	"NODE_PATH", "NPM_CONFIG_PREFIX",

	// Go
	"GOROOT",

	// Compile and link paths
	"CPATH", "C_INCLUDE_PATH", "CPLUS_INCLUDE_PATH",
	"LIBRARY_PATH", "PKG_CONFIG_PATH", "CMAKE_PREFIX_PATH",

	// Conda
	"CONDA_PREFIX", "CONDA_DEFAULT_ENV", "CONDARC", "MAMBARC", "MAMBA_ROOT_PREFIX",
	"CONDA_PKGS_DIRS", "CONDA_ENVS_PATH", "CONDA_ENVS_DIRS",

	// Dynamic loader
	"LD_PRELOAD",
}

// homeFolderEnv names host variables that only move a package folder out of the home directory.
var homeFolderEnv = []string{
	"R_LIBS_USER", "PYTHONUSERBASE", "JULIA_DEPOT_PATH",
	"GOPATH", "GOBIN",
	"CARGO_HOME", "CARGO_INSTALL_ROOT", "RUSTUP_HOME",
}

// homeFolderEnvUnset returns those of homeFolderEnv removed before a launch.
//   - All are, for an isolated launch or with an environment mounted, where packages belong in the environment.
//   - Otherwise only one that names a folder of an environment is, which a container around this one passes on.
func homeFolderEnvUnset(envMounted, isolated bool) []string {
	if envMounted || isolated {
		return homeFolderEnv
	}
	var unset []string
	for _, name := range homeFolderEnv {
		if strings.HasPrefix(os.Getenv(name), "/cnt_") {
			unset = append(unset, name)
		}
	}
	return unset
}

// isolatedEnvUnset names more host variables, removed before an isolated launch only.
//   - Each is a pip option that names a host path or changes where packages are installed.
//   - The address of a package index stays. A site without internet needs its own.
var isolatedEnvUnset = []string{
	"PIP_CONFIG_FILE", "PIP_FIND_LINKS", "PIP_NO_INDEX", "PIP_CACHE_DIR", "PIP_LOG", "PIP_REPORT", "PIP_PYTHON",
	"PIP_REQUIREMENT", "PIP_CONSTRAINT", "PIP_BUILD_CONSTRAINT", "PIP_EDITABLE",
	"PIP_TARGET", "PIP_PREFIX", "PIP_ROOT", "PIP_USER", "PIP_SRC", "PIP_DRY_RUN",
}

// noEvalEnv names the host variables that act as --no-eval or --compat, with which PATH is not evaluated and no command is found.
var noEvalEnv = []string{
	"APPTAINER_NO_EVAL", "APPTAINER_COMPAT", "SINGULARITY_NO_EVAL", "SINGULARITY_COMPAT",
}

// keptEnv names the host variables a condatainer inside reads, besides its own CNT_ ones, those of the job and those of the temp directories.
var keptEnv = []string{
	"USER", "SCRATCH", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME",
	"CUDA_VISIBLE_DEVICES", "OMP_NUM_THREADS",
}

// KeptHostEnv returns the entries of environ that a launch sets itself, so they reach the container when a flag clears its environment.
//   - They are what a condatainer inside reads: the CNT_ variables, those of the job, those that name a temp directory, and keptEnv.
//   - One is left out when --no-env among flags names it, or when the user sets it through APPTAINERENV_.
//   - Apptainer evaluates a value, so what a shell expands in double quotes is escaped.
func KeptHostEnv(environ, flags []string) []string {
	var dropped []string
	for _, flag := range flags {
		if names, ok := strings.CutPrefix(flag, "--no-env="); ok {
			dropped = append(dropped, strings.Split(names, ",")...)
		}
	}
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		for _, prefix := range []string{"APPTAINERENV_", "SINGULARITYENV_"} {
			if name, ok := strings.CutPrefix(name, prefix); ok {
				dropped = append(dropped, name)
			}
		}
	}
	escape := strings.NewReplacer(`\`, `\\`, "$", `\$`, "`", "\\`")
	var kept []string
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		if slices.Contains(dropped, name) {
			continue
		}
		if strings.HasPrefix(name, "CNT_") || jobenv.Owner(name) != "" || slices.Contains(tmpDirVars(), name) || slices.Contains(keptEnv, name) {
			kept = append(kept, name+"="+escape.Replace(value))
		}
	}
	return kept
}

// credentialEnvSuffixes, credentialEnvPrefixes and credentialEnvNames say which host variables hold a secret.
//   - A name is compared in upper case.
//   - The list is best effort. A secret under another name passes.
var (
	credentialEnvSuffixes = []string{"_TOKEN", "_SECRET", "_PASSWORD", "_API_KEY"}
	credentialEnvPrefixes = []string{"AWS_"}
	credentialEnvNames    = []string{"SSH_AUTH_SOCK"}
)

// CredentialEnv returns the names in environ, as KEY=VALUE entries, that hold a credential.
func CredentialEnv(environ []string) []string {
	var names []string
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		if isCredentialEnv(strings.ToUpper(name)) {
			names = append(names, name)
		}
	}
	return names
}

func isCredentialEnv(upper string) bool {
	return slices.Contains(credentialEnvNames, upper) ||
		slices.ContainsFunc(credentialEnvSuffixes, func(s string) bool { return strings.HasSuffix(upper, s) }) ||
		slices.ContainsFunc(credentialEnvPrefixes, func(p string) bool { return strings.HasPrefix(upper, p) })
}
