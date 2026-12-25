package broker

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
)

const maxSize = 1 << 20

var invalid = errors.New("invalid message")

func unique(d *json.Decoder, depth int) error {
	if depth > 128 {
		return invalid
	}
	t, e := d.Token()
	if e != nil {
		return e
	}
	switch t {
	case json.Delim('{'):
		seen := map[string]bool{}
		for d.More() {
			key, e := d.Token()
			if e != nil {
				return e
			}
			k, ok := key.(string)
			if !ok || seen[k] {
				return invalid
			}
			seen[k] = true
			if e = unique(d, depth+1); e != nil {
				return e
			}
		}
	case json.Delim('['):
		for d.More() {
			if e := unique(d, depth+1); e != nil {
				return e
			}
		}
	default:
		return nil
	}
	_, e = d.Token()
	return e
}
func valid(s string) bool {
	return len(s) <= 256 && strings.TrimSpace(s) != "" && strings.TrimSpace(s) == s && !strings.ContainsAny(s, "\x00\n\r")
}
func topics(a []string) bool {
	if a == nil {
		return false
	}
	seen := map[string]bool{}
	for _, s := range a {
		if !valid(s) || seen[s] {
			return false
		}
		seen[s] = true
	}
	return true
}

// decode는 JSON 객체 한 건을 읽는다. 객체가 아니면 obj가 nil이고, 자료형이 맞지 않으면 typed가 거짓이다.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	err := e.Encode(v)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), err
}

// size는 발행을 wss 구독자에게 보낼 delivery의 바이트 수다. 접수한 발행은 이 꼴로도 상한 안에 들어야 한다.
