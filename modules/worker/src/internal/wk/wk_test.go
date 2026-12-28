package wk

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
)

func testWorker(t *testing.T, dir, name, cfg string) *Worker {
	t.Helper()
	c, err := LoadConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &Worker{Cfg: c, Store: Store{Dir: dir}, Bus: &Bus{}, Actor: "test", Name: name,
		Logf: func(string, ...any) {}}
}

// Claims from many workers at once never take one job twice and never pass
// the limits counted over all of them.
func TestClaimsAcrossWorkers(t *testing.T) {
	dir := t.TempDir()
	cfg := `{"limits": {"max_parallel": 3, "per_agent": 2, "per_adapter": ["sh=1"]},
	  "agents": [{"name": "a", "command": ["cat"], "tier": "read"},
	             {"name": "b", "command": ["cat"], "adapter": "cat2", "tier": "read"},
	             {"name": "c", "command": ["sh"], "tier": "read"}]}`
	w0 := testWorker(t, dir, "w0", cfg)
	for i := 0; i < 30; i++ {
		if _, err := w0.Enqueue(EnqueueRequest{Agent: []string{"a", "b", "c"}[i%3], Prompt: fmt.Sprint("p", i)}); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	seen := map[int64]string{}
	var wg sync.WaitGroup
	for k := 0; k < 8; k++ {
		w := testWorker(t, dir, fmt.Sprint("w", k+1), cfg)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				c, err := w.claim()
				if err != nil {
					t.Error(err)
					return
				}
				if c == nil {
					return
				}
				mu.Lock()
				if prev, ok := seen[c.job.ID]; ok {
					t.Errorf("job %d claimed by %s and %s", c.job.ID, prev, w.Name)
				}
				seen[c.job.ID] = w.Name
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	d, err := w0.Store.Read()
	if err != nil {
		t.Fatal(err)
	}
	cnt := countRunning(d)
	if cnt.total != 3 || cnt.adapter["sh"] != 1 || cnt.agent["a"] > 2 || cnt.agent["b"] > 2 {
		t.Fatalf("limits passed: %+v", cnt)
	}
	if len(seen) != 3 {
		t.Fatalf("claimed %d jobs, want 3", len(seen))
	}
}

func TestScrub(t *testing.T) {
	c, err := LoadConfig(`{"redact": {"patterns": ["internal-[0-9]+"]}}`)
	if err != nil {
		t.Fatal(err)
	}
	in := "key sk-abcdefghijklmnop1234 and ghp_abcdefghijklmnopqrstuvwxyz12 password: \"hunter 2\" internal-42 ok"
	out := c.Scrub(in)
	for _, leak := range []string{"sk-abc", "ghp_", "hunter", "internal-42"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q leaked: %s", leak, out)
		}
	}
	if !strings.HasSuffix(out, " ok") || !strings.Contains(out, "password: [redacted]") {
		t.Errorf("scrubbed too much or too little: %s", out)
	}
}

func TestConfigRefusals(t *testing.T) {
	for _, cfg := range []string{
		`{"agents": [{"name": "Bad", "command": ["cat"], "tier": "read"}]}`,
		`{"agents": [{"name": "a", "command": [], "tier": "read"}]}`,
		`{"agents": [{"name": "a", "command": ["cat"], "tier": "root"}]}`,
		`{"agents": [{"name": "a", "command": ["cat"], "tier": "read", "pass_env": ["KOMBINAT_CONFIG"]}]}`,
		`{"agents": [{"name": "a", "command": ["cat"], "tier": "read"}, {"name": "a", "command": ["cat"], "tier": "read"}]}`,
		`{"limits": {"per_adapter": ["gpu"]}}`,
		`{"gate": {"tiers": ["admin"]}}`,
		`{"redact": {"patterns": ["("]}}`,
	} {
		if _, err := LoadConfig(cfg); exitCode(err) != exitConfig {
			t.Errorf("%s: want a config error, got %v", cfg, err)
		}
	}
}

// A dead worker's running job fails; a live worker's stays.
func TestSweep(t *testing.T) {
	dir := t.TempDir()
	w := testWorker(t, dir, "w1", "")
	for i := 0; i < 2; i++ {
		if _, err := w.Enqueue(EnqueueRequest{Agent: "echo", Prompt: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	_ = w.Store.Update(func(d *storeDoc) (bool, error) {
		d.Jobs[0].State, d.Jobs[0].Worker = StateRunning, "dead"
		d.Jobs[1].State, d.Jobs[1].Worker = StateRunning, "live"
		return true, nil
	})
	if err := w.Store.beat("live"); err != nil {
		t.Fatal(err)
	}
	failed := w.Sweep()
	if len(failed) != 1 || failed[0].ID != 1 {
		t.Fatalf("swept %+v", failed)
	}
	if _, err := w.Loop(true, io.Discard); err != nil {
		t.Fatal(err)
	}
	d, _ := w.Store.Read()
	if d.Jobs[1].State != StateRunning {
		t.Fatalf("live job touched: %+v", d.Jobs[1])
	}
}
