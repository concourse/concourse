//go:build linux

package workercmd

import (
	"fmt"
	"os"

	bespec "github.com/concourse/concourse/v8/worker/runtime/spec"
)

const tunDevicePath = "/dev/net/tun"

// CheckPrivilegedModeDevices fails fast when rootless mode lacks the tun device.
func CheckPrivilegedModeDevices(mode bespec.PrivilegedMode, tunPath string) error {
	if mode != bespec.RootlessPrivilegedMode {
		return nil
	}

	info, err := os.Stat(tunPath)
	if err != nil {
		return fmt.Errorf("rootless privileged mode requires %s on the worker: %w", tunPath, err)
	}

	if info.Mode()&os.ModeCharDevice == 0 {
		return fmt.Errorf("rootless privileged mode requires %s on the worker to be a character device", tunPath)
	}

	return nil
}
