// SPDX-License-Identifier: MPL-2.0

// Package client is a client of the API a Verizon CR1000A or CR1000B
// router's web interface uses, which Verizon doesn't document. Its sign-in
// and page parsing are a Go port of cr1000a.py in
// Brishen/verizon_router_client at a72e09fb (MIT;
// licenses/verizon_router_client-LICENSE.txt), checked against the router's
// own login page.
package client

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// TLSName is the name in the router's certificate, which Verizon's own root
// CA signs. The client verifies it under this name whatever address it
// reaches the router at, and sends it as the host, as the router's own pages
// are served under it.
const TLSName = "mynetworksettings.com"

// verizonRootCA is Verizon Fios Root CA (OU BHRx Root CA, valid 2018-12-31
// to 2118-12-07, SHA-256 79:21:06:74:...:82:79:52), the CA that signs the
// router's certificate, from verizon_router_client at a72e09fb
// (src/verizon_router_client/cert/Verizon Fios Root CA.pem).
//
//go:embed verizon-fios-root-ca.pem
var verizonRootCA []byte

// Client reaches one router.
type Client struct {
	// URL is the router's web interface, as https://<address>.
	URL      string
	Password string
	// Timeout bounds each request; 0 means 30 seconds.
	Timeout time.Duration
	// HTTP, when set, replaces the client that verifies the router against
	// Verizon's root CA: tests set it to reach a fake router.
	HTTP *http.Client
	// Sleep, when set, replaces the waits after each write: tests set it.
	Sleep func(ctx context.Context, d time.Duration) error

	once sync.Once
	http *http.Client
	err  error
}

// Session is one signed-in session. Close signs it out.
type Session struct {
	c       *Client
	cookie  string
	pages   map[string]*Page
	release func()
}

// hostLocks hold one session at a time per router: its sessions are few
// (System Settings' number of concurrent sessions, 1 to 10), and its writes
// read and rewrite whole settings.
var hostLocks sync.Map

func (c *Client) lock() func() {
	m, _ := hostLocks.LoadOrStore(c.URL, &sync.Mutex{})
	mu := m.(*sync.Mutex) //nolint:forcetypeassert // only *sync.Mutex is stored
	mu.Lock()
	return mu.Unlock
}

func (c *Client) client() (*http.Client, error) {
	c.once.Do(func() {
		if c.HTTP != nil {
			hc := *c.HTTP
			hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			c.http = &hc
			return
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(verizonRootCA) {
			c.err = errors.New("cr1000: the embedded Verizon root CA doesn't parse")
			return
		}
		timeout := c.Timeout
		if timeout == 0 {
			timeout = 30 * time.Second
		}
		c.http = &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: TLSName, MinVersion: tls.VersionTLS12},
			},
			// A successful sign-in answers 302; its cookie is all that's wanted.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	})
	return c.http, c.err
}

func (c *Client) do(ctx context.Context, method, path, cookie string, form url.Values) (*http.Response, []byte, error) {
	hc, err := c.client()
	if err != nil {
		return nil, nil, err
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.URL, "/")+path, body)
	if err != nil {
		return nil, nil, err
	}
	req.Host = TLSName
	req.Header.Set("Referer", "https://"+TLSName+"/")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("cr1000: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("cr1000: %s %s: %w", method, path, err)
	}
	return resp, data, nil
}

// loginStatus is loginStatus.cgi's answer.
type loginStatus struct {
	LoginToken string `json:"loginToken"`
	Token      string `json:"token"`
	IsLogin    string `json:"islogin"`
}

func (c *Client) status(ctx context.Context, cookie string) (*loginStatus, error) {
	_, data, err := c.do(ctx, http.MethodGet, "/loginStatus.cgi", cookie, nil)
	if err != nil {
		return nil, err
	}
	var s loginStatus
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("cr1000: loginStatus.cgi isn't JSON; is this a CR1000A or CR1000B? %w", err)
	}
	return &s, nil
}

// Open signs in, one session at a time per router. The caller must Close the
// session, which signs it out.
func (c *Client) Open(ctx context.Context) (*Session, error) {
	release := c.lock()
	s, err := c.open(ctx)
	if err != nil {
		release()
		return nil, err
	}
	s.release = release
	return s, nil
}

func (c *Client) open(ctx context.Context) (*Session, error) {
	st, err := c.status(ctx, "")
	if err != nil {
		return nil, err
	}
	form := url.Values{
		"luci_username":   {arcMD5("admin")},
		"luci_password":   {loginPassword(c.Password, st.LoginToken)},
		"luci_view":       {"Mobile"},
		"luci_token":      {st.LoginToken},
		"luci_keep_login": {"0"},
	}
	resp, data, err := c.do(ctx, http.MethodPost, "/login.cgi", "", form)
	if err != nil {
		return nil, err
	}
	for _, ck := range resp.Cookies() {
		if ck.Name == "sysauth" && ck.Value != "" {
			return &Session{c: c, cookie: "sysauth=" + ck.Value, pages: map[string]*Page{}}, nil
		}
	}
	var refusal struct {
		Flag       int `json:"flag"`
		Timeout    int `json:"timeout"`
		MaxSession int `json:"maxsession"`
	}
	if json.Unmarshal(data, &refusal) == nil {
		return nil, &RefusedError{Flag: refusal.Flag, Timeout: refusal.Timeout, MaxSession: refusal.MaxSession}
	}
	return nil, fmt.Errorf("cr1000: sign-in answered %d without a session", resp.StatusCode)
}

// Close signs the session out, as the router's page does (POST logout.cgi
// with loginStatus.cgi's token), so that it holds none of the router's
// session slots, and releases the router to the next session.
func (s *Session) Close(ctx context.Context) error {
	if s.release == nil {
		return nil
	}
	defer func() { s.release(); s.release = nil }()
	// Signing out mustn't be skipped because the caller's context ended.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	st, err := s.c.status(ctx, s.cookie)
	if err != nil {
		return err
	}
	if _, _, err := s.c.do(ctx, http.MethodPost, "/logout.cgi", s.cookie, url.Values{"token": {st.Token}}); err != nil {
		return err
	}
	return nil
}

// Page reads a data page, cgi_<name>.js, once per session.
func (s *Session) Page(ctx context.Context, name string) (*Page, error) {
	if p, ok := s.pages[name]; ok {
		return p, nil
	}
	resp, data, err := s.c.do(ctx, http.MethodGet, "/cgi/cgi_"+name+".js", s.cookie, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cr1000: cgi_%s.js answered %d", name, resp.StatusCode)
	}
	p, err := ParsePage(data)
	if err != nil {
		return nil, fmt.Errorf("cr1000: cgi_%s.js: %w", name, err)
	}
	s.pages[name] = p
	return p, nil
}

// Token returns the session's form token, which writes carry.
func (s *Session) Token(ctx context.Context) (string, error) {
	st, err := s.c.status(ctx, s.cookie)
	if err != nil {
		return "", err
	}
	if st.IsLogin != "1" || st.Token == "" {
		return "", errors.New("cr1000: the session has ended")
	}
	return st.Token, nil
}

// Post sends a form to an endpoint within the session, and forgets the pages
// read, which it may change.
func (s *Session) Post(ctx context.Context, path string, form url.Values) ([]byte, error) {
	resp, data, err := s.c.do(ctx, http.MethodPost, path, s.cookie, form)
	if err != nil {
		return nil, err
	}
	s.pages = map[string]*Page{}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cr1000: %s answered %d", path, resp.StatusCode)
	}
	return data, nil
}
