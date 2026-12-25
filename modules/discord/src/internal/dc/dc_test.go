package dc

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAddresses(t *testing.T) {
	for _, s := range []string{discordAPI, "http://127.0.0.1:9/api", "http://[::1]:9/api"} {
		if _, err := apiBase(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"", "https://example.org/api/v10", "http://discord.com/api/v10", "https://discord.com.example.org/api/v10", "http://localhost:9/api", "http://10.0.0.1/api", "http://a@127.0.0.1/api"} {
		if _, err := apiBase(s); err == nil {
			t.Errorf("%s must be refused: the token would go there", s)
		}
	}
	for s, loopback := range map[string]bool{"wss://gateway.discord.gg": false, "wss://gateway-us-east1-b.discord.gg/": false, "ws://127.0.0.1:9/gw": true} {
		if _, err := gatewayURL(s, loopback); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for s, loopback := range map[string]bool{"ws://gateway.discord.gg": false, "wss://evildiscord.gg": false, "wss://discord.gg.example.org": false, "ws://127.0.0.1:9/gw": false, "wss://gateway.discord.gg": true, "wss://gateway.discord.gg:8443": false, "wss://u@gateway.discord.gg": false} {
		if _, err := gatewayURL(s, loopback); err == nil {
			t.Errorf("gateway %s must be refused", s)
		}
	}
}

func TestToken(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "var", "modules", "discord")
	path := filepath.Join(root, "secrets", TokenName)
	for _, d := range []string{data, filepath.Dir(path)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	try := func(content string, mode os.FileMode) error {
		os.Remove(path)
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(path, mode)
		_, err := readToken(data)
		return err
	}
	good := strings.Repeat("Ab1_", 12)
	if err := try(good+"\n", 0o600); err != nil {
		t.Error(err)
	}
	for _, c := range []struct {
		text string
		mode os.FileMode
	}{{good, 0o640}, {good, 0o604}, {"Bot " + good, 0o600}, {"", 0o600}, {good + "\r\nX: y" + good, 0o600}} {
		err := try(c.text, c.mode)
		if err == nil {
			t.Errorf("%q with mode %o must be refused", c.text, c.mode)
		} else if strings.Contains(err.Error(), good) {
			t.Errorf("the error shows the token: %v", err)
		}
	}
	real := filepath.Join(root, "elsewhere")
	os.Remove(path)
	_ = os.WriteFile(real, []byte(good), 0o600)
	_ = os.Symlink(real, path)
	if _, err := readToken(data); err == nil {
		t.Error("a link must be refused")
	}
}

func TestQuote(t *testing.T) {
	for in, want := range map[string]string{
		"plain words":                        "`plain words`",
		"@everyone `x` **b**\n[a](http://b)": "`@everyone 'x' **b** [a](http://b)`",
		"read /home/me/plans/x.md now":       "`read [path] now`",
		`open C:\Users\me\x`:                 "`open [path]`",
		"see ~/notes":                        "`see [path]`",
		"and/or stays":                       "`and/or stays`",
		"api_key=hunter2 here":               "`[redacted] here`",
		"a\u202eb\u200bc\x1b":                "`abc`",
		"":                                   "`?`",
		"żółć":                               "`żółć`",
	} {
		if got := quote(in, 100); got != want {
			t.Errorf("quote(%q) = %s, want %s", in, got, want)
		}
	}
	if got := quote(strings.Repeat("a", 300), 10); got != "`aaaaaaaaa…`" {
		t.Error(got)
	}
}

func TestShowable(t *testing.T) {
	c := Defaults()
	a := &app{cfg: c, x: loadTexts("en")}
	r := approval{ID: 1, Tier: "write", Title: "Deploy", Detail: "make deploy\n\tnow", Subject: "job/1", Requester: "worker", State: "pending"}
	if _, why := a.showable(r); why != "review.tier" {
		t.Error("approving must be off by default")
	}
	a.cfg.Approve.Tiers = []string{"write"}
	text, why := a.showable(r)
	if why != "" || !strings.Contains(text, "```text\nmake deploy\n\tnow\n```") || !strings.Contains(text, "```text\nDeploy\n```") {
		t.Errorf("%q %q", text, why)
	}
	with := func(f func(*approval)) string {
		x := r
		f(&x)
		text, why := a.showable(x)
		if why != "" && text != "" {
			t.Error("a refused text must not be returned")
		}
		return why
	}
	for want, f := range map[string]func(*approval){
		"review.tier":    func(x *approval) { x.Tier = "exec" },
		"review.done":    func(x *approval) { x.State = "approved" },
		"review.inexact": func(x *approval) { x.Detail = "a\n```\nb" },
		"review.secret":  func(x *approval) { x.Detail = "PASSWORD=hunter2 run" },
		"review.long":    func(x *approval) { x.Detail = strings.Repeat("😀", 2000) },
	} {
		if got := with(f); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	for _, s := range []string{"a\u3164b", "a\u2800b", "a\u200bb", "a\u202eb", "a\ufe0fb", "a\rb"} {
		if with(func(x *approval) { x.Detail = s }) != "review.inexact" {
			t.Errorf("%q cannot be seen and must be refused", s)
		}
		if with(func(x *approval) { x.Title = s }) != "review.inexact" {
			t.Errorf("title %q must be refused", s)
		}
	}
}

func TestTake(t *testing.T) {
	a := &app{reviews: map[string]*review{}}
	press := func(user, msg string) *interaction {
		it := &interaction{}
		it.Member.User.ID, it.Message.ID = user, msg
		return it
	}
	put := func(d time.Duration) {
		a.reviews["k"] = &review{id: 1, user: "1", message: "m", expires: time.Now().Add(d)}
	}
	put(time.Minute)
	for _, it := range []*interaction{press("2", "m"), press("1", "other"), press("1", "")} {
		if a.take(it, "k") != nil {
			t.Error("another user or message must not use the button")
		}
	}
	if a.take(press("1", "m"), "forged") != nil {
		t.Error("forged")
	}
	if a.take(press("1", "m"), "k") == nil {
		t.Error("the right press must work")
	}
	if a.take(press("1", "m"), "k") != nil {
		t.Error("a button works once")
	}
	put(-time.Second)
	if a.take(press("1", "m"), "k") != nil {
		t.Error("an old button must not work")
	}
}

func TestMessageHasNoMentions(t *testing.T) {
	raw, err := json.Marshal(message{Embeds: []embed{{Title: "x"}}})
	if err != nil || !strings.Contains(string(raw), `"allowed_mentions":{"parse":[]}`) || !strings.Contains(string(raw), `"components":[]`) {
		t.Errorf("%s %v", raw, err)
	}
}

func TestLimits(t *testing.T) {
	r := newREST("http://127.0.0.1:1", "t")
	res := func(status int, kv ...string) *http.Response {
		h := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			h.Set(kv[i], kv[i+1])
		}
		return &http.Response{StatusCode: status, Header: h}
	}
	r.limits("a", res(200, "X-RateLimit-Remaining", "3", "X-RateLimit-Reset-After", "9"), 0, false)
	if !r.next["a"].IsZero() {
		t.Error("requests are left")
	}
	r.limits("a", res(200, "X-RateLimit-Remaining", "0", "X-RateLimit-Reset-After", "9"), 0, false)
	if d := time.Until(r.next["a"]); d < 8*time.Second || d > 9*time.Second {
		t.Error(d)
	}
	r.limits("b", res(429, "X-RateLimit-Global", "true"), 5, false)
	if d := time.Until(r.global); d < 4*time.Second {
		t.Error("the global limit holds every route", d)
	}
}

func TestLanguagesMatch(t *testing.T) {
	x := loadTexts("pl")
	if len(x.own) != len(x.en) {
		t.Errorf("pl has %d texts, en %d", len(x.own), len(x.en))
	}
	for k := range x.en {
		if x.own[k] == "" {
			t.Errorf("pl lacks %s", k)
		}
	}
	for _, c := range []texts{x, loadTexts("en")} {
		raw, _ := json.Marshal(commandList(c))
		if strings.Contains(string(raw), `"description":"command.`) {
			t.Errorf("a command has no description: %s", raw)
		}
		if d := c.t("command.add.state"); size(d) > 100 {
			t.Error("too long for Discord: ", d)
		}
	}
}
