package fl

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

// Found is one scan result: an agent the fleet could register.
type Found struct {
	Spec
	Via string `json:"via"`
}

// Scan looks for the harnesses of discover.harnesses on PATH (each as a
// tools-off agent and a full-access variant) and for the models of a local
// Ollama server. It reads nothing else and changes nothing.
func (f *Fleet) Scan() ([]Found, []string) {
	var out []Found
	var warns []string
	for _, h := range f.Cfg.Discover.Harnesses {
		p, err := exec.LookPath(driverProgram[h])
		if err != nil {
			continue
		}
		out = append(out,
			Found{Spec{Name: h, Description: "Discovered " + h + " with its tools off.", Kind: "harness", Driver: h,
				Access: "read", Tier: "read", Command: []string{}, PassEnv: []string{}, Pool: h}, p},
			Found{Spec{Name: h + "-full", Description: "Discovered " + h + " with its tools on; every job waits for a stamp.",
				Kind: "harness", Driver: h, Access: "full", Tier: "exec", Command: []string{}, PassEnv: []string{}, Pool: h}, p})
	}
	if u := f.Cfg.Discover.OllamaURL; u != "" {
		models, err := f.ollamaModels(u)
		if err != nil {
			warns = append(warns, fmt.Sprintf("ollama at %s: %v", u, err))
		}
		for _, m := range models {
			name := "ollama-" + sanitizeName(m)
			if !valueRe.MatchString(m) || !nameRe.MatchString(name) || len(name) > 64 {
				warns = append(warns, fmt.Sprintf("ollama model %q has a name the fleet cannot use", m))
				continue
			}
			out = append(out, Found{Spec{Name: name, Description: "Discovered local model " + m + ".", Kind: "local",
				Driver: "ollama", Model: m, Access: "read", Tier: "read", Command: []string{}, PassEnv: []string{}, Pool: "ollama"},
				strings.TrimRight(u, "/") + "/api/tags"})
		}
	}
	return out, warns
}

func (f *Fleet) ollamaModels(base string) ([]string, error) {
	c := &http.Client{Timeout: time.Duration(f.Cfg.Discover.TimeoutMS) * time.Millisecond,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Get(strings.TrimRight(base, "/") + "/api/tags")
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	var doc struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("bad answer: %v", err)
	}
	var names []string
	for _, m := range doc.Models {
		if len(names) == 200 {
			break
		}
		names = append(names, m.Name)
	}
	return names, nil
}

// WriteScan replaces the discovered layer with found (nil clears it).
func (f *Fleet) WriteScan(found []Found) error {
	specs := []Spec{}
	for _, x := range found {
		specs = append(specs, x.Spec)
	}
	return f.locked(func() error { return f.writeJSON("discovered.json", specs) })
}
