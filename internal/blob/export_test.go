package blob

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
)

// ErrAttemptTimeout is the cause with which an attempt that outlived
// AttemptTimeout ends.
var ErrAttemptTimeout = errAttemptTimeout

// DoForTest sends one request through do, for the methods the client has no
// method of its own for (HEAD, DELETE).
func (c *Client) DoForTest(ctx context.Context, method, key string, body []byte) (*http.Response, error) {
	return c.do(ctx, method, key, nil, body, nil)
}

// ConfigForTest returns the client's configuration with every default applied.
func ConfigForTest(c *Client) Config {
	return c.cfg
}

// TrustForTest makes the client's own transport trust pool's certificates. It
// must be called before the client's first request.
func TrustForTest(c *Client, pool *x509.CertPool) {
	c.cfg.HTTPClient.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: pool}
}
