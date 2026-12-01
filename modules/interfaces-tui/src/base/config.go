// Package base is everything the terminal interface needs without a terminal:
// config, texts, the API client, and the plain commands. Standard library only,
// so the cli entrypoint builds without the interface's dependencies.
package base

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Name is this module's name in the mesh.
const Name = "interfaces-tui"

// Version is the module version (module.json).
const Version = "0.1.1"

// Places in tab order.
var Places = []string{"home", "inbox", "work", "modules", "log", "config"}

// Config is the module's merged config.
type Config struct {
	Enabled bool `json:"enabled"`
	UI      struct {
		Locale       string `json:"locale"`
		StartPlace   string `json:"start_place"`
		PulseSeconds int    `json:"pulse_seconds"`
		LogLimit     int    `json:"log_limit"`
		Mouse        bool   `json:"mouse"`
	} `json:"ui"`
	Colors struct {
		Accent     string `json:"accent"`
		AccentText string `json:"accent_text"`
		Danger     string `json:"danger"`
		DangerText string `json:"danger_text"`
		Silver     string `json:"silver"`
		Highlight  string `json:"highlight"`
		Line       string `json:"line"`
		Mute       string `json:"mute"`
	} `json:"colors"`
}

// Defaults mirrors config.default.toml.
func Defaults() Config {
	var c Config
	c.UI.Locale, c.UI.StartPlace, c.UI.PulseSeconds, c.UI.LogLimit, c.UI.Mouse = "en", "home", 2, 300, true
	c.Colors.Accent, c.Colors.AccentText = "#105c5c", "#1f8a8a"
	c.Colors.Danger, c.Colors.DangerText = "#750f0f", "#b83a3a"
	c.Colors.Silver, c.Colors.Highlight = "#c0c0c0", "#7fffd4"
	c.Colors.Line, c.Colors.Mute = "#262626", "#7a7a7a"
	return c
}

var colorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// ParseConfig merges JSON over the defaults and validates every key.
func ParseConfig(raw []byte) (Config, error) {
	c := Defaults()
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &c); err != nil {
			return c, fmt.Errorf("config: %w", err)
		}
	}
	return c, c.Check()
}

// Check names the first invalid key.
func (c Config) Check() error {
	if c.UI.Locale != "en" && c.UI.Locale != "pl" {
		return fmt.Errorf("ui.locale must be en or pl")
	}
	if !IsPlace(c.UI.StartPlace) {
		return fmt.Errorf("ui.start_place must be one of %s", strings.Join(Places, ", "))
	}
	if c.UI.PulseSeconds < 1 || c.UI.PulseSeconds > 3600 {
		return fmt.Errorf("ui.pulse_seconds must be an integer from 1 to 3600")
	}
	if c.UI.LogLimit < 10 || c.UI.LogLimit > 1000 {
		return fmt.Errorf("ui.log_limit must be an integer from 10 to 1000")
	}
	for _, x := range []struct{ key, v string }{
		{"accent", c.Colors.Accent}, {"accent_text", c.Colors.AccentText}, {"danger", c.Colors.Danger},
		{"danger_text", c.Colors.DangerText}, {"silver", c.Colors.Silver}, {"highlight", c.Colors.Highlight},
		{"line", c.Colors.Line}, {"mute", c.Colors.Mute},
	} {
		if !colorRe.MatchString(x.v) {
			return fmt.Errorf("colors.%s must look like #105c5c", x.key)
		}
	}
	return nil
}

// IsPlace reports whether s names a place.
func IsPlace(s string) bool {
	for _, p := range Places {
		if p == s {
			return true
		}
	}
	return false
}
