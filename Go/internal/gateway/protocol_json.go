//go:build goexperiment.jsonv2

package gateway

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
)

// Decode directly from the caller's slice. A streaming Decoder would first
// grow its own buffer to fit the entire document, including inline media.
// Match encoding/json's defaults, but keep exact numeric tool arguments.
var protocolJSONOptions = jsonv2.JoinOptions(json.DefaultOptionsV1(),
	jsonv2.WithUnmarshalers(jsonv2.UnmarshalFromFunc(func(d *jsontext.Decoder, dst *any) error {
		if d.PeekKind() != '0' {
			return errors.ErrUnsupported
		}
		raw, err := d.ReadValue()
		if err == nil {
			*dst = json.Number(string(raw))
		}
		return err
	})))

func decodeProtocolJSON(raw []byte, target any) error {
	return jsonv2.Unmarshal(raw, target, protocolJSONOptions)
}

func marshalGeneration(wire A, inlineBytes int) ([]byte, error) {
	if inlineBytes < 256<<10 || inlineBytes > 32<<20 {
		return json.Marshal(wire)
	}
	// MarshalWrite appends directly to a bytes.Buffer. Leave space for the
	// envelope and the encoder's 25% growth margin so it needn't clone the
	// whole result. Use the same escaping and number handling as json.Marshal.
	var dst bytes.Buffer
	size := inlineBytes + 64<<10
	dst.Grow(size + size/4)
	if err := jsonv2.MarshalWrite(&dst, wire, json.DefaultOptionsV1()); err != nil {
		return nil, err
	}
	return dst.Bytes(), nil
}
