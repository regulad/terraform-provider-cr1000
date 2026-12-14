// SPDX-License-Identifier: MPL-2.0

package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// A Page is one of the router's data pages, GET /cgi/cgi_<name>.js: a script
// of addCfg("<key>", "<enc>", "<value>") calls, the settings its page edits,
// and addROD("<key>", <value>) calls, read-only data such as rule tables.
type Page struct {
	Cfg map[string]Cfg
	ROD map[string]json.RawMessage
}

// A Cfg is one addCfg call's value and its encoding marker.
type Cfg struct {
	Enc   string
	Value string
}

// Get returns a setting's value, and whether the page has it.
func (p *Page) Get(key string) (string, bool) {
	c, ok := p.Cfg[key]
	return c.Value, ok
}

// DecodeROD decodes a read-only value into v.
func (p *Page) DecodeROD(key string, v any) error {
	raw, ok := p.ROD[key]
	if !ok {
		return fmt.Errorf("cr1000: the page has no %s", key)
	}
	return json.Unmarshal(raw, v)
}

// ParsePage parses a data page's script. It reads each call's arguments as
// JSON, which the router writes them as, so a value holding "); or followed
// by a comment, as rule tables are, parses whole.
func ParsePage(script []byte) (*Page, error) {
	p := &Page{Cfg: map[string]Cfg{}, ROD: map[string]json.RawMessage{}}
	for _, fn := range []string{"addCfg(", "addROD("} {
		pos := 0
		for {
			i := bytes.Index(script[pos:], []byte(fn))
			if i < 0 {
				break
			}
			pos += i + len(fn)
			var key string
			var err error
			if pos, err = readValue(script, pos, &key); err != nil {
				return nil, fmt.Errorf("cr1000: reading a key after %s: %w", fn, err)
			}
			if fn == "addCfg(" {
				var c Cfg
				if pos, err = readArg(script, pos, &c.Enc); err != nil {
					return nil, fmt.Errorf("cr1000: reading %s's marker: %w", key, err)
				}
				if pos, err = readArg(script, pos, &c.Value); err != nil {
					return nil, fmt.Errorf("cr1000: reading %s: %w", key, err)
				}
				p.Cfg[key] = c
				continue
			}
			var raw json.RawMessage
			if pos, err = readROD(script, pos, &raw); err != nil {
				return nil, fmt.Errorf("cr1000: reading %s: %w", key, err)
			}
			p.ROD[key] = raw
		}
	}
	if len(p.Cfg) == 0 && len(p.ROD) == 0 {
		return nil, errors.New("cr1000: the page holds no addCfg or addROD calls; is the session signed in?")
	}
	return p, nil
}

func skipSpace(src []byte, pos int) int {
	for pos < len(src) && (src[pos] == ' ' || src[pos] == '\t' || src[pos] == '\r' || src[pos] == '\n') {
		pos++
	}
	return pos
}

// readValue decodes the JSON value at pos into v and returns the offset
// after it.
func readValue(src []byte, pos int, v any) (int, error) {
	pos = skipSpace(src, pos)
	dec := json.NewDecoder(bytes.NewReader(src[pos:]))
	if err := dec.Decode(v); err != nil {
		return 0, err
	}
	return pos + int(dec.InputOffset()), nil
}

// readArg reads the comma before a call's next argument, then the argument.
func readArg(src []byte, pos int, v any) (int, error) {
	pos = skipSpace(src, pos)
	if pos >= len(src) || src[pos] != ',' {
		return 0, errors.New("expected another argument")
	}
	return readValue(src, pos+1, v)
}

// readROD reads an addROD call's value: JSON, as the router writes most, or
// else a JavaScript expression, which the interface evaluates. A single-quoted
// string, as cgi_scheduler.js's szLocalTime is, reads as the string it
// spells; any other expression, such as cgi_wifi_wps.js's
// parseInt(" ", 10), reads as a string of its source text.
func readROD(src []byte, pos int, v *json.RawMessage) (int, error) {
	pos = skipSpace(src, pos)
	if pos >= len(src) || src[pos] != ',' {
		return 0, errors.New("expected another argument")
	}
	if next, err := readValue(src, pos+1, v); err == nil {
		return next, nil
	}
	start := skipSpace(src, pos+1)
	end, err := skipExpression(src, start)
	if err != nil {
		return 0, err
	}
	expr := bytes.TrimSpace(src[start:end])
	text := string(expr)
	if lit, ok := singleQuoted(expr); ok {
		text = lit
	}
	*v, err = json.Marshal(text)
	return end, err
}

// skipExpression returns the offset of the comma or closing parenthesis that
// ends the expression at pos, skipping over quoted strings and anything
// nested in brackets.
func skipExpression(src []byte, pos int) (int, error) {
	depth := 0
	for i := pos; i < len(src); i++ {
		switch c := src[i]; c {
		case '\'', '"':
			j, err := skipQuoted(src, i)
			if err != nil {
				return 0, err
			}
			i = j
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth == 0 {
				if c != ')' {
					return 0, fmt.Errorf("unbalanced %q", c)
				}
				return i, nil
			}
			depth--
		case ',':
			if depth == 0 {
				return i, nil
			}
		}
	}
	return 0, errors.New("the expression doesn't end")
}

// skipQuoted returns the offset of the quote that closes the string opening
// at pos.
func skipQuoted(src []byte, pos int) (int, error) {
	q := src[pos]
	for i := pos + 1; i < len(src); i++ {
		switch src[i] {
		case '\\':
			i++
		case q:
			return i, nil
		}
	}
	return 0, errors.New("a string doesn't end")
}

// singleQuoted returns the string a single-quoted JavaScript literal spells,
// when expr is exactly one.
func singleQuoted(expr []byte) (string, bool) {
	if len(expr) < 2 || expr[0] != '\'' || expr[len(expr)-1] != '\'' {
		return "", false
	}
	if end, err := skipQuoted(expr, 0); err != nil || end != len(expr)-1 {
		return "", false
	}
	var b strings.Builder
	body := expr[1 : len(expr)-1]
	for i := 0; i < len(body); i++ {
		if body[i] == '\\' && i+1 < len(body) {
			i++
			switch body[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			default:
				b.WriteByte(body[i])
			}
			continue
		}
		b.WriteByte(body[i])
	}
	return b.String(), true
}
