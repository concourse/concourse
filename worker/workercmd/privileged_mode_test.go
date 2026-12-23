//go:build linux

package workercmd_test

import (
	"os"
	"path/filepath"
	"testing"

	bespec "github.com/concourse/concourse/v8/worker/runtime/spec"
	"github.com/concourse/concourse/v8/worker/workercmd"
)

func TestCheckPrivilegedModeDevices_RootlessWithoutTunDevice(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "tun")

	err := workercmd.CheckPrivilegedModeDevices(bespec.RootlessPrivilegedMode, missing)
	if err == nil {
		t.Fatal("expected an error when the tun device is missing in rootless mode")
	}
}

func TestCheckPrivilegedModeDevices_RootlessWithRegularFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tun")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}

	err := workercmd.CheckPrivilegedModeDevices(bespec.RootlessPrivilegedMode, file)
	if err == nil {
		t.Fatal("expected an error when the tun path is not a character device")
	}
}

func TestCheckPrivilegedModeDevices_OtherModesIgnoreTunDevice(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "tun")

	for _, mode := range []bespec.PrivilegedMode{
		bespec.FullPrivilegedMode,
		bespec.FUSEOnlyPrivilegedMode,
		bespec.IgnorePrivilegedMode,
	} {
		if err := workercmd.CheckPrivilegedModeDevices(mode, missing); err != nil {
			t.Errorf("mode %v: expected no error, got %v", mode, err)
		}
	}
}
