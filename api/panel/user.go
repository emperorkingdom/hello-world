package panel

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/go-resty/resty/v2"
	log "github.com/sirupsen/logrus"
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

// Bounds on panel-supplied user lists. A legitimate list is a few
// thousand users (~200KB); these caps are orders of magnitude above
// that and exist so a broken/hostile panel (or a MITM on an http://
// panel URL) cannot OOM the process: previously a 13-byte msgpack
// body claiming 4 billion users made the decoder try to allocate
// 160GB (fatal, unrecoverable), and a 187MB JSON list built 2M
// users / +370MB heap before anything downstream could object.
const (
	maxUserListBytes = 32 << 20
	maxUsers         = 1 << 20
	maxMsgpackDepth  = 128
)

var errUserListTooLarge = errors.New("user list response exceeds size limit")

// limitReader errors once more than the limit has been read, unlike
// io.LimitReader whose silent EOF could let a truncated stream
// decode as a valid shorter user list.
type limitReader struct {
	r    io.Reader
	left int64
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.left <= 0 {
		var b [1]byte
		n, err := l.r.Read(b[:])
		if n > 0 {
			return 0, errUserListTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > l.left {
		p = p[:l.left]
	}
	n, err := l.r.Read(p)
	l.left -= int64(n)
	return n, err
}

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
		users, err := decodeUsersMsgpack(r.RawResponse.Body)
		if err != nil {
			return nil, err
		}
		userlist.Users = users
	} else {
		users, err := decodeUsersJSON(&limitReader{r: r.RawResponse.Body, left: maxUserListBytes})
		if err != nil {
			return nil, err
		}
		userlist.Users = users
	}
	c.setUserEtag(r.Header().Get("ETag"))
	return sanitizeUsers(userlist.Users), nil
}

// sanitizeUsers drops rows that cannot be legitimate users: empty
// or absurdly long UUIDs (a multi-MB "uuid" would be copied into
// limiter/counter/core keys many times over) and duplicate UUIDs
// (ambiguous UID/traffic mapping; cores and limiter disagreed on
// which row won). Dropping the row keeps the rest of the list
// syncing; the dropped user could not authenticate sanely anyway.
func sanitizeUsers(users []UserInfo) []UserInfo {
	seen := make(map[string]struct{}, len(users))
	out := users[:0]
	dropped := 0
	for _, u := range users {
		if u.Uuid == "" || len(u.Uuid) > 1024 {
			dropped++
			continue
		}
		if _, dup := seen[u.Uuid]; dup {
			dropped++
			continue
		}
		seen[u.Uuid] = struct{}{}
		out = append(out, u)
	}
	if dropped > 0 {
		log.Warnf("panel user list: dropped %d rows with empty/oversized/duplicate uuid", dropped)
	}
	return out
}

// decodeUsersMsgpack decodes the msgpack user list manually instead
// of decoder.Decode(&UserListBody): the vmihailenco/msgpack slice
// decoder preallocates from the claimed array length and its
// alloc-limit guard is broken upstream (flags&disableAllocLimitFlag
// != 1 is always true), so a tiny body claiming billions of users
// OOM-killed the process. Here the body is size-capped, nesting
// depth is pre-validated iteratively (the library's Skip/struct
// decoding recurses, so a deeply nested unknown field could exhaust
// the goroutine stack), the claimed user count is checked before
// allocating, and a missing "users" key is an error rather than an
// empty list that would delete every user (matching the JSON path).
func decodeUsersMsgpack(body io.Reader) ([]UserInfo, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxUserListBytes+1))
	if err != nil {
		return nil, fmt.Errorf("decode user list error: %w", err)
	}
	if len(data) > maxUserListBytes {
		return nil, fmt.Errorf("decode user list error: %w", errUserListTooLarge)
	}
	if err := validateMsgpackDepth(data, maxMsgpackDepth); err != nil {
		return nil, fmt.Errorf("decode user list error: %w", err)
	}
	dec := msgpack.NewDecoder(bytes.NewReader(data))
	users, found, err := decodeUsersMsgpackMap(dec, 0)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf(`decode user list error: no "users" field`)
	}
	return users, nil
}

func decodeUsersMsgpackMap(dec *msgpack.Decoder, depth int) (users []UserInfo, found bool, err error) {
	n, err := dec.DecodeMapLen()
	if err != nil {
		return nil, false, fmt.Errorf("decode user list error: %w", err)
	}
	if n < 0 || n > 1024 {
		return nil, false, fmt.Errorf("decode user list error: invalid top-level map size %d", n)
	}
	users = []UserInfo{}
	for i := 0; i < n; i++ {
		key, err := dec.DecodeString()
		if err != nil {
			return nil, false, fmt.Errorf("decode user list error: %w", err)
		}
		switch key {
		case "users":
			m, err := dec.DecodeArrayLen()
			if err != nil {
				return nil, false, fmt.Errorf("decode user list error: %w", err)
			}
			if m == -1 { // "users": null means empty, as in JSON
				users, found = []UserInfo{}, true
				continue
			}
			if m < 0 || m > maxUsers {
				return nil, false, fmt.Errorf("decode user list error: invalid user count %d", m)
			}
			capHint := m
			if capHint > 8192 {
				capHint = 8192
			}
			users = make([]UserInfo, 0, capHint)
			for j := 0; j < m; j++ {
				var u UserInfo
				if err := dec.Decode(&u); err != nil {
					return nil, false, fmt.Errorf("decode user list error: %w", err)
				}
				users = append(users, u)
			}
			found = true
		case "data":
			// Some panels wrap the payload, as handled for JSON.
			code, err := dec.PeekCode()
			if err != nil {
				return nil, false, fmt.Errorf("decode user list error: %w", err)
			}
			if depth < 8 && (code >= 0x80 && code <= 0x8f || code == 0xde || code == 0xdf) {
				nested, nestedFound, err := decodeUsersMsgpackMap(dec, depth+1)
				if err != nil {
					return nil, false, err
				}
				if nestedFound {
					return nested, true, nil
				}
				continue
			}
			if err := dec.Skip(); err != nil {
				return nil, false, fmt.Errorf("decode user list error: %w", err)
			}
		default:
			if err := dec.Skip(); err != nil {
				return nil, false, fmt.Errorf("decode user list error: %w", err)
			}
		}
	}
	return users, found, nil
}

// validateMsgpackDepth iteratively walks the first msgpack value in
// data, rejecting nesting deeper than maxDepth and any length that
// runs past the end of the buffer. Trailing bytes after the first
// value are ignored (the caller drains them for connection reuse,
// as before). It does not build anything; the real decoder still
// validates semantics afterwards.
func validateMsgpackDepth(data []byte, maxDepth int) error {
	// stack[i] = values still expected inside container i.
	var stack []int
	pos := 0
	complete := func() bool {
		// One value finished; unwind finished containers.
		for len(stack) > 0 {
			stack[len(stack)-1]--
			if stack[len(stack)-1] > 0 {
				return false
			}
			stack = stack[:len(stack)-1]
		}
		return true // top-level value complete
	}
	for {
		if pos >= len(data) {
			return errors.New("unexpected end of msgpack data")
		}
		code := data[pos]
		pos++
		children := -1 // >=0: container with this many child values
		skip := 0      // payload bytes to skip for scalars
		readLen := func(n int) (uint32, error) {
			if pos+n > len(data) {
				return 0, errors.New("unexpected end of msgpack data")
			}
			var v uint32
			for _, b := range data[pos : pos+n] {
				v = v<<8 | uint32(b)
			}
			pos += n
			return v, nil
		}
		var err error
		switch {
		case code <= 0x7f || code >= 0xe0: // fixint
		case code >= 0x80 && code <= 0x8f: // fixmap
			children = 2 * int(code&0x0f)
		case code >= 0x90 && code <= 0x9f: // fixarray
			children = int(code & 0x0f)
		case code >= 0xa0 && code <= 0xbf: // fixstr
			skip = int(code & 0x1f)
		default:
			switch code {
			case 0xc0, 0xc2, 0xc3: // nil, false, true
			case 0xc4, 0xd9: // bin8, str8
				var v uint32
				if v, err = readLen(1); err == nil {
					skip = int(v)
				}
			case 0xc5, 0xda: // bin16, str16
				var v uint32
				if v, err = readLen(2); err == nil {
					skip = int(v)
				}
			case 0xc6, 0xdb: // bin32, str32
				var v uint32
				if v, err = readLen(4); err == nil {
					skip = int64ToSkip(v)
				}
			case 0xc7: // ext8: len + type byte
				var v uint32
				if v, err = readLen(1); err == nil {
					skip = int(v) + 1
				}
			case 0xc8: // ext16
				var v uint32
				if v, err = readLen(2); err == nil {
					skip = int(v) + 1
				}
			case 0xc9: // ext32
				var v uint32
				if v, err = readLen(4); err == nil {
					skip = int64ToSkip(v + 1)
				}
			case 0xca, 0xce, 0xd2: // float32, uint32, int32
				skip = 4
			case 0xcb, 0xcf, 0xd3: // float64, uint64, int64
				skip = 8
			case 0xcc, 0xd0: // uint8, int8
				skip = 1
			case 0xcd, 0xd1: // uint16, int16
				skip = 2
			case 0xd4:
				skip = 2 // fixext1 + type
			case 0xd5:
				skip = 3
			case 0xd6:
				skip = 5
			case 0xd7:
				skip = 9
			case 0xd8:
				skip = 17
			case 0xdc: // array16
				var v uint32
				if v, err = readLen(2); err == nil {
					children = int(v)
				}
			case 0xdd: // array32
				var v uint32
				if v, err = readLen(4); err == nil {
					children = int64ToChildren(uint64(v))
				}
			case 0xde: // map16
				var v uint32
				if v, err = readLen(2); err == nil {
					children = 2 * int(v)
				}
			case 0xdf: // map32
				var v uint32
				if v, err = readLen(4); err == nil {
					children = int64ToChildren(2 * uint64(v))
				}
			default: // 0xc1 is never used
				return fmt.Errorf("invalid msgpack code %#x", code)
			}
		}
		if err != nil {
			return err
		}
		if skip < 0 || pos+skip > len(data) {
			return errors.New("msgpack value exceeds response size")
		}
		pos += skip
		if children > 0 {
			if len(stack)+1 > maxDepth {
				return fmt.Errorf("msgpack nesting deeper than %d", maxDepth)
			}
			stack = append(stack, children)
			continue
		}
		if complete() {
			return nil
		}
	}
}

// int64ToSkip converts a claimed payload length to a skip count,
// saturating so the bounds check rejects it instead of overflowing
// int on 32-bit platforms.
func int64ToSkip(v uint32) int {
	if uint64(v) > uint64(maxUserListBytes) {
		return maxUserListBytes + 1
	}
	return int(v)
}

func int64ToChildren(v uint64) int {
	if v > uint64(maxUserListBytes) {
		// More claimed children than bytes in the whole response:
		// the walk will hit end-of-data and reject; saturate to
		// avoid int overflow.
		return maxUserListBytes + 1
	}
	return int(v)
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
		// Capture the key string before any further decoder call:
		// jsontext tokens are voided by the next call (even
		// PeekKind), and touching a voided token panics. A panel
		// reply like {"data":null} used to crash the process here.
		keyStr := ""
		if key.Kind() == '"' {
			keyStr = key.String()
		}
		if keyStr == "data" && dec.PeekKind() == '{' {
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
		if keyStr != "users" {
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
			if len(users) >= maxUsers {
				return nil, false, fmt.Errorf("decode user list error: more than %d users", maxUsers)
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
	for uid, n := range alive.Alive {
		if n < 0 {
			// A negative alive count would silently disable the
			// cross-node device limit for that user.
			alive.Alive[uid] = 0
		}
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
		// Accumulate instead of overwriting: if a UID ever appears
		// twice (duplicate panel rows), overwriting silently drops
		// one entry's traffic.
		if e, ok := data[userTraffic[i].UID]; ok {
			e[0] += userTraffic[i].Upload
			e[1] += userTraffic[i].Download
		} else {
			data[userTraffic[i].UID] = []int64{userTraffic[i].Upload, userTraffic[i].Download}
		}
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
