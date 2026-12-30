package integration_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"code.cloudfoundry.org/lager/v3/lagertest"
	"github.com/concourse/concourse/v8/flag"
	"github.com/concourse/concourse/v8/worker/baggageclaim"
	"github.com/concourse/concourse/v8/worker/baggageclaim/baggageclaimcmd"
	"github.com/concourse/concourse/v8/worker/baggageclaim/client"
	"github.com/concourse/concourse/v8/worker/baggageclaim/internal/mtlstest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/tedsuo/ifrit"
)

var ctx = context.Background()

func TestIntegration(t *testing.T) {
	RegisterFailHandler(Fail)

	// poll less frequently
	SetDefaultEventuallyPollingInterval(100 * time.Millisecond)
	SetDefaultConsistentlyPollingInterval(100 * time.Millisecond)
	RunSpecs(t, "Baggage Claim Suite")
}

type BaggageClaimRunner struct {
	workers   *mtlstest.Workers
	process   ifrit.Process
	port      uint16
	volumeDir string
	driver    string
}

func NewRunner(driver string) *BaggageClaimRunner {
	GinkgoHelper()
	return &BaggageClaimRunner{
		workers:   mtlstest.New(),
		port:      uint16(7788 + GinkgoParallelProcess()),
		volumeDir: GinkgoT().TempDir(),
		driver:    driver,
	}
}

func (bcr *BaggageClaimRunner) Start() {
	GinkgoHelper()
	DeferCleanup(bcr.Stop)
	bcr.startProcess()
}

func (bcr *BaggageClaimRunner) startProcess() {
	GinkgoHelper()
	loopback := flag.IP{IP: net.IPv4(127, 0, 0, 1)}
	cmd := baggageclaimcmd.BaggageclaimCommand{
		CertStore:               bcr.workers.Store,
		BindIP:                  loopback,
		BindPort:                bcr.port,
		DebugBindIP:             loopback,
		DebugBindPort:           uint16(8099 + GinkgoParallelProcess()),
		VolumesDir:              flag.Dir(bcr.volumeDir),
		OverlaysDir:             filepath.Join(bcr.volumeDir, "overlays"),
		Driver:                  bcr.driver,
		P2pInterfaceNamePattern: "eth0",
		P2pInterfaceFamily:      4,
	}

	logger := lagertest.NewTestLogger("baggageclaim")
	runner, err := cmd.Runner(logger, nil)
	Expect(err).NotTo(HaveOccurred())

	bcr.process = ifrit.Background(runner)
	// Baggageclaim logs readiness without closing the outer ifrit ready channel.
	defer logger.Buffer().CancelDetects()
	select {
	case <-logger.Buffer().Detect(`baggageclaim\.listening`):
	case err := <-bcr.process.Wait():
		bcr.process = nil
		Fail(fmt.Sprintf("Baggageclaim exited before becoming ready: %v", err))
	case <-time.After(10 * time.Second):
		Fail("Timed out waiting for Baggageclaim to start")
	}
}

func (bcr *BaggageClaimRunner) Stop() {
	GinkgoHelper()
	if bcr.process == nil {
		return
	}
	bcr.process.Signal(os.Interrupt)
	select {
	case err := <-bcr.process.Wait():
		bcr.process = nil
		Expect(err).NotTo(HaveOccurred())
	case <-time.After(10 * time.Second):
		Fail("Timed out waiting for Baggageclaim to stop")
	}
}

func (bcr *BaggageClaimRunner) Bounce() {
	GinkgoHelper()
	bcr.Stop()
	bcr.startProcess()
}

func (bcr *BaggageClaimRunner) URL() string {
	return fmt.Sprintf("https://127.0.0.1:%d", bcr.port)
}

func (bcr *BaggageClaimRunner) Client() baggageclaim.Client {
	return client.New(bcr.URL(), bcr.workers.Transport)
}

func (bcr *BaggageClaimRunner) VolumeDir() string {
	return bcr.volumeDir
}

func (bcr *BaggageClaimRunner) CurrentHandles() []string {
	volumes, err := bcr.Client().ListVolumes(ctx, nil)
	Expect(err).NotTo(HaveOccurred())

	handles := []string{}

	for _, v := range volumes {
		handles = append(handles, v.Handle())
	}

	return handles
}

func writeData(volumePath string) string {
	filename := randSeq(10)
	newFilePath := filepath.Join(volumePath, filename)

	err := os.WriteFile(newFilePath, []byte(filename), 0755)
	Expect(err).NotTo(HaveOccurred())

	return filename
}

func randSeq(n int) string {
	letters := []rune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")

	b := make([]rune, n)
	for i := range b {
		b[i] = letters[rand.IntN(len(letters))]
	}
	return string(b)
}

func dataExistsInVolume(filename, volumePath string) bool {
	_, err := os.Stat(filepath.Join(volumePath, filename))
	return err == nil
}
