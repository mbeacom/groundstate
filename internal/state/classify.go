package state

import (
	"bytes"
	"encoding/json"
	"errors"
)

// Kind says what a file that looks like state actually is. Only KindState
// can be pushed by `move`.
type Kind string

const (
	// KindState is raw state (format v4): `state pull`, HCP's
	// hosted-state-download-url, terraform.tfstate(.backup), errored.tfstate.
	KindState Kind = "state"
	// KindJSONState is the external JSON representation (`terraform show
	// -json`, HCP's hosted-json-state-download-url). It has no lineage or
	// serial, so it can never be pushed.
	KindJSONState Kind = "json-state"
	// KindEncrypted is an OpenTofu encrypted envelope.
	KindEncrypted Kind = "encrypted"
	// KindBackendConfig is .terraform/terraform.tfstate: backend settings,
	// not state.
	KindBackendConfig Kind = "backend-config"
	// KindAPIResponse is a saved HCP/TFE API document. It may hold signed
	// download URLs, so it is treated as a secret and never echoed.
	KindAPIResponse Kind = "api-response"
	// KindUnknown is anything else (including unparseable state).
	KindUnknown Kind = "unknown"
)

// Explain says, without quoting the file, why a kind can't be moved and
// what to do instead. It is empty for KindState.
func (k Kind) Explain() string {
	switch k {
	case KindJSONState:
		return "JSON state export (show -json / hosted-json-state-download-url); it has no lineage or serial and cannot be pushed. Get the raw state (state pull / hosted-state-download-url), or reconstruct"
	case KindEncrypted:
		return ErrEncrypted.Error()
	case KindBackendConfig:
		return "backend settings (.terraform/terraform.tfstate), not state"
	case KindAPIResponse:
		return "an HCP/TFE API response, not state; it may hold signed download URLs, so treat the file as a secret"
	case KindUnknown:
		return "not a usable state file"
	}
	return ""
}

// Classify reads raw bytes and returns their kind. For KindState and
// KindEncrypted the Snapshot is filled (only lineage and serial for
// encrypted). It never returns content from the input.
func Classify(raw []byte) (Kind, Snapshot) {
	snap, err := Inspect(raw)
	switch {
	case err == nil:
		return KindState, snap
	case errors.Is(err, ErrEncrypted):
		return KindEncrypted, snap
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]json.RawMessage
	if dec.Decode(&doc) != nil {
		return KindUnknown, Snapshot{}
	}
	_, hasFormat := doc["format_version"]
	_, hasBackend := doc["backend"]
	_, hasLineage := doc["lineage"]
	_, hasData := doc["data"]
	switch {
	case hasFormat && !hasLineage:
		// show -json always carries format_version; values is absent
		// for an empty state.
		return KindJSONState, Snapshot{}
	case hasBackend && !hasLineage:
		return KindBackendConfig, Snapshot{}
	case hasData && !hasLineage:
		return KindAPIResponse, Snapshot{}
	}
	return KindUnknown, Snapshot{}
}
