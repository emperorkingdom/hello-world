package panel

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/emperorkingdom/hello-world/conf"
	"github.com/go-resty/resty/v2"
)

// Panel is the interface for different panel's api.

type Client struct {
	client    *resty.Client
	APIHost   string
	APISendIP string
	Token     string
	NodeType  string
	NodeId    int
	// etagMu guards nodeEtag/userEtag/responseBodyHash: the monitor
	// goroutine reads/writes them in GetNodeInfo/GetUserList while
	// e.g. the cert-renewal goroutine calls ResetNodeEtag. It is
	// only held around the field accesses, never during a request.
	etagMu           sync.Mutex
	nodeEtag         string
	userEtag         string
	responseBodyHash [32]byte // sha256 of last applied node config body
	UserList         *UserListBody
	AliveMap         *AliveMap
}

func New(c *conf.ApiConfig) (*Client, error) {
	// Validate up front: a scheme-less ApiHost or a malformed
	// ApiSendIP otherwise fails (or silently binds the wildcard
	// address, since ParseIP returns nil) on every request.
	c.APIHost = strings.TrimSuffix(strings.TrimSpace(c.APIHost), "/")
	if u, err := url.Parse(c.APIHost); err != nil ||
		(u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid ApiHost %q: must be http(s)://host", c.APIHost)
	} else if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		// Credentials/query in ApiHost would leak into the node tag
		// (built from ApiHost, logged on every cycle) and break the
		// request paths resty joins onto the base URL.
		return nil, fmt.Errorf("invalid ApiHost %q: must not contain credentials, query or fragment", c.APIHost)
	}
	if c.NodeID <= 0 {
		// A missing/typo'd NodeID otherwise polls the panel forever
		// with node_id=0/-1 and the node never comes up, with only
		// panel-side errors in the log.
		return nil, fmt.Errorf("invalid NodeID %d: must be positive", c.NodeID)
	}
	var client *resty.Client
	if c.APISendIP != "" {
		ip := net.ParseIP(c.APISendIP)
		if ip == nil {
			return nil, fmt.Errorf("invalid ApiSendIP %q", c.APISendIP)
		}
		client = resty.NewWithLocalAddr(&net.TCPAddr{
			IP: ip,
		})
	} else {
		client = resty.New()
	}
	// Pull/push are periodic tasks: the next cycle is the natural
	// retry. Previously 30s timeout x (1+3 retries) hung a pull for
	// ~121s on a dead panel and amplified load 4x on a struggling
	// one. Cap single-attempt timeout at 10s and retry only GETs on
	// non-timeout transport errors (POSTs have no idempotency key).
	timeout := c.Timeout
	if timeout <= 0 || timeout > 10 {
		timeout = 10
	}
	client.SetTimeout(time.Duration(timeout) * time.Second)
	// Cap buffered response bodies (node config, alive list, push
	// acks): without this a broken/hostile panel could stream an
	// unbounded body into memory (a 60MB node config built 1.26M
	// audit rules / +420MB heap). 32MB is far above any legitimate
	// node config. GetUserList sets DoNotParseResponse, which
	// bypasses this limit, and enforces its own cap instead.
	client.SetResponseBodyLimit(32 << 20)
	client.SetRetryCount(1)
	client.AddRetryCondition(func(resp *resty.Response, err error) bool {
		if err == nil || resp == nil || resp.Request == nil || resp.Request.Method != "GET" {
			return false
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return false // timeout: wait for next cycle
		}
		if errors.Is(err, resty.ErrResponseBodyTooLarge) {
			return false // retrying just downloads the huge body again
		}
		return true
	})
	// resty's own logger prints retry warnings with the full URL,
	// which carries the panel token; route it through redaction.
	client.SetLogger(redactingLogger{})
	client.OnError(func(req *resty.Request, err error) {
		var v *resty.ResponseError
		if errors.As(err, &v) {
			// The error string contains the request URL, which
			// carries the panel token as a query parameter; do not
			// write it to the log.
			logrus.Error(redactToken(v.Err.Error()))
		}
	})
	client.SetBaseURL(c.APIHost)
	// Check node type
	c.NodeType = strings.ToLower(strings.TrimSpace(c.NodeType))
	switch c.NodeType {
	case "v2ray":
		c.NodeType = "vmess"
	case
		"vmess",
		"trojan",
		"shadowsocks",
		"hysteria",
		"hysteria2",
		"tuic",
		"anytls",
		"vless":
	default:
		return nil, fmt.Errorf("unsupported Node type: %s", c.NodeType)
	}
	// set params
	client.SetQueryParams(map[string]string{
		"node_type": c.NodeType,
		"node_id":   strconv.Itoa(c.NodeID),
		"token":     c.Key,
	})
	return &Client{
		client:    client,
		Token:     c.Key,
		APIHost:   c.APIHost,
		APISendIP: c.APISendIP,
		NodeType:  c.NodeType,
		NodeId:    c.NodeID,
		UserList:  &UserListBody{},
		AliveMap:  &AliveMap{},
	}, nil
}

// ResetNodeEtag forces the next GetNodeInfo to re-fetch instead of
// getting 304, used when applying a node change failed locally.
func (c *Client) ResetNodeEtag() {
	c.etagMu.Lock()
	c.nodeEtag = ""
	c.responseBodyHash = [32]byte{}
	c.etagMu.Unlock()
}

// ResetUserEtag forces the next GetUserList to re-fetch.
func (c *Client) ResetUserEtag() {
	c.etagMu.Lock()
	c.userEtag = ""
	c.etagMu.Unlock()
}

func (c *Client) getNodeEtag() string {
	c.etagMu.Lock()
	defer c.etagMu.Unlock()
	return c.nodeEtag
}

func (c *Client) getUserEtag() string {
	c.etagMu.Lock()
	defer c.etagMu.Unlock()
	return c.userEtag
}

func (c *Client) setUserEtag(etag string) {
	c.etagMu.Lock()
	c.userEtag = etag
	c.etagMu.Unlock()
}

var tokenRe = regexp.MustCompile(`token=[^&\s]*`)

type redactingLogger struct{}

func (redactingLogger) Errorf(format string, v ...interface{}) {
	logrus.Error(redactToken(fmt.Sprintf(format, v...)))
}
func (redactingLogger) Warnf(format string, v ...interface{}) {
	logrus.Warn(redactToken(fmt.Sprintf(format, v...)))
}
func (redactingLogger) Debugf(format string, v ...interface{}) {
	logrus.Debug(redactToken(fmt.Sprintf(format, v...)))
}

func redactToken(s string) string {
	return tokenRe.ReplaceAllString(s, "token=***")
}
