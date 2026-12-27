package cmd

import (
	"fmt"

	"github.com/condatainer/condatainer/internal/registry"
	"github.com/spf13/cobra"
)

func newRegistryRemoveCommand(opts *registryOptions) *cobra.Command {
	remove := &cobra.Command{
		Use:   "remove [flags] <name|name@identity>",
		Short: "Remove published overlays from a source's registry",
		Long: `Remove published overlays from a source's registry.

What to remove:
- name@identity removes one build, on every architecture.
- A name alone removes all its builds.

What happens:
- It lists what it removes and asks first.
- If the name installed the removed build, it moves to the newest one left.
- A project that pins a removed build can no longer download it.`,
		Example: `  condatainer registry remove star/2.7.11b@9f2c1ab --source lab
  condatainer registry remove star/2.7.11b --source lab --arch arm64`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			target, err := parseRemoveTarget(args[0], opts.arch)
			if err != nil {
				return err
			}
			return runRemoval(cmd, opts, func(ep registryEndpoint, base, repo string, b registry.Backend) (registry.RemovePlan, error) {
				return registry.PlanRemove(ep.ctx, base, repo, b, target)
			})
		},
	}
	addSourceOnlyFlag(remove, opts)
	jsonFlag(remove.Flags(), &registryRemoveJSON)
	choiceFlag(remove, &opts.arch, "arch", "", registry.Archs, "Only this machine architecture", "")
	return remove
}

// parseRemoveTarget reads "name" or "name@identity".
func parseRemoveTarget(spec, arch string) (registry.RemoveTarget, error) {
	addr, err := parseRegistryAddress(spec, arch)
	if err != nil {
		return registry.RemoveTarget{}, err
	}
	if addr.Equiv != "" {
		return registry.RemoveTarget{}, fmt.Errorf("%q is not a build; give a name or name@identity", spec)
	}
	return registry.RemoveTarget{Name: addr.Name, Identity: addr.Identity, Scheme: addr.Scheme, Arch: arch}, nil
}
