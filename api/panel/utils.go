package panel

import (
	"fmt"
	"strings"

	"github.com/go-resty/resty/v2"
)

// Debug set the client debug for client
func (c *Client) Debug() {
	c.client.SetDebug(true)
}

func (c *Client) assembleURL(path string) string {
	// Not path.Join: it collapses "http://" to "http:/" in the
	// error messages this is used for.
	return strings.TrimSuffix(c.APIHost, "/") + path
}

// sanitizeSnippet makes a panel error body safe to put in an error
// that ends up in the log: cap the length, redact any echoed token,
// and flatten control characters (a multi-line/binary body would
// otherwise forge extra log lines).
func sanitizeSnippet(body []byte) string {
	if len(body) > 512 {
		body = body[:512]
	}
	s := redactToken(string(body))
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

func (c *Client) checkResponse(res *resty.Response, path string, err error) error {
	if err != nil {
		return fmt.Errorf("request %s failed: %s", c.assembleURL(path), redactToken(err.Error()))
	}
	if res == nil {
		return fmt.Errorf("request %s failed: nil response", c.assembleURL(path))
	}
	// Anything outside 2xx is a failure here; 304 is handled by the
	// callers before this. Previously a 301 without Location or a
	// 204 fell through and surfaced as a confusing decode error.
	if code := res.StatusCode(); code < 200 || code >= 300 {
		return fmt.Errorf("request %s failed: status %d: %s",
			c.assembleURL(path), code, sanitizeSnippet(res.Body()))
	}
	return nil
}
