package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"code.cloudfoundry.org/lager/v3"
	"code.cloudfoundry.org/lager/v3/lagerctx"
	"github.com/google/uuid"
	"github.com/tedsuo/rata"

	"github.com/concourse/concourse/v8/tracing"
	"github.com/concourse/concourse/v8/worker/baggageclaim"
	"github.com/concourse/concourse/v8/worker/baggageclaim/volume"
)

const httpUnprocessableEntity = 422

var ErrListVolumesFailed = errors.New("failed to list volumes")
var ErrGetVolumeFailed = errors.New("failed to get volume")
var ErrCreateVolumeFailed = errors.New("failed to create volume")
var ErrDestroyVolumeFailed = errors.New("failed to destroy volume")
var ErrSetPropertyFailed = errors.New("failed to set property on volume")
var ErrGetPrivilegedFailed = errors.New("failed to get privileged status of volume")
var ErrSetPrivilegedFailed = errors.New("failed to change privileged status of volume")
var ErrStreamInFailed = errors.New("failed to stream in to volume")
var ErrStreamOutFailed = errors.New("failed to stream out from volume")
var ErrStreamOutNotFound = errors.New("no such file or directory")
var ErrStreamOutPathEscape = errors.New("given path escapes the volume")
var ErrStreamP2pOutFailed = errors.New("failed to stream p2p out from volume")
var ErrGetP2pUrlFailed = errors.New("failed to get p2p url, network interface list is empty")
var ErrGetListSysNetworkInterface = errors.New("failed to get a list of the system's network interface")
var ErrGetNetworkInterfaceAddr = errors.New("failed to get network interface addr for given interface")
var ErrInvalidStreamInURL = errors.New("invalid stream in URL")

type VolumeServer struct {
	strategizer    volume.Strategizer
	volumeRepo     volume.Repository
	volumePromises volume.PromiseList

	p2pInterfacePattern *regexp.Regexp
	p2pInterfaceFamily  int
	p2pStreamPort       uint16

	logger lager.Logger
}

func NewVolumeServer(
	logger lager.Logger,
	strategizer volume.Strategizer,
	volumeRepo volume.Repository,
	p2pInterfacePattern *regexp.Regexp,
	p2pInterfaceFamily int,
	p2pStreamPort uint16,
) *VolumeServer {
	return &VolumeServer{
		strategizer:         strategizer,
		volumeRepo:          volumeRepo,
		volumePromises:      volume.NewPromiseList(),
		p2pInterfacePattern: p2pInterfacePattern,
		p2pInterfaceFamily:  p2pInterfaceFamily,
		p2pStreamPort:       p2pStreamPort,
		logger:              logger,
	}
}

func (vs *VolumeServer) CreateVolume(w http.ResponseWriter, req *http.Request) {
	hLog := vs.logger.Session("create-volume")

	hLog.Debug("start")
	defer hLog.Debug("done")

	ctx := lagerctx.NewContext(req.Context(), hLog)

	request, handle, strategy, hLog, err := vs.prepareCreate(w, req, hLog)
	if err != nil {
		return
	}

	createdVolume, err := vs.doCreate(ctx, w, request, handle, strategy, hLog, vs)
	if err != nil {
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)

	if err := json.NewEncoder(w).Encode(createdVolume); err != nil {
		hLog.Error("failed-to-encode", err, lager.Data{
			"volume-path": createdVolume.Path,
		})
	}
}

func (vs *VolumeServer) CreateVolumeAsync(w http.ResponseWriter, req *http.Request) {
	hLog := vs.logger.Session("create-volume-async")

	hLog.Debug("start")
	defer hLog.Debug("done")

	request, handle, strategy, hLog, err := vs.prepareCreate(w, req, hLog)
	if err != nil {
		return
	}

	// The volume is created after the response is sent, so the span and the
	// context must outlive the request.
	ctx, span := tracing.StartSpan(context.WithoutCancel(req.Context()), "server.CreateVolumeAsync", tracing.Attrs{
		"volume":   handle,
		"strategy": strategy.String(),
	})

	handlers := &createVolumeHandlerAsync{
		promise: volume.NewPromise(),
		server:  vs,
	}

	err = vs.volumePromises.AddPromise(handle, handlers.promise)
	if err != nil {
		hLog.Error("failed-to-add-promise", err)
		RespondWithError(w, err, http.StatusInternalServerError)
		tracing.End(span, err)
		return
	}

	go func() {
		_, err := vs.doCreate(ctx, w, request, handle, strategy, hLog, handlers)
		tracing.End(span, err)
	}()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)

	future := baggageclaim.VolumeFutureResponse{
		Handle: handle,
	}

	if err := json.NewEncoder(w).Encode(future); err != nil {
		hLog.Error("failed-to-encode", err, lager.Data{
			"future": future.Handle,
		})
	}
}

func (vs *VolumeServer) CreateVolumeAsyncCancel(w http.ResponseWriter, req *http.Request) {
	handle := rata.Param(req, "handle")

	hLog := vs.logger.Session("create-volume-async-cancel", lager.Data{
		"handle": handle,
	})

	hLog.Debug("start")
	defer hLog.Debug("done")

	if _, err := uuid.Parse(handle); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		hLog.Error("invalid-handle", err)
		return
	}

	promise := vs.volumePromises.GetPromise(handle)
	if promise == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	if promise.IsPending() {
		err := promise.Reject(volume.ErrPromiseCanceled)
		if err != nil {
			hLog.Error("failed-to-reject-promise", err)
			RespondWithError(w, err, http.StatusInternalServerError)
			return
		}
	}

	vs.volumePromises.RemovePromise(handle)

	w.WriteHeader(http.StatusNoContent)
}

func (vs *VolumeServer) CreateVolumeAsyncCheck(w http.ResponseWriter, req *http.Request) {
	handle := rata.Param(req, "handle")

	hLog := vs.logger.Session("create-volume-async-check", lager.Data{
		"handle": handle,
	})

	hLog.Debug("start")
	defer hLog.Debug("done")

	if _, err := uuid.Parse(handle); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		hLog.Error("invalid-handle", err)
		return
	}

	promise := vs.volumePromises.GetPromise(handle)
	if promise == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	if promise.IsPending() {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	createdVolume, err, errPromise := promise.GetValue()
	if errPromise != nil {
		hLog.Error("failed-to-get-value-from-promise", errPromise)
		RespondWithError(w, errPromise, http.StatusInternalServerError)
		return
	}

	if err != nil {
		vs.creationFailed(w, err)
		return
	}

	hLog = hLog.WithData(lager.Data{
		"volume": createdVolume.Handle,
	})

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)

	if err := json.NewEncoder(w).Encode(createdVolume); err != nil {
		hLog.Error("failed-to-encode", err, lager.Data{
			"volume-path": createdVolume.Path,
		})
	}
}

func (vs *VolumeServer) DestroyVolume(w http.ResponseWriter, req *http.Request) {
	handle := rata.Param(req, "handle")

	hLog := vs.logger.Session("destroy", lager.Data{
		"volume": handle,
	})

	hLog.Debug("start")
	defer hLog.Debug("done")

	if _, err := uuid.Parse(handle); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		hLog.Error("invalid-handle", err)
		return
	}

	ctx := lagerctx.NewContext(req.Context(), hLog)

	err := vs.volumeRepo.DestroyVolume(ctx, handle)
	if err != nil {
		if err == volume.ErrVolumeDoesNotExist {
			hLog.Info("volume-does-not-exist")
			RespondWithError(w, ErrDestroyVolumeFailed, http.StatusNotFound)
		} else {
			hLog.Error("failed-to-destroy", err)
			RespondWithError(w, ErrDestroyVolumeFailed, http.StatusInternalServerError)
		}

		return
	}

	hLog.Info("destroyed")

	w.WriteHeader(http.StatusNoContent)
}

func (vs *VolumeServer) DestroyVolumes(w http.ResponseWriter, req *http.Request) {
	hLog := vs.logger.Session("destroy-volumes")

	hLog.Debug("start")
	defer hLog.Debug("done")

	w.Header().Set("Content-Type", "application/json")
	var volumes []string
	err := json.NewDecoder(req.Body).Decode(&volumes)

	if err != nil {
		hLog.Error("failed-to-destroy-volumes", err)
		RespondWithError(w, ErrDestroyVolumeFailed, http.StatusBadRequest)
		return
	}

	var handleWg sync.WaitGroup
	var errChan = make(chan error, len(volumes))

	for _, handle := range volumes {
		volumeLog := hLog.Session("destroy", lager.Data{"handle": handle})

		ctx := lagerctx.NewContext(req.Context(), volumeLog)

		handleWg.Add(1)
		go func(handle string) {
			defer handleWg.Done()

			if _, err := uuid.Parse(handle); err != nil {
				volumeLog.Error("invalid-handle", err)
				errChan <- fmt.Errorf("invalid handle: %w", err)
			}

			err := vs.volumeRepo.DestroyVolume(ctx, handle)
			if err != nil {
				if err == volume.ErrVolumeDoesNotExist {
					volumeLog.Info("volume-does-not-exist")
				} else {
					volumeLog.Error("failed-to-destroy-volume", err)
					errChan <- err
				}
			}
		}(handle)
	}

	hLog.Debug("waiting-for-volumes-to-be-destroyed")

	handleWg.Wait()
	close(errChan)

	if len(errChan) > 0 {
		RespondWithError(w, ErrDestroyVolumeFailed, http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (vs *VolumeServer) CleanupOrphanedVolumes(w http.ResponseWriter, req *http.Request) {
	hLog := vs.logger.Session("cleanup-orphaned-volumes")

	hLog.Debug("start")
	defer hLog.Debug("done")

	ctx := lagerctx.NewContext(req.Context(), hLog)

	err := vs.volumeRepo.CleanupOrphanedVolumes(ctx)
	if err != nil {
		hLog.Error("failed-to-cleanup-orphaned-volumes", err)
		RespondWithError(w, err, http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (vs *VolumeServer) ListVolumes(w http.ResponseWriter, req *http.Request) {
	hLog := vs.logger.Session("list-volumes")

	hLog.Debug("start")
	defer hLog.Debug("done")

	ctx := lagerctx.NewContext(req.Context(), hLog)

	w.Header().Set("Content-Type", "application/json")

	properties, err := ConvertQueryToProperties(req.URL.Query())
	if err != nil {
		RespondWithError(w, err, httpUnprocessableEntity)
		return
	}

	volumes, err := vs.volumeRepo.ListVolumes(ctx, properties)
	if err != nil {
		hLog.Error("failed-to-list-volumes", err)
		RespondWithError(w, ErrListVolumesFailed, http.StatusInternalServerError)
		return
	}

	if err := json.NewEncoder(w).Encode(volumes); err != nil {
		hLog.Error("failed-to-encode", err)
	}
}

func (vs *VolumeServer) GetVolume(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	handle := rata.Param(req, "handle")

	hLog := vs.logger.Session("get-volume", lager.Data{
		"volume": handle,
	})

	hLog.Debug("start")
	defer hLog.Debug("done")

	if _, err := uuid.Parse(handle); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		hLog.Error("invalid-handle", err)
		return
	}

	ctx := lagerctx.NewContext(req.Context(), hLog)

	vol, found, err := vs.volumeRepo.GetVolume(ctx, handle)
	if err != nil {
		hLog.Error("failed-to-get-volume", err)
		RespondWithError(w, ErrGetVolumeFailed, http.StatusInternalServerError)
		return
	}

	if !found {
		hLog.Info("volume-not-found")
		RespondWithError(w, ErrGetVolumeFailed, http.StatusNotFound)
		return
	}

	if err := json.NewEncoder(w).Encode(vol); err != nil {
		hLog.Error("failed-to-encode", err)
	}
}

func (vs *VolumeServer) SetProperty(w http.ResponseWriter, req *http.Request) {
	handle := rata.Param(req, "handle")
	propertyName := rata.Param(req, "property")

	hLog := vs.logger.Session("set-property", lager.Data{
		"volume":   handle,
		"property": propertyName,
	})

	hLog.Debug("start")
	defer hLog.Debug("done")

	if _, err := uuid.Parse(handle); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		hLog.Error("invalid-handle", err)
		return
	}

	ctx := lagerctx.NewContext(req.Context(), hLog)

	var request baggageclaim.PropertyRequest
	err := json.NewDecoder(req.Body).Decode(&request)
	if err != nil {
		RespondWithError(w, ErrSetPropertyFailed, http.StatusBadRequest)
		return
	}

	propertyValue := request.Value

	hLog.Debug("setting-property")

	err = vs.volumeRepo.SetProperty(ctx, handle, propertyName, propertyValue)
	if err != nil {
		hLog.Error("failed-to-set-property", err)

		if err == volume.ErrVolumeDoesNotExist {
			RespondWithError(w, ErrSetPropertyFailed, http.StatusNotFound)
		} else {
			RespondWithError(w, ErrSetPropertyFailed, http.StatusInternalServerError)
		}

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (vs *VolumeServer) GetPrivileged(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	handle := rata.Param(req, "handle")

	hLog := vs.logger.Session("get-privileged", lager.Data{
		"volume": handle,
	})

	hLog.Debug("start")
	defer hLog.Debug("done")

	if _, err := uuid.Parse(handle); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		hLog.Error("invalid-handle", err)
		return
	}

	ctx := lagerctx.NewContext(req.Context(), hLog)

	privileged, err := vs.volumeRepo.GetPrivileged(ctx, handle)
	if err != nil {
		hLog.Error("failed-to-change-privileged-status", err)

		if err == volume.ErrVolumeDoesNotExist {
			RespondWithError(w, ErrGetPrivilegedFailed, http.StatusNotFound)
		} else {
			RespondWithError(w, ErrGetPrivilegedFailed, http.StatusInternalServerError)
		}

		return
	}

	if err := json.NewEncoder(w).Encode(privileged); err != nil {
		hLog.Error("failed-to-encode", err)
	}
}

func (vs *VolumeServer) SetPrivileged(w http.ResponseWriter, req *http.Request) {
	handle := rata.Param(req, "handle")

	hLog := vs.logger.Session("set-privileged", lager.Data{
		"volume": handle,
	})

	hLog.Debug("start")
	defer hLog.Debug("done")

	if _, err := uuid.Parse(handle); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		hLog.Error("invalid-handle", err)
		return
	}

	ctx := lagerctx.NewContext(req.Context(), hLog)

	var request baggageclaim.PrivilegedRequest
	err := json.NewDecoder(req.Body).Decode(&request)
	if err != nil {
		RespondWithError(w, ErrSetPrivilegedFailed, http.StatusBadRequest)
		return
	}

	privileged := request.Value

	hLog.Debug("setting-privileged", lager.Data{"privileged": privileged})

	err = vs.volumeRepo.SetPrivileged(ctx, handle, privileged)
	if err != nil {
		hLog.Error("failed-to-change-privileged-status", err)

		if err == volume.ErrVolumeDoesNotExist {
			RespondWithError(w, ErrSetPrivilegedFailed, http.StatusNotFound)
		} else {
			RespondWithError(w, ErrSetPrivilegedFailed, http.StatusInternalServerError)
		}

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (vs *VolumeServer) StreamIn(w http.ResponseWriter, req *http.Request) {
	handle := rata.Param(req, "handle")

	hLog := vs.logger.Session("stream-in", lager.Data{
		"volume": handle,
	})

	hLog.Debug("start")
	defer hLog.Debug("done")

	if _, err := uuid.Parse(handle); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		hLog.Error("invalid-handle", err)
		return
	}

	ctx := lagerctx.NewContext(req.Context(), hLog)

	var subPath string
	if queryPath, ok := req.URL.Query()["path"]; ok {
		subPath = queryPath[0]
	}

	// Parsing limit as a float value which allows to use a small limit less than MB in tests.
	var limitInMB float64
	if queryLimit, ok := req.URL.Query()["limit"]; ok {
		var err error
		limitInMB, err = strconv.ParseFloat(queryLimit[0], 64)
		if err != nil || limitInMB < 0 {
			RespondWithError(w, fmt.Errorf("invalid limit %s", queryLimit[0]), http.StatusBadRequest)
			return
		}
	}

	badStream, err := vs.volumeRepo.StreamIn(ctx, handle, subPath, baggageclaim.Encoding(req.Header.Get("Content-Encoding")), limitInMB, req.Body)
	if err != nil {
		if err == volume.ErrVolumeDoesNotExist {
			hLog.Info("volume-not-found")
			RespondWithError(w, ErrStreamInFailed, http.StatusNotFound)
			return
		}

		if err == volume.ErrUnsupportedStreamEncoding {
			hLog.Info("unsupported-stream-encoding")
			RespondWithError(w, ErrStreamInFailed, http.StatusBadRequest)
			return
		}

		if streamLimitErr, ok := errors.AsType[volume.ErrExceedStreamLimit](err); ok {
			hLog.Error("exceeded-stream-limit", streamLimitErr)
			RespondWithError(w, streamLimitErr, http.StatusForbidden)
			return
		}

		if badStream {
			hLog.Info("bad-stream-payload", lager.Data{"error": err.Error()})
			RespondWithError(w, ErrStreamInFailed, http.StatusBadRequest)
			return
		}

		hLog.Error("failed-to-stream-into-volume", err)
		RespondWithError(w, ErrStreamInFailed, http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (vs *VolumeServer) StreamOut(w http.ResponseWriter, req *http.Request) {
	handle := rata.Param(req, "handle")

	hLog := vs.logger.Session("stream-out", lager.Data{
		"volume": handle,
	})

	hLog.Debug("start")
	defer hLog.Debug("done")

	if _, err := uuid.Parse(handle); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		hLog.Error("invalid-handle", err)
		return
	}

	ctx := lagerctx.NewContext(req.Context(), hLog)

	var subPath string
	if queryPath, ok := req.URL.Query()["path"]; ok {
		subPath = queryPath[0]
	}

	err := vs.volumeRepo.StreamOut(ctx, handle, subPath, baggageclaim.Encoding(req.Header.Get("Accept-Encoding")), w)
	if err != nil {
		if err == volume.ErrVolumeDoesNotExist {
			hLog.Info("volume-not-found")
			RespondWithError(w, ErrStreamOutFailed, http.StatusNotFound)
			return
		}

		if err == volume.ErrUnsupportedStreamEncoding {
			hLog.Info("unsupported-stream-encoding")
			RespondWithError(w, ErrStreamOutFailed, http.StatusBadRequest)
			return
		}

		if os.IsNotExist(err) {
			hLog.Info("source-path-not-found")
			RespondWithError(w, ErrStreamOutNotFound, http.StatusNotFound)
			return
		}

		// error returned by os.Root operations. Currently no better way
		// to detect this error.
		if strings.Contains(err.Error(), "path escapes from parent") {
			hLog.Info("path-escapes-volume")
			RespondWithError(w, ErrStreamOutPathEscape, http.StatusBadRequest)
			return
		}

		hLog.Error("failed-to-stream-out", err)
		RespondWithError(w, ErrStreamOutFailed, http.StatusInternalServerError)
		return
	}
}

func (vs *VolumeServer) GetP2pUrl(w http.ResponseWriter, req *http.Request) {
	hLog := vs.logger.Session("get-p2p-url")
	hLog.Debug("start")
	defer hLog.Debug("done")

	ifaces, err := net.Interfaces()
	if err != nil {
		RespondWithError(w, ErrGetListSysNetworkInterface, http.StatusInternalServerError)
		return
	}

	for _, i := range ifaces {
		if !vs.p2pInterfacePattern.MatchString(i.Name) {
			continue
		}

		addrs, err := i.Addrs()
		if err != nil {
			RespondWithError(w, ErrGetNetworkInterfaceAddr, http.StatusInternalServerError)
			return
		}

		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}

			if vs.p2pInterfaceFamily == 6 {
				if strings.Contains(ip.String(), ".") {
					continue
				}
			} else { // Default to use IPv4
				if strings.Contains(ip.String(), ":") {
					continue
				}
			}
			hLog.Debug("found-ip", lager.Data{"ip": ip.String()})

			fmt.Fprintf(w, "http://%s:%d", ip.String(), vs.p2pStreamPort)
			return
		}
	}

	RespondWithError(w, ErrGetP2pUrlFailed, http.StatusInternalServerError)
}

func (vs *VolumeServer) StreamP2pOut(w http.ResponseWriter, req *http.Request) {
	handle := rata.Param(req, "handle")

	hLog := vs.logger.Session("stream-p2p-out", lager.Data{
		"volume": handle,
	})

	hLog.Debug("start")
	defer hLog.Debug("done")

	if _, err := uuid.Parse(handle); err != nil {
		hLog.Error("invalid-handle", err)
		RespondWithError(w, ErrStreamP2pOutFailed, http.StatusBadRequest)
		return
	}

	ctx := lagerctx.NewContext(req.Context(), hLog)

	var subPath, streamInURL, encoding string
	if queryPath, ok := req.URL.Query()["path"]; ok {
		subPath = queryPath[0]
	}
	if subPath == "" {
		hLog.Info("missing-param-path")
		RespondWithError(w, ErrStreamP2pOutFailed, http.StatusBadRequest)
		return
	}
	if queryPath, ok := req.URL.Query()["streamInURL"]; ok {
		streamInURL = queryPath[0]
	}
	if streamInURL == "" {
		hLog.Info("missing-param-streamInURL")
		RespondWithError(w, ErrStreamP2pOutFailed, http.StatusBadRequest)
		return
	}

	err := vs.validateStreamInURL(streamInURL)
	if err != nil {
		hLog.Info("invalid-streamInURL", lager.Data{"stream-in-url": streamInURL})
		RespondWithError(w, ErrInvalidStreamInURL, http.StatusBadRequest)
		return
	}

	if queryPath, ok := req.URL.Query()["encoding"]; ok {
		encoding = queryPath[0]
	}
	if encoding == "" {
		hLog.Info("missing-param-encoding")
		RespondWithError(w, ErrStreamP2pOutFailed, http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "plain/text")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Declaring the trailer before the first write lets the byte count follow
	// the body. Clients that predate the trailer keep reading the unchanged
	// "ok"/error body.
	w.Header().Set("Trailer", baggageclaim.StreamP2pOutBytesTrailer)

	type streamResult struct {
		bytesSent int64
		err       error
	}
	doneChan := make(chan streamResult, 1)
	go func() {
		bytesSent, err := vs.volumeRepo.StreamP2pOut(ctx, handle, subPath, baggageclaim.Encoding(encoding), streamInURL)
		if err != nil {
			hLog.Error("failed-to-stream-out", err)
			err = fmt.Errorf("%s: %w", ErrStreamP2pOutFailed, err)
		}
		doneChan <- streamResult{bytesSent: bytesSent, err: err}
	}()

	// Send a white space to client as an indicator of in-progress every 30 seconds.
	// After source worker finishes sending volume to dest worker, send client "ok"
	// for success or an error message, followed by the byte count as a trailer.
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			fmt.Fprintf(w, "\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		case result := <-doneChan:
			if result.err != nil {
				fmt.Fprintf(w, "%s", result.err.Error())
			} else {
				fmt.Fprintf(w, "ok")
			}
			// Set after the final body write so that the count is sent only as a
			// trailer and not also as a header.
			w.Header().Set(baggageclaim.StreamP2pOutBytesTrailer, strconv.FormatInt(result.bytesSent, 10))
			return
		}
	}
}

func (vs *VolumeServer) validateStreamInURL(streamInURL string) error {
	u, err := url.Parse(streamInURL)
	if err != nil {
		return err
	}

	if u.Scheme != "http" && u.Scheme != "https" {
		return ErrInvalidStreamInURL
	}

	if u.Port() == "" || u.Hostname() == "" {
		return ErrInvalidStreamInURL
	}

	if net.ParseIP(u.Hostname()) == nil {
		return ErrInvalidStreamInURL
	}

	var pathRegex = regexp.MustCompile(`^/volumes/[^/]+/stream-in$`)
	if !pathRegex.MatchString(u.Path) {
		return ErrInvalidStreamInURL
	}

	params, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return err
	}

	for key, _ := range params {
		if key != "path" && key != "limit" {
			return ErrInvalidStreamInURL
		}
	}

	return nil
}

func (vs *VolumeServer) generateHandle() (string, error) {
	handle, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}

	return handle.String(), nil
}

func (vs *VolumeServer) prepareCreate(w http.ResponseWriter, req *http.Request, hLog lager.Logger) (baggageclaim.VolumeRequest, string, volume.Strategy, lager.Logger, error) {
	var request baggageclaim.VolumeRequest
	err := json.NewDecoder(req.Body).Decode(&request)
	if err != nil {
		hLog.Error("failed-to-decode-request", err)
		RespondWithError(w, ErrCreateVolumeFailed, http.StatusBadRequest)
		return baggageclaim.VolumeRequest{}, "", nil, hLog, err
	}

	handle := request.Handle
	if handle == "" {
		handle, err = vs.generateHandle()
		if err != nil {
			hLog.Error("failed-to-generate-handle", err)
			RespondWithError(w, ErrCreateVolumeFailed, http.StatusBadRequest)
			return baggageclaim.VolumeRequest{}, "", nil, hLog, err
		}
	}

	if _, err := uuid.Parse(handle); err != nil {
		return baggageclaim.VolumeRequest{}, "", nil, hLog, fmt.Errorf("invalid handle: %w", err)
	}

	hLog = hLog.WithData(lager.Data{
		"handle":     handle,
		"privileged": request.Privileged,
		"strategy":   request.Strategy,
	})

	strategy, err := vs.strategizer.StrategyFor(request)
	if err != nil {
		hLog.Error("could-not-produce-strategy", err)
		RespondWithError(w, ErrCreateVolumeFailed, httpUnprocessableEntity)
		return baggageclaim.VolumeRequest{}, "", nil, hLog, err
	}

	return request, handle, strategy, hLog, nil
}

func (vs *VolumeServer) doCreate(ctx context.Context, w http.ResponseWriter, request baggageclaim.VolumeRequest, handle string, strategy volume.Strategy, hLog lager.Logger, handlers volumeCreationHandler) (volume.Volume, error) {
	hLog.Debug("creating")
	ctx = lagerctx.NewContext(ctx, hLog)

	createdVolume, err := vs.volumeRepo.CreateVolume(
		ctx,
		handle,
		strategy,
		volume.VolumeOpts{
			Privileged: request.Privileged,
			Properties: volume.Properties(request.Properties),
			Uid:        request.Uid,
			Gid:        request.Gid,
		},
	)

	if err != nil {
		hLog.Error("failed-to-create", err)
		return handlers.creationFailed(w, err)
	}

	hLog = hLog.WithData(lager.Data{
		"volume": createdVolume.Handle,
	})

	hLog.Debug("created")

	return handlers.creationSucceeded(ctx, createdVolume, hLog)
}

type volumeCreationHandler interface {
	creationFailed(w http.ResponseWriter, err error) (volume.Volume, error)
	creationSucceeded(ctx context.Context, createdVolume volume.Volume, hLog lager.Logger) (volume.Volume, error)
}

func (vs *VolumeServer) creationFailed(w http.ResponseWriter, err error) (volume.Volume, error) {
	var code int
	switch err {
	case volume.ErrParentVolumeNotFound:
		code = httpUnprocessableEntity
	case volume.ErrNoParentVolumeProvided:
		code = httpUnprocessableEntity
	default:
		code = http.StatusInternalServerError
	}
	RespondWithError(w, ErrCreateVolumeFailed, code)
	return volume.Volume{}, err
}

func (vs *VolumeServer) creationSucceeded(ctx context.Context, createdVolume volume.Volume, hLog lager.Logger) (volume.Volume, error) {
	return createdVolume, nil
}

type createVolumeHandlerAsync struct {
	promise volume.Promise
	server  *VolumeServer
}

func (h *createVolumeHandlerAsync) creationFailed(w http.ResponseWriter, err error) (volume.Volume, error) {
	h.promise.Reject(err)

	return volume.Volume{}, err
}

func (h *createVolumeHandlerAsync) creationSucceeded(ctx context.Context, createdVolume volume.Volume, hLog lager.Logger) (volume.Volume, error) {
	err := h.promise.Fulfill(createdVolume)
	if err != nil {
		if err == volume.ErrPromiseCanceled {
			hLog.Info("promise-was-canceled")

			hLogDestroy := lagerctx.FromContext(ctx).Session("destroy-via-cancel", lager.Data{
				"volume": createdVolume.Handle,
			})

			hLogDestroy.Debug("start")
			defer hLogDestroy.Debug("done")

			err := h.server.volumeRepo.DestroyVolume(lagerctx.NewContext(ctx, hLogDestroy), createdVolume.Handle)
			if err != nil {
				if err != volume.ErrVolumeDoesNotExist {
					hLogDestroy.Error("failed-to-destroy", err)
				}
			}
		} else {
			hLog.Error("failed-to-fulfill-promise", err)
		}

		return volume.Volume{}, err
	}

	return createdVolume, nil
}
