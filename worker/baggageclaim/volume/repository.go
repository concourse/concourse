package volume

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"

	"code.cloudfoundry.org/lager/v3"
	"code.cloudfoundry.org/lager/v3/lagerctx"
	"github.com/concourse/concourse/v8/tracing"
	"github.com/concourse/concourse/v8/worker/baggageclaim"
	"github.com/concourse/concourse/v8/worker/baggageclaim/uidgid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
)

var ErrVolumeDoesNotExist = errors.New("volume does not exist")
var ErrVolumeIsCorrupted = errors.New("volume is corrupted")
var ErrUnsupportedStreamEncoding = errors.New("unsupported stream encoding")

//go:generate go run github.com/maxbrunsfeld/counterfeiter/v6 -generate

//counterfeiter:generate . Repository
type Repository interface {
	ListVolumes(ctx context.Context, queryProperties Properties) (Volumes, error)
	GetVolume(ctx context.Context, handle string) (Volume, bool, error)
	CreateVolume(ctx context.Context, handle string, strategy Strategy, opts VolumeOpts) (Volume, error)
	DestroyVolume(ctx context.Context, handle string) error
	DestroyVolumeAndDescendants(ctx context.Context, handle string) error

	SetProperty(ctx context.Context, handle string, propertyName string, propertyValue string) error
	GetPrivileged(ctx context.Context, handle string) (bool, error)
	SetPrivileged(ctx context.Context, handle string, privileged bool) error

	StreamIn(ctx context.Context, handle string, path string, encoding baggageclaim.Encoding, limitInMB float64, stream io.Reader) (bool, error)
	StreamOut(ctx context.Context, handle string, path string, encoding baggageclaim.Encoding, dest io.Writer) error

	// StreamP2pOut streams a volume path to another worker's stream-in URL and
	// returns the number of compressed bytes it sent.
	StreamP2pOut(ctx context.Context, handle string, path string, encoding baggageclaim.Encoding, streamInURL string) (int64, error)

	VolumeParent(ctx context.Context, handle string) (Volume, bool, error)

	// CleanupOrphanedVolumes removes stale dead/ directory entries and
	// orphaned driver-specific resources not associated with any live or
	// initializing volume.
	CleanupOrphanedVolumes(ctx context.Context) error
}

var _ Repository = (*repository)(nil)

type repository struct {
	filesystem Filesystem

	locker    LockManager
	p2pClient *http.Client

	gzipStreamer Streamer
	zstdStreamer Streamer
	s2Streamer   Streamer
	rawStreamer  Streamer
	namespacer   func(bool) uidgid.Namespacer

	namespacePrivilegedVolumes bool
}

func NewRepository(
	filesystem Filesystem,
	locker LockManager,
	privilegedNamespacer uidgid.Namespacer,
	unprivilegedNamespacer uidgid.Namespacer,
	namespacePrivilegedVolumes bool,
	p2pTransport http.RoundTripper,
) Repository {
	return &repository{
		p2pClient: &http.Client{
			Transport: p2pTransport,
			// Only send volume data to the validated stream-in endpoint.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		filesystem:                 filesystem,
		locker:                     locker,
		namespacePrivilegedVolumes: namespacePrivilegedVolumes,

		rawStreamer: &tarGzipStreamer{
			namespacer: unprivilegedNamespacer,
			skipGzip:   true,
		},

		gzipStreamer: &tarGzipStreamer{
			namespacer: unprivilegedNamespacer,
		},

		s2Streamer: &tarS2Streamer{
			namespacer: unprivilegedNamespacer,
		},

		zstdStreamer: &tarZstdStreamer{
			namespacer: unprivilegedNamespacer,
		},

		namespacer: func(privileged bool) uidgid.Namespacer {
			if privileged {
				return privilegedNamespacer
			} else {
				return unprivilegedNamespacer
			}
		},
	}
}

func (repo *repository) DestroyVolume(ctx context.Context, handle string) error {
	repo.locker.Lock(handle)
	defer repo.locker.Unlock(handle)

	logger := lagerctx.FromContext(ctx).Session("destroy-volume", lager.Data{
		"volume": handle,
	})

	volume, found, err := repo.filesystem.LookupVolume(handle)
	if err != nil {
		logger.Error("failed-to-lookup-volume", err)
		return err
	}

	if !found {
		logger.Info("volume-not-found")
		return ErrVolumeDoesNotExist
	}

	err = volume.Destroy()
	if err != nil {
		logger.Error("failed-to-destroy", err)
		return err
	}

	logger.Info("destroyed")

	return nil
}

func (repo *repository) DestroyVolumeAndDescendants(ctx context.Context, handle string) error {
	allVolumes, err := repo.filesystem.ListVolumes()
	if err != nil {
		return err
	}

	found := false
	for _, candidate := range allVolumes {
		if candidate.Handle() == handle {
			found = true
		}
	}
	if !found {
		return ErrVolumeDoesNotExist
	}

	for _, candidate := range allVolumes {
		candidateParent, found, err := candidate.Parent()
		if err != nil {
			continue
		}
		if !found {
			continue
		}

		if candidateParent.Handle() == handle {
			err = repo.DestroyVolumeAndDescendants(ctx, candidate.Handle())
			if err != nil {
				return err
			}
		}
	}

	return repo.DestroyVolume(ctx, handle)
}

func (repo *repository) CleanupOrphanedVolumes(ctx context.Context) error {
	logger := lagerctx.FromContext(ctx).Session("cleanup-orphaned-volumes")
	logger.Debug("start")
	defer logger.Debug("done")

	return repo.filesystem.CleanupOrphanedEntries()
}

func (repo *repository) CreateVolume(ctx context.Context,
	handle string,
	strategy Strategy,
	opts VolumeOpts,
) (_ Volume, err error) {
	ctx, span := tracing.StartSpan(ctx, "volumeRepository.CreateVolume", tracing.Attrs{
		"volume":   handle,
		"strategy": strategy.String(),
	})
	defer func() { tracing.End(span, err) }()
	logger := lagerctx.FromContext(ctx).Session("create-volume", lager.Data{"handle": handle})
	logger.Debug("creating")
	defer logger.Debug("created")

	// only the import strategy uses the gzip streamer as,
	// base resource type rootfs' are available locally as .tgz
	initVolume, err := strategy.Materialize(logger, handle, repo.filesystem, repo.gzipStreamer)
	if err != nil {
		logger.Error("failed-to-materialize-strategy", err)
		return Volume{}, err
	}

	var initialized bool
	defer func() {
		if !initialized {
			initVolume.Destroy()
		}
	}()

	err = initVolume.StoreProperties(opts.Properties)
	if err != nil {
		logger.Error("failed-to-set-properties", err)
		return Volume{}, err
	}

	err = initVolume.StorePrivileged(opts.Privileged)
	if err != nil {
		logger.Error("failed-to-set-privileged", err)
		return Volume{}, err
	}

	namespacer := repo.namespacer(opts.Privileged)
	uid := opts.GetUid()
	gid := opts.GetGid()
	if uid >= 0 && gid >= 0 {
		err = namespacer.NamespacePathToUser(logger, initVolume.DataPath(), uid, gid)
		if err != nil {
			logger.Error("failed-to-namespace-data-to-user", err)
			return Volume{}, err
		}
	} else {
		err = namespacer.NamespacePath(logger, initVolume.DataPath())
		if err != nil {
			logger.Error("failed-to-namespace-data", err)
			return Volume{}, err
		}
	}

	liveVolume, err := initVolume.Initialize()
	if err != nil {
		logger.Error("failed-to-initialize-volume", err)
		return Volume{}, err
	}

	initialized = true

	return Volume{
		Handle:     liveVolume.Handle(),
		Path:       liveVolume.DataPath(),
		VolumeOpts: opts,
	}, nil
}

func (repo *repository) ListVolumes(ctx context.Context, queryProperties Properties) (Volumes, error) {
	logger := lagerctx.FromContext(ctx).Session("list-volumes")

	liveVolumes, err := repo.filesystem.ListVolumes()
	if err != nil {
		logger.Error("failed-to-list-volumes", err)
		return nil, err
	}

	healthyVolumes := make(Volumes, 0, len(liveVolumes))

	for _, liveVolume := range liveVolumes {
		volume, err := repo.volumeFrom(liveVolume)
		if err == ErrVolumeDoesNotExist {
			continue
		}

		if err != nil {
			logger.Error("failed-hydrating-volume", err, lager.Data{"handle": liveVolume.Handle()})
			continue
		}

		if volume.Properties.HasProperties(queryProperties) {
			healthyVolumes = append(healthyVolumes, volume)
		}
	}

	return healthyVolumes, nil
}

func (repo *repository) GetVolume(ctx context.Context, handle string) (Volume, bool, error) {
	logger := lagerctx.FromContext(ctx).Session("get-volume", lager.Data{
		"volume": handle,
	})

	liveVolume, found, err := repo.filesystem.LookupVolume(handle)
	if err != nil {
		logger.Error("failed-to-lookup-volume", err)
		return Volume{}, false, err
	}

	if !found {
		logger.Info("volume-not-found")
		return Volume{}, false, nil
	}

	volume, err := repo.volumeFrom(liveVolume)
	if err == ErrVolumeDoesNotExist {
		return Volume{}, false, nil
	}

	if err != nil {
		logger.Error("failed-to-hydrate-volume", err)
		return Volume{}, false, err
	}

	return volume, true, nil
}

func (repo *repository) SetProperty(ctx context.Context,
	handle string,
	propertyName string,
	propertyValue string,
) error {
	repo.locker.Lock(handle)
	defer repo.locker.Unlock(handle)

	logger := lagerctx.FromContext(ctx).Session("set-property", lager.Data{
		"volume":   handle,
		"property": propertyName,
	})

	volume, found, err := repo.filesystem.LookupVolume(handle)
	if err != nil {
		logger.Error("failed-to-lookup-volume", err)
		return err
	}

	if !found {
		logger.Info("volume-not-found")
		return ErrVolumeDoesNotExist
	}

	properties, err := volume.LoadProperties()
	if err != nil {
		logger.Error("failed-to-read-properties", err, lager.Data{
			"volume": handle,
		})
		return err
	}

	properties = properties.UpdateProperty(propertyName, propertyValue)

	err = volume.StoreProperties(properties)
	if err != nil {
		logger.Error("failed-to-store-properties", err)
		return err
	}

	return nil
}

func (repo *repository) GetPrivileged(ctx context.Context, handle string) (bool, error) {
	repo.locker.Lock(handle)
	defer repo.locker.Unlock(handle)

	logger := lagerctx.FromContext(ctx).Session("get-privileged", lager.Data{
		"volume": handle,
	})

	volume, found, err := repo.filesystem.LookupVolume(handle)
	if err != nil {
		logger.Error("failed-to-lookup-volume", err)
		return false, err
	}

	if !found {
		logger.Info("volume-not-found")
		return false, ErrVolumeDoesNotExist
	}

	privileged, err := volume.LoadPrivileged()
	if err != nil {
		logger.Error("failed-to-load-privileged", err)
		return false, err
	}

	return privileged, nil
}

func (repo *repository) SetPrivileged(ctx context.Context, handle string, privileged bool) error {
	repo.locker.Lock(handle)
	defer repo.locker.Unlock(handle)

	logger := lagerctx.FromContext(ctx).Session("set-privileged", lager.Data{
		"volume": handle,
	})

	volume, found, err := repo.filesystem.LookupVolume(handle)
	if err != nil {
		logger.Error("failed-to-lookup-volume", err)
		return err
	}

	if !found {
		logger.Info("volume-not-found")
		return ErrVolumeDoesNotExist
	}

	err = repo.namespacer(privileged).NamespacePath(logger, volume.DataPath())
	if err != nil {
		logger.Error("failed-to-namespace-volume", err)
		return err
	}

	err = volume.StorePrivileged(privileged)
	if err != nil {
		logger.Error("failed-to-store-privileged", err)
		return err
	}

	return nil
}

func (repo *repository) StreamIn(ctx context.Context,
	handle string,
	path string,
	encoding baggageclaim.Encoding,
	limitInMB float64,
	stream io.Reader,
) (_ bool, err error) {
	path = strings.TrimLeft(path, "/")
	if path == "" {
		path = "."
	}

	ctx, span := tracing.StartSpan(ctx, "volumeRepository.StreamIn", tracing.Attrs{
		"volume":   handle,
		"sub-path": path,
		"encoding": string(encoding),
	})
	defer func() { tracing.End(span, err) }()

	logger := lagerctx.FromContext(ctx).Session("stream-in", lager.Data{
		"volume":   handle,
		"sub-path": path,
		"encoding": encoding,
	})

	volume, found, err := repo.filesystem.LookupVolume(handle)
	if err != nil {
		logger.Error("failed-to-lookup-volume", err)
		return false, err
	}

	if !found {
		logger.Info("volume-not-found")
		return false, ErrVolumeDoesNotExist
	}

	err = volume.MkdirAll(path, 0755)
	if err != nil {
		if os.IsExist(err) {
			// If path exists, verify it's a directory
			fi, statErr := volume.Stat(path)
			if statErr != nil {
				logger.Error("failed-to-stat-existing-path", statErr)
				return false, statErr
			}
			if !fi.IsDir() {
				logger.Error("destination-exists-but-not-directory", err)
				return false, fmt.Errorf("destination exists but is not a directory: %w", err)
			}
		} else {
			logger.Error("failed-to-create-destination-path", err)
			return false, err
		}
	}

	destinationPath, err := volume.FilePath(path)
	if err != nil {
		logger.Error("failed-to-get-destination-path", err)
		return false, err
	}

	privileged, err := volume.LoadPrivileged()
	if err != nil {
		logger.Error("failed-to-check-if-volume-is-privileged", err)
		return false, err
	}

	err = repo.namespacer(privileged).NamespacePath(logger, volume.DataPath())
	if err != nil {
		logger.Error("failed-to-namespace-path", err)
		return false, err
	}

	limitedReader := NewLimitedReader(int(limitInMB*1024*1024), stream)
	// FUSE-only and ignore mode map even privileged volumes into a user
	// namespace; tar must use that same mapping rather than host ownership.
	privileged = privileged && !repo.namespacePrivilegedVolumes
	var badStream bool
	switch encoding {
	case baggageclaim.ZstdEncoding:
		badStream, err = repo.zstdStreamer.In(limitedReader, destinationPath, privileged)
	case baggageclaim.GzipEncoding:
		badStream, err = repo.gzipStreamer.In(limitedReader, destinationPath, privileged)
	case baggageclaim.S2Encoding:
		badStream, err = repo.s2Streamer.In(limitedReader, destinationPath, privileged)
	case baggageclaim.RawEncoding:
		badStream, err = repo.rawStreamer.In(limitedReader, destinationPath, privileged)
	default:
		return false, ErrUnsupportedStreamEncoding
	}
	if err != nil {
		if limitedReader.LastError() != nil {
			err = fmt.Errorf("%s: %w", err, limitedReader.LastError())
		}
		return badStream, err
	}

	return badStream, nil
}

func (repo *repository) StreamOut(ctx context.Context,
	handle string,
	path string,
	encoding baggageclaim.Encoding,
	dest io.Writer,
) (err error) {
	ctx, span := tracing.StartSpan(ctx, "volumeRepository.StreamOut", tracing.Attrs{
		"volume":   handle,
		"sub-path": path,
	})
	defer func() { tracing.End(span, err) }()

	logger := lagerctx.FromContext(ctx).Session("stream-out", lager.Data{
		"volume":   handle,
		"sub-path": path,
	})

	volume, found, err := repo.filesystem.LookupVolume(handle)
	if err != nil {
		logger.Error("failed-to-lookup-volume", err)
		return err
	}

	if !found {
		logger.Info("volume-not-found")
		return ErrVolumeDoesNotExist
	}

	var srcPath string
	path = strings.TrimLeft(path, "/")
	switch path {
	case "", ".":
		// request is for the entire volume
		srcPath = volume.DataPath()
	default:
		srcPath, err = volume.FilePath(path)
		if err != nil {
			logger.Error("failed-to-stream-from-volume", err)
			return err
		}
	}

	logger = logger.WithData(lager.Data{
		"full-path": srcPath,
	})

	isPrivileged, err := volume.LoadPrivileged()
	if err != nil {
		logger.Error("failed-to-check-if-volume-is-privileged", err)
		return err
	}

	isPrivileged = isPrivileged && !repo.namespacePrivilegedVolumes

	// What the streamer writes to dest is what goes to the caller, so count it
	// there.
	sent := &countingWriter{Writer: dest}
	defer func() { span.SetAttributes(attribute.Int64("streamed-bytes", sent.count.Load())) }()

	switch encoding {
	case baggageclaim.ZstdEncoding:
		return repo.zstdStreamer.Out(sent, srcPath, isPrivileged)
	case baggageclaim.GzipEncoding:
		return repo.gzipStreamer.Out(sent, srcPath, isPrivileged)
	case baggageclaim.S2Encoding:
		return repo.s2Streamer.Out(sent, srcPath, isPrivileged)
	case baggageclaim.RawEncoding:
		return repo.rawStreamer.Out(sent, srcPath, isPrivileged)
	}

	return ErrUnsupportedStreamEncoding
}

func (repo *repository) StreamP2pOut(ctx context.Context,
	handle string,
	path string,
	encoding baggageclaim.Encoding,
	streamInURL string,
) (_ int64, err error) {
	ctx, span := tracing.StartSpan(ctx, "volumeRepository.StreamP2pOut", tracing.Attrs{
		"volume":   handle,
		"sub-path": path,
		"encoding": string(encoding),
	})
	defer func() { tracing.End(span, err) }()

	logger := lagerctx.FromContext(ctx).Session("stream-p2p-out", lager.Data{
		"volume":   handle,
		"sub-path": path,
		"encoding": encoding,
	})

	logger.Debug("start")
	defer logger.Debug("done")

	volume, found, err := repo.filesystem.LookupVolume(handle)
	if err != nil {
		logger.Error("failed-to-lookup-volume", err)
		return 0, err
	}

	if !found {
		logger.Info("volume-not-found")
		return 0, ErrVolumeDoesNotExist
	}

	var srcPath string
	path = strings.TrimLeft(path, "/")
	switch path {
	case "", ".":
		// request is for the entire volume
		srcPath = volume.DataPath()
	default:
		srcPath, err = volume.FilePath(path)
		if err != nil {
			logger.Error("failed-to-stream-from-volume", err)
			return 0, err
		}
	}

	logger = logger.WithData(lager.Data{
		"full-path": srcPath,
	})

	isPrivileged, err := volume.LoadPrivileged()
	if err != nil {
		logger.Error("failed-to-check-if-volume-is-privileged", err)
		return 0, err
	}

	logger.Debug("p2p-streaming-start", lager.Data{"streamInURL": streamInURL})
	isPrivileged = isPrivileged && !repo.namespacePrivilegedVolumes

	reader, writer := io.Pipe()
	// What the HTTP transport reads from the pipe is what goes to the
	// destination, so count it there.
	sent := &countingReader{ReadCloser: reader}
	defer func() { span.SetAttributes(attribute.Int64("streamed-bytes", sent.count.Load())) }()

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, streamInURL, sent)
	if err != nil {
		logger.Error("failed-to-create-p2p-stream-in-request", err)
		return 0, err
	}
	if req.URL.Scheme != "https" {
		return 0, errors.New("p2p stream-in requires HTTPS")
	}

	go func() {
		var err error
		switch encoding {
		case baggageclaim.ZstdEncoding:
			err = repo.zstdStreamer.Out(writer, srcPath, isPrivileged)
		case baggageclaim.GzipEncoding:
			err = repo.gzipStreamer.Out(writer, srcPath, isPrivileged)
		case baggageclaim.S2Encoding:
			err = repo.s2Streamer.Out(writer, srcPath, isPrivileged)
		case baggageclaim.RawEncoding:
			err = repo.rawStreamer.Out(writer, srcPath, isPrivileged)
		default:
			err = ErrUnsupportedStreamEncoding
		}
		if err != nil {
			writer.CloseWithError(fmt.Errorf("failed to compress source volume: %w", err))
			return
		}
		writer.Close()
	}()

	req.Header.Set("Content-Encoding", string(encoding))
	tracing.Inject(ctx, propagation.HeaderCarrier(req.Header))
	resp, err := repo.p2pClient.Do(req)
	if err != nil {
		return sent.count.Load(), err
	}

	defer resp.Body.Close()

	logger.Debug("p2p-streaming-end", lager.Data{"code": resp.StatusCode})

	if resp.StatusCode == http.StatusNoContent {
		return sent.count.Load(), nil
	}

	// Upon stream-in failure, decode error message from stream-in api.
	var errorResponse struct {
		Message string `json:"error"`
	}
	err = json.NewDecoder(resp.Body).Decode(&errorResponse)
	if err != nil {
		errorResponse.Message = err.Error()
	}

	return sent.count.Load(), fmt.Errorf("p2p-stream-in %d: %s", resp.StatusCode, errorResponse.Message)
}

func (repo *repository) VolumeParent(ctx context.Context, handle string) (Volume, bool, error) {
	logger := lagerctx.FromContext(ctx).Session("volume-parent")

	liveVolume, found, err := repo.filesystem.LookupVolume(handle)
	if err != nil {
		logger.Error("failed-to-lookup-volume", err)
		return Volume{}, false, err
	}

	if !found {
		logger.Info("volume-not-found")
		return Volume{}, false, ErrVolumeDoesNotExist
	}

	parentVolume, found, err := liveVolume.Parent()
	if err != nil {
		logger.Error("failed-to-get-parent-volume", err)
		return Volume{}, false, err
	}

	if !found {
		return Volume{}, false, nil
	}

	volume, err := repo.volumeFrom(parentVolume)
	if err != nil {
		logger.Error("failed-to-hydrate-parent-volume", err)
		return Volume{}, true, ErrVolumeIsCorrupted
	}

	return volume, true, nil
}

func (repo *repository) volumeFrom(liveVolume FilesystemLiveVolume) (Volume, error) {
	properties, err := liveVolume.LoadProperties()
	if err != nil {
		return Volume{}, err
	}

	isPrivileged, err := liveVolume.LoadPrivileged()
	if err != nil {
		return Volume{}, err
	}

	return Volume{
		Handle:     liveVolume.Handle(),
		Path:       liveVolume.DataPath(),
		Properties: properties,
		Privileged: isPrivileged,
	}, nil
}

type ErrExceedStreamLimit struct {
	Limit int
}

func (e ErrExceedStreamLimit) Error() string {
	if e.Limit < 1024*1024 {
		return fmt.Sprintf("exceeded volume streaming limit of %dB", e.Limit)
	} else {
		return fmt.Sprintf("exceeded volume streaming limit of %dMB", e.Limit>>20)
	}
}

type LimitedReader struct {
	limit      int
	read       int
	underlying io.Reader

	lastErr error
}

func (w *LimitedReader) LastError() error {
	return w.lastErr
}

func (w *LimitedReader) Read(p []byte) (int, error) {
	if w.limit <= 0 {
		return w.underlying.Read(p)
	}

	if w.lastErr != nil {
		return 0, w.lastErr
	}

	// An HTTP request body can return the last bytes together with io.EOF.
	n, err := w.underlying.Read(p)
	w.read += n

	if w.read > w.limit {
		w.lastErr = ErrExceedStreamLimit{w.limit}
		return n - (w.read - w.limit), w.lastErr
	}

	return n, err
}

func NewLimitedReader(limit int, reader io.Reader) *LimitedReader {
	return &LimitedReader{
		limit:      limit,
		read:       0,
		underlying: reader,
	}
}

// countingReader counts the bytes read through it, so that a span can record
// how much data a stream carried. The count is atomic because the HTTP
// transport reads a request body on its own goroutine, and Close is passed
// through so the transport can still close the pipe and stop the compression
// when the request fails.
type countingReader struct {
	io.ReadCloser
	count atomic.Int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.count.Add(int64(n))
	return n, err
}

// countingWriter counts the bytes written through it, so that a span can
// record how much data a stream carried. The count is atomic because the
// streamers write on other goroutines than the one that reads it: exec copies
// tar's output on one, and the zstd and s2 compressors write from their own.
type countingWriter struct {
	io.Writer
	count atomic.Int64
}

func (w *countingWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	w.count.Add(int64(n))
	return n, err
}
