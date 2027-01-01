package transport

import (
	"errors"
	"net/http"

	"github.com/concourse/retryhttp"
)

type hijackableClient struct {
	endpoint      *GardenEndpoint
	plain, secure retryhttp.HijackableClient
}

func NewHijackableClient(endpoint *GardenEndpoint, plain, secure retryhttp.HijackableClient) retryhttp.HijackableClient {
	return &hijackableClient{endpoint: endpoint, plain: plain, secure: secure}
}

func (c *hijackableClient) Do(request *http.Request) (*http.Response, retryhttp.HijackCloser, error) {
	endpoint, err := c.endpoint.resolve()
	if err != nil {
		return nil, nil, err
	}
	client := c.plain
	if endpoint.Scheme == "https" {
		client = c.secure
	}
	if client == nil {
		return nil, nil, errors.New("missing Garden hijackable client")
	}
	response, hijackCloser, err := client.Do(gardenRequest(request, endpoint))
	if err != nil {
		c.endpoint.invalidate(endpoint)
	}
	return response, hijackCloser, err
}
