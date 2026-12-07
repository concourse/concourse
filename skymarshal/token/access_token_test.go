package token_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/concourse/concourse/v8/atc/atcfakes"

	"code.cloudfoundry.org/lager/v3/lagertest"
	"github.com/concourse/concourse/v8/atc/db"
	"github.com/concourse/concourse/v8/atc/db/dbfakes"
	"github.com/concourse/concourse/v8/skymarshal/token"
	"github.com/concourse/concourse/v8/skymarshal/token/tokenfakes"
	"github.com/go-jose/go-jose/v4/jwt"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Access Tokens", func() {

	Describe("StoreAccessToken", func() {
		var (
			generator              *tokenfakes.FakeGenerator
			claimsParser           *tokenfakes.FakeClaimsParser
			accessTokenFactory     *dbfakes.FakeAccessTokenFactory
			userFactory            *dbfakes.FakeUserFactory
			displayUserIdGenerator *atcfakes.FakeDisplayUserIdGenerator

			dummyLogger *lagertest.TestLogger
		)

		BeforeEach(func() {
			generator = new(tokenfakes.FakeGenerator)
			claimsParser = new(tokenfakes.FakeClaimsParser)
			accessTokenFactory = new(dbfakes.FakeAccessTokenFactory)
			userFactory = new(dbfakes.FakeUserFactory)
			displayUserIdGenerator = new(atcfakes.FakeDisplayUserIdGenerator)

			dummyLogger = lagertest.NewTestLogger("whatever")
		})

		type testCase struct {
			it string

			path       string
			statusCode int
			body       string

			parseClaimsErrors   bool
			generateTokenErrors bool
			storeTokenErrors    bool
			storeUserErrors     bool

			expectStatusCode int
			expectBody       string
		}

		for _, t := range []testCase{
			{
				it: "forwards non-token requests",

				path:       "/sky/issuer/callback",
				statusCode: 200,
				body:       "some payload",

				expectStatusCode: 200,
				expectBody:       "some payload",
			},
			{
				it: "modifies the access token",

				path:       "/sky/issuer/token",
				statusCode: 200,
				body:       `{"access_token":"123","token_type":"bearer","expires_in":1234,"id_token":"a.b.c"}`,

				expectStatusCode: 200,
				expectBody:       `{"access_token":"123abc","token_type":"bearer","expires_in":1234,"id_token":"a.b.c"}`,
			},
			{
				it: "converts RFC 8693 token-exchange responses, which have no id_token",

				path:       "/sky/issuer/token",
				statusCode: 200,
				body:       `{"access_token":"a.b.c","issued_token_type":"urn:ietf:params:oauth:token-type:access_token","token_type":"bearer","expires_in":1234}`,

				expectStatusCode: 200,
				expectBody:       `{"access_token":"123abc","token_type":"bearer","expires_in":1234,"issued_token_type":"urn:ietf:params:oauth:token-type:access_token"}`,
			},
			{
				it: "forwards failure response",

				path:       "/sky/issuer/token",
				statusCode: 418,
				body:       "i've made a huge mistake",

				expectStatusCode: 418,
				expectBody:       "i've made a huge mistake",
			},
			{
				it: "errors if parsing claims fails",

				path:       "/sky/issuer/token",
				statusCode: 200,
				body:       `{"access_token":"123","token_type":"bearer","expires_in":1234,"id_token":"invalid"}`,

				parseClaimsErrors: true,

				expectStatusCode: 500,
			},
			{
				it: "errors if generating token fails",

				path:       "/sky/issuer/token",
				statusCode: 200,
				body:       `{"access_token":"123","token_type":"bearer","expires_in":1234,"id_token":"a.b.c"}`,

				generateTokenErrors: true,

				expectStatusCode: 500,
			},
			{
				it: "errors if storing token fails",

				path:       "/sky/issuer/token",
				statusCode: 200,
				body:       `{"access_token":"123","token_type":"bearer","expires_in":1234,"id_token":"a.b.c"}`,

				storeTokenErrors: true,

				expectStatusCode: 500,
			},
			{
				it: "errors if storing user fails",

				path:       "/sky/issuer/token",
				statusCode: 200,
				body:       `{"access_token":"123","token_type":"bearer","expires_in":1234,"id_token":"a.b.c"}`,

				storeUserErrors: true,

				expectStatusCode: 500,
			},
		} {

			It(t.it, func() {
				baseHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(t.statusCode)
					w.Write([]byte(t.body))
				})
				handler := token.StoreAccessToken(dummyLogger, baseHandler, generator, claimsParser, accessTokenFactory, userFactory, displayUserIdGenerator)
				r, _ := http.NewRequest("GET", t.path, nil)
				rec := httptest.NewRecorder()

				if t.parseClaimsErrors {
					claimsParser.ParseClaimsReturns(db.Claims{}, errors.New("claims parse error"))
				}

				if t.generateTokenErrors {
					generator.GenerateAccessTokenReturns("", errors.New("generate error"))
				} else {
					generator.GenerateAccessTokenReturns("123abc", nil)
				}

				if t.storeTokenErrors {
					accessTokenFactory.CreateAccessTokenReturns(errors.New("store token error"))
				}

				if t.storeUserErrors {
					userFactory.CreateOrUpdateUserReturns(errors.New("upsert user error"))
				}

				handler.ServeHTTP(rec, r)

				result := rec.Result()
				Expect(result.StatusCode).To(Equal(t.expectStatusCode))
				Expect(rec.Body.String()).To(Equal(t.expectBody))
			})
		}

		DescribeTable("restricting fly grants",
			func(basicID, secret, form, query, wantError string) {
				called := false
				baseHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					called = true
					w.WriteHeader(http.StatusUnauthorized)
				})
				handler := token.StoreAccessToken(dummyLogger, baseHandler, generator, claimsParser, accessTokenFactory, userFactory, displayUserIdGenerator)
				r := httptest.NewRequest(http.MethodPost, "/sky/issuer/token"+query, strings.NewReader(form))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				if basicID != "" {
					r.SetBasicAuth(basicID, secret)
				}

				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, r)

				if wantError == "" {
					Expect(called).To(BeTrue())
					Expect(rec.Code).To(Equal(http.StatusUnauthorized))
					return
				}
				Expect(called).To(BeFalse())
				Expect(rec.Code).To(Equal(http.StatusBadRequest))
				Expect(rec.Header().Get("Content-Type")).To(Equal("application/json"))
				Expect(rec.Body.String()).To(MatchJSON(`{"error":"` + wantError + `"}`))
			},
			Entry("allows password with Basic auth", "fly", "Zmx5", "grant_type=password", "", ""),
			Entry("allows password with form auth", "", "", "client_id=fly&grant_type=password", "", ""),
			Entry("blocks refresh with a wrong secret", "fly", "wrong", "grant_type=refresh_token", "", "unauthorized_client"),
			Entry("blocks token exchange without a secret", "", "", "client_id=fly&grant_type=urn:ietf:params:oauth:grant-type:token-exchange", "", "unauthorized_client"),
			Entry("blocks a missing grant", "", "", "client_id=fly", "", "unauthorized_client"),
			Entry("decodes the Basic username and gives it precedence", "%66ly", "", "client_id=other&grant_type=refresh_token", "", "unauthorized_client"),
			Entry("honors another Basic client over the form client", "other", "", "client_id=fly&grant_type=refresh_token", "", ""),
			Entry("ignores a query grant", "fly", "", "grant_type=refresh_token", "?grant_type=password", "unauthorized_client"),
			Entry("allows another form client", "", "", "client_id=other&grant_type=refresh_token", "", ""),
			Entry("rejects a malformed form", "fly", "", "grant_type=%", "", "invalid_request"),
		)

		Describe("choosing the token to parse claims from", func() {
			var serveTokenResponse = func(body string) {
				baseHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(200)
					w.Write([]byte(body))
				})
				handler := token.StoreAccessToken(dummyLogger, baseHandler, generator, claimsParser, accessTokenFactory, userFactory, displayUserIdGenerator)
				r, _ := http.NewRequest("GET", "/sky/issuer/token", nil)
				generator.GenerateAccessTokenReturns("123abc", nil)
				handler.ServeHTTP(httptest.NewRecorder(), r)
			}

			It("parses claims from the id_token when present", func() {
				serveTokenResponse(`{"access_token":"123","token_type":"bearer","expires_in":1234,"id_token":"a.b.c"}`)

				Expect(claimsParser.ParseClaimsCallCount()).To(Equal(1))
				Expect(claimsParser.ParseClaimsArgsForCall(0)).To(Equal("a.b.c"))
			})

			It("parses claims from the access_token when id_token is absent (RFC 8693 token exchange)", func() {
				serveTokenResponse(`{"access_token":"x.y.z","issued_token_type":"urn:ietf:params:oauth:token-type:access_token","token_type":"bearer","expires_in":1234}`)

				Expect(claimsParser.ParseClaimsCallCount()).To(Equal(1))
				Expect(claimsParser.ParseClaimsArgsForCall(0)).To(Equal("x.y.z"))
			})
		})
	})

	Describe("Token Generation", func() {
		It("generates a token with the unix timestamp", func() {
			factory := token.Factory{}
			expectExpiry := jwt.NewNumericDate(time.Now())
			rawToken, err := factory.GenerateAccessToken(db.Claims{
				Expiry: expectExpiry,
			})
			Expect(err).ToNot(HaveOccurred())
			expiry, err := factory.ParseExpiry(rawToken)
			Expect(err).ToNot(HaveOccurred())

			Expect(expiry).To(Equal(expectExpiry.Time()))
		})
	})
})
