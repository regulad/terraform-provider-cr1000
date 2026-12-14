// SPDX-License-Identifier: MPL-2.0

package client

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
)

// The sign-in's hashing matches verizon_router_client's, which
// tools/client_vectors.py ran on fixed inputs.
func TestHashingMatchesOracle(t *testing.T) {
	raw, err := os.ReadFile("testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Admin string `json:"luci_username_admin"`
		Cases []struct {
			Password, Token string
			ArcMD5          string `json:"arc_md5"`
			LoginPassword   string `json:"luci_password"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if got := arcMD5("admin"); got != v.Admin {
		t.Errorf("luci_username(admin) = %s, want %s", got, v.Admin)
	}
	for _, c := range v.Cases {
		if got := arcMD5(c.Password); got != c.ArcMD5 {
			t.Errorf("arcMD5(%q) = %s, want %s", c.Password, got, c.ArcMD5)
		}
		if got := loginPassword(c.Password, c.Token); got != c.LoginPassword {
			t.Errorf("loginPassword(%q, %q) = %s, want %s", c.Password, c.Token, got, c.LoginPassword)
		}
	}
}

// A page parses whole, though a rule table holds "); and a comment follows
// it, as the router's do.
func TestParsePage(t *testing.T) {
	script := []byte(`addCfg("upnp_enable", "", "1");
addCfg("sys_hostName", "", "CR1000B\/x");
addROD("portforwardings", { "portforwardings": [ { "id": 2, "name": "a\");b", "enable": 1 } ] });

// port rule (for ACL, port forwarding, static NAT)
addROD("portrules", { "portrules": [ ] });
addROD("reservePort", [4577, 4567]);
`)
	p, err := ParsePage(script)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := p.Get("sys_hostName"); v != "CR1000B/x" {
		t.Errorf("sys_hostName = %q", v)
	}
	var fw struct {
		Rules []struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
		} `json:"portforwardings"`
	}
	if err := p.DecodeROD("portforwardings", &fw); err != nil {
		t.Fatal(err)
	}
	if len(fw.Rules) != 1 || fw.Rules[0].Name != `a");b` {
		t.Errorf("portforwardings = %+v", fw)
	}
	var ports []int
	if err := p.DecodeROD("reservePort", &ports); err != nil || len(ports) != 2 {
		t.Errorf("reservePort = %v, %v", ports, err)
	}
	if _, ok := p.ROD["portrules"]; !ok {
		t.Error("portrules wasn't read")
	}
}

func TestRefusalMessages(t *testing.T) {
	var re *RefusedError
	err := error(&RefusedError{Flag: 2, MaxSession: 1})
	if !errors.As(err, &re) || re.Flag != 2 {
		t.Fatal("not a RefusedError")
	}
	if (&RefusedError{Flag: 1}).Error() != "cr1000: the router refused the password" {
		t.Error("flag 1's message")
	}
}

// TestLiveSession signs in to a real router, reads a page, signs out, and
// checks that the router ended the session. It changes nothing. It runs only
// with CR1000_LIVE=1, CR1000_URL and CR1000_PASSWORD set.
func TestLiveSession(t *testing.T) {
	if os.Getenv("CR1000_LIVE") != "1" {
		t.Skip("set CR1000_LIVE=1, CR1000_URL and CR1000_PASSWORD to read a real router")
	}
	ctx := context.Background()
	c := &Client{URL: os.Getenv("CR1000_URL"), Password: os.Getenv("CR1000_PASSWORD")}
	s, err := c.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cookie := s.cookie
	p, err := s.Page(ctx, "ui_admin")
	if err != nil {
		_ = s.Close(ctx)
		t.Fatal(err)
	}
	if _, ok := p.Get("session_max"); !ok {
		t.Error("ui_admin has no session_max")
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := c.status(ctx, cookie)
	if err != nil {
		t.Fatal(err)
	}
	if st.IsLogin != "0" {
		t.Errorf("after signing out, the session's islogin is %q", st.IsLogin)
	}
}

// A read-only value that isn't JSON reads as a string: a single-quoted one as
// the string it spells, any other expression as its source text.
func TestParsePageJavaScriptValues(t *testing.T) {
	script := []byte(`addROD("szLocalTime", '2026-12-14T09:00 it\'s');
addROD("wps_remain_time", parseInt(" ", 10));
addCfg("after", "x", "1");
`)
	p, err := ParsePage(script)
	if err != nil {
		t.Fatal(err)
	}
	var local, remain string
	if err := p.DecodeROD("szLocalTime", &local); err != nil || local != "2026-12-14T09:00 it's" {
		t.Errorf("szLocalTime = %q, %v", local, err)
	}
	if err := p.DecodeROD("wps_remain_time", &remain); err != nil || remain != `parseInt(" ", 10)` {
		t.Errorf("wps_remain_time = %q, %v", remain, err)
	}
	if v, _ := p.Get("after"); v != "1" {
		t.Errorf("after = %q", v)
	}
}
