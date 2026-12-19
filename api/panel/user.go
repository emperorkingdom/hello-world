package panel

import (
	"fmt"
	"io"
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

// maxDrainBytes caps how much of an unread response body tail is
// discarded to make the connection reusable. The legitimate tail is
// tiny (the closing brace / fields after "users", or nothing for
// msgpack); the cap only guards against a panel streaming an
// endless body, in which case the connection is simply closed.
const maxDrainBytes = 4 << 20

// drainAndClose discards the unread tail of body and closes it.
// GetUserList streams the decode and stops at the end of the users
// array/object, so without draining, net/http cannot return the
// connection to the idle pool (it only slurps up to 2KB on Close)
// and every pull paid a fresh TCP+TLS handshake despite resty's
// keep-alive transport.
func drainAndClose(body io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, maxDrainBytes))
	_ = body.Close()
}

// GetUserList will pull user from v2board
func (c *Client) GetUserList() ([]UserInfo, error) {
	const path = "/api/v1/server/UniProxy/user"
	r, err := c.client.R().
		SetHeader("If-None-Match", c.getUserEtag()).
		SetHeader("X-Response-Format", "msgpack").
		SetDoNotParseResponse(true).
		Get(path)
	if r == nil || r.RawResponse == nil {
		if err != nil {
			return nil, fmt.Errorf("request %s failed: %s", c.assembleURL(path), redactToken(err.Error()))
		}
		return nil, fmt.Errorf("received nil response or raw response")
	}
	defer drainAndClose(r.RawResponse.Body)

	if err != nil {
		return nil, fmt.Errorf("request %s failed: %s", c.assembleURL(path), redactToken(err.Error()))
	}
	if r.StatusCode() == 304 {
		return nil, nil
	}
	if r.StatusCode() >= 400 {
		// DoNotParseResponse means checkResponse's r.Body() is
		// always empty here; read a snippet from the raw body so
		// the panel's error message is not lost. The deferred
		// drain discards the rest for connection reuse.
		snippet, _ := io.ReadAll(io.LimitReader(r.RawResponse.Body, 512))
		return nil, fmt.Errorf("request %s failed: status %d: %s",
			c.assembleURL(path), r.StatusCode(), string(snippet))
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
		users, err := decodeUsersJSON(r.RawResponse.Body)
		if err != nil {
			return nil, err
		}
		userlist.Users = users
	}
	c.setUserEtag(r.Header().Get("ETag"))
	return userlist.Users, nil
}

// decodeUsersJSON streams the top-level object looking for the
// "users" key, skipping other values wholesale. The previous token
// scan stopped at the first "users" string anywhere in the stream,
// so a preceding field like {"message":"users",...} or a nested
// object with a "users" key broke (or hijacked) the decode. The
// returned slice is always non-nil; "users":null means empty. The
// caller drains whatever follows the users array (closing brace,
// trailing fields) for connection reuse.
func decodeUsersJSON(body io.Reader) ([]UserInfo, error) {
	dec := jsontext.NewDecoder(body)
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, fmt.Errorf("decode user list error: %w", err)
	}
	if tok.Kind() != '{' {
		return nil, fmt.Errorf(`decode user list error: expected top-level object`)
	}
	users, found, err := scanUsersObject(dec)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf(`decode user list error: no "users" field`)
	}
	return users, nil
}

// scanUsersObject scans one JSON object (its '{' already consumed)
// for a "users" array, also looking inside a nested "data" object
// (some panels wrap the payload; the old token scan found those).
func scanUsersObject(dec *jsontext.Decoder) (users []UserInfo, found bool, err error) {
	users = []UserInfo{}
	for dec.PeekKind() != '}' {
		key, err := dec.ReadToken()
		if err != nil {
			return nil, false, fmt.Errorf("decode user list error: %w", err)
		}
		if key.Kind() == '"' && key.String() == "data" && dec.PeekKind() == '{' {
			if _, err := dec.ReadToken(); err != nil { // consume '{'
				return nil, false, fmt.Errorf("decode user list error: %w", err)
			}
			nested, nestedFound, err := scanUsersObject(dec)
			if err != nil {
				return nil, false, err
			}
			if nestedFound {
				return nested, true, nil
			}
			continue
		}
		if key.Kind() != '"' || key.String() != "users" {
			if _, err := dec.ReadValue(); err != nil { // skip value
				return nil, false, fmt.Errorf("decode user list error: %w", err)
			}
			continue
		}
		tok, err := dec.ReadToken()
		if err != nil {
			return nil, false, fmt.Errorf("decode user list error: %w", err)
		}
		if tok.Kind() == 'n' {
			// "users": null is how some panels encode an empty list.
			return users, true, nil
		}
		if tok.Kind() != '[' {
			return nil, false, fmt.Errorf(`decode user list error: expected "users" array`)
		}
		for dec.PeekKind() != ']' {
			val, err := dec.ReadValue()
			if err != nil {
				return nil, false, fmt.Errorf("decode user list error: read user object: %w", err)
			}
			var u UserInfo
			if err := json.Unmarshal(val, &u); err != nil {
				return nil, false, fmt.Errorf("decode user list error: unmarshal user error: %w", err)
			}
			users = append(users, u)
		}
		return users, true, nil
	}
	// Consume the closing '}' so a caller scanning an outer object
	// (the "data" wrapper case) continues at the right place.
	if _, err := dec.ReadToken(); err != nil {
		return nil, false, fmt.Errorf("decode user list error: %w", err)
	}
	return users, false, nil
}

// GetUserAlive fetches the alive_ip count for users. On failure it
// returns (nil, err): callers keep previous alive data (nil map) but
// the outage is visible in logs instead of silently swallowed.
func (c *Client) GetUserAlive() (map[int]int, error) {
	const path = "/api/v1/server/UniProxy/alivelist"
	r, err := c.client.R().
		ForceContentType("application/json").
		Get(path)
	if err = c.checkResponse(r, path, err); err != nil {
		return nil, err
	}
	alive := &AliveMap{}
	if err := json.Unmarshal(r.Body(), alive); err != nil {
		return nil, err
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
