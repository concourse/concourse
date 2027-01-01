package present

import (
	"github.com/concourse/concourse/v8/atc"
	"github.com/concourse/concourse/v8/atc/db"
)

func Worker(workerInfo db.Worker) atc.Worker {
	gardenAddr := ""
	if workerInfo.GardenAddr() != nil {
		gardenAddr = *workerInfo.GardenAddr()
	}
	baggageclaimURL := ""
	if workerInfo.BaggageclaimURL() != nil {
		baggageclaimURL = *workerInfo.BaggageclaimURL()
	}
	version := ""
	if workerInfo.Version() != nil {
		version = *workerInfo.Version()
	}
	activeTasks, err := workerInfo.ActiveTasks()
	if err != nil {
		activeTasks = 0
	}

	atcWorker := atc.Worker{
		GardenAddr:          gardenAddr,
		GardenMTLSSupported: workerInfo.GardenMTLSSupported(),
		BaggageclaimURL:     baggageclaimURL,
		HTTPProxyURL:        workerInfo.HTTPProxyURL(),
		HTTPSProxyURL:       workerInfo.HTTPSProxyURL(),
		NoProxy:             workerInfo.NoProxy(),
		ActiveContainers:    workerInfo.ActiveContainers(),
		ActiveVolumes:       workerInfo.ActiveVolumes(),
		ActiveTasks:         activeTasks,
		ResourceTypes:       workerInfo.ResourceTypes(),
		Platform:            workerInfo.Platform(),
		Tags:                workerInfo.Tags(),
		Name:                workerInfo.Name(),
		Team:                workerInfo.TeamName(),
		State:               string(workerInfo.State()),
		Version:             version,
		Ephemeral:           workerInfo.Ephemeral(),
		P2PStreamingGroup:   workerInfo.P2PStreamingGroup(),
	}

	if !workerInfo.StartTime().IsZero() {
		atcWorker.StartTime = workerInfo.StartTime().Unix()
	}

	return atcWorker
}
