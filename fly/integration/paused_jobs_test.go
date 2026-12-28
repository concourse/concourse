package integration_test

import (
	"net/http"
	"os/exec"

	"github.com/concourse/concourse/v8/atc"
	"github.com/concourse/concourse/v8/fly/ui"
	"github.com/fatih/color"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gexec"
	"github.com/onsi/gomega/ghttp"
)

var _ = Describe("Paused Jobs", func() {
	It("lists only paused jobs with their comments", func() {
		atcServer.AppendHandlers(
			ghttp.CombineHandlers(
				ghttp.VerifyRequest("GET", "/api/v1/teams/main/pipelines/pipeline/jobs"),
				ghttp.RespondWithJSONEncoded(http.StatusOK, []atc.Job{
					{Name: "job-1", Paused: true, PausedBy: "someone", PausedComment: "broken deploy"},
					{Name: "job-2", Paused: true},
					{Name: "job-3"},
				}),
			),
		)

		flyCmd := exec.Command(flyPath, "-t", targetName, "paused-jobs", "-p", "pipeline")
		sess, err := gexec.Start(flyCmd, GinkgoWriter, GinkgoWriter)
		Expect(err).NotTo(HaveOccurred())
		Eventually(sess).Should(gexec.Exit(0))

		Expect(sess.Out).To(PrintTable(ui.Table{
			Headers: ui.TableRow{
				{Contents: "name", Color: color.New(color.Bold)},
				{Contents: "paused", Color: color.New(color.Bold)},
				{Contents: "paused_by", Color: color.New(color.Bold)},
				{Contents: "paused_at", Color: color.New(color.Bold)},
				{Contents: "paused_comment", Color: color.New(color.Bold)},
			},
			Data: []ui.TableRow{
				{{Contents: "job-1"}, {Contents: "yes"}, {Contents: "someone"}, {Contents: "n/a"}, {Contents: "broken deploy"}},
				{{Contents: "job-2"}, {Contents: "yes"}, {Contents: "n/a"}, {Contents: "n/a"}, {Contents: "n/a"}},
			},
		}))
	})
})
