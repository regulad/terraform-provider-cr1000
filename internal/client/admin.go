// SPDX-License-Identifier: MPL-2.0

package client

// AdminPasswordHash is the value System Settings writes to cgi_ui_admin.js's
// user_userPass for a new administrator password: the router's ArcMD5 of it
// (do_encode(password, true) in the interface's bundle), which is SHA-512, as
// lowercase hexadecimal, of MD5's lowercase hexadecimal digest. It is the
// same hash the sign-in builds luci_password from, so it is
// password-equivalent: never print it or keep it in state.
func AdminPasswordHash(password string) string {
	return arcMD5(password)
}
