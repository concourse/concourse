package transport

import (
	"net/http"
	"net/url"
	"sync"

	"github.com/concourse/concourse/v8/atc/db"
)

// GardenEndpoint keeps the address and protocol from one worker registration
// together across regular requests and hijacked process streams.
type GardenEndpoint struct {
	workerName string
	db         TransportDB
	mu         sync.Mutex
	cached     *url.URL
}

func NewGardenEndpoint(worker db.Worker, workerDB TransportDB) *GardenEndpoint {
	return &GardenEndpoint{workerName: worker.Name(), db: workerDB, cached: gardenURL(worker)}
}

func gardenURL(worker db.Worker) *url.URL {
	host := worker.GardenAddr()
	if host == nil {
		return nil
	}
	scheme := "http"
	if worker.GardenMTLSSupported() {
		scheme = "https"
	}
	return &url.URL{Host: *host, Scheme: scheme}
}

func (e *GardenEndpoint) resolve() (*url.URL, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cached != nil {
		return e.cached, nil
	}

	worker, found, err := e.db.GetWorker(e.workerName)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, WorkerMissingError{WorkerName: e.workerName}
	}
	e.cached = gardenURL(worker)
	if e.cached == nil {
		return nil, WorkerUnreachableError{WorkerName: e.workerName, WorkerState: string(worker.State())}
	}
	return e.cached, nil
}

func (e *GardenEndpoint) invalidate(failed *url.URL) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cached == failed {
		e.cached = nil
	}
}

func gardenRequest(req *http.Request, endpoint *url.URL) *http.Request {
	updated := req.Clone(req.Context())
	updated.URL.Host = endpoint.Host
	updated.URL.Scheme = endpoint.Scheme
	updated.Host = endpoint.Host
	return updated
}
