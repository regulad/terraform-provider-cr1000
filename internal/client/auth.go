// SPDX-License-Identifier: MPL-2.0

package client

import (
	"crypto/md5" //nolint:gosec // the router's sign-in is defined over MD5
	"crypto/sha512"
	"encoding/hex"
	"fmt"
)

// js8bit is a string's bytes as the router's JavaScript sees them, each
// character's code unit masked to 8 bits (calcMD5's charCodeAt(i) & 255), as
// verizon_router_client's _js_8bit_bytes takes them.
func js8bit(s string) []byte {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		if r > 0xFFFF {
			// A JavaScript string holds this as a surrogate pair.
			r -= 0x10000
			out = append(out, byte(0xD800+(r>>10)), byte(0xDC00+(r&0x3FF)))
			continue
		}
		out = append(out, byte(r))
	}
	return out
}

// arcMD5 is the router's ArcMD5: SHA-512, as lowercase hexadecimal, of MD5's
// lowercase hexadecimal digest of s (verizon_router_client's arc_md5).
func arcMD5(s string) string {
	m := md5.Sum(js8bit(s)) //nolint:gosec // the router's sign-in is defined over MD5
	h := sha512.Sum512([]byte(hex.EncodeToString(m[:])))
	return hex.EncodeToString(h[:])
}

// loginPassword is luci_password, the router's login_encode: SHA-512, as
// lowercase hexadecimal, of the login token followed by ArcMD5(password), or
// ArcMD5(password) alone without a token (verizon_router_client's
// luci_password). The token is used as the router sends it.
func loginPassword(password, token string) string {
	if token == "" {
		return arcMD5(password)
	}
	h := sha512.Sum512([]byte(token + arcMD5(password)))
	return hex.EncodeToString(h[:])
}

// A RefusedError is a sign-in the router refused. Its POST /login.cgi answers
// 403 with a JSON body whose flag gives the reason, as the router's own login
// page (updateLoginInfo) reads it.
type RefusedError struct {
	Flag       int
	Timeout    int // seconds sign-in stays locked
	MaxSession int
}

func (e *RefusedError) Error() string {
	switch {
	case e.Timeout > 0:
		return fmt.Sprintf("cr1000: sign-in is locked for %d seconds after too many wrong passwords", e.Timeout)
	case e.Flag == 1:
		return "cr1000: the router refused the password"
	case e.Flag == 2:
		return fmt.Sprintf("cr1000: the router allows %d administrator session(s) at a time, and that many are open: "+
			"sign out elsewhere, wait for them to expire, or raise System Settings' number of concurrent sessions", e.MaxSession)
	case e.Flag == 7:
		return "cr1000: sign-in is locked after five wrong passwords"
	}
	return fmt.Sprintf("cr1000: the router refused the sign-in (flag %d)", e.Flag)
}
