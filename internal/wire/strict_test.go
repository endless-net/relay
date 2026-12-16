package wire

import (
	"encoding/base64"
	"testing"
)

func TestStrictRejectsAmbiguity(t *testing.T) {
	if _, _, err := DecodeClientMessage([]byte{'{', '"', 'x', '"', ':', '"', 0xff, '"', '}'}); err == nil {
		t.Fatal("invalid UTF-8 silently replaced")
	}
	for _, raw := range []string{`{"type":"client_frame","type":"client_frame"}`, `{"TYPE":"client_frame"}`, `{"credential":{"node_id":"a","node_id":"b"}}`, `{} {}`, `{"payload":"YQ==\n"}`, `{"payload":"YR=="}`} {
		if _, _, e := DecodeClientMessage([]byte(raw)); e == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	if frame, hb, e := DecodeClientMessage([]byte(`{"type":"client_frame","protocol_version":1,"peer_id":"p","peer_network_id":"n","payload":"YQ=="}`)); e != nil || hb || string(frame.Payload) != "a" {
		t.Fatal(e)
	}
}

func TestClientMessageStrictDispatch(t *testing.T) {
	const hb = `{"time":"2026-01-02T03:04:05Z","protocol_version":1,"type":"heartbeat"}`
	if _, ok, err := DecodeClientMessage([]byte(hb)); !ok || err != nil {
		t.Fatal(err)
	}
	const prefix = `{"peer_network_id":"n","peer_id":"p","protocol_version":1,"type":"client_frame",`
	for _, tail := range []string{`"payload":"YQ==","time":null}`, `"payload":"YQ==","peer_id":"p"}`, `"payload":"YQ==","\u0074ype":"client_frame"}`, `"payload":"YQ==\n"}`, `"payload":"YR=="}`, `"payload":"YQ=="} {}`, `"payload":"YQ==","x":1}`, `"payload":[97]}`} {
		if _, _, err := DecodeClientMessage([]byte(prefix + tail)); err == nil {
			t.Fatal(tail)
		}
	}
	for _, n := range []int{MaxFramePayloadBytes, MaxFramePayloadBytes + 1, MaxFramePayloadBytes + 2} {
		raw := prefix + `"payload":"` + base64.StdEncoding.EncodeToString(make([]byte, n)) + `"}`
		_, _, err := DecodeClientMessage([]byte(raw))
		if (err == nil) != (n == MaxFramePayloadBytes) {
			t.Fatal(n, err)
		}
	}
}
