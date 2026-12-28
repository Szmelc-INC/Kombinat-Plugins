// Package co connects two Kombinat instances: messages and a shared list of
// goals over mutually authenticated TLS. What a peer sends is stored as text
// and shown; nothing here starts a job, runs a command or changes a setting
// because of it.
package co

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Config mirrors config.default.toml; tests/coop.sh checks that both agree.
type Config struct {
	Enabled bool `json:"enabled"`
	Listen  struct {
		Enabled bool   `json:"enabled"`
		Address string `json:"address"`
		Port    int    `json:"port"`
		Public  string `json:"public"`
	} `json:"listen"`
	Sync struct {
		Seconds int `json:"seconds"`
	} `json:"sync"`
	Limits struct {
		MessageBytes      int `json:"message_bytes"`
		ItemsPerHour      int `json:"items_per_hour"`
		RequestsPerMinute int `json:"requests_per_minute"`
		KeptMessages      int `json:"kept_messages"`
	} `json:"limits"`
	Notify struct {
		Module string `json:"module"`
	} `json:"notify"`
	Output struct {
		Locale string `json:"locale"`
	} `json:"output"`
	Gates struct {
		HumanActors []string `json:"human_actors"`
		SendActors  []string `json:"send_actors"`
	} `json:"gates"`
}

// failure is an error with a code from the closed list in MODULE.md.
type failure struct{ code, msg string }

func (f failure) Error() string { return f.msg }

func fail(code, format string, a ...any) error { return failure{code, fmt.Sprintf(format, a...)} }

var exitCodes = map[string]int{"internal": 1, "invalid": 2, "not_found": 3, "conflict": 4, "config": 5, "unreachable": 6, "forbidden": 7}

func codeOf(err error) string {
	var f failure
	if errors.As(err, &f) {
		return f.code
	}
	return "internal"
}

func loadConfig() (Config, error) {
	var c Config
	c.Listen.Address = "127.0.0.1"
	c.Listen.Port = 2145
	c.Sync.Seconds = 20
	c.Limits.MessageBytes = 8192
	c.Limits.ItemsPerHour = 300
	c.Limits.RequestsPerMinute = 60
	c.Limits.KeptMessages = 500
	c.Notify.Module = "notifications"
	c.Output.Locale = "en"
	c.Gates.HumanActors = []string{"cli", "web", "tui"}
	c.Gates.SendActors = []string{}
	if raw := os.Getenv("KOMBINAT_CONFIG"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fail("config", "KOMBINAT_CONFIG: %v", err)
		}
	}
	for _, r := range []struct {
		key         string
		v, min, max int
	}{
		{"listen.port", c.Listen.Port, 1024, 65535},
		{"sync.seconds", c.Sync.Seconds, 5, 3600},
		{"limits.message_bytes", c.Limits.MessageBytes, 256, 65536},
		{"limits.items_per_hour", c.Limits.ItemsPerHour, 1, 10000},
		{"limits.requests_per_minute", c.Limits.RequestsPerMinute, 10, 600},
		{"limits.kept_messages", c.Limits.KeptMessages, 50, 5000},
	} {
		if r.v < r.min || r.v > r.max {
			return c, fail("config", "%s must be %d to %d", r.key, r.min, r.max)
		}
	}
	ip, err := netip.ParseAddr(c.Listen.Address)
	if err != nil || ip.Unmap().IsUnspecified() || ip.IsMulticast() {
		return c, fail("config", "listen.address must be one IP address of this computer, never 0.0.0.0 or ::")
	}
	if c.Listen.Public != "" {
		if _, err := cleanAddress(c.Listen.Public); err != nil {
			return c, fail("config", "listen.public: %v", err)
		}
	}
	if c.Notify.Module != "" && !regexp.MustCompile(`^[a-z][a-z0-9-]*$`).MatchString(c.Notify.Module) {
		return c, fail("config", "notify.module must be a module name")
	}
	if c.Output.Locale != "en" && c.Output.Locale != "pl" {
		return c, fail("config", "output.locale must be en or pl")
	}
	return c, nil
}

// actor is who asks. Only the core sets KOMBINAT_ACTOR, so a run by hand
// without the core counts as the human.
func (c Config) human() bool {
	actor := os.Getenv("KOMBINAT_ACTOR")
	return actor == "" || slices.Contains(c.Gates.HumanActors, actor)
}

func (c Config) maySend() bool {
	return c.human() || slices.Contains(c.Gates.SendActors, os.Getenv("KOMBINAT_ACTOR"))
}

// by marks what is sent: "human" or "agent".
func (c Config) by() string {
	if c.human() {
		return byHuman
	}
	return byAgent
}

func (c Config) listenOn() string {
	return net.JoinHostPort(c.Listen.Address, strconv.Itoa(c.Listen.Port))
}

var hostShape = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._:%-]*[A-Za-z0-9])?$|^::1$`)

// cleanAddress checks HOST:PORT as the human typed it or as a card carries it.
func cleanAddress(s string) (string, error) {
	host, port, err := net.SplitHostPort(strings.TrimSpace(s))
	n, perr := strconv.Atoi(port)
	if err != nil || perr != nil || n < 1 || n > 65535 || len(host) > 253 || !hostShape.MatchString(host) {
		return "", fail("invalid", "an address is HOST:PORT, for example 100.64.0.7:2145")
	}
	if ip, err := netip.ParseAddr(host); err == nil && ip.Unmap().IsUnspecified() {
		return "", fail("invalid", "%s is no address to connect to", host)
	}
	return net.JoinHostPort(host, strconv.Itoa(n)), nil
}

// texts reads the module's own language pack, English first.
func texts(locale string) func(key string, vars ...string) string {
	all := map[string]string{}
	for _, l := range []string{"en", locale} {
		if raw, err := os.ReadFile(filepath.Join("locales", l+".json")); err == nil {
			_ = json.Unmarshal(raw, &all)
		}
	}
	return func(key string, vars ...string) string {
		s := all["module.coop."+key]
		if s == "" {
			s = key
		}
		return strings.NewReplacer(vars...).Replace(s)
	}
}
