package fl

import "testing"

func TestLoopbackURL(t *testing.T) {
	for u, want := range map[string]bool{
		"http://127.0.0.1:11434":          true,
		"http://localhost:11434/":         true,
		"http://[::1]:11434":              true,
		"https://127.0.0.1:11434":         false,
		"http://127.0.0.1:1@evil.example": false,
		"http://127.0.0.1.evil.example":   false,
		"http://localhost.evil.example":   false,
		"http://10.0.0.2:11434":           false,
	} {
		if got := loopbackURL(u); got != want {
			t.Errorf("loopbackURL(%q) = %v, want %v", u, got, want)
		}
	}
}

func TestSanitizeName(t *testing.T) {
	for in, want := range map[string]string{"qwen3:8b": "qwen3-8b", "hf.co/X/Y:Q4_K": "hf-co-x-y-q4-k", "--a--": "a"} {
		if got := sanitizeName(in); got != want {
			t.Errorf("sanitizeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalize(t *testing.T) {
	s := Spec{Name: "loc", Driver: "ollama", Model: "qwen3:8b", Tier: "read"}
	if err := s.normalize(); err != nil {
		t.Fatal(err)
	}
	if s.Kind != "local" || s.Access != "read" || s.Pool != "ollama" {
		t.Errorf("defaults: %+v", s)
	}
	raw := Spec{Name: "raw", Command: []string{"/usr/bin/tr", "a", "b"}, Tier: "write"}
	if err := raw.normalize(); err != nil || raw.Pool != "tr" || raw.Kind != "harness" {
		t.Errorf("raw: %v %+v", err, raw)
	}
	for _, bad := range []Spec{
		{Name: "a", Driver: "claude", Access: "full", Tier: "write"},
		{Name: "a", Driver: "echo", Access: "full", Tier: "exec"},
		{Name: "a", Command: []string{"cat"}, Model: "m", Tier: "read"},
		{Name: "a", Driver: "ollama", Tier: "read"},
		{Name: "A", Driver: "echo", Tier: "read"},
		{Name: "a", Command: []string{"cat"}, Tier: "read", PassEnv: []string{"KOMBINAT_DATA"}},
	} {
		if err := bad.normalize(); err == nil {
			t.Errorf("normalize(%+v) passed", bad)
		}
	}
}

func TestCaps(t *testing.T) {
	c, err := LoadConfig(`{"meter": {"caps": ["claude=40/400", "ollama=0/50"]}}`)
	if err != nil {
		t.Fatal(err)
	}
	if k := c.CapOf("claude"); k.PerHour != 40 || k.PerDay != 400 {
		t.Errorf("claude cap: %+v", k)
	}
	if k := c.CapOf("none"); k.PerHour != 0 || k.PerDay != 0 {
		t.Errorf("no cap: %+v", k)
	}
	if _, err := LoadConfig(`{"meter": {"caps": ["a=1/1", "a=2/2"]}}`); err == nil {
		t.Error("a pool listed twice passed")
	}
}
