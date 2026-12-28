// Package dc is the discord module: a bot that tells the owner what waits,
// failed or finished, and takes a few commands back. Other modules are reached
// only through the module bus.
package dc

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	discordAPI = "https://discord.com/api/v10"
	// TokenName is the token's file in the root's secrets directory. The core reads
	// only api_token and token-* there, so a bot token never becomes an API token.
	TokenName = "discord_bot_token"
)

var (
	idRe     = regexp.MustCompile(`^[0-9]{5,20}$`)
	actionRe = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z0-9_-]+)+$`)
	tokenRe  = regexp.MustCompile(`^[A-Za-z0-9._-]{20,200}$`)
)

// Config mirrors config.default.toml.
type Config struct {
	Enabled bool `json:"enabled"`
	Discord struct {
		GuildID string `json:"guild_id"`
		APIURL  string `json:"api_url"`
	} `json:"discord"`
	Owner struct {
		IDs []string `json:"ids"`
	} `json:"owner"`
	Channels struct {
		Controls string `json:"controls"`
		Logs     string `json:"logs"`
	} `json:"channels"`
	Notify struct {
		Waiting       []string `json:"waiting"`
		Failures      []string `json:"failures"`
		Finished      []string `json:"finished"`
		MaxAgeMinutes int      `json:"max_age_minutes"`
	} `json:"notify"`
	Share struct {
		Titles bool `json:"titles"`
	} `json:"share"`
	Chat struct {
		Enabled bool `json:"enabled"`
	} `json:"chat"`
	Approve struct {
		Tiers         []string `json:"tiers"`
		WindowSeconds int      `json:"window_seconds"`
	} `json:"approve"`
	Output struct {
		Locale string `json:"locale"`
	} `json:"output"`
}

// Defaults returns the values of config.default.toml.
func Defaults() Config {
	var c Config
	c.Discord.APIURL = discordAPI
	c.Owner.IDs = []string{}
	c.Notify.Waiting = []string{"approvals.request"}
	c.Notify.Failures = []string{"worker.failed", "proposals.run.failed", "core.module.worker.exit"}
	c.Notify.Finished = []string{"worker.done"}
	c.Notify.MaxAgeMinutes = 60
	c.Share.Titles = true
	c.Approve.Tiers, c.Approve.WindowSeconds = []string{}, 300
	c.Output.Locale = "en"
	return c
}

// LoadConfig merges KOMBINAT_CONFIG (JSON) over the defaults and checks it.
func LoadConfig(raw string) (Config, error) {
	c := Defaults()
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fmt.Errorf("KOMBINAT_CONFIG: %w", err)
		}
	}
	return c, c.check()
}

func (c *Config) check() error {
	if _, err := apiBase(c.Discord.APIURL); err != nil {
		return err
	}
	// In a fixed order: the same mistakes must read the same at every start.
	for _, id := range [][2]string{{"discord.guild_id", c.Discord.GuildID}, {"channels.controls", c.Channels.Controls}, {"channels.logs", c.Channels.Logs}} {
		if id[1] != "" && !idRe.MatchString(id[1]) {
			return fmt.Errorf("%s %q is not a Discord id (digits only, in quotes)", id[0], id[1])
		}
	}
	for _, id := range c.Owner.IDs {
		if !idRe.MatchString(id) {
			return fmt.Errorf("owner.ids %q is not a Discord id (digits only, in quotes)", id)
		}
	}
	seen := map[string]bool{}
	for _, l := range []struct {
		key  string
		list []string
	}{{"notify.waiting", c.Notify.Waiting}, {"notify.failures", c.Notify.Failures}, {"notify.finished", c.Notify.Finished}} {
		for _, a := range l.list {
			// The bot's own calls are core.module.run events: sending those would feed itself.
			if !actionRe.MatchString(a) || strings.HasPrefix(a, "discord.") || a == "core.module.run" {
				return fmt.Errorf("%s: %q cannot be sent (want an event action; not discord.* or core.module.run)", l.key, a)
			}
			if seen[a] {
				return fmt.Errorf("%s: %q is listed twice", l.key, a)
			}
			seen[a] = true
		}
	}
	for _, t := range c.Approve.Tiers {
		if !slices.Contains([]string{"read", "write", "exec"}, t) {
			return fmt.Errorf("approve.tiers: %q is not read, write or exec", t)
		}
	}
	if n := c.Approve.WindowSeconds; n < 30 || n > 840 {
		return fmt.Errorf("approve.window_seconds must be 30-840, got %d", n)
	}
	if n := c.Notify.MaxAgeMinutes; n < 0 || n > 10080 {
		return fmt.Errorf("notify.max_age_minutes must be 0-10080, got %d", n)
	}
	if !slices.Contains([]string{"en", "pl"}, c.Output.Locale) {
		return fmt.Errorf("output.locale %q is not en or pl", c.Output.Locale)
	}
	return nil
}

// Missing names the settings without which the bot does not start.
func (c *Config) Missing() []string {
	var out []string
	if c.Discord.GuildID == "" {
		out = append(out, "discord.guild_id is empty")
	}
	if len(c.Owner.IDs) == 0 {
		out = append(out, "owner.ids is empty")
	}
	if c.Channels.Controls == "" {
		out = append(out, "channels.controls is empty")
	}
	return out
}

// apiBase accepts Discord's own API or a loopback address (tests), so no setting
// can send the token anywhere else. It reports whether the address is loopback.
func apiBase(s string) (loopback bool, err error) {
	if s == discordAPI {
		return false, nil
	}
	if u, err := url.Parse(s); err == nil && u.Scheme == "http" && u.User == nil && u.RawQuery == "" && isLoopback(u.Hostname()) {
		return true, nil
	}
	return false, fmt.Errorf("discord.api_url must be %s", discordAPI)
}

func isLoopback(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// gatewayURL checks a gateway address Discord answered with and adds the version.
func gatewayURL(s string, loopback bool) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || u.User != nil {
		return nil, errors.New("the gateway address is not usable")
	}
	host := u.Hostname()
	if loopback {
		if u.Scheme != "ws" || !isLoopback(host) {
			return nil, errors.New("a loopback API must name a loopback gateway")
		}
	} else if u.Scheme != "wss" || (u.Port() != "" && u.Port() != "443") || !strings.HasSuffix(host, ".discord.gg") {
		return nil, fmt.Errorf("the gateway %q is not Discord's", host)
	}
	u.RawQuery = "v=10&encoding=json"
	return u, nil
}

// tokenPath is ROOT/secrets/discord_bot_token; the core keeps module data in ROOT/var/modules/NAME.
func tokenPath(data string) string {
	return filepath.Join(data, "..", "..", "..", "secrets", TokenName)
}

// tokenMark tells one version of the token file from the next, without its content.
func tokenMark(data string) string {
	info, err := os.Lstat(tokenPath(data))
	if err != nil {
		return ""
	}
	return info.ModTime().UTC().Format(time.RFC3339Nano)
}

// readToken reads the bot token from a plain file only its owner can read. Its
// errors never hold the content.
func readToken(data string) (string, error) {
	where := "secrets/" + TokenName
	if data == "" {
		return "", errors.New("KOMBINAT_DATA is not set")
	}
	path := tokenPath(data)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%s does not exist", where)
	}
	if err != nil {
		return "", fmt.Errorf("%s cannot be read", where)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a plain file", where)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s can be read by others: chmod 600 it", where)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s cannot be read", where)
	}
	tok := strings.TrimSpace(string(raw))
	if !tokenRe.MatchString(tok) {
		return "", fmt.Errorf("%s does not hold one bot token", where)
	}
	return tok, nil
}
