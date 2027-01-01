package transport

import (
	"errors"
	"net/http"
)

type gardenRoundTripper struct {
	endpoint      *GardenEndpoint
	plain, secure http.RoundTripper
}

func NewGardenRoundTripper(endpoint *GardenEndpoint, plain, secure http.RoundTripper) http.RoundTripper {
	return &gardenRoundTripper{endpoint: endpoint, plain: plain, secure: secure}
}

func (c *gardenRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	endpoint, err := c.endpoint.resolve()
	if err != nil {
		return nil, err
	}
	rt := c.plain
	if endpoint.Scheme == "https" {
		rt = c.secure
	}
	if rt == nil {
		return nil, errors.New("missing Garden transport")
	}
	response, err := rt.RoundTrip(gardenRequest(request, endpoint))
	if err != nil {
		c.endpoint.invalidate(endpoint)
	}
	return response, err
}
