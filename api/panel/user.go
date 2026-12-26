package panel

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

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
// On early errors a bounded drain lets the HTTP transport reuse the connection.
func drainAndClose(body io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, maxDrainBytes))
	_ = body.Close()
}

// GetUserList will pull user from v2board
func (c *Client) GetUserList() ([]UserInfo, error) {
	const path = "/api/v1/server/UniProxy/user"
	req := c.client.R().
		SetHeader("X-Response-Format", "msgpack").
		SetDoNotParseResponse(true)
	if etag := c.getUserEtag(); etag != "" {
		req.SetHeader("If-None-Match", etag)
	}
	r, err := req.Get(path)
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
	if code := r.StatusCode(); code < 200 || code >= 300 {
		// DoNotParseResponse means checkResponse's r.Body() is
		// always empty here; read a snippet from the raw body so
		// the panel's error message is not lost. The deferred
		// drain discards the rest for connection reuse.
		snippet, _ := io.ReadAll(io.LimitReader(r.RawResponse.Body, 512))
		return nil, fmt.Errorf("request %s failed: status %d: %s",
			c.assembleURL(path), code, sanitizeSnippet(snippet))
	}
	// Users must start as an empty (non-nil) slice: a panel that
	// returns zero users (everyone expired / over traffic) has to be
	// distinguishable from the 304 "unchanged" case above, which
	// returns (nil, nil). Returning nil here made the monitor keep
	// the old user list forever, so expired users were never removed.
	userlist := &UserListBody{Users: []UserInfo{}}
	// Media types are case-insensitive; a panel/CDN sending
	// "Application/X-Msgpack" previously fell into the JSON decoder
	// and failed every user sync.
	if strings.Contains(strings.ToLower(r.Header().Get("Content-Type")), "msgpack") {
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

// maxDeviceLimit bounds a panel device_limit; anything larger is
// indistinguishable from unlimited and only risks overflow in
// downstream comparisons.
const maxDeviceLimit = 1000000

// sanitizeUsers drops rows that cannot be legitimate users: empty
// or absurdly long UUIDs (a multi-MB "uuid" would be copied into
// limiter/counter/core keys many times over), duplicate UUIDs
// (ambiguous UID/traffic mapping; cores and limiter disagreed on
// which row won), non-positive IDs (traffic/alive accounting is
// keyed by UID; id 0/-1 rows pollute the push payload and collide
// with each other) and duplicate IDs under different UUIDs (each
// row gets its own device-limit budget, bypassing the limit, and
// traffic attribution becomes ambiguous). Speed/device limits are
// clamped so the limiter's Mbps->bytes multiplication cannot
// overflow. Dropping the row keeps the rest of the list syncing;
// the dropped user could not authenticate sanely anyway.
func sanitizeUsers(users []UserInfo) []UserInfo {
	seenUUID := make(map[string]struct{}, len(users))
	seenID := make(map[int]struct{}, len(users))
	out := users[:0]
	dropped := 0
	for _, u := range users {
		if u.Id <= 0 || u.Uuid == "" || len(u.Uuid) > 1024 {
			dropped++
			continue
		}
		if _, dup := seenUUID[u.Uuid]; dup {
			dropped++
			continue
		}
		if _, dup := seenID[u.Id]; dup {
			dropped++
			continue
		}
		seenUUID[u.Uuid] = struct{}{}
		seenID[u.Id] = struct{}{}
		u.SpeedLimit = ClampMbps(u.SpeedLimit)
		switch {
		case u.DeviceLimit < 0:
			u.DeviceLimit = 0
		case u.DeviceLimit > maxDeviceLimit:
			u.DeviceLimit = maxDeviceLimit
		}
		out = append(out, u)
	}
	// Do not retain discarded UUID strings via the tail of the slice. A
	// mostly-invalid response should not pin a large backing array either.
	if dropped > 0 {
		if len(out) < len(users)/2 {
			compact := make([]UserInfo, len(out))
			copy(compact, out)
			out = compact
		} else {
			clear(users[len(out):])
		}
	}
	if dropped > 0 && sanitizeWarnThrottle.allow() {
		// Throttled: a panel without etag support re-sends the same
		// bad rows every pull cycle, and this warning otherwise
		// repeats at pull frequency forever.
		log.Warnf("panel user list: dropped %d rows with invalid/duplicate id or uuid", dropped)
	}
	return out
}

// warnThrottle allows one log line per interval, process-wide.
type warnThrottle struct {
	last atomic.Int64 // unix nano
}

func (t *warnThrottle) allow() bool {
	now := time.Now().UnixNano()
	last := t.last.Load()
	if now-last < int64(time.Minute) {
		return false
	}
	return t.last.CompareAndSwap(last, now)
}

var sanitizeWarnThrottle warnThrottle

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
				// Return at the first "users" key, matching the
				// streaming JSON decoder, which cannot unread
				// past it: a duplicate "users" (or a later "data"
				// wrapper) used to override the first list here
				// while JSON kept the first, so the same panel
				// payload synced different users depending on
				// the response format.
				return []UserInfo{}, true, nil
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
				u, err := decodeUserMsgpack(dec)
				if err != nil {
					return nil, false, err
				}
				users = append(users, u)
			}
			return users, true, nil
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

// decodeUserMsgpack decodes one user element manually instead of
// dec.Decode(&UserInfo) so the msgpack path matches the JSON path
// on malformed rows (verified by the equivalence tests):
//   - a uint64 above MaxInt64 in id/speed_limit/device_limit wraps
//     to a negative int in the library's DecodeInt64 (id 2^64-1
//     became UID -1, whose traffic/alive accounting then collides
//     with nobody), while JSON rejects it as out of range;
//   - a duplicate key inside the user object is an error in
//     encoding/json/v2 but last-wins in the library struct decoder.
//
// Null elements and null fields decode as zero values, float or
// string numbers are errors, and unknown fields are skipped, all
// as in JSON. The key cap mirrors the top-level map cap; a real
// user row has four keys.
func decodeUserMsgpack(dec *msgpack.Decoder) (UserInfo, error) {
	var u UserInfo
	n, err := dec.DecodeMapLen()
	if err != nil {
		return u, fmt.Errorf("decode user list error: %w", err)
	}
	if n == -1 { // null element: zero user, dropped by sanitizeUsers
		return u, nil
	}
	if n < 0 || n > 1024 {
		return u, fmt.Errorf("decode user list error: invalid user map size %d", n)
	}
	// Duplicate-key check with a stack array + linear scan: a real
	// row has 4 keys, and a map allocation per user dominated the
	// msgpack decode allocations. Rows with more keys than the
	// array fall back to a map seeded from it.
	var seenArr [16]string
	seen := seenArr[:0]
	var seenMap map[string]struct{}
	for i := 0; i < n; i++ {
		key, err := dec.DecodeString()
		if err != nil {
			return u, fmt.Errorf("decode user list error: %w", err)
		}
		if seenMap != nil {
			if _, dup := seenMap[key]; dup {
				return u, fmt.Errorf("decode user list error: duplicate user field %q", key)
			}
			seenMap[key] = struct{}{}
		} else {
			for _, k := range seen {
				if k == key {
					return u, fmt.Errorf("decode user list error: duplicate user field %q", key)
				}
			}
			if len(seen) == len(seenArr) {
				seenMap = make(map[string]struct{}, n)
				for _, k := range seen {
					seenMap[k] = struct{}{}
				}
				seenMap[key] = struct{}{}
			} else {
				seen = append(seen, key)
			}
		}
		switch key {
		case "id":
			u.Id, err = decodeMsgpackIntField(dec)
		case "speed_limit":
			u.SpeedLimit, err = decodeMsgpackIntField(dec)
		case "device_limit":
			u.DeviceLimit, err = decodeMsgpackIntField(dec)
		case "uuid":
			u.Uuid, err = dec.DecodeString()
			if err != nil {
				err = fmt.Errorf("decode user list error: %w", err)
			}
		default:
			err = dec.Skip()
			if err != nil {
				err = fmt.Errorf("decode user list error: %w", err)
			}
		}
		if err != nil {
			return u, err
		}
	}
	return u, nil
}

// decodeMsgpackIntField decodes an int field, rejecting uint64
// values that do not fit in an int64 instead of wrapping them
// negative. Null decodes as 0 and floats/strings/bools are
// errors, matching the JSON path.
func decodeMsgpackIntField(dec *msgpack.Decoder) (int, error) {
	code, err := dec.PeekCode()
	if err != nil {
		return 0, fmt.Errorf("decode user list error: %w", err)
	}
	if code == 0xcf { // uint64: the only encoding that can overflow int64
		v, err := dec.DecodeUint64()
		if err != nil {
			return 0, fmt.Errorf("decode user list error: %w", err)
		}
		if v > math.MaxInt64 {
			return 0, fmt.Errorf("decode user list error: integer %d out of range", v)
		}
		return int(v), nil
	}
	v, err := dec.DecodeInt64()
	if err != nil {
		return 0, fmt.Errorf("decode user list error: %w", err)
	}
	return int(v), nil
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
					skip = int64ToSkip(uint64(v))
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
					// Widen before +1 (type byte): in uint32,
					// v == 0xffffffff wrapped to a skip of 0 and
					// the truncated value passed validation.
					skip = int64ToSkip(uint64(v) + 1)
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
func int64ToSkip(v uint64) int {
	if v > uint64(maxUserListBytes) {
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
// returned slice is always non-nil; "users":null means empty.
func decodeUsersJSON(body io.Reader) ([]UserInfo, error) {
	// Keep the first users list, as the MessagePack path does. Still
	// consume and validate duplicate fields after the selected list.
	dec := jsontext.NewDecoder(body, jsontext.AllowDuplicateNames(true))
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
	// The scanner returns as soon as it has the first list. Validate the
	// rest of this document before committing the ETag or replacing users.
	for dec.StackDepth() > 0 {
		if _, err := dec.ReadToken(); err != nil {
			return nil, fmt.Errorf("incomplete user list: %w", err)
		}
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		if err == nil {
			return nil, errors.New("unexpected second JSON value after user list")
		}
		return nil, fmt.Errorf("read user list trailer: %w", err)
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
			if len(users) >= maxUsers {
				return nil, false, fmt.Errorf("decode user list error: more than %d users", maxUsers)
			}
			// Stream-decode in place: ReadValue+Unmarshal copied
			// every user object into a fresh []byte and re-scanned
			// it, roughly doubling decode allocations.
			var u UserInfo
			if err := json.UnmarshalDecode(dec, &u, jsontext.AllowDuplicateNames(false)); err != nil {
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
	counts, err := c.FetchUserAlive()
	if err == nil {
		c.AliveMap = &AliveMap{Alive: counts}
	}
	return counts, err
}

// FetchUserAlive transfers ownership of the response to the caller.
// Unlike GetUserAlive it does not retain the unfiltered panel-wide map
// on the client after a node has selected its own users.
func (c *Client) FetchUserAlive() (map[int]int, error) {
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
	if len(alive.Alive) > maxUsers {
		// The 32MB body cap still allows ~1M+ entries; retaining a
		// map far larger than any user list is pure memory pressure.
		// Error (not truncation) so callers keep the previous map.
		return nil, fmt.Errorf("alive list too large: %d entries", len(alive.Alive))
	}
	for uid, n := range alive.Alive {
		switch {
		case uid <= 0:
			delete(alive.Alive, uid)
		case n < 0:
			// A negative alive count would silently disable the
			// cross-node device limit for that user.
			alive.Alive[uid] = 0
		case n > maxDeviceLimit:
			alive.Alive[uid] = maxDeviceLimit
		}
	}
	return alive.Alive, nil
}

type UserTraffic struct {
	UID      int
	Upload   int64
	Download int64
}

// marshalUserTraffic builds the push payload {"<uid>":[up,down],...}
// by hand: encoding/json on map[int][]int64 allocates a slice per
// user plus a string key per entry and sorts the keys, on every
// push cycle for every active user. Key order in a JSON object is
// not meaningful to the panel. Negative counters (overflowed or
// corrupted upstream) are clamped to 0 instead of being reported
// as negative traffic, and accumulation saturates instead of
// wrapping.
func marshalUserTraffic(userTraffic []UserTraffic) []byte {
	data := make(map[int][2]int64, len(userTraffic))
	for i := range userTraffic {
		t := userTraffic[i]
		if t.UID <= 0 {
			continue
		}
		e := data[t.UID]
		e[0] = saturatingAdd(e[0], max(t.Upload, 0))
		e[1] = saturatingAdd(e[1], max(t.Download, 0))
		data[t.UID] = e
	}
	buf := make([]byte, 0, 2+len(data)*24)
	buf = append(buf, '{')
	first := true
	for uid, e := range data {
		if !first {
			buf = append(buf, ',')
		}
		first = false
		buf = append(buf, '"')
		buf = strconv.AppendInt(buf, int64(uid), 10)
		buf = append(buf, '"', ':', '[')
		buf = strconv.AppendInt(buf, e[0], 10)
		buf = append(buf, ',')
		buf = strconv.AppendInt(buf, e[1], 10)
		buf = append(buf, ']')
	}
	buf = append(buf, '}')
	return buf
}

func saturatingAdd(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// ReportUserTraffic reports the user traffic
func (c *Client) ReportUserTraffic(userTraffic []UserTraffic) error {
	return c.ReportTrafficBatch(userTraffic, "")
}

// ReportTrafficBatch preserves the existing UniProxy body. A cooperating
// panel can deduplicate retries by node ID + Idempotency-Key.
func (c *Client) ReportTrafficBatch(userTraffic []UserTraffic, key string) error {
	data := marshalUserTraffic(userTraffic)
	const path = "/api/v1/server/UniProxy/push"
	// The push endpoint has no idempotency key: resty's automatic
	// retry would re-send the same traffic if the panel processed
	// the first attempt but the response was lost, double-counting
	// it. Disable retry for this request; the caller keeps failed
	// traffic in its pending buffer and re-reports next cycle.
	req := c.client.R()
	if key != "" {
		req.SetHeader("Idempotency-Key", key)
	}
	r, err := req.
		SetBody(data).
		// []byte body: resty does not infer a JSON content type
		// (it sent text/plain), and ForceContentType only controls
		// response parsing. Set the request header explicitly.
		SetHeader("Content-Type", "application/json").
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
