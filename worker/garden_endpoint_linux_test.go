package worker_test

import (
	"net"

	"github.com/concourse/concourse/v8/worker/workercmd"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeTable("Garden endpoint and advertised mTLS support", func(runtime, external, expected string, useMTLS bool) {
	cmd := workercmd.WorkerCommand{}
	cmd.Runtime = runtime
	cmd.BindIP.IP = net.ParseIP("127.0.0.1")
	cmd.BindPort = 7777
	if external != "" {
		Expect(cmd.ExternalGardenURL.UnmarshalFlag(external)).To(Succeed())
	}
	endpoint, supported := cmd.GardenEndpoint()
	Expect(endpoint.String()).To(Equal(expected))
	Expect(supported).To(Equal(useMTLS))
},
	Entry("containerd", "containerd", "", "https://127.0.0.1:7777", true),
	Entry("Houdini", "houdini", "", "https://127.0.0.1:7777", true),
	Entry("Guardian", "guardian", "", "http://127.0.0.1:7777", false),
	Entry("external HTTP", "containerd", "http://garden", "http://garden:80", false),
	Entry("external HTTPS", "houdini", "https://garden", "https://garden:443", false),
	Entry("external HTTPS with a port", "guardian", "https://garden:8888", "https://garden:8888", false),
)
