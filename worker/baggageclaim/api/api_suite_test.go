package api_test

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"testing"

	"github.com/concourse/concourse/v8/worker/baggageclaim/internal/mtlstest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestAPI(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "API Suite")
}

type apiClient struct {
	baseURL *url.URL
	*http.Client
}

func startAPI(workers *mtlstest.Workers, handler http.Handler) *apiClient {
	GinkgoHelper()
	server := workers.NewServer(handler)
	baseURL, err := url.Parse(server.URL)
	Expect(err).NotTo(HaveOccurred())
	return &apiClient{baseURL: baseURL, Client: &http.Client{Transport: workers.Transport}}
}

type apiResponse struct {
	StatusCode int
	Header     http.Header
	Trailer    http.Header
	Body       *bytes.Buffer
}

func (c *apiClient) request(method, path string, body io.Reader) *apiResponse {
	GinkgoHelper()
	req, err := http.NewRequest(method, path, body)
	Expect(err).NotTo(HaveOccurred())
	return c.do(req)
}

func (c *apiClient) do(req *http.Request) *apiResponse {
	GinkgoHelper()
	req.URL = c.baseURL.ResolveReference(req.URL)
	resp, err := c.Do(req)
	Expect(err).NotTo(HaveOccurred())

	// Read to EOF before inspecting trailers.
	body := new(bytes.Buffer)
	_, err = body.ReadFrom(resp.Body)
	closeErr := resp.Body.Close()
	Expect(err).NotTo(HaveOccurred())
	Expect(closeErr).NotTo(HaveOccurred())
	return &apiResponse{StatusCode: resp.StatusCode, Header: resp.Header, Trailer: resp.Trailer, Body: body}
}

func (c *apiClient) streamP2pOut(handle, path, streamInURL, encoding string) *apiResponse {
	GinkgoHelper()
	query := url.Values{
		"path":        {path},
		"streamInURL": {streamInURL},
		"encoding":    {encoding},
	}
	return c.request(http.MethodPut, "/volumes/"+handle+"/stream-p2p-out?"+query.Encode(), nil)
}
