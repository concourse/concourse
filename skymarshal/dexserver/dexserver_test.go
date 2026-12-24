package dexserver_test

import (
	"context"
	"sort"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"code.cloudfoundry.org/lager/v3"
	"github.com/concourse/concourse/v8/flag"
	"github.com/concourse/concourse/v8/skymarshal/dexserver"
	store "github.com/concourse/concourse/v8/skymarshal/storage"
	"github.com/concourse/dex/server"
	"github.com/concourse/dex/storage"
	"golang.org/x/crypto/bcrypt"
)

var _ = Describe("Dex Server", func() {
	var config *dexserver.DexConfig
	var serverConfig server.Config
	var storage storage.Storage
	var logger lager.Logger
	var err error
	var expectErr bool

	BeforeEach(func() {
		logger = lager.NewLogger("dex")

		storage, err = store.NewPostgresStorage(logger, flag.PostgresConfig{
			Host:     "127.0.0.1",
			Port:     uint16(5433 + GinkgoParallelProcess()),
			User:     "postgres",
			SSLMode:  "disable",
			Database: "testdb",
		})
		Expect(err).ToNot(HaveOccurred())

		config = &dexserver.DexConfig{
			Logger:            logger,
			Storage:           storage,
			PasswordConnector: "local",
		}

		expectErr = false
	})

	AfterEach(func() {
		storage.Close()
	})

	JustBeforeEach(func() {
		serverConfig, err = dexserver.NewDexServerConfig(config)
		if expectErr {
			Expect(err).To(HaveOccurred())
		} else {
			Expect(err).ToNot(HaveOccurred())
		}
	})

	Describe("Configuration", func() {

		Context("static configuration", func() {
			BeforeEach(func() {
				config.IssuerURL = "http://example.com/"
			})

			It("configures expected values", func() {
				Expect(serverConfig.PasswordConnector).To(Equal("local"))
				Expect(serverConfig.SupportedResponseTypes).To(ConsistOf("code", "token", "id_token"))
				Expect(serverConfig.SkipApprovalScreen).To(BeTrue())
				Expect(serverConfig.Issuer).To(Equal(config.IssuerURL))
				Expect(serverConfig.Logger).NotTo(BeNil())
			})
		})

		Context("when local users are configured", func() {
			ConfiguresUsersCorrectly := func() {
				It("should configure local connector", func() {
					connectors, err := storage.ListConnectors(context.TODO())
					Expect(err).NotTo(HaveOccurred())

					Expect(connectors[0].ID).To(Equal("local"))
					Expect(connectors[0].Type).To(Equal("local"))
					Expect(connectors[0].Name).To(Equal("Username/Password"))
				})

				It("should configure local users", func() {
					passwords, err := storage.ListPasswords(context.TODO())
					Expect(err).NotTo(HaveOccurred())

					// we're adding users from a map, which is unordered
					sort.Slice(passwords, func(i, j int) bool {
						return passwords[i].Username < passwords[j].Username
					})

					Expect(passwords[0].UserID).To(Equal("some-user-0"))
					Expect(passwords[0].Username).To(Equal("some-user-0"))
					Expect(passwords[0].Email).To(Equal("some-user-0"))
					Expect(bcrypt.CompareHashAndPassword(passwords[0].Hash, []byte("some-password-0"))).NotTo(HaveOccurred())

					Expect(passwords[1].UserID).To(Equal("some-user-1"))
					Expect(passwords[1].Username).To(Equal("some-user-1"))
					Expect(passwords[1].Email).To(Equal("some-user-1"))
					Expect(bcrypt.CompareHashAndPassword(passwords[1].Hash, []byte("some-password-1"))).NotTo(HaveOccurred())
				})
			}

			Context("when the user's password is provided as a bcrypt hash", func() {
				BeforeEach(func() {
					config.Users = map[string]string{
						"some-user-0": "$2a$10$3veRX245rLrpOKrgu7jIyOEKF5Km5tY86bZql6/oTMssgPO/6XJju",
						"some-user-1": "$2a$10$31qaZYMqx7mplkLoMrpPHeF3xf5eN37Zyv3e/QdPUs6S6IqrDA9Du",
					}
				})

				ConfiguresUsersCorrectly()
			})

			Context("when the user's password is provided in plaintext", func() {
				BeforeEach(func() {
					config.Users = map[string]string{
						"some-user-0": "some-password-0",
						"some-user-1": "some-password-1",
					}
				})

				ConfiguresUsersCorrectly()

				Context("when a user's password is changed", func() {
					BeforeEach(func() {
						// First create the first config based on the parent Context
						serverConfig, err = dexserver.NewDexServerConfig(config)
						Expect(err).ToNot(HaveOccurred())

						// The final config will be created in the JustBeforeEach block
						config.Users = map[string]string{
							"some-user-0": "some-password-0",
							"some-user-1": "some-password-1-changed",
						}
					})

					It("should update the user's password", func() {
						passwords, err := storage.ListPasswords(context.TODO())
						Expect(err).NotTo(HaveOccurred())

						// we're adding users from a map, which is unordered
						sort.Slice(passwords, func(i, j int) bool {
							return passwords[i].Username < passwords[j].Username
						})

						Expect(passwords[0].UserID).To(Equal("some-user-0"))
						Expect(passwords[0].Username).To(Equal("some-user-0"))
						Expect(passwords[0].Email).To(Equal("some-user-0"))
						Expect(bcrypt.CompareHashAndPassword(passwords[0].Hash, []byte("some-password-0"))).NotTo(HaveOccurred())

						Expect(passwords[1].UserID).To(Equal("some-user-1"))
						Expect(passwords[1].Username).To(Equal("some-user-1"))
						Expect(passwords[1].Email).To(Equal("some-user-1"))
						Expect(bcrypt.CompareHashAndPassword(passwords[1].Hash, []byte("some-password-1-changed"))).NotTo(HaveOccurred())
					})
				})

				Context("when a user is then removed", func() {
					BeforeEach(func() {
						// First create the first config based on the parent Context
						serverConfig, err = dexserver.NewDexServerConfig(config)
						Expect(err).ToNot(HaveOccurred())

						// The final config will be created in the JustBeforeEach block
						config.Users = map[string]string{
							"some-user-0": "some-password-0",
						}
					})

					It("should remove the user's password", func() {
						passwords, err := storage.ListPasswords(context.TODO())
						Expect(err).NotTo(HaveOccurred())

						Expect(len(passwords)).To(Equal(1))

						Expect(passwords[0].UserID).To(Equal("some-user-0"))
						Expect(passwords[0].Username).To(Equal("some-user-0"))
						Expect(passwords[0].Email).To(Equal("some-user-0"))
						Expect(bcrypt.CompareHashAndPassword(passwords[0].Hash, []byte("some-password-0"))).NotTo(HaveOccurred())
					})
				})
			})

			Context("when not using local connector", func() {
				BeforeEach(func() {
					config.PasswordConnector = "ldap"
					config.Users = map[string]string{
						"some-user-0": "some-password-0",
					}

					expectErr = true
				})

				It("errors", func() {
					// error check happens in JustBeforeEach
				})
			})
		})

		Context("when clients are configured", func() {
			BeforeEach(func() {
				config.Clients = map[string]flag.DexClient{
					"some-client-id": {Secret: "some-client-secret"},
				}
				config.RedirectURL = "http://example.com"
			})

			It("should contain the configured clients", func() {
				clients, err := storage.ListClients(context.TODO())
				Expect(err).NotTo(HaveOccurred())
				Expect(clients).To(HaveLen(1))
				Expect(clients[0].ID).To(Equal("some-client-id"))
				Expect(clients[0].Secret).To(Equal("some-client-secret"))
				Expect(clients[0].RedirectURIs).To(ConsistOf("http://example.com"))
			})

			Context("when a client has a custom redirect URI", func() {
				BeforeEach(func() {
					config.Clients = map[string]flag.DexClient{
						"some-client-id": {Secret: "some-client-secret"},
						"mcp-client-id": {
							Secret:      "mcp-client-secret",
							RedirectURI: "https://mcp.example.com/setup/callback",
						},
					}
				})

				It("registers each client with the right redirect URIs", func() {
					clients, err := storage.ListClients(context.TODO())
					Expect(err).NotTo(HaveOccurred())
					Expect(clients).To(HaveLen(2))

					secrets := map[string]string{}
					redirectURIs := map[string][]string{}
					for _, c := range clients {
						secrets[c.ID] = c.Secret
						redirectURIs[c.ID] = c.RedirectURIs
					}

					By("registering the custom client with only its own redirect URI")
					Expect(secrets["mcp-client-id"]).To(Equal("mcp-client-secret"))
					Expect(redirectURIs["mcp-client-id"]).To(ConsistOf("https://mcp.example.com/setup/callback"))

					By("keeping the default redirect URI for clients without one")
					Expect(secrets["some-client-id"]).To(Equal("some-client-secret"))
					Expect(redirectURIs["some-client-id"]).To(ConsistOf("http://example.com"))
				})
			})
		})
	})
})
