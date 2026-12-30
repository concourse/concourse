package integration_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/concourse/concourse/v8/worker/baggageclaim"
)

var _ = Describe("Restarting", func() {
	var (
		runner *BaggageClaimRunner
		client baggageclaim.Client
	)

	BeforeEach(func() {
		runner = NewRunner("naive")
		runner.Start()

		client = runner.Client()
	})

	It("can get volumes after Baggageclaim restarts", func() {
		createdVolume, err := client.CreateVolume(ctx, "some-handle", baggageclaim.VolumeSpec{})
		Expect(err).NotTo(HaveOccurred())

		Expect(runner.CurrentHandles()).To(ConsistOf(createdVolume.Handle()))

		runner.Bounce()

		Expect(runner.CurrentHandles()).To(ConsistOf(createdVolume.Handle()))
		volume, found, err := client.LookupVolume(ctx, createdVolume.Handle())
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(volume.Handle()).To(Equal(createdVolume.Handle()))
	})
})
