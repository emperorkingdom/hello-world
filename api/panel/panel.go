package panel

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/emperorkingdom/hello-world/conf"
	"github.com/go-resty/resty/v2"
)

// Panel is the interface for different panel's api.

type Client struct {
	client           *resty.Client
	APIHost          string
	APISendIP        string
	Token            string
	NodeType         string
	NodeId           int
	nodeEtag         string
	userEtag         string
	responseBodyHash string
	UserList         *UserListBody
	AliveMap         *AliveMap
}

func New(c *conf.ApiConfig) (*Client, error) {
	// Validate up front: a scheme-less ApiHost or a malformed
	// ApiSendIP otherwise fails (or silently binds the wildcard
	// address, since ParseIP returns nil) on every request.
	if u, err := url.Parse(c.APIHost); err != nil ||
		(u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid ApiHost %q: must be http(s)://host", c.APIHost)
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
	client.SetRetryCount(3)
	if c.Timeout > 0 {
		client.SetTimeout(time.Duration(c.Timeout) * time.Second)
	} else {
		client.SetTimeout(5 * time.Second)
	}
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
	c.NodeType = strings.ToLower(c.NodeType)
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
	c.nodeEtag = ""
	c.responseBodyHash = ""
}

// ResetUserEtag forces the next GetUserList to re-fetch.
func (c *Client) ResetUserEtag() {
	c.userEtag = ""
}

var tokenRe = regexp.MustCompile(`token=[^&\s]*`)

func redactToken(s string) string {
	return tokenRe.ReplaceAllString(s, "token=***")
}
