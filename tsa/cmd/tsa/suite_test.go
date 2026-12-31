package main_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	gclient "code.cloudfoundry.org/garden/client"
	gconn "code.cloudfoundry.org/garden/client/connection"
	gfakes "code.cloudfoundry.org/garden/gardenfakes"
	gserver "code.cloudfoundry.org/garden/server"
	"code.cloudfoundry.org/lager/v3/lagertest"
	"code.cloudfoundry.org/localip"
	"github.com/concourse/concourse/v8/atc"
	"github.com/concourse/concourse/v8/mtls"
	"github.com/concourse/concourse/v8/tsa"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gexec"
	"github.com/onsi/gomega/ghttp"
	"github.com/tedsuo/ifrit"
	ginkgomon "github.com/tedsuo/ifrit/ginkgomon_v2"
	"golang.org/x/crypto/ssh"
)

func TestIntegration(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "TSA Integration Suite")
}

var tsaPath string
var certStore *mtls.CertStore

var mtlsClients, mtlsServers []tls.Certificate
var mtlsRoots *x509.CertPool
var mtlsResponse []byte

var _ = BeforeSuite(func() {
	var err error
	tsaPath, err = gexec.Build("github.com/concourse/concourse/v8/tsa/cmd/tsa", "-ldflags", "-X 'github.com/concourse/concourse/v8/atc/worker/gardenruntime/gclient.idleConnTimeoutOverride=5s'")
	Expect(err).NotTo(HaveOccurred())

	// Start TSA after the key switch, while both CAs are still trusted.
	var cas []*x509.Certificate
	mtlsRoots = x509.NewCertPool()
	now := time.Now()
	for range 2 {
		client, server, ca, err := mtls.GenerateServerAndClientCerts(now.Add(-time.Minute), now.Add(time.Hour))
		Expect(err).NotTo(HaveOccurred())
		mtlsClients = append(mtlsClients, client)
		mtlsServers = append(mtlsServers, server)
		cas = append(cas, ca)
		mtlsRoots.AddCert(ca)
	}
	mtlsResponse, err = mtls.MarshalCertsWithCAs(mtlsClients[1], mtlsServers[1], cas)
	Expect(err).NotTo(HaveOccurred())
})

var _ = AfterSuite(func() {
	gexec.CleanupBuildArtifacts()
})

var (
	forwardHost string

	tsaPort           int
	tsaDebugPort      int
	heartbeatInterval = 1 * time.Second
	tsaProcess        ifrit.Process

	gardenRequestTimeout = 3 * time.Second

	gardenAddr  string
	fakeBackend *gfakes.FakeBackend

	gardenServer       *gserver.GardenServer
	baggageclaimServer *ghttp.Server
	atcServer          *ghttp.Server
	authServer         *ghttp.Server

	hostKeyFile    string
	hostPubKey     ssh.PublicKey
	hostPubKeyFile string

	authorizedKeysFile string

	globalKey           *rsa.PrivateKey
	globalKeyFile       string
	teamKey             *rsa.PrivateKey
	teamKeyFile         string
	teamPubKeyFile      string
	otherTeamKey        *rsa.PrivateKey
	otherTeamKeyFile    string
	otherTeamPubKeyFile string

	tsaRunner *ginkgomon.Runner
	tsaClient *tsa.Client
)

var _ = BeforeEach(func() {
	tsaPort = 9800 + GinkgoParallelProcess()
	tsaDebugPort = 9900 + GinkgoParallelProcess()

	gardenPort := 9001 + GinkgoParallelProcess()
	gardenAddr = fmt.Sprintf("127.0.0.1:%d", gardenPort)

	fakeBackend = new(gfakes.FakeBackend)

	gardenServer = gserver.New("tcp", gardenAddr, 0, 0, fakeBackend, lagertest.NewTestLogger("garden"))
	certStore = mtls.NewCertStore()
	certStore.Set(mtlsClients[0], mtlsServers[0], mtlsRoots)
	Expect(gardenServer.SetupBomberman()).To(Succeed())
	listener, err := gardenServer.Listen()
	Expect(err).NotTo(HaveOccurred())
	go func() {
		defer GinkgoRecover()
		Expect(gardenServer.Serve(tls.NewListener(listener, mtls.NewServerTLSConfig(certStore, 0)))).To(Succeed())
	}()
	Eventually(gardenClient(gardenAddr).Ping).Should(Succeed())

	// Keep Baggageclaim reachable when a spec changes Garden's trusted CAs.
	baggageclaimStore := mtls.NewCertStore()
	baggageclaimStore.Set(certStore.Get())
	baggageclaimServer = ghttp.NewUnstartedServer()
	baggageclaimServer.HTTPTestServer.TLS = mtls.NewServerTLSConfig(baggageclaimStore, 0)
	baggageclaimServer.HTTPTestServer.StartTLS()

	atcServer = ghttp.NewServer()
	authServer = ghttp.NewServer()

	authServer.AppendHandlers(ghttp.CombineHandlers(
		ghttp.VerifyRequest("POST", "/token"),
		ghttp.VerifyBasicAuth("some-client", "some-client-secret"),
		ghttp.RespondWithJSONEncoded(200, map[string]string{
			"token_type":   "bearer",
			"access_token": "access-token",
			"id_token":     "id-token",
		}),
	))

	hostKeyFile, hostPubKeyFile, _, hostPubKey = generateSSHKeypair()

	globalKeyFile, _, globalKey, _ = generateSSHKeypair()

	teamKeyFile, teamPubKeyFile, teamKey, _ = generateSSHKeypair()
	otherTeamKeyFile, otherTeamPubKeyFile, otherTeamKey, _ = generateSSHKeypair()

	authorizedKeys, err := os.CreateTemp("", "authorized-keys")
	Expect(err).NotTo(HaveOccurred())

	defer authorizedKeys.Close()

	authorizedKeysFile = authorizedKeys.Name()

	userPrivateKeyBytes, err := os.ReadFile(globalKeyFile)
	Expect(err).NotTo(HaveOccurred())

	userSigner, err := ssh.ParsePrivateKey(userPrivateKeyBytes)
	Expect(err).NotTo(HaveOccurred())

	_, err = authorizedKeys.Write(ssh.MarshalAuthorizedKey(userSigner.PublicKey()))
	Expect(err).NotTo(HaveOccurred())

	forwardHost, err = localip.LocalIP()
	Expect(err).NotTo(HaveOccurred())

	tsaCommand := exec.Command(
		tsaPath,
		"--bind-port", strconv.Itoa(tsaPort),
		"--peer-address", forwardHost,
		"--debug-bind-port", strconv.Itoa(tsaDebugPort),
		"--host-key", hostKeyFile,
		"--authorized-keys", authorizedKeysFile,
		"--team-authorized-keys", "some-team:"+teamPubKeyFile,
		"--team-authorized-keys", "some-other-team:"+otherTeamPubKeyFile,
		"--client-id", "some-client",
		"--client-secret", "some-client-secret",
		"--token-url", authServer.URL()+"/token",
		"--atc-url", atcServer.URL(),
		"--garden-request-timeout", gardenRequestTimeout.String(),
		"--heartbeat-interval", heartbeatInterval.String(),
	)

	tsaRunner = ginkgomon.New(ginkgomon.Config{
		Command:       tsaCommand,
		Name:          "tsa",
		StartCheck:    "tsa.listening",
		AnsiColorCode: "32m",
	})

	tsaClient = &tsa.Client{
		Hosts:    []string{fmt.Sprintf("127.0.0.1:%d", tsaPort)},
		HostKeys: []ssh.PublicKey{hostPubKey},

		Worker: atc.Worker{
			GardenMTLSSupported: true,
			Name:                "some-worker",

			Platform: "linux",
			Tags:     []string{"some", "tags"},

			ResourceTypes: []atc.WorkerResourceType{
				{Type: "resource-type-a", Image: "resource-image-a"},
				{Type: "resource-type-b", Image: "resource-image-b"},
			},
		},
	}

	atcServer.AppendHandlers(ghttp.CombineHandlers(
		ghttp.VerifyRequest("GET", "/api/v1/mtls"),
		ghttp.VerifyHeaderKV("Authorization", "Bearer access-token"),
		ghttp.RespondWith(200, mtlsResponse),
	))
	tsaProcess = ginkgomon.Invoke(tsaRunner)
	// Keep the startup fetch out of each command's request history.
	atcServer.Reset()
})

var _ = AfterEach(func() {
	atcServer.Close()
	authServer.Close()
	gardenServer.Stop()
	baggageclaimServer.Close()
	ginkgomon.Interrupt(tsaProcess)
})

func gardenClient(addr string) gclient.Client {
	dialer := mtls.NewClientDialer(certStore, &net.Dialer{Timeout: gardenRequestTimeout}, 0)
	return gclient.New(gconn.NewWithDialerAndLogger(func(_, _ string) (net.Conn, error) {
		return dialer.Dial("tcp", addr)
	}, lagertest.NewTestLogger("garden-client")))
}

func generateSSHKeypair() (string, string, *rsa.PrivateKey, ssh.PublicKey) {
	path, err := os.MkdirTemp("", "tsa-key")
	Expect(err).NotTo(HaveOccurred())

	privateKeyPath := filepath.Join(path, "id_rsa")
	publicKeyPath := privateKeyPath + ".pub"

	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	Expect(err).NotTo(HaveOccurred())

	privateKeyBytes := pem.EncodeToMemory(&pem.Block{
		Type:    "RSA PRIVATE KEY",
		Headers: nil,
		Bytes:   x509.MarshalPKCS1PrivateKey(privateKey),
	})

	publicKeyRsa, err := ssh.NewPublicKey(&privateKey.PublicKey)
	Expect(err).NotTo(HaveOccurred())

	publicKeyBytes := ssh.MarshalAuthorizedKey(publicKeyRsa)

	err = os.WriteFile(privateKeyPath, privateKeyBytes, 0600)
	Expect(err).NotTo(HaveOccurred())

	err = os.WriteFile(publicKeyPath, publicKeyBytes, 0600)
	Expect(err).NotTo(HaveOccurred())

	return privateKeyPath, publicKeyPath, privateKey, publicKeyRsa
}
