package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Backend is the backend an initialised working directory is bound to, as
// the engine recorded it in <data dir>/terraform.tfstate after init. These
// are names and keys, never credentials.
type Backend struct {
	Type           string `json:"type"`
	StorageAccount string `json:"storageAccount,omitempty"`
	Container      string `json:"container,omitempty"`
	Key            string `json:"key,omitempty"`
}

func (b Backend) String() string {
	if b.Type != "azurerm" {
		return b.Type
	}
	return fmt.Sprintf("azurerm %s/%s/%s", b.StorageAccount, b.Container, b.Key)
}

// ReadBackend reads the backend binding of an initialised directory. With
// no recorded binding the engine uses the implicit local backend.
// TF_DATA_DIR (relative to dir) is honoured, as both engines do.
func ReadBackend(dir string) (Backend, error) {
	data := os.Getenv("TF_DATA_DIR")
	if data == "" {
		data = ".terraform"
	}
	if !filepath.IsAbs(data) {
		data = filepath.Join(dir, data)
	}
	b, err := os.ReadFile(filepath.Join(data, "terraform.tfstate"))
	if errors.Is(err, os.ErrNotExist) {
		return Backend{Type: "local"}, nil
	}
	if err != nil {
		return Backend{}, err
	}
	var doc struct {
		Backend *struct {
			Type   string         `json:"type"`
			Config map[string]any `json:"config"`
		} `json:"backend"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return Backend{}, errors.New("backend record is not valid JSON")
	}
	if doc.Backend == nil || doc.Backend.Type == "" {
		return Backend{Type: "local"}, nil
	}
	str := func(k string) string { s, _ := doc.Backend.Config[k].(string); return s }
	return Backend{
		Type:           doc.Backend.Type,
		StorageAccount: str("storage_account_name"),
		Container:      str("container_name"),
		Key:            str("key"),
	}, nil
}
