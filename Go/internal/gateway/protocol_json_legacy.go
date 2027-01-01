//go:build !goexperiment.jsonv2

package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
)

// Compatibility for toolchains explicitly built with GOEXPERIMENT=nojsonv2.
func decodeProtocolJSON(raw []byte, target any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(target); err != nil {
		return err
	}
	if len(bytes.Trim(raw[dec.InputOffset():], " \r\n\t")) != 0 {
		return errors.New("unexpected data after JSON value")
	}
	return nil
}

func marshalGeneration(wire A, _ int) ([]byte, error) {
	return json.Marshal(wire)
}
