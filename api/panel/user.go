package panel

import (
	"fmt"
	"strings"

	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/go-resty/resty/v2"
	"github.com/vmihailenco/msgpack/v5"
)

type OnlineUser struct {
	UID int
	IP  string
}

type UserInfo struct {
	Id          int    `json:"id" msgpack:"id"`
	Uuid        string `json:"uuid" msgpack:"uuid"`
	SpeedLimit  int    `json:"speed_limit" msgpack:"speed_limit"`
	DeviceLimit int    `json:"device_limit" msgpack:"device_limit"`
}

type UserListBody struct {
	Users []UserInfo `json:"users" msgpack:"users"`
}

type AliveMap struct {
	Alive map[int]int `json:"alive"`
}

// GetUserList will pull user from v2board
func (c *Client) GetUserList() ([]UserInfo, error) {
	const path = "/api/v1/server/UniProxy/user"
	r, err := c.client.R().
		SetHeader("If-None-Match", c.userEtag).
		SetHeader("X-Response-Format", "msgpack").
		SetDoNotParseResponse(true).
		Get(path)
	if r == nil || r.RawResponse == nil {
		return nil, fmt.Errorf("received nil response or raw response")
	}
	defer r.RawResponse.Body.Close()

	if r.StatusCode() == 304 {
		return nil, nil
	}

	if err = c.checkResponse(r, path, err); err != nil {
		return nil, err
	}
	// Users must start as an empty (non-nil) slice: a panel that
	// returns zero users (everyone expired / over traffic) has to be
	// distinguishable from the 304 "unchanged" case above, which
	// returns (nil, nil). Returning nil here made the monitor keep
	// the old user list forever, so expired users were never removed.
	userlist := &UserListBody{Users: []UserInfo{}}
	if strings.Contains(r.Header().Get("Content-Type"), "application/x-msgpack") {
		decoder := msgpack.NewDecoder(r.RawResponse.Body)
		if err := decoder.Decode(userlist); err != nil {
			return nil, fmt.Errorf("decode user list error: %w", err)
		}
		if userlist.Users == nil {
			userlist.Users = []UserInfo{}
		}
	} else {
		dec := jsontext.NewDecoder(r.RawResponse.Body)
		for {
			tok, err := dec.ReadToken()
			if err != nil {
				return nil, fmt.Errorf("decode user list error: %w", err)
			}
			if tok.Kind() == '"' && tok.String() == "users" {
				break
			}
		}
		tok, err := dec.ReadToken()
		if err != nil {
			return nil, fmt.Errorf("decode user list error: %w", err)
		}
		if tok.Kind() == 'n' {
			// "users": null is how some panels encode an empty list.
			c.userEtag = r.Header().Get("ETag")
			return userlist.Users, nil
		}
		if tok.Kind() != '[' {
			return nil, fmt.Errorf(`decode user list error: expected "users" array`)
		}
		for dec.PeekKind() != ']' {
			val, err := dec.ReadValue()
			if err != nil {
				return nil, fmt.Errorf("decode user list error: read user object: %w", err)
			}
			var u UserInfo
			if err := json.Unmarshal(val, &u); err != nil {
				return nil, fmt.Errorf("decode user list error: unmarshal user error: %w", err)
			}
			userlist.Users = append(userlist.Users, u)
		}
	}
	c.userEtag = r.Header().Get("ETag")
	return userlist.Users, nil
}

// GetUserAlive will fetch the alive_ip count for users
// GetUserAlive returns (nil, nil) when the fetch fails so callers keep
// the previous alive data instead of clearing device-limit state.
func (c *Client) GetUserAlive() (map[int]int, error) {
	const path = "/api/v1/server/UniProxy/alivelist"
	r, err := c.client.R().
		ForceContentType("application/json").
		Get(path)
	if err != nil || r == nil || r.StatusCode() >= 399 {
		return nil, nil
	}
	alive := &AliveMap{}
	if err := json.Unmarshal(r.Body(), alive); err != nil {
		return nil, nil
	}
	if alive.Alive == nil {
		// {"alive":null} means nobody is online; return an empty map
		// so stale device counts are cleared instead of kept forever
		// (nil is reserved for "fetch failed, keep old data").
		alive.Alive = map[int]int{}
	}
	c.AliveMap = alive
	return alive.Alive, nil
}

type UserTraffic struct {
	UID      int
	Upload   int64
	Download int64
}

// ReportUserTraffic reports the user traffic
func (c *Client) ReportUserTraffic(userTraffic []UserTraffic) error {
	data := make(map[int][]int64, len(userTraffic))
	for i := range userTraffic {
		data[userTraffic[i].UID] = []int64{userTraffic[i].Upload, userTraffic[i].Download}
	}
	const path = "/api/v1/server/UniProxy/push"
	// The push endpoint has no idempotency key: resty's automatic
	// retry would re-send the same traffic if the panel processed
	// the first attempt but the response was lost, double-counting
	// it. Disable retry for this request; the caller keeps failed
	// traffic in its pending buffer and re-reports next cycle.
	r, err := c.client.R().
		SetBody(data).
		ForceContentType("application/json").
		AddRetryCondition(func(_ *resty.Response, _ error) bool { return false }).
		Post(path)
	err = c.checkResponse(r, path, err)
	if err != nil {
		return err
	}
	return nil
}

func (c *Client) ReportNodeOnlineUsers(data *map[int][]string) error {
	const path = "/api/v1/server/UniProxy/alive"
	r, err := c.client.R().
		SetBody(data).
		ForceContentType("application/json").
		AddRetryCondition(func(_ *resty.Response, _ error) bool { return false }).
		Post(path)
	err = c.checkResponse(r, path, err)
	if err != nil {
		// Propagate the failure: returning nil here made the caller
		// log "online users reported" while the panel was unreachable
		// (observed during a panel-disconnect test), hiding the outage.
		return err
	}
	return nil
}
