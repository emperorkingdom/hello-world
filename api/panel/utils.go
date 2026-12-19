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
func (c *Client) checkResponse(res *resty.Response, path string, err error) error {
	if err != nil {
		return fmt.Errorf("request %s failed: %s", c.assembleURL(path), redactToken(err.Error()))
	}
	if res == nil {
		return fmt.Errorf("request %s failed: nil response", c.assembleURL(path))
	}
	if res.StatusCode() >= 400 {
		body := res.Body()
		if len(body) > 512 {
			body = body[:512]
		}
		return fmt.Errorf("request %s failed: status %d: %s", c.assembleURL(path), res.StatusCode(), string(body))
	}
	return nil
}
