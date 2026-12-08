package integration_test

import (
	"fmt"
	"net/http"
	"os/exec"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/concourse/concourse/v8/atc"
	"github.com/onsi/gomega/gbytes"
	"github.com/onsi/gomega/gexec"
	"github.com/onsi/gomega/ghttp"
	"github.com/tedsuo/rata"
)

var _ = Describe("expose-pipeline", func() {
	DescribeTable("rejects invalid instance var arguments without API requests", func(arguments []string, message string) {
		requestCount := len(atcServer.ReceivedRequests())
		flyCmd := exec.Command(flyPath, append([]string{"-t", targetName, "expose-pipeline"}, arguments...)...)

		sess, err := gexec.Start(flyCmd, GinkgoWriter, GinkgoWriter)
		Expect(err).NotTo(HaveOccurred())

		Eventually(sess).Should(gexec.Exit(1))
		Expect(sess.Err).To(gbytes.Say(message))
		Expect(atcServer.ReceivedRequests()).To(HaveLen(requestCount))
	},
		Entry("without a pipeline", []string{"-i", "branch=master"}, "pipeline"),
		Entry("with inline instance vars", []string{"-p", "awesome-pipeline/branch:master", "-i", "env=prod"}, "instance vars specified both in pipeline name and via --instance-var"),
		Entry("with a malformed pair", []string{"-p", "awesome-pipeline", "-i", "branch"}, "must be name=value"),
		Entry("with invalid YAML", []string{"-p", "awesome-pipeline", "-i", "branch=["}, "error converting YAML"),
	)

	Context("when the pipeline name is specified", func() {
		var (
			path        string
			queryParams string
			err         error
		)
		BeforeEach(func() {
			path, err = atc.Routes.CreatePathForRoute(atc.ExposePipeline, rata.Params{"pipeline_name": "awesome-pipeline", "team_name": "main"})
			Expect(err).NotTo(HaveOccurred())

			queryParams = "vars.branch=%22master%22"
		})

		DescribeTable("exposes a pipeline instance using flags", func(arguments []string, query string) {
			atcServer.AppendHandlers(ghttp.CombineHandlers(
				ghttp.VerifyRequest("PUT", path, query),
				ghttp.RespondWith(http.StatusOK, nil),
			))
			flyCmd := exec.Command(flyPath, append([]string{"-t", targetName, "expose-pipeline", "-p", "awesome-pipeline"}, arguments...)...)

			sess, err := gexec.Start(flyCmd, GinkgoWriter, GinkgoWriter)
			Expect(err).NotTo(HaveOccurred())

			Eventually(sess).Should(gexec.Exit(0))
			Expect(sess.Out).To(gbytes.Say(`exposed 'awesome-pipeline/branch:master`))
		},
			Entry("short flag", []string{"-i", "branch=master"}, "vars.branch=%22master%22"),
			Entry("long flag", []string{"--instance-var", "branch=master"}, "vars.branch=%22master%22"),
			Entry("repeated YAML values", []string{"-i", "branch=master", "-i", "replicas=3", "-i", "env.region=eu"}, "vars.branch=%22master%22&vars.replicas=3&vars.env.region=%22eu%22"),
		)

		It("reports a missing pipeline instance", func() {
			atcServer.AppendHandlers(ghttp.CombineHandlers(
				ghttp.VerifyRequest("PUT", path, queryParams),
				ghttp.RespondWith(http.StatusNotFound, nil),
			))
			flyCmd := exec.Command(flyPath, "-t", targetName, "expose-pipeline", "-p", "awesome-pipeline", "-i", "branch=master")

			sess, err := gexec.Start(flyCmd, GinkgoWriter, GinkgoWriter)
			Expect(err).NotTo(HaveOccurred())

			Eventually(sess).Should(gexec.Exit(1))
			Expect(sess.Err).To(gbytes.Say(`pipeline 'awesome-pipeline/branch:master' not found`))
		})

		Context("when the pipeline exists", func() {
			BeforeEach(func() {
				atcServer.AppendHandlers(
					ghttp.CombineHandlers(
						ghttp.VerifyRequest("PUT", path, queryParams),
						ghttp.RespondWith(http.StatusOK, nil),
					),
				)
			})

			It("exposes the pipeline", func() {
				Expect(func() {
					flyCmd := exec.Command(flyPath, "-t", targetName, "expose-pipeline", "-p", "awesome-pipeline/branch:master")

					sess, err := gexec.Start(flyCmd, GinkgoWriter, GinkgoWriter)
					Expect(err).NotTo(HaveOccurred())

					Eventually(sess).Should(gbytes.Say(`exposed 'awesome-pipeline/branch:master'`))

					Eventually(sess).Should(gexec.Exit(0))
				}).To(Change(func() int {
					return len(atcServer.ReceivedRequests())
				}).By(2))
			})
		})

		Context("when the pipeline doesn't exist", func() {
			BeforeEach(func() {
				atcServer.AppendHandlers(
					ghttp.CombineHandlers(
						ghttp.VerifyRequest("PUT", path),
						ghttp.RespondWith(http.StatusNotFound, nil),
					),
				)
			})

			It("prints helpful message", func() {
				Expect(func() {
					flyCmd := exec.Command(flyPath, "-t", targetName, "expose-pipeline", "-p", "awesome-pipeline")

					sess, err := gexec.Start(flyCmd, GinkgoWriter, GinkgoWriter)
					Expect(err).NotTo(HaveOccurred())

					Eventually(sess.Err).Should(gbytes.Say(`pipeline 'awesome-pipeline' not found`))

					Eventually(sess).Should(gexec.Exit(1))
				}).To(Change(func() int {
					return len(atcServer.ReceivedRequests())
				}).By(2))
			})
		})
	})

	Context("when the pipline name is not specified", func() {
		It("errors", func() {
			Expect(func() {
				flyCmd := exec.Command(flyPath, "-t", targetName, "expose-pipeline")

				sess, err := gexec.Start(flyCmd, GinkgoWriter, GinkgoWriter)
				Expect(err).NotTo(HaveOccurred())

				Eventually(sess).Should(gexec.Exit(1))
			}).To(Change(func() int {
				return len(atcServer.ReceivedRequests())
			}).By(0))
		})
	})

	Context("when the pipeline flag is invalid", func() {
		It("fails and print invalid flag error", func() {
			flyCmd := exec.Command(flyPath, "-t", targetName, "expose-pipeline", "-p", "forbidden/pipelinename")

			sess, err := gexec.Start(flyCmd, GinkgoWriter, GinkgoWriter)
			Expect(err).NotTo(HaveOccurred())

			Eventually(sess).Should(gexec.Exit(1))

			Expect(sess.Err).To(gbytes.Say("error: invalid argument for flag `" + osFlag("p", "pipeline")))
		})
	})

	Context("user is NOT targeting the same team the pipeline belongs to", func() {
		team := "diff-team"
		BeforeEach(func() {
			atcServer.AppendHandlers(
				ghttp.CombineHandlers(
					ghttp.VerifyRequest("GET", fmt.Sprintf("/api/v1/teams/%s", team)),
					ghttp.RespondWithJSONEncoded(http.StatusOK, atc.Team{
						Name: team,
					}),
				),
			)
		})

		Context("when the pipeline name is specified", func() {
			var (
				path        string
				queryParams string
				err         error
			)
			BeforeEach(func() {
				path, err = atc.Routes.CreatePathForRoute(atc.ExposePipeline, rata.Params{"pipeline_name": "awesome-pipeline", "team_name": team})
				Expect(err).NotTo(HaveOccurred())

				queryParams = "vars.branch=%22master%22"
			})

			Context("when the pipeline exists", func() {
				BeforeEach(func() {
					atcServer.AppendHandlers(
						ghttp.CombineHandlers(
							ghttp.VerifyRequest("PUT", path, queryParams),
							ghttp.RespondWith(http.StatusOK, nil),
						),
					)
				})

				It("exposes the pipeline", func() {
					Expect(func() {
						flyCmd := exec.Command(flyPath, "-t", targetName, "expose-pipeline", "-p", "awesome-pipeline/branch:master", "--team", team)

						sess, err := gexec.Start(flyCmd, GinkgoWriter, GinkgoWriter)
						Expect(err).NotTo(HaveOccurred())

						Eventually(sess).Should(gbytes.Say(`exposed 'awesome-pipeline/branch:master'`))

						Eventually(sess).Should(gexec.Exit(0))
					}).To(Change(func() int {
						return len(atcServer.ReceivedRequests())
					}).By(3))
				})
			})

			Context("when the pipeline doesn't exist", func() {
				BeforeEach(func() {
					atcServer.AppendHandlers(
						ghttp.CombineHandlers(
							ghttp.VerifyRequest("PUT", path),
							ghttp.RespondWith(http.StatusNotFound, nil),
						),
					)
				})

				It("prints helpful message", func() {
					Expect(func() {
						flyCmd := exec.Command(flyPath, "-t", targetName, "expose-pipeline", "-p", "awesome-pipeline", "--team", team)

						sess, err := gexec.Start(flyCmd, GinkgoWriter, GinkgoWriter)
						Expect(err).NotTo(HaveOccurred())

						Eventually(sess.Err).Should(gbytes.Say(`pipeline 'awesome-pipeline' not found`))

						Eventually(sess).Should(gexec.Exit(1))
					}).To(Change(func() int {
						return len(atcServer.ReceivedRequests())
					}).By(3))
				})
			})
		})
	})

})
