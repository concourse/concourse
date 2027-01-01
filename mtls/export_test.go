package mtls

import "time"

func (t *Transport) TLSHandshakeTimeout() time.Duration {
	return t.currentTransport().TLSHandshakeTimeout
}
