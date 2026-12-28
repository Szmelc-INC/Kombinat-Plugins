package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
)

const (
	exitInternal = 1
	exitUsage    = 2
	exitNotFound = 3
	exitConfig   = 5
	exitRefused  = 7
)

type failure struct {
	code int
	msg  string
}

func (f failure) Error() string { return f.msg }

func fail(code int, format string, a ...any) error { return failure{code, fmt.Sprintf(format, a...)} }

func exitCode(err error) int {
	var f failure
	if errors.As(err, &f) {
		return f.code
	}
	return exitInternal
}

// Config mirrors config.default.toml; tests/capabilities.sh checks that both agree.
type Config struct {
	Enabled  bool `json:"enabled"`
	Register struct {
		Allow []string `json:"allow"`
		Deny  []string `json:"deny"`
	} `json:"register"`
	Require struct {
		Verified []string `json:"verified"`
	} `json:"require"`
	Probes struct {
		MaxAgeDays int `json:"max_age_days"`
	} `json:"probes"`
	Modules struct {
		Fleet  string `json:"fleet"`
		Worker string `json:"worker"`
	} `json:"modules"`

	allow, deny []rule
}

// rule is one "WHO=CAPABILITY" of the human's config.
type rule struct{ who, capability string }

func (r rule) matches(a agent, capability string) bool {
	return (r.who == "*" || r.who == a.Name || (a.Driver != "" && r.who == "driver:"+a.Driver)) && covers(r.capability, capability)
}

// covers says that the bare family name stands for each of its members: tools for tools:SET.
func covers(have, asked string) bool {
	family, _, _ := strings.Cut(asked, ":")
	return have == asked || have == family
}

var (
	nameRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	whoRe  = regexp.MustCompile(`^(\*|(driver:)?[a-z][a-z0-9]*(-[a-z0-9]+)*)$`)
	// capabilityRe takes the names this module knows and any other the human registers.
	capabilityRe = regexp.MustCompile(`^[a-z][a-z0-9]*([.-][a-z0-9]+)*(:[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127})?$`)
)

// validCapability refuses a value on a name that has none: a yes to
// network:HOST would step around what a probe says about network.
func validCapability(s string) bool {
	family, _, valued := strings.Cut(s, ":")
	return capabilityRe.MatchString(s) && !(valued && slices.Contains(fixed, family))
}

func loadConfig() (Config, error) {
	var c Config
	c.Register.Allow, c.Register.Deny, c.Require.Verified = []string{}, []string{}, []string{}
	c.Probes.MaxAgeDays = 30
	c.Modules.Fleet, c.Modules.Worker = "fleet", "worker"
	if raw := os.Getenv("KOMBINAT_CONFIG"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fail(exitConfig, "KOMBINAT_CONFIG: %v", err)
		}
	}
	for _, l := range []struct {
		key  string
		from []string
		to   *[]rule
	}{{"register.allow", c.Register.Allow, &c.allow}, {"register.deny", c.Register.Deny, &c.deny}} {
		for _, s := range l.from {
			who, capability, _ := strings.Cut(s, "=")
			if !whoRe.MatchString(who) || !validCapability(capability) {
				return c, fail(exitConfig, "%s: %q is not WHO=CAPABILITY (an agent, driver:NAME or *; e.g. files.write or tools:SET)", l.key, s)
			}
			*l.to = append(*l.to, rule{who, capability})
		}
	}
	for _, s := range c.Require.Verified {
		if !validCapability(s) {
			return c, fail(exitConfig, "require.verified: %q is not a capability", s)
		}
	}
	if d := c.Probes.MaxAgeDays; d < 0 || d > 3650 {
		return c, fail(exitConfig, "probes.max_age_days must be 0 to 3650")
	}
	if !nameRe.MatchString(c.Modules.Fleet) {
		return c, fail(exitConfig, "modules.fleet must be a module name")
	}
	if m := c.Modules.Worker; m != "" && !nameRe.MatchString(m) {
		return c, fail(exitConfig, "modules.worker must be a module name or empty")
	}
	return c, nil
}

func (c Config) mustVerify(capability string) bool {
	return slices.ContainsFunc(c.Require.Verified, func(have string) bool { return covers(have, capability) })
}
