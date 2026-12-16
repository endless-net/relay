package wire

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

var errMessage = errors.New("invalid relay message")

// DecodeClientMessage consumes one flat client frame or heartbeat. Exact keys
// and duplicates are checked before dispatch, independent of field order.
func DecodeClientMessage(raw []byte) (ClientFrame, bool, error) {
	var frame ClientFrame
	if !utf8.Valid(raw) {
		return frame, false, errMessage
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	first, err := dec.Token()
	if err != nil || first != json.Delim('{') {
		return frame, false, errMessage
	}
	var stamp, encoded string
	fields := map[string]any{
		"type": &frame.Type, "protocol_version": &frame.ProtocolVersion,
		"peer_id": &frame.PeerID, "peer_network_id": &frame.PeerNetworkID,
		"payload": &encoded, "time": &stamp,
	}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		target := fields[name]
		if err != nil || !ok || target == nil || dec.Decode(target) != nil {
			return ClientFrame{}, false, errMessage
		}
		delete(fields, name)
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return ClientFrame{}, false, errMessage
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return ClientFrame{}, false, errMessage
	}
	if frame.Type == MessageHeartbeat {
		if frame.ProtocolVersion != Version || len(fields) != 3 || fields["time"] != nil {
			return ClientFrame{}, false, errMessage
		}
		if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil {
			return ClientFrame{}, false, errMessage
		}
		return ClientFrame{}, true, nil
	}
	// Strict rejects nonzero padding bits but still permits line breaks.
	if fields["time"] == nil || len(fields) != 1 || strings.ContainsAny(encoded, "\r\n") || len(encoded) > base64.StdEncoding.EncodedLen(MaxFramePayloadBytes) {
		return ClientFrame{}, false, errMessage
	}
	frame.Payload, err = base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || frame.Validate() != nil {
		return ClientFrame{}, false, errMessage
	}
	return frame, false, nil
}
