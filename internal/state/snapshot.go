// Package state inspects Terraform/OpenTofu state and decides whether `move`
// may push a source state over a target (spec §4.2, ADR-0004 invariant 5).
//
// Nothing here performs I/O against a backend. The decision is a pure function
// so every row of the decision table is tested without Azure.
package state

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// SupportedFormatVersion is the only state format `move` accepts.
const SupportedFormatVersion = 4

// Snapshot is what `move` needs to know about one state, and nothing else.
// It never holds resource attributes, so it is safe to log (ADR-0004 invariant 4).
type Snapshot struct {
	FormatVersion    int    `json:"formatVersion"`
	Lineage          string `json:"lineage"`
	Serial           uint64 `json:"serial"`
	TerraformVersion string `json:"terraformVersion"`
	// PayloadHash is the SHA-256 of the state with `serial` and
	// `terraform_version` removed, in canonical JSON. Two states with the same
	// payload are the same state, whatever their serial: azurerm increments
	// the serial on the first push into an empty key.
	PayloadHash string `json:"payloadHash"`
	// Resources is the number of resource entries, for evidence.
	Resources int `json:"resources"`
	// Empty is true when the state has no resources and no outputs, the
	// same test Terraform's own state push uses. azurerm writes such a
	// state, with a fresh lineage, the first time init touches a key.
	Empty bool `json:"empty"`
}

// ErrNotState means the input is not a usable state file. Messages built from
// it never include state content.
var ErrNotState = errors.New("not a usable state file")

// ErrEncrypted means the state is an OpenTofu encrypted envelope. Only its
// lineage and serial are readable. groundstate does not decrypt state
// (ADR-0006 item 3 is open), so it must be decrypted outside the tool.
var ErrEncrypted = errors.New("state is encrypted (OpenTofu state encryption); groundstate cannot read it, decrypt it outside groundstate first")

// Inspect parses raw state bytes into a Snapshot.
func Inspect(raw []byte) (Snapshot, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // keep numbers exact so hashing is stable
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		// Deliberately drop the decoder's message: it can quote input bytes.
		return Snapshot{}, fmt.Errorf("%w: invalid JSON", ErrNotState)
	}

	var s Snapshot
	if _, enc := doc["encryption_version"]; enc {
		s.Lineage, _ = doc["lineage"].(string)
		if n, ok := doc["serial"].(json.Number); ok {
			if v, err := n.Int64(); err == nil && v >= 0 {
				s.Serial = uint64(v)
			}
		}
		return s, ErrEncrypted
	}
	v, ok := doc["version"].(json.Number)
	if !ok {
		return Snapshot{}, fmt.Errorf("%w: missing version", ErrNotState)
	}
	fv, err := v.Int64()
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: version is not an integer", ErrNotState)
	}
	s.FormatVersion = int(fv)

	if s.Lineage, ok = doc["lineage"].(string); !ok || s.Lineage == "" {
		return Snapshot{}, fmt.Errorf("%w: missing lineage", ErrNotState)
	}
	sn, ok := doc["serial"].(json.Number)
	if !ok {
		return Snapshot{}, fmt.Errorf("%w: missing serial", ErrNotState)
	}
	serial, err := sn.Int64()
	if err != nil || serial < 0 {
		return Snapshot{}, fmt.Errorf("%w: serial is not a non-negative integer", ErrNotState)
	}
	s.Serial = uint64(serial)
	s.TerraformVersion, _ = doc["terraform_version"].(string)
	if rs, ok := doc["resources"].([]any); ok {
		s.Resources = len(rs)
	}
	outs, _ := doc["outputs"].(map[string]any)
	s.Empty = s.Resources == 0 && len(outs) == 0

	delete(doc, "serial")
	delete(doc, "terraform_version")
	canon, err := json.Marshal(doc) // encoding/json sorts map keys
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: cannot canonicalise", ErrNotState)
	}
	sum := sha256.Sum256(canon)
	s.PayloadHash = hex.EncodeToString(sum[:])
	return s, nil
}
