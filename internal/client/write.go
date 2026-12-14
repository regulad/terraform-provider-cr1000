// SPDX-License-Identifier: MPL-2.0

package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"time"
)

// A Change sets one setting, a key of a data page, to a value.
type Change struct {
	Page  string // the data page that holds the key, cgi_<page>.js
	Key   string
	Value string
}

// A Write is one request a settings page sends when it saves: either a form
// to apply_abstract.cgi, as its subForm sends, or a rule table's request to
// db.cgi, as its subDBForm sends.
type Write struct {
	// Action and Params are apply_abstract.cgi's action and action_params,
	// each sent only when not empty.
	Action, Params string
	// Changes are the settings the form sets.
	Changes []Change
	// DB, when not nil, is a rule table's request, sent to db.cgi as JSON in
	// place of the form.
	DB any
	// Wait is how long the page waits after sending before it reads the
	// router again (subForm's and subDBForm's wait).
	Wait time.Duration
}

// Write sends w, then waits w.Wait. The router answers nothing a caller can
// read, as the interface never reads it either, so callers read the pages
// again to see what took.
func (s *Session) Write(ctx context.Context, w Write) error {
	var err error
	if w.DB != nil {
		err = s.db(ctx, w.DB)
	} else {
		err = s.apply(ctx, w.Action, w.Params, w.Changes)
	}
	if err != nil {
		return err
	}
	return s.c.sleep(ctx, w.Wait)
}

// apply posts a form as the web interface's subForm does: the session's
// token, the action and its parameters when given, and each changed key under
// the name its data page gives it, the addCfg call's second argument, rather
// than the key itself. It sends only the changes given; the interface sends
// every key changed in the browser's session.
func (s *Session) apply(ctx context.Context, action, params string, changes []Change) error {
	token, err := s.Token(ctx)
	if err != nil {
		return err
	}
	form := url.Values{"token": {token}}
	if action != "" {
		form.Set("action", action)
	}
	if params != "" {
		form.Set("action_params", params)
	}
	for _, c := range changes {
		p, err := s.Page(ctx, c.Page)
		if err != nil {
			return err
		}
		cfg, ok := p.Cfg[c.Key]
		if !ok {
			// The interface's setCfg ignores a key its page doesn't define.
			return fmt.Errorf("cr1000: cgi_%s.js has no %s to set", c.Page, c.Key)
		}
		if cfg.Enc == "" {
			return fmt.Errorf("cr1000: cgi_%s.js gives %s no name to post it under", c.Page, c.Key)
		}
		form.Set(cfg.Enc, c.Value)
	}
	_, err = s.Post(ctx, "/apply_abstract.cgi", form)
	return err
}

// db posts a rule table's request as the web interface's subDBForm does:
// data, the request as JSON, and the session's token, to db.cgi.
func (s *Session) db(ctx context.Context, request any) error {
	token, err := s.Token(ctx)
	if err != nil {
		return err
	}
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}
	_, err = s.Post(ctx, "/db.cgi", url.Values{"data": {string(data)}, "token": {token}})
	return err
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
