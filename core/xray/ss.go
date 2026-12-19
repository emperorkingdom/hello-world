package xray

import (
	"encoding/base64"
	"strings"

	"github.com/emperorkingdom/hello-world/api/panel"
	"github.com/emperorkingdom/hello-world/common/format"
	"github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/common/serial"
	"github.com/xtls/xray-core/proxy/shadowsocks"
	"github.com/xtls/xray-core/proxy/shadowsocks_2022"
)

// buildSSUsers returns the built users together with the panel
// records they came from. Skipped users (short uuid, unknown cipher)
// must not shift the pairing: AddUsers indexes the two slices in
// parallel to write uidMap, and a shift misattributes traffic to the
// wrong uid.
func buildSSUsers(tag string, userInfo []panel.UserInfo, cypher string, serverKey string) (users []*protocol.User, infos []panel.UserInfo) {
	users = make([]*protocol.User, 0, len(userInfo))
	infos = make([]panel.UserInfo, 0, len(userInfo))
	for i := range userInfo {
		if u := buildSSUser(tag, &userInfo[i], cypher, serverKey); u != nil {
			users = append(users, u)
			infos = append(infos, userInfo[i])
		}
	}
	return users, infos
}

func buildSSUser(tag string, userInfo *panel.UserInfo, cypher string, serverKey string) (user *protocol.User) {
	if serverKey == "" {
		if getCipherFromString(cypher) == shadowsocks.CipherType_UNKNOWN &&
			!strings.EqualFold(cypher, "none") && !strings.EqualFold(cypher, "plain") {
			// Unknown cipher (typo / unsupported): skip instead of
			// silently downgrading the user to no encryption.
			return nil
		}
		ssAccount := &shadowsocks.Account{
			Password:   userInfo.Uuid,
			CipherType: getCipherFromString(cypher),
		}
		return &protocol.User{
			Level:   0,
			Email:   format.UserTag(tag, userInfo.Uuid),
			Account: serial.ToTypedMessage(ssAccount),
		}
	} else {
		var keyLength int
		switch cypher {
		case "2022-blake3-aes-128-gcm":
			keyLength = 16
		case "2022-blake3-aes-256-gcm":
			keyLength = 32
		case "2022-blake3-chacha20-poly1305":
			keyLength = 32
		default:
			// Unknown SS2022 cipher: skip the user instead of
			// building an account with an empty key.
			return nil
		}
		if len(userInfo.Uuid) < keyLength {
			// A malformed/short uuid from the panel must not
			// panic the whole process; skip this user.
			return nil
		}
		ssAccount := &shadowsocks_2022.Account{
			Key: base64.StdEncoding.EncodeToString([]byte(userInfo.Uuid[:keyLength])),
		}
		return &protocol.User{
			Level:   0,
			Email:   format.UserTag(tag, userInfo.Uuid),
			Account: serial.ToTypedMessage(ssAccount),
		}
	}
}

func getCipherFromString(c string) shadowsocks.CipherType {
	switch strings.ToLower(c) {
	case "aes-128-gcm", "aead_aes_128_gcm":
		return shadowsocks.CipherType_AES_128_GCM
	case "aes-256-gcm", "aead_aes_256_gcm":
		return shadowsocks.CipherType_AES_256_GCM
	case "chacha20-poly1305", "aead_chacha20_poly1305", "chacha20-ietf-poly1305":
		return shadowsocks.CipherType_CHACHA20_POLY1305
	case "none", "plain":
		return shadowsocks.CipherType_UNKNOWN
	default:
		return shadowsocks.CipherType_UNKNOWN
	}
}
