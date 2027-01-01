package gclient_test

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"strings"
	"time"

	"code.cloudfoundry.org/garden"
	"code.cloudfoundry.org/garden/gardenfakes"
	"code.cloudfoundry.org/garden/server"
	"code.cloudfoundry.org/lager/v3/lagertest"
	"github.com/concourse/concourse/v8/atc/db/dbfakes"
	"github.com/concourse/concourse/v8/atc/worker/gardenruntime/gclient"
	"github.com/concourse/concourse/v8/atc/worker/gardenruntime/transport/transportfakes"
	"github.com/concourse/concourse/v8/mtls"
	"github.com/concourse/retryhttp"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gbytes"
)

var _ = DescribeTableSubtree("Garden transport", func(useMTLS bool) {
	var (
		addr        string
		serverStore *mtls.CertStore
		client      gclient.Client
		container   *gardenfakes.FakeContainer
		backend     *gardenfakes.FakeBackend
	)

	BeforeEach(func() {
		backend = new(gardenfakes.FakeBackend)
		container = new(gardenfakes.FakeContainer)
		container.HandleReturns("test")
		backend.ContainersReturns([]garden.Container{container}, nil)
		backend.LookupReturns(container, nil)
		logger := lagertest.NewTestLogger("garden")
		s := server.New("tcp", "127.0.0.1:0", 0, 0, backend, logger)
		Expect(s.SetupBomberman()).To(Succeed())
		listener, err := s.Listen()
		Expect(err).NotTo(HaveOccurred())
		addr = listener.Addr().String()
		var clientStore *mtls.CertStore
		if useMTLS {
			clientStore = newCertStore()
			serverStore = mtls.NewCertStore()
			serverStore.Set(clientStore.Get())
			config := mtls.NewServerTLSConfig(serverStore)
			config.NextProtos = []string{"http/1.1"}
			listener = tls.NewListener(listener, config)
		}
		done := make(chan error, 1)
		go func() { done <- s.Serve(listener) }()
		DeferCleanup(func() {
			Expect(s.Stop()).To(Succeed())
			Eventually(done).Should(Receive(BeNil()))
		})

		worker := new(dbfakes.FakeWorker)
		worker.NameReturns("worker")
		worker.GardenAddrReturns(&addr)
		worker.GardenMTLSSupportedReturns(useMTLS)
		db := new(transportfakes.FakeTransportDB)
		db.GetWorkerReturns(worker, true, nil)
		client = gclient.NewGardenClientFactory(db, logger, worker,
			retryhttp.NewExponentialBackOffFactory(time.Second), 3*time.Second, clientStore).NewClient()
		Expect(client.Ping()).To(Succeed())
	})

	if useMTLS {
		It("rejects plaintext requests before reaching Garden", func() {
			resp, err := http.Get("http://" + addr + "/ping")
			if err == nil {
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusBadRequest))
			}
			Expect(backend.PingCallCount()).To(Equal(1))
		})

		It("rejects untrusted servers for regular and hijacked requests", func(ctx SpecContext) {
			c, err := client.Lookup("test")
			Expect(err).NotTo(HaveOccurred())
			serverStore.Set(newCertStore().Get())
			Expect(client.Ping()).To(MatchError(ContainSubstring("x509")))
			_, err = c.Run(ctx, garden.ProcessSpec{}, garden.ProcessIO{})
			Expect(err).To(MatchError(ContainSubstring("x509")))
			Expect(container.RunCallCount()).To(BeZero())
		})
	}

	DescribeTable("streams process I/O and exit status", func(ctx SpecContext, attach bool) {
		c, err := client.Lookup("test")
		Expect(err).NotTo(HaveOccurred())
		exit := make(chan int, 1)
		defer close(exit)
		proc := new(gardenfakes.FakeProcess)
		proc.IDReturns("pid")
		proc.WaitCalls(func() (int, error) { return <-exit, nil })
		container.RunReturns(proc, nil)
		container.AttachReturns(proc, nil)

		stdout, stderr := gbytes.NewBuffer(), gbytes.NewBuffer()
		streams := garden.ProcessIO{Stdin: strings.NewReader("input"), Stdout: stdout, Stderr: stderr}
		var remote garden.Process
		var local garden.ProcessIO
		if attach {
			remote, err = c.Attach(ctx, "pid", streams)
			Expect(err).NotTo(HaveOccurred())
			_, local = container.AttachArgsForCall(0)
		} else {
			remote, err = c.Run(ctx, garden.ProcessSpec{Path: "cat"}, streams)
			Expect(err).NotTo(HaveOccurred())
			_, local = container.RunArgsForCall(0)
		}
		Expect(remote.ID()).To(Equal("pid"))
		input, err := io.ReadAll(local.Stdin)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(input)).To(Equal("input"))
		_, err = io.WriteString(local.Stdout, "output")
		Expect(err).NotTo(HaveOccurred())
		_, err = io.WriteString(local.Stderr, "warning")
		Expect(err).NotTo(HaveOccurred())
		Eventually(stdout).Should(gbytes.Say("output"))
		Eventually(stderr).Should(gbytes.Say("warning"))
		exit <- 17
		status, err := remote.Wait()
		Expect(err).NotTo(HaveOccurred())
		Expect(status).To(Equal(17))
	}, Entry("Run", false), Entry("Attach", true))

	It("closes the hijacked process stream on cancellation", func() {
		c, err := client.Lookup("test")
		Expect(err).NotTo(HaveOccurred())
		exit := make(chan struct{})
		defer close(exit)
		proc := new(gardenfakes.FakeProcess)
		proc.IDReturns("pid")
		proc.WaitCalls(func() (int, error) {
			<-exit
			return 0, nil
		})
		container.RunReturns(proc, nil)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		remote, err := c.Run(ctx, garden.ProcessSpec{}, garden.ProcessIO{})
		Expect(err).NotTo(HaveOccurred())
		cancel()
		_, err = remote.Wait()
		Expect(err).To(MatchError(context.Canceled))
	})
}, Entry("mTLS", true), Entry("HTTP", false))
