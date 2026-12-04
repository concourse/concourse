package integration_test

import (
	"uuid"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/concourse/concourse/v8/worker/baggageclaim"
)

var _ = Describe("Destroying", func() {
	var (
		runner *BaggageClaimRunner
		client baggageclaim.Client
	)

	BeforeEach(func() {
		runner = NewRunner(baggageClaimPath, "naive")
		runner.Start()

		client = runner.Client()
	})

	AfterEach(func() {
		runner.Stop()
		runner.Cleanup()
	})

	It("destroys volume", func() {
		createdVolume, err := client.CreateVolume(ctx, uuid.NewV4().String(), baggageclaim.VolumeSpec{})
		Expect(err).NotTo(HaveOccurred())

		Expect(runner.CurrentHandles()).To(ConsistOf(createdVolume.Handle()))

		err = createdVolume.Destroy(ctx)
		Expect(err).NotTo(HaveOccurred())

		Expect(runner.CurrentHandles()).NotTo(ConsistOf(createdVolume.Handle()))
	})
})
