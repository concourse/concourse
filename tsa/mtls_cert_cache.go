package tsa

import (
	"encoding/json"
	"errors"
	"io"
	"sync"

	"github.com/concourse/concourse/v8/mtls"
)

// MTLSCertCache keeps TSA's transport and worker credentials from the last
// successful ATC refresh. Call Update before using the store.
type MTLSCertCache struct {
	store mtls.CertStore

	mu       sync.Mutex
	response []byte
}

// Store returns the live certificate store used by TSA's transports.
func (c *MTLSCertCache) Store() *mtls.CertStore {
	return &c.store
}

// Update validates the full ATC response before publishing any credentials.
func (c *MTLSCertCache) Update(data []byte) error {
	clients, servers, roots, err := mtls.UnmarshalCerts(data)
	if err != nil {
		return err
	}

	// Use the first active pair like ATC, but keep every CA during rotation.
	// MarshalCerts can only recover the CAs of the pairs it encodes.
	var response mtls.CertResponse
	if err := json.Unmarshal(data, &response); err != nil {
		return err
	}
	response.Clients = response.Clients[:1]
	response.Servers = response.Servers[:1]
	body, err := json.Marshal(response)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.store.Set(clients[0], servers[0], roots)
	c.response = body
	return nil
}

// WriteResponse sends the cached worker credentials without blocking refreshes.
func (c *MTLSCertCache) WriteResponse(w io.Writer) error {
	c.mu.Lock()
	body := c.response
	c.mu.Unlock()
	if body == nil {
		return errors.New("mTLS certificates unavailable")
	}
	_, err := w.Write(body)
	return err
}
