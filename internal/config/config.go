// Package config is dcide's own settings file, config.json in the user's
// config folder (DCIDE_CONFIG names another): the defaults `dcide models use`
// and the window's "Set as default" choose, which the command line, the
// daemon and the window all start from. A flag beats an environment
// variable, which beats this file, which beats the lock's default.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Config is the file's contents. A field left empty means the lock's
// default.
type Config struct {
	// Model is the decision model's name in the lock.
	Model string `json:"model,omitempty"`
	// ASRModel is the speech model's name in the lock.
	ASRModel string `json:"asr_model,omitempty"`
}

// Path is the file: DCIDE_CONFIG, else dcide/config.json in the user's
// config folder; "" when there is no such folder.
func Path() string {
	if p := os.Getenv("DCIDE_CONFIG"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "dcide", "config.json")
}

// Load reads the file. A file that is not there is the zero Config.
func Load() (Config, error) {
	var c Config
	p := Path()
	if p == "" {
		return c, nil
	}
	raw, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, fmt.Errorf("%s: %w", p, err)
	}
	return c, nil
}

// Get is Load without its error: a file that cannot be read sets nothing.
func Get() Config {
	c, _ := Load()
	return c
}

// Save writes the file, whole, by renaming a finished copy into place.
func Save(c Config) error {
	p := Path()
	if p == "" {
		return errors.New("there is no user config folder to keep dcide's settings in")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
