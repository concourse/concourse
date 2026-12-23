//go:build linux

package api_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"uuid"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"code.cloudfoundry.org/lager/v3/lagertest"

	"github.com/concourse/concourse/v8/worker/baggageclaim"
	"github.com/concourse/concourse/v8/worker/baggageclaim/api"
	"github.com/concourse/concourse/v8/worker/baggageclaim/uidgid"
	"github.com/concourse/concourse/v8/worker/baggageclaim/volume"
	"github.com/concourse/concourse/v8/worker/baggageclaim/volume/driver"
)

var _ = Describe("Volume Server", func() {
	var (
		handler http.Handler

		volumeDir string
		tempDir   string
	)

	BeforeEach(func() {
		var err error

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

		privilegedNamespacer := &uidgid.UidNamespacer{
			Translator: uidgid.NewTranslator(uidgid.NewPrivilegedMapper()),
			Logger:     logger.Session("uid-namespacer"),
		}

		unprivilegedNamespacer := &uidgid.UidNamespacer{
			Translator: uidgid.NewTranslator(uidgid.NewUnprivilegedMapper()),
			Logger:     logger.Session("uid-namespacer"),
		}

		repo := volume.NewRepository(
			fs,
			volume.NewLockManager(),
			privilegedNamespacer,
			unprivilegedNamespacer,
			false,
		)

		strategizer := volume.NewStrategizer()

		re := regexp.MustCompile("eth0")
		handler, err = api.NewHandler(logger, strategizer, repo, re, 4, 7766)
		Expect(err).NotTo(HaveOccurred())
	})

	AfterEach(func() {
		err := os.RemoveAll(tempDir + "/*")
		Expect(err).NotTo(HaveOccurred())
	})

	DescribeTable("follows a requested file symlink during stream-out", func(p2p bool) {
		const handle = "symlink-volume"
		body := new(bytes.Buffer)
		Expect(json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
			Handle:     handle,
			Strategy:   encStrategy(map[string]string{"type": "empty"}),
			Privileged: true,
		})).To(Succeed())

		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/volumes", body))
		Expect(recorder.Code).To(Equal(http.StatusCreated))

		dataPath := filepath.Join(volumeDir, "live", handle, "volume")
		Expect(os.WriteFile(filepath.Join(dataPath, "target.txt"), []byte("file content"), 0644)).To(Succeed())
		Expect(os.Mkdir(filepath.Join(dataPath, "ci"), 0755)).To(Succeed())
		Expect(os.Symlink("../target.txt", filepath.Join(dataPath, "ci", "link.txt"))).To(Succeed())

		var archive io.Reader
		recorder = httptest.NewRecorder()
		if p2p {
			received := make(chan []byte, 1)
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, err := io.ReadAll(r.Body)
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				received <- data
				w.WriteHeader(http.StatusNoContent)
			}))
			DeferCleanup(receiver.Close)
			request := httptest.NewRequest(http.MethodPut, "/volumes/"+handle+"/stream-p2p-out?path=ci/link.txt&encoding=gzip&streamInURL="+receiver.URL+"/volumes/destination/stream-in", nil)
			handler.ServeHTTP(recorder, request)
			Expect(recorder.Code).To(Equal(http.StatusOK))
			Expect(recorder.Body.String()).To(Equal("ok"))
			var data []byte
			Expect(received).To(Receive(&data))
			archive = bytes.NewReader(data)
		} else {
			request := httptest.NewRequest(http.MethodPut, "/volumes/"+handle+"/stream-out?path=ci/link.txt", nil)
			request.Header.Set("Accept-Encoding", string(baggageclaim.GzipEncoding))
			handler.ServeHTTP(recorder, request)
			Expect(recorder.Code).To(Equal(http.StatusOK))
			archive = recorder.Body
		}

		gzipReader, err := gzip.NewReader(archive)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(gzipReader.Close)
		tarReader := tar.NewReader(gzipReader)
		header, err := tarReader.Next()
		Expect(err).NotTo(HaveOccurred())
		Expect(header.Name).To(Equal("target.txt"))
		Expect(header.Typeflag).To(Equal(byte(tar.TypeReg)))
		Expect(io.ReadAll(tarReader)).To(Equal([]byte("file content")))
	},
		Entry("directly", false),
		Entry("peer to peer", true),
	)

	Describe("streaming tar files into volumes", func() {
		var (
			myVolume     volume.Volume
			tgzBuffer    *bytes.Buffer
			isPrivileged bool
		)

		JustBeforeEach(func() {
			body := &bytes.Buffer{}

			err := json.NewEncoder(body).Encode(baggageclaim.VolumeRequest{
				Handle: uuid.NewV4().String(),
				Strategy: encStrategy(map[string]string{
					"type": "empty",
				}),
				Privileged: isPrivileged,
			})
			Expect(err).NotTo(HaveOccurred())

			request, err := http.NewRequest("POST", "/volumes", body)
			Expect(err).NotTo(HaveOccurred())

			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			Expect(recorder.Code).To(Equal(201))

			err = json.NewDecoder(recorder.Body).Decode(&myVolume)
			Expect(err).NotTo(HaveOccurred())
		})

		Context("when tar file is valid", func() {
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

			Context("when volume is not privileged", func() {
				BeforeEach(func() {
					isPrivileged = false
				})

				It("namespaces volume path", func() {
					request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-in?path=%s", myVolume.Handle, "dest-path"), tgzBuffer)
					Expect(err).NotTo(HaveOccurred())
					request.Header.Set("Content-Encoding", "gzip")
					recorder := httptest.NewRecorder()
					handler.ServeHTTP(recorder, request)
					Expect(recorder.Code).To(Equal(204))

					tarInfoPath := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "dest-path", "some-file")
					Expect(tarInfoPath).To(BeAnExistingFile())

					stat, err := os.Stat(tarInfoPath)
					Expect(err).ToNot(HaveOccurred())

					maxUID := uidgid.MustGetMaxValidUID()
					maxGID := uidgid.MustGetMaxValidGID()

					sysStat := stat.Sys().(*syscall.Stat_t)
					Expect(sysStat.Uid).To(Equal(uint32(maxUID)))
					Expect(sysStat.Gid).To(Equal(uint32(maxGID)))
				})
			})

			Context("when volume privileged", func() {
				BeforeEach(func() {
					isPrivileged = true
				})

				It("namespaces volume path", func() {
					request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-in?path=%s", myVolume.Handle, "dest-path"), tgzBuffer)
					Expect(err).NotTo(HaveOccurred())
					request.Header.Set("Content-Encoding", "gzip")
					recorder := httptest.NewRecorder()
					handler.ServeHTTP(recorder, request)
					Expect(recorder.Code).To(Equal(204))

					tarInfoPath := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "dest-path", "some-file")
					Expect(tarInfoPath).To(BeAnExistingFile())

					stat, err := os.Stat(tarInfoPath)
					Expect(err).ToNot(HaveOccurred())

					sysStat := stat.Sys().(*syscall.Stat_t)
					Expect(sysStat.Uid).To(Equal(uint32(0)))
					Expect(sysStat.Gid).To(Equal(uint32(0)))
				})
			})
		})

		Context("when tar entries carry symbolic owner names", func() {
			BeforeEach(func() {
				isPrivileged = true
				tgzBuffer = new(bytes.Buffer)
				gzWriter := gzip.NewWriter(tgzBuffer)
				tarWriter := tar.NewWriter(gzWriter)

				// Without --numeric-owner, tar resolves "root" to UID 0 on
				// extract. With the flag, the numeric 1234 is preserved as-is.
				err := tarWriter.WriteHeader(&tar.Header{
					Name:  "some-file",
					Mode:  0600,
					Size:  int64(len("file-content")),
					Uid:   1234,
					Gid:   1234,
					Uname: "root",
					Gname: "root",
				})
				Expect(err).NotTo(HaveOccurred())
				_, err = tarWriter.Write([]byte("file-content"))
				Expect(err).NotTo(HaveOccurred())

				Expect(tarWriter.Close()).To(Succeed())
				Expect(gzWriter.Close()).To(Succeed())
			})

			It("preserves numeric ownership rather than resolving names", func() {
				request, err := http.NewRequest("PUT", fmt.Sprintf("/volumes/%s/stream-in?path=%s", myVolume.Handle, "dest-path"), tgzBuffer)
				Expect(err).NotTo(HaveOccurred())
				request.Header.Set("Content-Encoding", "gzip")
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, request)
				Expect(recorder.Code).To(Equal(204))

				tarInfoPath := filepath.Join(volumeDir, "live", myVolume.Handle, "volume", "dest-path", "some-file")
				Expect(tarInfoPath).To(BeAnExistingFile())

				stat, err := os.Stat(tarInfoPath)
				Expect(err).ToNot(HaveOccurred())

				sysStat := stat.Sys().(*syscall.Stat_t)
				Expect(sysStat.Uid).To(Equal(uint32(1234)))
				Expect(sysStat.Gid).To(Equal(uint32(1234)))
			})
		})
	})
})
