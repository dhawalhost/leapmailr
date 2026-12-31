package service

import (
	"bytes"
	"encoding/json"
)

// checkObject accepts a JSON object, or nothing.
func checkObject(name string, v *json.RawMessage) error {
	*v = orNothing(*v)
	if *v != nil && (!json.Valid(*v) || !bytes.HasPrefix(bytes.TrimSpace(*v), []byte("{"))) {
		return invalid("%s must be a JSON object", name)
	}
	return nil
}

// orNothing turns a JSON null into an empty column.
func orNothing(v json.RawMessage) json.RawMessage {
	if len(v) == 0 || string(v) == "null" {
		return nil
	}
	return v
}
