package wire

import (
	"testing"
)

func TestStrictRejectsAmbiguity(t *testing.T) {
	if err := CheckJSON([]byte{'{', '"', 'x', '"', ':', '"', 0xff, '"', '}'}); err == nil {
		t.Fatal("invalid UTF-8 silently replaced")
	}
	for _, raw := range []string{`{"type":"client_frame","type":"client_frame"}`, `{"TYPE":"client_frame"}`, `{"credential":{"node_id":"a","node_id":"b"}}`, `{} {}`, `{"payload":"YQ==\n"}`, `{"payload":"YR=="}`} {
		var frame ClientFrame
		if e := DecodeStrict([]byte(raw), &frame); e == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	var frame ClientFrame
	if e := DecodeStrict([]byte(`{"type":"client_frame","protocol_version":1,"peer_id":"p","peer_network_id":"n","payload":"YQ=="}`), &frame); e != nil {
		t.Fatal(e)
	}
}
