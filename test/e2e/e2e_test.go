//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"testing"
	"time"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// A VM written by hand boots the chalkos-k8s KVM image from its containerDisk in maintenance
// mode; the controller installs the Machine written by hand at the VM's address, and the node
// runs.
func TestHandMadeMachine(t *testing.T) {
	apply(t, "testdata/handmade-vm.yaml", nil)
	var ip string
	waitFor(t, 20*time.Minute, "cp1's launcher", func(ctx context.Context) (err error) {
		ip, err = launcherIP(ctx, "cp1")
		return err
	})
	t.Logf("cp1's launcher has the address %s", ip)
	apply(t, "testdata/handmade-cluster.yaml", map[string]string{"@CP_IP@": ip})
	waitFor(t, 30*time.Minute, "cp1 running", func(ctx context.Context) error {
		phase, err := machinePhase(ctx, "cp1")
		if err != nil {
			return err
		}
		if phase != v1.MachineRunning {
			return fmt.Errorf("phase %s", phase)
		}
		return nil
	})
}
