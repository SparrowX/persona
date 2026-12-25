package codexstart

import (
	"bufio"
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestRequestSkipsOtherIDsAndDecodes(t *testing.T) {
	in := &bytes.Buffer{}
	lines := bufio.NewScanner(strings.NewReader(`{"id":99,"result":{}}
{"id":7,"result":{"ok":true,"n":3}}
`))
	var got struct {
		OK bool `json:"ok"`
		N  int  `json:"n"`
	}
	reply, matched, err := Request(in, lines, 7, "model/list", map[string]any{"includeHidden": true}, &got)
	if err != nil || !matched {
		t.Fatalf("Request matched=%v err=%v", matched, err)
	}
	if reply.IsError() || !got.OK || got.N != 3 {
		t.Fatalf("unexpected reply=%+v decoded=%+v", reply, got)
	}
	if want := `"id":7,"method":"model/list"`; !strings.Contains(in.String(), want) {
		t.Fatalf("request frame %q does not contain %q", in.String(), want)
	}
}

func TestRequestReturnsRPCErrorReply(t *testing.T) {
	lines := bufio.NewScanner(strings.NewReader(`{"id":2,"error":{"code":-32601,"message":"unknown method"}}
`))
	reply, matched, err := Request(&bytes.Buffer{}, lines, 2, "project/list", nil, nil)
	if err != nil || !matched || !reply.IsError() || reply.Code() != -32601 || reply.Message() != "unknown method" {
		t.Fatalf("reply=%+v matched=%v err=%v", reply, matched, err)
	}
}

func TestRequestEndsWithoutAnswer(t *testing.T) {
	lines := bufio.NewScanner(strings.NewReader(`{"id":1,"result":{}}
`))
	_, matched, err := Request(&bytes.Buffer{}, lines, 42, "x", nil, nil)
	if err != nil || matched {
		t.Fatalf("expected no match, got matched=%v err=%v", matched, err)
	}
}

func TestRequestDecodeErrorWrapsMethod(t *testing.T) {
	lines := bufio.NewScanner(strings.NewReader(`{"id":1,"result":{"n":"not-an-int"}}
`))
	var got struct {
		N int `json:"n"`
	}
	_, matched, err := Request(&bytes.Buffer{}, lines, 1, "m", nil, &got)
	if !matched || err == nil || !strings.Contains(err.Error(), "m: invalid response") {
		t.Fatalf("matched=%v err=%v", matched, err)
	}
}

func TestRequestWriteError(t *testing.T) {
	w := &errWriter{}
	_, _, err := Request(w, bufio.NewScanner(strings.NewReader("")), 1, "m", nil, nil)
	if !errors.Is(err, errWriteFailed) {
		t.Fatalf("want write error, got %v", err)
	}
}

var errWriteFailed = errors.New("write failed")

type errWriter struct{}

func (*errWriter) Write([]byte) (int, error) { return 0, errWriteFailed }
