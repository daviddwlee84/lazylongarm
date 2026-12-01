package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/pelletier/go-toml/v2"
)

// ErrChangedOnDisk means the config file changed while it was being edited
// by hand (another lazylongarm run saved it), so the edit was not written.
var ErrChangedOnDisk = errors.New("the config file changed while you edited it")

// Check parses and validates a config document the way Load would, without
// reading or writing any file. It returns the keys this build does not know
// (kept, not an error).
func Check(data []byte) ([]string, error) {
	c := &Config{}
	if err := toml.Unmarshal(data, c); err != nil {
		return nil, parseError("the edited config", err)
	}
	raw := map[string]any{}
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil, parseError("the edited config", err)
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	c.unknown = findUnknown(raw, reflect.TypeOf(*c), nil)
	return c.UnknownKeys(), nil
}

// WriteRaw replaces the config file at path with data verbatim (comments and
// layout kept), under the config lock, but only while the file still holds
// expect (nil = it did not exist). data must already pass Check.
func WriteRaw(path string, expect, data []byte) error {
	if _, err := Check(data); err != nil {
		return err
	}
	c := &Config{path: path}
	unlock, err := c.lock()
	if err != nil {
		return err
	}
	defer unlock()
	current, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if expect != nil {
			return ErrChangedOnDisk
		}
	case err != nil:
		return err
	case !bytes.Equal(current, expect):
		return ErrChangedOnDisk
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.toml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}
