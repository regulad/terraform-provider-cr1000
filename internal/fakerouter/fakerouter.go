// SPDX-License-Identifier: MPL-2.0

// Package fakerouter is a stand-in for a CR1000A or CR1000B's web API, for
// tests: it serves data pages, signs sessions in and out, and takes
// apply_abstract.cgi forms and db.cgi requests as the router's own pages send
// them, recording each.
package fakerouter

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// A Form is one apply_abstract.cgi request, with each field it set named by
// its key, as the field's name was given on a data page.
type Form struct {
	Action, Params string
	Set            map[string]string
}

// A Router is a fake router. Its fields may be set before the server starts,
// and read or changed between requests through Lock.
type Router struct {
	mu sync.Mutex

	// Cfg is each data page's settings, page -> key -> value. A key may be on
	// several pages, as on the router; a form sets it on every page.
	Cfg map[string]map[string]string
	// ROD is each data page's read-only data, page -> key -> value, rendered
	// as JSON. A func() any value is called at each load, so that tables
	// shared by several pages render from one place.
	ROD map[string]map[string]any
	// Tables are rule tables, target -> rows, for HandleTable.
	Tables map[string][]map[string]any
	// OnDB, when set, handles each db.cgi request after HandleTable's targets.
	OnDB func(r *Router, req map[string]any) error
	// MaxSessions is how many sessions may be signed in at once; 0 means 10.
	MaxSessions int

	// Forms and DB record every write, in order.
	Forms []Form
	DB    []map[string]any
	// Errors records each request the fake router refused, and why.
	Errors []string

	encs     map[string]string // field name -> key, from every page load
	sessions map[string]bool
	token    string
	nextID   int
	handlers map[string]tableHandler
}

// New returns an empty fake router.
func New() *Router {
	return &Router{
		Cfg:      map[string]map[string]string{},
		ROD:      map[string]map[string]any{},
		Tables:   map[string][]map[string]any{},
		encs:     map[string]string{},
		sessions: map[string]bool{},
		handlers: map[string]tableHandler{},
		nextID:   100,
	}
}

// Lock locks the router against its server while a test reads or changes
// its fields; the returned function unlocks it.
func (r *Router) Lock() func() {
	r.mu.Lock()
	return r.mu.Unlock
}

// Set sets a key on a page, creating both as needed.
func (r *Router) Set(page, key, value string) {
	defer r.Lock()()
	if r.Cfg[page] == nil {
		r.Cfg[page] = map[string]string{}
	}
	r.Cfg[page][key] = value
}

// Get returns a key's value on a page.
func (r *Router) Get(page, key string) string {
	defer r.Lock()()
	return r.Cfg[page][key]
}

// OpenSessions returns how many sessions are signed in.
func (r *Router) OpenSessions() int {
	defer r.Lock()()
	return len(r.sessions)
}

// Start serves the router over TLS until the test ends, and returns a client
// of it whose writes don't wait.
func (r *Router) Start(t testing.TB) *client.Client {
	t.Helper()
	srv := httptest.NewTLSServer(r)
	t.Cleanup(srv.Close)
	return &client.Client{
		URL:      srv.URL,
		Password: "fake-password",
		HTTP:     srv.Client(),
		Sleep:    func(context.Context, time.Duration) error { return nil },
	}
}

func randomName() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	signedIn := false
	if ck, err := req.Cookie("sysauth"); err == nil && r.sessions[ck.Value] {
		signedIn = true
	}
	switch {
	case req.URL.Path == "/loginStatus.cgi":
		r.loginStatus(w, signedIn)
	case req.URL.Path == "/login.cgi" && req.Method == http.MethodPost:
		r.login(w)
	case req.URL.Path == "/logout.cgi" && req.Method == http.MethodPost:
		r.logout(w, req, signedIn)
	case !signedIn:
		r.refuse(w, http.StatusForbidden, "%s %s without a session", req.Method, req.URL.Path)
	case strings.HasPrefix(req.URL.Path, "/cgi/cgi_") && strings.HasSuffix(req.URL.Path, ".js"):
		r.page(w, strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/cgi/cgi_"), ".js"))
	case req.URL.Path == "/apply_abstract.cgi" && req.Method == http.MethodPost:
		r.apply(w, req)
	case req.URL.Path == "/db.cgi" && req.Method == http.MethodPost:
		r.db(w, req)
	default:
		r.refuse(w, http.StatusNotFound, "%s %s", req.Method, req.URL.Path)
	}
}

func (r *Router) refuse(w http.ResponseWriter, code int, format string, args ...any) {
	r.Errors = append(r.Errors, fmt.Sprintf(format, args...))
	w.WriteHeader(code)
}

func (r *Router) loginStatus(w http.ResponseWriter, signedIn bool) {
	if r.token == "" {
		r.token = randomName()
	}
	islogin := "0"
	if signedIn {
		islogin = "1"
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"islogin": islogin, "wizard": "1", "token": r.token,
		"loginToken": "0123456789abcdef0123456789abcdef", "expires": 600,
	})
}

func (r *Router) login(w http.ResponseWriter) {
	maxSessions := r.MaxSessions
	if maxSessions == 0 {
		maxSessions = 10
	}
	if len(r.sessions) >= maxSessions {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]int{"flag": 2, "timeout": 0, "maxsession": maxSessions})
		return
	}
	id := randomName()
	r.sessions[id] = true
	http.SetCookie(w, &http.Cookie{Name: "sysauth", Value: id})
	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusFound)
}

func (r *Router) logout(w http.ResponseWriter, req *http.Request, signedIn bool) {
	if !signedIn || req.FormValue("token") != r.token {
		r.refuse(w, http.StatusForbidden, "logout.cgi without a session or its token")
		return
	}
	ck, _ := req.Cookie("sysauth")
	delete(r.sessions, ck.Value)
}

func (r *Router) page(w http.ResponseWriter, name string) {
	cfg, rod := r.Cfg[name], r.ROD[name]
	if cfg == nil && rod == nil {
		r.refuse(w, http.StatusNotFound, "cgi_%s.js: no such page", name)
		return
	}
	var b strings.Builder
	for _, key := range sortedKeys(cfg) {
		enc := randomName()
		r.encs[enc] = key
		k, _ := json.Marshal(key)
		v, _ := json.Marshal(cfg[key])
		fmt.Fprintf(&b, "addCfg(%s, %q, %s);\n", k, enc, v)
	}
	for _, key := range sortedKeys(rod) {
		v := rod[key]
		if f, ok := v.(func() any); ok {
			v = f()
		}
		k, _ := json.Marshal(key)
		data, err := json.Marshal(v)
		if err != nil {
			r.refuse(w, http.StatusInternalServerError, "cgi_%s.js: %s: %v", name, key, err)
			return
		}
		fmt.Fprintf(&b, "addROD(%s, %s);\n", k, data)
	}
	_, _ = w.Write([]byte(b.String()))
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (r *Router) apply(w http.ResponseWriter, req *http.Request) {
	if err := req.ParseForm(); err != nil || req.PostForm.Get("token") != r.token {
		r.refuse(w, http.StatusForbidden, "apply_abstract.cgi without the session's token")
		return
	}
	f := Form{Action: req.PostForm.Get("action"), Params: req.PostForm.Get("action_params"), Set: map[string]string{}}
	for name, values := range req.PostForm {
		switch name {
		case "token", "action", "action_params":
			continue
		}
		key, ok := r.encs[name]
		if !ok {
			r.refuse(w, http.StatusBadRequest, "apply_abstract.cgi: %q is no page's field name", name)
			return
		}
		f.Set[key] = values[0]
	}
	for key, v := range f.Set {
		for _, page := range r.Cfg {
			if _, ok := page[key]; ok {
				page[key] = v
			}
		}
	}
	r.Forms = append(r.Forms, f)
}

func (r *Router) db(w http.ResponseWriter, req *http.Request) {
	if err := req.ParseForm(); err != nil || req.PostForm.Get("token") != r.token {
		r.refuse(w, http.StatusForbidden, "db.cgi without the session's token")
		return
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(req.PostForm.Get("data")), &data); err != nil {
		r.refuse(w, http.StatusBadRequest, "db.cgi: data isn't JSON: %v", err)
		return
	}
	r.DB = append(r.DB, data)
	to, _ := data["to"].(string)
	if h, ok := r.handlers[to]; ok {
		if err := r.handleTable(h, data); err != nil {
			r.refuse(w, http.StatusBadRequest, "db.cgi %s: %v", to, err)
		}
		return
	}
	if r.OnDB != nil {
		if err := r.OnDB(r, data); err != nil {
			r.refuse(w, http.StatusBadRequest, "db.cgi %s: %v", to, err)
		}
		return
	}
	r.refuse(w, http.StatusBadRequest, "db.cgi: no table %q", to)
}

type tableHandler struct {
	idField string
	uuid    bool
}

// HandleTable makes db.cgi keep target's rows in Tables[target], taking
// create, update and delete requests whose body is one row, and edit
// requests whose body is a list of rows each with its own type, as the
// interface's single-object and batch styles send them. idField names the
// router-assigned key (id, or uuid for parental rules); with uuid it is a
// string, otherwise a number. Updates replace a row's fields with those sent.
func (r *Router) HandleTable(target, idField string, uuid bool) {
	defer r.Lock()()
	r.handlers[target] = tableHandler{idField: idField, uuid: uuid}
}

// Rows returns a table's rows, for a ROD value.
func (r *Router) Rows(target string) func() any {
	return func() any {
		rows := r.Tables[target]
		if rows == nil {
			return []map[string]any{}
		}
		return rows
	}
}

func (r *Router) handleTable(h tableHandler, data map[string]any) error {
	to, _ := data["to"].(string)
	op, _ := data["type"].(string)
	if op == "edit" {
		items, ok := data["body"].([]any)
		if !ok {
			return fmt.Errorf("an edit's body isn't a list")
		}
		for _, it := range items {
			item, ok := it.(map[string]any)
			if !ok {
				return fmt.Errorf("an edit's item isn't an object")
			}
			row := maps.Clone(item) // r.DB keeps the request as sent.
			itemOp, _ := row["type"].(string)
			delete(row, "type")
			if err := r.tableOp(h, to, itemOp, row); err != nil {
				return err
			}
		}
		return nil
	}
	if items, ok := data["body"].([]any); ok { // the multi_* targets
		for _, it := range items {
			row, _ := it.(map[string]any)
			if err := r.tableOp(h, to, op, row); err != nil {
				return err
			}
		}
		return nil
	}
	row, ok := data["body"].(map[string]any)
	if !ok {
		return fmt.Errorf("the body isn't an object")
	}
	return r.tableOp(h, to, op, row)
}

func idKey(v any) string { return fmt.Sprint(v) }

func (r *Router) tableOp(h tableHandler, to, op string, row map[string]any) error {
	rows := r.Tables[to]
	find := func() int {
		for i, existing := range rows {
			if idKey(existing[h.idField]) == idKey(row[h.idField]) {
				return i
			}
		}
		return -1
	}
	switch op {
	case "create":
		row = maps.Clone(row) // r.DB keeps the request as sent.
		r.nextID++
		if h.uuid {
			row[h.idField] = fmt.Sprintf("uuid-%d", r.nextID)
		} else {
			row[h.idField] = r.nextID
		}
		r.Tables[to] = append(rows, row)
	case "update":
		i := find()
		if i < 0 {
			return fmt.Errorf("update of %v: no such row", row[h.idField])
		}
		for k, v := range row {
			rows[i][k] = v
		}
	case "delete":
		i := find()
		if i < 0 {
			return fmt.Errorf("delete of %v: no such row", row[h.idField])
		}
		r.Tables[to] = append(rows[:i], rows[i+1:]...)
	default:
		return fmt.Errorf("unknown operation %q", op)
	}
	return nil
}
