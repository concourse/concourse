//go:build !linux

package workercmd

import (
	"os"
	"path/filepath"
	"runtime"
	"time"

	"code.cloudfoundry.org/lager/v3"
	"github.com/concourse/concourse/v8"
	"github.com/concourse/concourse/v8/atc"
	"github.com/concourse/concourse/v8/flag"
	"github.com/concourse/concourse/v8/mtls"
	"github.com/jessevdk/go-flags"
	"github.com/tedsuo/ifrit"
)

type RuntimeConfiguration struct {
}

type GuardianRuntime struct {
	RequestTimeout time.Duration `long:"request-timeout" default:"5m" description:"How long to wait for requests to the Garden server to complete. 0 means no timeout."`
}

type ContainerdRuntime struct {
}

type Certs struct{}

func (cmd WorkerCommand) LessenRequirements(prefix string, command *flags.Command) {
	// created in the work-dir
	command.FindOptionByLongName(prefix + "baggageclaim-volumes").Required = false
}

func (cmd *WorkerCommand) gardenServerRunner(logger lager.Logger, certStore *mtls.CertStore) (ifrit.Runner, error) {
	runner, err := cmd.houdiniRunner(logger, certStore)
	if err != nil {
		return nil, err
	}

	return runner, nil
}

func (cmd *WorkerCommand) baggageclaimRunner(logger lager.Logger, certStore *mtls.CertStore) (ifrit.Runner, error) {
	volumesDir := filepath.Join(cmd.WorkDir.Path(), "volumes")

	err := os.MkdirAll(volumesDir, 0755)
	if err != nil {
		return nil, err
	}

	cmd.Baggageclaim.VolumesDir = flag.Dir(volumesDir)

	cmd.Baggageclaim.OverlaysDir = filepath.Join(cmd.WorkDir.Path(), "overlays")

	cmd.Baggageclaim.CertStore = certStore

	return cmd.Baggageclaim.Runner(logger, nil)
}

func (cmd *WorkerCommand) worker(_ lager.Logger) (atc.Worker, error) {
	worker := cmd.Worker.Worker()
	worker.Platform = runtime.GOOS
	worker.Version = concourse.WorkerVersion
	var err error

	worker.Name, err = cmd.workerName()
	if err != nil {
		return atc.Worker{}, err
	}

	return worker, nil
}

func (cmd *WorkerCommand) usesGuardian() bool { return false }
