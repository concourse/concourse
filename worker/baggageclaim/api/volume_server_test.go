package api_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/concourse/concourse/v8/go-archive/tarfs"
	"github.com/klauspost/compress/zstd"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"code.cloudfoundry.org/lager/v3/lagertest"
	"github.com/concourse/concourse/v8/go-archive/tgzfs"

	"github.com/concourse/concourse/v8/tracing"
	"github.com/concourse/concourse/v8/worker/baggageclaim"
	"github.com/concourse/concourse/v8/worker/baggageclaim/api"
	"github.com/concourse/concourse/v8/worker/baggageclaim/internal/mtlstest"
	"github.com/concourse/concourse/v8/worker/baggageclaim/uidgid"
	"github.com/concourse/concourse/v8/worker/baggageclaim/volume"
	"github.com/concourse/concourse/v8/worker/baggageclaim/volume/driver"
)

var _ = Describe("Volume Server", func() {
	var (
		workers *mtlstest.Workers
		client  *apiClient
		handler http.Handler

		volumeDir string
		tempDir   string

		networkInterface string
		interfaceFamily  int
	)

	BeforeEach(func() {
		var err error
		networkInterface = "lo"
		interfaceFamily = 4

		tempDir, err = os.MkdirTemp("", fmt.Sprintf("baggageclaim_volume_dir_%d", GinkgoParallelProcess()))
		Expect(err).NotTo(HaveOccurred())

		// os.MkdirTemp creates it 0700; we need public readability for
		// unprivileged StreamIn
		err = os.Chmod(tempDir, 0755)
		Expect(err).NotTo(HaveOccurred())

		volumeDir = tempDir
	})

	JustBeforeEach(func() {
		logger := lagertest.NewTestLogger("volume-server")

		fs, err := volume.NewFilesystem(logger, &driver.NaiveDriver{}, volumeDir)
		Expect(err).NotTo(HaveOccurred())

		var privilegedNamespacer, unprivilegedNamespacer uidgid.Namespacer
		if runtime.GOOS == "linux" {
			privilegedNamespacer = &uidgid.UidNamespacer{
				Translator: uidgid.NewTranslator(uidgid.NewPrivilegedMapper()),
				Logger:     logger.Session("uid-namespacer"),
			}

			unprivilegedNamespacer = &uidgid.UidNamespacer{
				Translator: uidgid.NewTranslator(uidgid.NewUnprivilegedMapper()),
				Logger:     logger.Session("uid-namespacer"),
			}
		} else {
			privilegedNamespacer = &uidgid.NoopNamespacer{}
			unprivilegedNamespacer = &uidgid.NoopNamespacer{}
		}

		workers = mtlstest.New()
		repo := volume.NewRepository(
			fs,
			volume.NewLockManager(),
			privilegedNamespacer,
			unprivilegedNamespacer,
			false,
			workers.Transport,
		)

		strategizer := volume.NewStrategizer()

		re := regexp.MustCompile(networkInterface)
		handler, err = api.NewHandler(logger, strategizer, repo, re, interfaceFamily, 7766)
		Expect(err).NotTo(HaveOccurred())
		client = startAPI(workers, handler)
	})

	AfterEach(func() {
		// keep trying; async volume creation tests can cause failures on windows
		// while multiple processes have a file open
		Eventually(func() error {
			return os.RemoveAll(tempDir)
		}, time.Minute).ShouldNot(HaveOccurred())
	})

	It("rejects clients without a certificate", func() {
		_, server, roots := workers.Store.Get()
		anonymous := &http.Client{Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: server.Leaf.DNSNames[0]},
		}}
		DeferCleanup(anonymous.CloseIdleConnections)

		resp, err := anonymous.Get(client.baseURL.String() + "/volumes")
		if resp != nil {
			resp.Body.Close()
		}
		Expect(err).To(MatchError(ContainSubstring("certificate required")))
	})

	Describe("listing the volumes", func() {
		var resp *apiResponse

		JustBeforeEach(func() {
			resp = client.request("GET", "/volumes", nil)
		})

		Context("when there are no volumes", func() {
			It("returns an empty array", func() {
				Expect(resp.Body).To(MatchJSON(`[]`))
			})
		})
	})

	Describe("tracing", func() {
		var spanRecorder *tracetest.SpanRecorder

		BeforeEach(func() {
			spanRecorder = new(tracetest.SpanRecorder)
			tracing.ConfigureTraceProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spanRecorder)))
		})

		AfterEach(func() {
			tracing.Configured = false
		})

		It("continues the trace from the request headers", func() {
			body := &bytes.Buffer{}
			err := json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
				Handle: "some-handle",
				Strategy: encStrategy(map[string]string{
					"type": "empty",
				}),
			})
			Expect(err).NotTo(HaveOccurred())

			request, err := http.NewRequest("POST", "/volumes", body)
			Expect(err).NotTo(HaveOccurred())
			request.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")

			resp := client.do(request)
			Expect(resp.StatusCode).To(Equal(http.StatusCreated))

			Expect(spanRecorder.Ended()).ToNot(BeEmpty())
			for _, span := range spanRecorder.Ended() {
				Expect(span.SpanContext().TraceID().String()).To(Equal("4bf92f3577b34da6a3ce929d0e0e4736"))
			}
		})
	})

	Describe("querying for volumes with properties", func() {
		props := baggageclaim.VolumeProperties{
			"property-query": "value",
		}

		It("finds volumes that have a property", func() {
			body := &bytes.Buffer{}

			err := json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
				Handle: "some-handle",
				Strategy: encStrategy(map[string]string{
					"type": "empty",
				}),
				Properties: props,
			})
			Expect(err).NotTo(HaveOccurred())

			resp := client.request("POST", "/volumes", body)
			Expect(resp.StatusCode).To(Equal(201))

			body.Reset()
			err = json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
				Handle: "another-handle",
				Strategy: encStrategy(map[string]string{
					"type": "empty",
				}),
			})
			Expect(err).NotTo(HaveOccurred())

			resp = client.request("POST", "/volumes", body)
			Expect(resp.StatusCode).To(Equal(201))

			resp = client.request("GET", "/volumes?property-query=value", nil)
			Expect(resp.StatusCode).To(Equal(200))

			var volumes volume.Volumes
			err = json.NewDecoder(resp.Body).Decode(&volumes)
			Expect(err).NotTo(HaveOccurred())

			Expect(volumes).To(HaveLen(1))
		})

		It("returns an error if an invalid set of properties are specified", func() {
			resp := client.request("GET", "/volumes?property-query=value&property-query=another-value", nil)

			Expect(resp.StatusCode).To(Equal(422))
		})
	})

	Describe("creating a volume with uid and gid", func() {
		It("accepts uid and gid in the request body", func() {
			body := &bytes.Buffer{}
			err := json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
				Handle: "some-handle",
				Strategy: encStrategy(map[string]string{
					"type": "empty",
				}),
				Uid: new(1234),
				Gid: new(5678),
			})
			Expect(err).NotTo(HaveOccurred())

			resp := client.request("POST", "/volumes", body)
			Expect(resp.StatusCode).To(Equal(201))

			var created volume.Volume
			Expect(json.NewDecoder(resp.Body).Decode(&created)).To(Succeed())
			Expect(created.Handle).To(Equal("some-handle"))
			Expect(*created.Uid).To(Equal(1234))
			Expect(*created.Gid).To(Equal(5678))
		})
	})

	Describe("streaming tar files into volumes", func() {
		var (
			myVolume     volume.Volume
			tgzBuffer    *bytes.Buffer
			isPrivileged bool
		)

		JustBeforeEach(func() {
			body := &bytes.Buffer{}

			err := json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
				Handle: "some-handle",
				Strategy: encStrategy(map[string]string{
					"type": "empty",
				}),
				Privileged: isPrivileged,
			})
			Expect(err).NotTo(HaveOccurred())

			resp := client.request("POST", "/volumes", body)
			Expect(resp.StatusCode).To(Equal(201))

			err = json.NewDecoder(resp.Body).Decode(&myVolume)
			Expect(err).NotTo(HaveOccurred())
		})

		Context("when tar file is valid", func() {

			Context("when using gzip encoding", func() {
				BeforeEach(func() {
					tgzBuffer = new(bytes.Buffer)
					gzWriter := gzip.NewWriter(tgzBuffer)
					defer gzWriter.Close()

					tarWriter := tar.NewWriter(gzWriter)
					defer tarWriter.Close()

					err := tarWriter.WriteHeader(&tar.Header{
						Name: "some-file",
						Mode: 0600,
						Size: int64(len("file-content")),
					})
					Expect(err).NotTo(HaveOccurred())
					_, err = tarWriter.Write([]byte("file-content"))
					Expect(err).NotTo(HaveOccurred())
				})

				It("extracts the tar stream into the volume's DataPath", func() {
					request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-in?path=%s", myVolume.Handle, "dest-path"), tgzBuffer)
					Expect(err).NotTo(HaveOccurred())
					request.Header.Set("Content-Encoding", string(baggageclaim.GzipEncoding))
					resp := client.do(request)
					Expect(resp.StatusCode).To(Equal(204))

					tarContentsPath := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "dest-path", "some-file")
					Expect(tarContentsPath).To(BeAnExistingFile())

					Expect(os.ReadFile(tarContentsPath)).To(Equal([]byte("file-content")))
				})

				It("fails to extract the tar stream into the volume's DataPath if hit streaming limit", func() {
					// Set streaming limit to 9-byte
					request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-in?limit=0.000009&path=%s", myVolume.Handle, "dest-path"), tgzBuffer)
					Expect(err).NotTo(HaveOccurred())
					request.Header.Set("Content-Encoding", string(baggageclaim.GzipEncoding))
					resp := client.do(request)
					Expect(resp.StatusCode).To(Equal(403))
					Expect(resp.Body.String()).To(ContainSubstring("exceeded volume streaming limit of 9B"))

					tarContentsPath := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "dest-path", "some-file")
					Expect(tarContentsPath).ToNot(BeAnExistingFile())
				})
			})

			Context("when using zstd encoding", func() {
				BeforeEach(func() {
					tgzBuffer = new(bytes.Buffer)
					zstdWriter, err := zstd.NewWriter(tgzBuffer)
					Expect(err).ToNot(HaveOccurred())
					defer zstdWriter.Close()

					tarWriter := tar.NewWriter(zstdWriter)
					defer tarWriter.Close()

					err = tarWriter.WriteHeader(&tar.Header{
						Name: "some-file",
						Mode: 0600,
						Size: int64(len("file-content")),
					})
					Expect(err).NotTo(HaveOccurred())
					_, err = tarWriter.Write([]byte("file-content"))
					Expect(err).NotTo(HaveOccurred())
				})

				It("extracts the tar stream into the volume's DataPath", func() {
					// Set streaming limit to 9-byte
					request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-in?path=%s", myVolume.Handle, "dest-path"), tgzBuffer)
					Expect(err).NotTo(HaveOccurred())
					request.Header.Set("Content-Encoding", string(baggageclaim.ZstdEncoding))
					resp := client.do(request)
					Expect(resp.StatusCode).To(Equal(204))

					tarContentsPath := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "dest-path", "some-file")
					Expect(tarContentsPath).To(BeAnExistingFile())

					Expect(os.ReadFile(tarContentsPath)).To(Equal([]byte("file-content")))
				})

				It("fails to extract the tar stream into the volume's DataPath if hit streaming limit", func() {
					request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-in?limit=0.000009&path=%s", myVolume.Handle, "dest-path"), tgzBuffer)
					Expect(err).NotTo(HaveOccurred())
					request.Header.Set("Content-Encoding", string(baggageclaim.ZstdEncoding))
					resp := client.do(request)
					Expect(resp.StatusCode).To(Equal(403))
					Expect(resp.Body.String()).To(ContainSubstring("exceeded volume streaming limit of 9B"))
					tarContentsPath := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "dest-path", "some-file")
					Expect(tarContentsPath).ToNot(BeAnExistingFile())
				})
			})

			Context("when using raw encoding", func() {
				var tarBuffer *bytes.Buffer
				BeforeEach(func() {
					tarBuffer = new(bytes.Buffer)
					tarWriter := tar.NewWriter(tarBuffer)
					defer tarWriter.Close()

					err := tarWriter.WriteHeader(&tar.Header{
						Name: "some-file",
						Mode: 0600,
						Size: int64(len("file-content")),
					})
					Expect(err).NotTo(HaveOccurred())
					_, err = tarWriter.Write([]byte("file-content"))
					Expect(err).NotTo(HaveOccurred())
				})

				It("extracts the tar stream into the volume's DataPath", func() {
					// Set streaming limit to 9-byte
					request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-in?path=%s", myVolume.Handle, "dest-path"), tarBuffer)
					Expect(err).NotTo(HaveOccurred())
					request.Header.Set("Content-Encoding", string(baggageclaim.RawEncoding))
					resp := client.do(request)
					Expect(resp.StatusCode).To(Equal(204))

					tarContentsPath := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "dest-path", "some-file")
					Expect(tarContentsPath).To(BeAnExistingFile())

					Expect(os.ReadFile(tarContentsPath)).To(Equal([]byte("file-content")))
				})

				It("fails to extract the tar stream into the volume's DataPath if hit streaming limit", func() {
					request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-in?limit=0.000009&path=%s", myVolume.Handle, "dest-path"), tarBuffer)
					Expect(err).NotTo(HaveOccurred())
					request.Header.Set("Content-Encoding", string(baggageclaim.RawEncoding))
					resp := client.do(request)
					Expect(resp.StatusCode).To(Equal(403))
					Expect(resp.Body.String()).To(ContainSubstring("exceeded volume streaming limit of 9B"))
					tarContentsPath := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "dest-path", "some-file")
					Expect(tarContentsPath).ToNot(BeAnExistingFile())
				})
			})
		})

		Context("when the tar stream is invalid", func() {
			BeforeEach(func() {
				tgzBuffer = new(bytes.Buffer)
				tgzBuffer.Write([]byte("This is an invalid tar file!"))
			})

			Context("when using gzip encoding", func() {
				It("returns 400 when err is exitError", func() {
					request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-in", myVolume.Handle), tgzBuffer)
					Expect(err).NotTo(HaveOccurred())
					request.Header.Set("Content-Encoding", string(baggageclaim.GzipEncoding))
					resp := client.do(request)
					Expect(resp.StatusCode).To(Equal(400))
				})

			})
			Context("when using zstd encoding", func() {
				It("returns 400 when err is exitError", func() {
					request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-in", myVolume.Handle), tgzBuffer)
					Expect(err).NotTo(HaveOccurred())
					request.Header.Set("Content-Encoding", string(baggageclaim.ZstdEncoding))
					resp := client.do(request)
					Expect(resp.StatusCode).To(Equal(400))
				})
			})
		})

		Context("when using an unsupported encoding", func() {
			BeforeEach(func() {
				tgzBuffer = new(bytes.Buffer)
			})

			It("returns 400 when err is UnsupportedEncodingError", func() {
				request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-in", myVolume.Handle), tgzBuffer)
				Expect(err).NotTo(HaveOccurred())
				request.Header.Set("Content-Encoding", "unsupported")
				resp := client.do(request)
				Expect(resp.StatusCode).To(Equal(400))
			})
		})

		It("returns 404 when volume is not found", func() {
			tgzBuffer = new(bytes.Buffer)
			resp := client.request("PUT", fmt.Sprintf("/volumes/%s/stream-in", "invalid-handle"), tgzBuffer)
			Expect(resp.StatusCode).To(Equal(404))
		})
	})

	Describe("streaming tar out of a volume", func() {
		var (
			myVolume  volume.Volume
			tarBuffer *bytes.Buffer
			encoding  string
		)

		BeforeEach(func() {
			tarBuffer = new(bytes.Buffer)
		})

		JustBeforeEach(func() {
			body := &bytes.Buffer{}

			err := json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
				Handle: "some-handle",
				Strategy: encStrategy(map[string]string{
					"type": "empty",
				}),
			})
			Expect(err).NotTo(HaveOccurred())

			resp := client.request("POST", "/volumes", body)
			Expect(resp.StatusCode).To(Equal(201))

			err = json.NewDecoder(resp.Body).Decode(&myVolume)
			Expect(err).NotTo(HaveOccurred())
		})

		It("returns 404 when source path is invalid", func() {
			request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-out?path=%s", myVolume.Handle, "bogus-path"), nil)
			Expect(err).NotTo(HaveOccurred())
			request.Header.Set("Accept-Encoding", string(baggageclaim.GzipEncoding))
			resp := client.do(request)
			Expect(resp.StatusCode).To(Equal(404))

			var responseError *api.ErrorResponse
			err = json.NewDecoder(resp.Body).Decode(&responseError)
			Expect(err).NotTo(HaveOccurred())
			Expect(responseError.Message).To(Equal("no such file or directory"))
		})

		It("returns 400 when the source path escapes the volume", func() {
			request, err := http.NewRequest(http.MethodPut, fmt.Sprintf("/volumes/%s/stream-out?path=..", myVolume.Handle), nil)
			Expect(err).NotTo(HaveOccurred())
			request.Header.Set("Accept-Encoding", string(baggageclaim.GzipEncoding))

			resp := client.do(request)

			Expect(resp.StatusCode).To(Equal(http.StatusBadRequest))
			Expect(resp.Body.String()).To(MatchJSON(`{"error":"given path escapes the volume"}`))
		})

		Context("when streaming a file", func() {

			JustBeforeEach(func() {
				streamInRequest, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-in?path=%s", myVolume.Handle, "dest-path"), tarBuffer)
				Expect(err).NotTo(HaveOccurred())
				streamInRequest.Header.Set("Content-Encoding", encoding)
				streamInResp := client.do(streamInRequest)
				Expect(streamInResp.StatusCode).To(Equal(204))

				tarContentsPath := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "dest-path", "some-file")
				Expect(tarContentsPath).To(BeAnExistingFile())

				Expect(os.ReadFile(tarContentsPath)).To(Equal([]byte("file-content")))
			})

			Context("when using gzip encoding", func() {
				BeforeEach(func() {
					gzWriter := gzip.NewWriter(tarBuffer)
					defer gzWriter.Close()

					tarWriter := tar.NewWriter(gzWriter)
					defer tarWriter.Close()

					err := tarWriter.WriteHeader(&tar.Header{
						Name: "some-file",
						Mode: 0600,
						Size: int64(len("file-content")),
					})
					Expect(err).NotTo(HaveOccurred())
					_, err = tarWriter.Write([]byte("file-content"))
					Expect(err).NotTo(HaveOccurred())
					encoding = string(baggageclaim.GzipEncoding)
				})

				It("creates a tar", func() {
					request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-out?path=%s", myVolume.Handle, "dest-path"), nil)
					Expect(err).NotTo(HaveOccurred())
					request.Header.Set("Accept-Encoding", string(baggageclaim.GzipEncoding))
					resp := client.do(request)
					Expect(resp.StatusCode).To(Equal(200))

					unpackedDir := filepath.Join(tempDir, "unpacked-dir")
					err = os.MkdirAll(unpackedDir, os.ModePerm)
					Expect(err).NotTo(HaveOccurred())
					defer os.RemoveAll(unpackedDir)

					err = tgzfs.Extract(resp.Body, unpackedDir)
					Expect(err).NotTo(HaveOccurred())

					fileInfo, err := os.Stat(filepath.Join(unpackedDir, "some-file"))
					Expect(err).NotTo(HaveOccurred())
					Expect(fileInfo.IsDir()).To(BeFalse())
					Expect(fileInfo.Size()).To(Equal(int64(len("file-content"))))

					contents, err := os.ReadFile(filepath.Join(unpackedDir, "./some-file"))
					Expect(err).NotTo(HaveOccurred())
					Expect(string(contents)).To(Equal("file-content"))
				})
			})

			Context("when using zstd encoding", func() {
				BeforeEach(func() {
					zstdWriter, err := zstd.NewWriter(tarBuffer)
					Expect(err).NotTo(HaveOccurred())
					defer zstdWriter.Close()

					tarWriter := tar.NewWriter(zstdWriter)
					defer tarWriter.Close()

					err = tarWriter.WriteHeader(&tar.Header{
						Name: "some-file",
						Mode: 0600,
						Size: int64(len("file-content")),
					})
					Expect(err).NotTo(HaveOccurred())
					_, err = tarWriter.Write([]byte("file-content"))
					Expect(err).NotTo(HaveOccurred())
					encoding = string(baggageclaim.ZstdEncoding)
				})

				It("creates a tar", func() {
					request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-out?path=%s", myVolume.Handle, "dest-path"), nil)
					Expect(err).NotTo(HaveOccurred())
					request.Header.Set("Accept-Encoding", string(baggageclaim.ZstdEncoding))
					resp := client.do(request)
					Expect(resp.StatusCode).To(Equal(200))

					unpackedDir := filepath.Join(tempDir, "unpacked-dir")
					err = os.MkdirAll(unpackedDir, os.ModePerm)
					Expect(err).NotTo(HaveOccurred())
					defer os.RemoveAll(unpackedDir)

					zstdReader, err := zstd.NewReader(resp.Body)
					Expect(err).NotTo(HaveOccurred())
					defer zstdReader.Close()
					err = tarfs.Extract(zstdReader, unpackedDir)
					Expect(err).NotTo(HaveOccurred())

					fileInfo, err := os.Stat(filepath.Join(unpackedDir, "some-file"))
					Expect(err).NotTo(HaveOccurred())
					Expect(fileInfo.IsDir()).To(BeFalse())
					Expect(fileInfo.Size()).To(Equal(int64(len("file-content"))))

					contents, err := os.ReadFile(filepath.Join(unpackedDir, "./some-file"))
					Expect(err).NotTo(HaveOccurred())
					Expect(string(contents)).To(Equal("file-content"))
				})
			})
		})

		Context("when streaming a directory", func() {
			var tarDir string

			BeforeEach(func() {
				tarDir = filepath.Join(tempDir, "tar-dir")

				err := os.MkdirAll(filepath.Join(tarDir, "sub"), os.ModePerm)
				Expect(err).NotTo(HaveOccurred())

				err = os.WriteFile(filepath.Join(tarDir, "sub", "some-file"), []byte("some-file-content"), os.ModePerm)
				Expect(err).NotTo(HaveOccurred())

				err = os.WriteFile(filepath.Join(tarDir, "other-file"), []byte("other-file-content"), os.ModePerm)
				Expect(err).NotTo(HaveOccurred())

				tarBuffer = new(bytes.Buffer)
			})

			JustBeforeEach(func() {
				streamInRequest, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-in?path=%s", myVolume.Handle, "dest-path"), tarBuffer)
				Expect(err).NotTo(HaveOccurred())
				streamInRequest.Header.Set("Content-Encoding", encoding)
				streamInResp := client.do(streamInRequest)
				Expect(streamInResp.StatusCode).To(Equal(204))

				tarContentsPath := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "dest-path")
				Expect(tarContentsPath).To(BeADirectory())
			})

			Context("when using gzip encoding", func() {
				BeforeEach(func() {
					err := tgzfs.Compress(tarBuffer, tarDir, ".")
					Expect(err).NotTo(HaveOccurred())
					encoding = string(baggageclaim.GzipEncoding)
				})

				It("creates a tar", func() {
					request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-out?path=%s", myVolume.Handle, "dest-path"), nil)
					Expect(err).NotTo(HaveOccurred())
					request.Header.Set("Accept-Encoding", string(baggageclaim.GzipEncoding))
					resp := client.do(request)
					Expect(resp.StatusCode).To(Equal(200))

					unpackedDir := filepath.Join(tempDir, "unpacked-dir")
					err = os.MkdirAll(unpackedDir, os.ModePerm)
					Expect(err).NotTo(HaveOccurred())
					defer os.RemoveAll(unpackedDir)

					err = tgzfs.Extract(resp.Body, unpackedDir)
					Expect(err).NotTo(HaveOccurred())

					fileInfo, err := os.Stat(filepath.Join(unpackedDir, "other-file"))
					Expect(err).NotTo(HaveOccurred())
					Expect(fileInfo.IsDir()).To(BeFalse())
					Expect(fileInfo.Size()).To(Equal(int64(len("other-file-content"))))

					contents, err := os.ReadFile(filepath.Join(unpackedDir, "other-file"))
					Expect(err).NotTo(HaveOccurred())
					Expect(string(contents)).To(Equal("other-file-content"))

					dirInfo, err := os.Stat(filepath.Join(unpackedDir, "sub"))
					Expect(err).NotTo(HaveOccurred())
					Expect(dirInfo.IsDir()).To(BeTrue())

					fileInfo, err = os.Stat(filepath.Join(unpackedDir, "sub/some-file"))
					Expect(err).NotTo(HaveOccurred())
					Expect(fileInfo.IsDir()).To(BeFalse())
					Expect(fileInfo.Size()).To(Equal(int64(len("some-file-content"))))

					contents, err = os.ReadFile(filepath.Join(unpackedDir, "sub/some-file"))
					Expect(err).NotTo(HaveOccurred())
					Expect(string(contents)).To(Equal("some-file-content"))
				})
			})

			Context("when using zstd encoding", func() {
				BeforeEach(func() {
					zstdWriter, err := zstd.NewWriter(tarBuffer)
					Expect(err).ToNot(HaveOccurred())
					err = tarfs.Compress(zstdWriter, tarDir, ".")
					Expect(err).NotTo(HaveOccurred())
					zstdWriter.Close()
					encoding = string(baggageclaim.ZstdEncoding)
				})

				It("creates a tar", func() {
					request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-out?path=%s", myVolume.Handle, "dest-path"), nil)
					Expect(err).NotTo(HaveOccurred())
					request.Header.Set("Accept-Encoding", string(baggageclaim.ZstdEncoding))
					resp := client.do(request)
					Expect(resp.StatusCode).To(Equal(200))

					unpackedDir := filepath.Join(tempDir, "unpacked-dir")
					err = os.MkdirAll(unpackedDir, os.ModePerm)
					Expect(err).NotTo(HaveOccurred())
					defer os.RemoveAll(unpackedDir)

					tarByteReader, err := zstd.NewReader(resp.Body)
					Expect(err).NotTo(HaveOccurred())
					defer tarByteReader.Close()
					err = tarfs.Extract(tarByteReader, unpackedDir)
					Expect(err).NotTo(HaveOccurred())
					fileInfo, err := os.Stat(filepath.Join(unpackedDir, "other-file"))
					Expect(err).NotTo(HaveOccurred())
					Expect(fileInfo.IsDir()).To(BeFalse())
					Expect(fileInfo.Size()).To(Equal(int64(len("other-file-content"))))

					contents, err := os.ReadFile(filepath.Join(unpackedDir, "other-file"))
					Expect(err).NotTo(HaveOccurred())
					Expect(string(contents)).To(Equal("other-file-content"))

					dirInfo, err := os.Stat(filepath.Join(unpackedDir, "sub"))
					Expect(err).NotTo(HaveOccurred())
					Expect(dirInfo.IsDir()).To(BeTrue())

					fileInfo, err = os.Stat(filepath.Join(unpackedDir, "sub/some-file"))
					Expect(err).NotTo(HaveOccurred())
					Expect(fileInfo.IsDir()).To(BeFalse())
					Expect(fileInfo.Size()).To(Equal(int64(len("some-file-content"))))

					contents, err = os.ReadFile(filepath.Join(unpackedDir, "sub/some-file"))
					Expect(err).NotTo(HaveOccurred())
					Expect(string(contents)).To(Equal("some-file-content"))
				})
			})
		})

		Context("when using an unsupported encoding", func() {
			It("returns 400 when err is UnsupportedEncodingError", func() {
				request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-out", myVolume.Handle), nil)
				Expect(err).NotTo(HaveOccurred())
				request.Header.Set("Accept-Encoding", "unsupported")
				resp := client.do(request)
				Expect(resp.StatusCode).To(Equal(400))
			})
		})

		It("returns 404 when volume is not found", func() {
			resp := client.request("PUT", fmt.Sprintf("/volumes/%s/stream-out", "invalid-handle"), nil)
			Expect(resp.StatusCode).To(Equal(404))
		})
	})

	Describe("updating a volume", func() {
		It("can have it's properties updated", func() {
			body := &bytes.Buffer{}

			err := json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
				Handle: "some-handle",
				Strategy: encStrategy(map[string]string{
					"type": "empty",
				}),
				Properties: baggageclaim.VolumeProperties{
					"property-name": "property-val",
				},
			})
			Expect(err).NotTo(HaveOccurred())

			resp := client.request("POST", "/volumes", body)
			Expect(resp.StatusCode).To(Equal(201))

			resp = client.request("GET", "/volumes?property-name=property-val", nil)
			Expect(resp.StatusCode).To(Equal(200))

			var volumes volume.Volumes
			err = json.NewDecoder(resp.Body).Decode(&volumes)
			Expect(err).NotTo(HaveOccurred())
			Expect(volumes).To(HaveLen(1))

			err = json.NewEncoder(body).Encode(baggageclaim.PropertyRequest{
				Value: "other-val",
			})
			Expect(err).NotTo(HaveOccurred())

			resp = client.request("PUT", fmt.Sprintf("/volumes/%s/properties/property-name", volumes[0].Handle), body)
			Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
			Expect(resp.Body.String()).To(BeEmpty())

			resp = client.request("GET", "/volumes?property-name=other-val", nil)
			Expect(resp.StatusCode).To(Equal(200))

			err = json.NewDecoder(resp.Body).Decode(&volumes)
			Expect(err).NotTo(HaveOccurred())

			Expect(volumes).To(HaveLen(1))
		})

	})

	Describe("destroying a volume", func() {
		It("can be destroyed", func() {
			body := &bytes.Buffer{}

			err := json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
				Handle: "some-handle",
				Strategy: encStrategy(map[string]string{
					"type": "empty",
				}),
			})
			Expect(err).NotTo(HaveOccurred())

			resp := client.request("POST", "/volumes", body)
			Expect(resp.StatusCode).To(Equal(201))

			var createdVolume volume.Volume
			err = json.NewDecoder(resp.Body).Decode(&createdVolume)
			Expect(err).NotTo(HaveOccurred())

			resp = client.request("DELETE", fmt.Sprintf("/volumes/%s", createdVolume.Handle), nil)
			Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
			Expect(resp.Body.String()).To(BeEmpty())

			resp = client.request("GET", "/volumes", body)
			Expect(resp.StatusCode).To(Equal(200))

			var volumes volume.Volumes
			err = json.NewDecoder(resp.Body).Decode(&volumes)
			Expect(err).NotTo(HaveOccurred())
			Expect(volumes).To(HaveLen(0))
		})
	})

	Describe("destroying volumes", func() {
		It("can be destroyed", func() {
			for i := 1; i < 3; i++ {
				body := &bytes.Buffer{}
				err := json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
					Handle: fmt.Sprintf("some-handle-%d", i),
					Strategy: encStrategy(map[string]string{
						"type": "empty",
					}),
				})
				Expect(err).NotTo(HaveOccurred())

				resp := client.request("POST", "/volumes", body)
				Expect(resp.StatusCode).To(Equal(201))
			}

			resp := client.request("GET", "/volumes", nil)
			Expect(resp.StatusCode).To(Equal(200))

			var volumes volume.Volumes
			err := json.NewDecoder(resp.Body).Decode(&volumes)
			Expect(err).NotTo(HaveOccurred())
			Expect(volumes).To(HaveLen(2))

			body := &bytes.Buffer{}
			err = json.NewEncoder(body).Encode([]string{"some-handle-1", "some-handle-2", "some-handle-3"})
			Expect(err).NotTo(HaveOccurred())

			resp = client.request("DELETE", "/volumes/destroy", body)
			Expect(resp.StatusCode).To(Equal(204))

			resp = client.request("GET", "/volumes", nil)
			Expect(resp.StatusCode).To(Equal(200))

			var volumes1 volume.Volumes
			err = json.NewDecoder(resp.Body).Decode(&volumes1)
			Expect(err).NotTo(HaveOccurred())
			Expect(volumes1).To(HaveLen(0))
		})
	})

	Describe("creating a volume", func() {
		var (
			resp *apiResponse
			body io.ReadWriter
		)

		JustBeforeEach(func() {
			resp = client.request("POST", "/volumes", body)
		})

		Context("when there are properties given", func() {
			var properties baggageclaim.VolumeProperties

			Context("with valid properties", func() {
				BeforeEach(func() {
					properties = baggageclaim.VolumeProperties{
						"property-name": "property-value",
					}

					body = &bytes.Buffer{}
					_ = json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
						Handle: "some-handle",
						Strategy: encStrategy(map[string]string{
							"type": "empty",
						}),
						Properties: properties,
					})
				})

				It("creates the properties file", func() {
					var response volume.Volume
					err := json.NewDecoder(resp.Body).Decode(&response)
					Expect(err).NotTo(HaveOccurred())

					propertiesPath := filepath.Join(volumeDir, "live", response.Handle, "properties.json")
					Expect(propertiesPath).To(BeAnExistingFile())

					propertiesContents, err := os.ReadFile(propertiesPath)
					Expect(err).NotTo(HaveOccurred())

					var storedProperties baggageclaim.VolumeProperties
					err = json.Unmarshal(propertiesContents, &storedProperties)
					Expect(err).NotTo(HaveOccurred())

					Expect(storedProperties).To(Equal(properties))
				})

				It("returns the properties in the response", func() {
					Expect(resp.Body).To(ContainSubstring(`"property-name":"property-value"`))
				})
			})
		})

		Context("when there are no properties given", func() {
			BeforeEach(func() {
				body = &bytes.Buffer{}
				_ = json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
					Handle: "some-handle",
					Strategy: encStrategy(map[string]string{
						"type": "empty",
					}),
				})
			})

			It("writes a nice JSON", func() {
				Expect(resp.Body).To(ContainSubstring(`"path":`))
				Expect(resp.Body).To(ContainSubstring(`"handle":"some-handle"`))
			})

			Context("when handle is not provided in request", func() {
				BeforeEach(func() {
					body = &bytes.Buffer{}
					_ = json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
						Strategy: encStrategy(map[string]string{
							"type": "empty",
						}),
					})
				})

				It("generates a handle", func() {
					Expect(resp.Body).To(ContainSubstring(`"path":`))
					uuidV4Regexp := `[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[0-9a-f]{4}-[0-9a-f]{12}`
					Expect(resp.Body).To(MatchRegexp(`"handle":"` + uuidV4Regexp + `"`))
				})
			})

			Context("when invalid JSON is submitted", func() {
				BeforeEach(func() {
					body = bytes.NewBufferString("{{{{{{")
				})

				It("returns a 400 Bad Request response", func() {
					Expect(resp.StatusCode).To(Equal(http.StatusBadRequest))
				})

				It("writes a nice JSON response", func() {
					Expect(resp.Body).To(ContainSubstring(`"error":`))
				})

				It("does not create a volume", func() {
					getResp := client.request("GET", "/volumes", nil)
					Expect(getResp.Body).To(MatchJSON("[]"))
				})
			})

			Context("when no strategy is submitted", func() {
				BeforeEach(func() {
					body = bytes.NewBufferString("{}")
				})

				It("returns a 422 Unprocessable Entity response", func() {
					Expect(resp.StatusCode).To(Equal(422))
				})

				It("writes a nice JSON response", func() {
					Expect(resp.Body).To(ContainSubstring(`"error":`))
				})

				It("does not create a volume", func() {
					getResp := client.request("GET", "/volumes", nil)
					Expect(getResp.Body).To(MatchJSON("[]"))
				})
			})

			Context("when an unrecognized strategy is submitted", func() {
				BeforeEach(func() {
					body = &bytes.Buffer{}
					_ = json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
						Handle: "some-handle",
						Strategy: encStrategy(map[string]string{
							"type": "grime",
						}),
					})
				})

				It("returns a 422 Unprocessable Entity response", func() {
					Expect(resp.StatusCode).To(Equal(422))
				})

				It("writes a nice JSON response", func() {
					Expect(resp.Body).To(ContainSubstring(`"error":`))
				})

				It("does not create a volume", func() {
					getResp := client.request("GET", "/volumes", nil)
					Expect(getResp.Body).To(MatchJSON("[]"))
				})
			})

			Context("when the strategy is cow but not parent volume is provided", func() {
				BeforeEach(func() {
					body = &bytes.Buffer{}
					_ = json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
						Handle: "some-handle",
						Strategy: encStrategy(map[string]string{
							"type": "cow",
						}),
					})
				})

				It("returns a 422 Unprocessable Entity response", func() {
					Expect(resp.StatusCode).To(Equal(422))
				})

				It("writes a nice JSON response", func() {
					Expect(resp.Body).To(ContainSubstring(`"error":`))
				})

				It("does not create a volume", func() {
					getResp := client.request("GET", "/volumes", nil)
					Expect(getResp.Body).To(MatchJSON("[]"))
				})
			})

			Context("when the strategy is cow and the parent volume does not exist", func() {
				BeforeEach(func() {
					body = &bytes.Buffer{}
					_ = json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
						Strategy: encStrategy(map[string]string{
							"type":   "cow",
							"volume": "#pain",
						}),
					})
				})

				It("returns a 422 Unprocessable Entity response", func() {
					Expect(resp.StatusCode).To(Equal(422))
				})

				It("writes a nice JSON response", func() {
					Expect(resp.Body).To(ContainSubstring(`"error":`))
				})

				It("does not create a volume", func() {
					getResp := client.request("GET", "/volumes", nil)
					Expect(getResp.Body).To(MatchJSON("[]"))
				})
			})
		})
	})

	Describe("creating a volume asynchronously", func() {
		It("returns a volume future", func() {
			body := &bytes.Buffer{}
			err := json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
				Handle: "some-handle-1",
				Strategy: encStrategy(map[string]string{
					"type": "empty",
				}),
			})
			Expect(err).NotTo(HaveOccurred())

			resp := client.request("POST", "/volumes-async", body)

			Expect(resp.StatusCode).To(Equal(201))

			var volumeFuture baggageclaim.VolumeFutureResponse
			err = json.NewDecoder(resp.Body).Decode(&volumeFuture)
			Expect(err).NotTo(HaveOccurred())
			Expect(volumeFuture.Handle).To(Equal("some-handle-1"))
		})

		Context("after creating a future", func() {
			It("returns a volume as soon as it has been created", func() {
				body := &bytes.Buffer{}
				err := json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
					Handle: "some-handle-2",
					Strategy: encStrategy(map[string]string{
						"type": "empty",
					}),
				})
				Expect(err).NotTo(HaveOccurred())

				resp := client.request("POST", "/volumes-async", body)

				Expect(resp.StatusCode).To(Equal(201))

				var volumeFuture baggageclaim.VolumeFutureResponse
				err = json.NewDecoder(resp.Body).Decode(&volumeFuture)
				Expect(err).NotTo(HaveOccurred())

				resp = client.request("GET", "/volumes-async/"+volumeFuture.Handle, nil)

				Expect(resp.StatusCode).To(SatisfyAny(Equal(204), Equal(200)))

				Eventually(func() *apiResponse {
					return client.request("GET", "/volumes-async/"+volumeFuture.Handle, nil)
				}).Should(SatisfyAll(
					WithTransform(func(resp *apiResponse) int { return resp.StatusCode }, Equal(200)),
					WithTransform(func(resp *apiResponse) baggageclaim.VolumeResponse {
						var volumeResponse baggageclaim.VolumeResponse
						err := json.NewDecoder(resp.Body).Decode(&volumeResponse)
						Expect(err).NotTo(HaveOccurred())
						return volumeResponse
					}, Equal(baggageclaim.VolumeResponse{
						Handle:     "some-handle-2",
						Path:       filepath.Join(volumeDir, "live", "some-handle-2", "volume"),
						Properties: nil,
					})),
				))
			})

			It("can be canceled", func() {
				body := &bytes.Buffer{}
				err := json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
					Handle: "some-handle-3",
					Strategy: encStrategy(map[string]string{
						"type": "empty",
					}),
				})
				Expect(err).NotTo(HaveOccurred())

				resp := client.request("POST", "/volumes-async", body)

				Expect(resp.StatusCode).To(Equal(201))

				var volumeFuture baggageclaim.VolumeFutureResponse
				err = json.NewDecoder(resp.Body).Decode(&volumeFuture)
				Expect(err).NotTo(HaveOccurred())

				resp = client.request("DELETE", "/volumes-async/"+volumeFuture.Handle, nil)

				Expect(resp.StatusCode).To(Equal(204))
			})
		})
	})

	Describe("p2p stream tar out of a volume", func() {
		var (
			myVolume    volume.Volume
			encoding    string
			otherWorker *httptest.Server
		)

		JustBeforeEach(func() {
			// Init a fake remote worker
			otherWorker = workers.NewServer(handler)

			// Create a volume to stream out
			body := &bytes.Buffer{}
			err := json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
				Handle: "some-handle",
				Strategy: encStrategy(map[string]string{
					"type": "empty",
				}),
			})
			Expect(err).NotTo(HaveOccurred())
			resp := client.request("POST", "/volumes", body)
			Expect(resp.StatusCode).To(Equal(http.StatusCreated))

			err = json.NewDecoder(resp.Body).Decode(&myVolume)
			Expect(err).NotTo(HaveOccurred())
		})

		It("does not upload volume data to an untrusted worker", func() {
			received := make(chan struct{}, 1)
			untrusted := mtlstest.New().NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received <- struct{}{}
				w.WriteHeader(http.StatusNoContent)
			}))
			streamInURL := untrusted.URL + "/volumes/dest/stream-in"
			resp := client.streamP2pOut(myVolume.Handle, ".", streamInURL, "gzip")
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			Expect(resp.Body.String()).To(ContainSubstring("certificate signed by unknown authority"))
			Expect(received).NotTo(Receive())
		})

		It("does not follow a redirect to a plaintext destination", func() {
			redirect := workers.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", "http://"+r.Host+"/volumes/dest/stream-in")
				w.WriteHeader(http.StatusFound)
			}))
			streamInURL := redirect.URL + "/volumes/dest/stream-in"
			resp := client.streamP2pOut(myVolume.Handle, ".", streamInURL, "gzip")
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			Expect(resp.Body.String()).To(ContainSubstring("p2p-stream-in 302"))
		})

		It("returns an error when source path is invalid", func() {
			streamInP2pURL := fmt.Sprintf("%s/volumes/%s/stream-in?path=dest-path", otherWorker.URL, myVolume.Handle)
			resp := client.streamP2pOut(myVolume.Handle, "bogus-path", streamInP2pURL, "gzip")

			Expect(resp.StatusCode).To(Equal(200)) // status code should always be 200, error is in body
			Expect(resp.Body.String()).To(MatchRegexp("failed to stream p2p out from volume: .*: (no such file or directory|The system cannot find the file specified)"))
		})

		DescribeTable("rejects invalid streamInURL values", func(streamInURL string) {
			resp := client.streamP2pOut(myVolume.Handle, ".", streamInURL, "gzip")
			Expect(resp.StatusCode).To(Equal(http.StatusBadRequest))
			Expect(resp.Body).To(MatchJSON(`{"error":"invalid stream in URL"}`))
		},
			Entry("returns an error when url has no scheme",
				"127.0.0.1:7788/volumes/some-handle/stream-in?path=dest-path",
			),
			Entry("rejects plaintext destinations",
				"http://127.0.0.1:7788/volumes/some-handle/stream-in?path=dest-path",
			),
			Entry("returns an error when url has no port",
				"https://127.0.0.1/volumes/some-handle/stream-in?path=dest-path",
			),
			Entry("returns an error when url has query params other than 'path' or 'limit'",
				"https://127.0.0.1:7788/volumes/some-handle/stream-in?foo=bar",
			),
			Entry("returns an error when url has an invalid endpoint path",
				"https://127.0.0.1:7788/foo/some-handle/bar?path=dest-path",
			),
			Entry("returns an error when url's hostname is not an ip address",
				"https://some-worker:7788/volumes/some-handle/stream-in?path=dest-path",
			),
		)

		It("accepts an HTTPS destination with path and limit parameters", func() {
			filePath := filepath.Join(myVolume.Path, "some-file")
			Expect(os.WriteFile(filePath, []byte("some-file-content"), 0644)).To(Succeed())
			streamInURL := otherWorker.URL + "/volumes/" + myVolume.Handle + "/stream-in?path=dest-path&limit=1"
			resp := client.streamP2pOut(myVolume.Handle, "some-file", streamInURL, "gzip")
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			Expect(resp.Body.String()).To(Equal("ok"))
		})

		Context("when streaming a file", func() {
			JustBeforeEach(func() {
				// Create a file in the volume.
				filePath := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "some-file")
				err := os.WriteFile(filePath, []byte("some-file-content"), os.ModePerm)
				Expect(err).ToNot(HaveOccurred())

				streamInP2pURL := fmt.Sprintf("%s/volumes/%s/stream-in?path=dest-path", otherWorker.URL, myVolume.Handle)
				streamP2pOutResp := client.streamP2pOut(myVolume.Handle, "some-file", streamInP2pURL, encoding)
				Expect(streamP2pOutResp.StatusCode).To(Equal(200))
				Expect(strings.TrimSpace(streamP2pOutResp.Body.String())).To(Equal("ok"))

				destContentsPath := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "dest-path", "some-file")
				Expect(destContentsPath).To(BeAnExistingFile())
				Expect(os.ReadFile(destContentsPath)).To(Equal([]byte("some-file-content")))
			})

			Context("when using gzip encoding", func() {
				BeforeEach(func() {
					encoding = string(baggageclaim.GzipEncoding)
				})

				It("should succeed", func() {
					// tests are in JustBeforeEach
				})
			})

			Context("when using zstd encoding", func() {
				BeforeEach(func() {
					encoding = string(baggageclaim.ZstdEncoding)
				})

				It("should succeed", func() {
					// tests are in JustBeforeEach
				})
			})
		})

		Context("when streaming a directory", func() {
			JustBeforeEach(func() {
				// Create a dir and a few files under the dir in the volume.
				path := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "some-dir")
				err := os.MkdirAll(filepath.Join(path, "sub"), os.ModePerm)
				Expect(err).NotTo(HaveOccurred())
				err = os.WriteFile(filepath.Join(path, "sub", "some-file"), []byte("some-file-content"), os.ModePerm)
				Expect(err).NotTo(HaveOccurred())
				err = os.WriteFile(filepath.Join(path, "other-file"), []byte("other-file-content"), os.ModePerm)
				Expect(err).NotTo(HaveOccurred())

				streamInP2pURL := fmt.Sprintf("%s/volumes/%s/stream-in?path=dest-path", otherWorker.URL, myVolume.Handle)
				streamP2pOutResp := client.streamP2pOut(myVolume.Handle, "some-dir", streamInP2pURL, encoding)
				Expect(streamP2pOutResp.StatusCode).To(Equal(200))
				Expect(strings.TrimSpace(streamP2pOutResp.Body.String())).To(Equal("ok"))

				someContentsPath := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "dest-path", "sub", "some-file")
				Expect(someContentsPath).To(BeAnExistingFile())
				Expect(os.ReadFile(someContentsPath)).To(Equal([]byte("some-file-content")))

				otherContentsPath := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "dest-path", "other-file")
				Expect(otherContentsPath).To(BeAnExistingFile())
				Expect(os.ReadFile(otherContentsPath)).To(Equal([]byte("other-file-content")))
			})

			Context("when using gzip encoding", func() {
				BeforeEach(func() {
					encoding = string(baggageclaim.GzipEncoding)
				})
				It("should succeed", func() {
					// real tests are in JustBeforeEach
				})
			})

			Context("when using zstd encoding", func() {
				BeforeEach(func() {
					encoding = string(baggageclaim.ZstdEncoding)
				})
				It("should succeed", func() {
					// real tests are in JustBeforeEach
				})
			})
		})
	})

	Describe("get p2p url", func() {
		var resp *apiResponse
		JustBeforeEach(func() {
			resp = client.request("GET", "/p2p-url", nil)
		})

		Context("when a valid interface name is given", func() {
			BeforeEach(func() {
				networkInterface = "lo"
				if runtime.GOOS == "windows" {
					networkInterface = "Loopback"
				}
			})

			It("returns an IPv4 URL by default", func() {
				Expect(resp.StatusCode).To(Equal(200))
				Expect(resp.Body.String()).To(Equal("https://127.0.0.1:7766"))
			})

			Context("when IPv6 is selected", func() {
				BeforeEach(func() {
					addrs, err := net.InterfaceAddrs()
					Expect(err).NotTo(HaveOccurred())
					if !slices.ContainsFunc(addrs, func(addr net.Addr) bool {
						ip, ok := addr.(*net.IPNet)
						return ok && ip.IP.Equal(net.IPv6loopback)
					}) {
						Skip("IPv6 loopback is unavailable")
					}

					interfaceFamily = 6
				})

				It("brackets the IPv6 address in the URL", func() {
					Expect(resp.StatusCode).To(Equal(http.StatusOK))
					Expect(resp.Body.String()).To(Equal("https://[::1]:7766"))
				})
			})
		})

		Context("when an invalid interface name is given", func() {
			BeforeEach(func() {
				networkInterface = "dummy_interface"
			})

			It("returns a url successfully", func() {
				Expect(resp.StatusCode).To(Equal(500))
			})
		})
	})

	Describe("cleanup orphaned volumes", func() {
		It("returns 204 on success", func() {
			resp := client.request("POST", "/volumes/cleanup-orphans", nil)

			Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
		})
	})
})

func encStrategy(strategy map[string]string) *json.RawMessage {
	bytes, err := json.Marshal(strategy)
	Expect(err).NotTo(HaveOccurred())

	msg := json.RawMessage(bytes)

	return &msg
}
