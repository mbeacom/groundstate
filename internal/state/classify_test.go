package state

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClassify(t *testing.T) {
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	tests := []struct {
		name string
		raw  []byte
		want Kind
	}{
		{"raw state", []byte(`{"version":4,"terraform_version":"1.13.3","serial":1,"lineage":"L","outputs":{},"resources":[]}`), KindState},
		{"terraform show -json", read("terraform_show_json.json"), KindJSONState},
		{"tofu show -json", read("tofu_show_json.json"), KindJSONState},
		{"empty show -json", []byte(`{"format_version":"1.0"}`), KindJSONState},
		{"terraform backend record", read("terraform_backend_config.json"), KindBackendConfig},
		{"tofu backend record", read("tofu_backend_config.json"), KindBackendConfig},
		{"opentofu encrypted", read("opentofu_encrypted_state.json"), KindEncrypted},
		{"HCP API response", []byte(`{"data":{"id":"sv-1","type":"state-versions"}}`), KindAPIResponse},
		{"not JSON", []byte("not json"), KindUnknown},
		{"other JSON", []byte(`{"name":"x"}`), KindUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _ := Classify(tt.raw)
			if got != tt.want {
				t.Fatalf("Classify = %s, want %s", got, tt.want)
			}
			if (got == KindState) != (got.Explain() == "") {
				t.Fatalf("Explain for %s = %q", got, got.Explain())
			}
		})
	}
}
