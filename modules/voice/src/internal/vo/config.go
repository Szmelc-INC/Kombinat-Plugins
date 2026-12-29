// Package vo turns a recording into text with a local program and passes the
// text on: to the assistant, or into a task. It keeps nothing.
package vo

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Config mirrors config.default.toml; tests/voice.sh checks that both agree.
type Config struct {
	Enabled     bool `json:"enabled"`
	Recognition struct {
		Engine         string   `json:"engine"`
		Python         string   `json:"python"`
		CardModel      string   `json:"card_model"`
		IdleSeconds    int      `json:"idle_seconds"`
		Program        string   `json:"program"`
		Model          string   `json:"model"`
		SpeechModel    string   `json:"speech_model"`
		Language       string   `json:"language"`
		Threads        int      `json:"threads"`
		TimeoutSeconds int      `json:"timeout_seconds"`
		Prompt         string   `json:"prompt"`
		Ignore         []string `json:"ignore"`
	} `json:"recognition"`
	Record struct {
		MaxSeconds int `json:"max_seconds"`
	} `json:"record"`
	Talk struct {
		SendAtOnce bool    `json:"send_at_once"`
		DoAtOnce   bool    `json:"do_at_once"`
		Speak      bool    `json:"speak"`
		Read       string  `json:"read"`
		Voice      string  `json:"voice"`
		Rate       float64 `json:"rate"`
	} `json:"talk"`
	Speaker struct {
		Engine      string `json:"engine"`
		Python      string `json:"python"`
		Model       string `json:"model"`
		Voice       string `json:"voice"`
		IdleSeconds int    `json:"idle_seconds"`
	} `json:"speaker"`
	Listen struct {
		Name          string   `json:"name"`
		Words         []string `json:"words"`
		Unlike        []string `json:"unlike"`
		Reach         float64  `json:"reach"`
		PauseMS       int      `json:"pause_ms"`
		FollowSeconds int      `json:"follow_seconds"`
	} `json:"listen"`
	Notices struct {
		Enabled   bool     `json:"enabled"`
		Levels    []string `json:"levels"`
		QuietFrom string   `json:"quiet_from"`
		QuietTo   string   `json:"quiet_to"`
	} `json:"notices"`
	Modules struct {
		Assistant string `json:"assistant"`
		Tasks     string `json:"tasks"`
	} `json:"modules"`
	Gates struct {
		HumanActors []string `json:"human_actors"`
	} `json:"gates"`
}

// failure is an error with a code from the closed list in MODULE.md.
type failure struct{ code, msg string }

func (f failure) Error() string { return f.msg }

func fail(code, format string, a ...any) error { return failure{code, fmt.Sprintf(format, a...)} }

// 3 is not here: it is the cli's "not ready" and "nothing heard".
var exitCodes = map[string]int{"internal": 1, "invalid": 2, "not_found": 4, "busy": 4, "config": 5, "forbidden": 7}

func codeOf(err error) string {
	var f failure
	if errors.As(err, &f) {
		return f.code
	}
	return "internal"
}

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

var hourRe = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// noticeLevels are the levels of the notifications module.
var noticeLevels = []string{"info", "attention", "done", "error", "elevated"}

var voiceRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,60}$`)

func loadConfig() (Config, error) {
	var c Config
	c.Recognition.Engine = engineProgram
	c.Recognition.Python = "~/.local/share/kombinat-tts/v-reverb/bin/python"
	c.Recognition.CardModel = "~/.local/share/kombinat-voice/turbo"
	c.Recognition.IdleSeconds = 3600
	c.Recognition.Program = "~/.local/share/kombinat-voice/whisper-cli"
	c.Recognition.Model = "~/.local/share/kombinat-voice/ggml-large-v3-turbo-q8_0.bin"
	c.Recognition.SpeechModel = "~/.local/share/kombinat-voice/silero-vad.bin"
	c.Recognition.Language = "pl"
	c.Recognition.TimeoutSeconds = 26
	c.Recognition.Prompt = "Kombinat, zadania, agenci, moduły, zatwierdzenia, worker, Claude, Codex."
	c.Recognition.Ignore = []string{"Dziękuję", "Dziękuje", "Dziękuję bardzo", "Dzięki", "Dziękuję za oglądanie", "Dziękuje za oglądanie", "Dziękuję za uwagę", "Dziękuje za uwagę", "Wszelkie prawa zastrzeżone", "Dzięki za obejrzenie", "Napisy stworzone przez społeczność Amara.org", "Thanks for watching"}
	c.Record.MaxSeconds = 24
	c.Talk.Speak = true
	c.Talk.Read = "all"
	c.Speaker.Engine = engineBrowser
	c.Speaker.Python = "~/.local/share/kombinat-tts/v-reverb/bin/python"
	c.Speaker.Model = "~/.local/share/kombinat-tts/reverb"
	c.Speaker.Voice = "pl_male_standard"
	c.Speaker.IdleSeconds = 300
	c.Listen.Name = "Claude"
	c.Listen.Words = []string{"claude", "claud", "clode", "clod", "clot", "cloud", "cloude", "clawd", "klaude", "klaud", "klode", "klod", "klot", "kloud", "klodzie"}
	c.Listen.Unlike = []string{"Claudia", "Klaudia", "Claudiusz", "Klaudiusz", "Klaudio"}
	c.Listen.Reach = 12
	c.Listen.PauseMS = 900
	c.Listen.FollowSeconds = 6
	c.Notices.Levels = []string{"attention", "done", "error"}
	c.Notices.QuietFrom, c.Notices.QuietTo = "22:00", "07:00"
	c.Talk.Voice = "Paulina"
	c.Talk.Rate = 1
	c.Modules.Assistant = "assistant"
	c.Modules.Tasks = "tasks"
	c.Gates.HumanActors = []string{"cli", "web", "tui"}
	if raw := os.Getenv("KOMBINAT_CONFIG"); raw != "" {
		// A list replaces the default one; Unmarshal starts it anew.
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return c, fail("config", "KOMBINAT_CONFIG: %v", err)
		}
	}
	for _, r := range []struct {
		key         string
		v, min, max int
	}{
		{"recognition.threads", c.Recognition.Threads, 0, 64},
		{"recognition.timeout_seconds", c.Recognition.TimeoutSeconds, 1, 28},
		{"recognition.idle_seconds", c.Recognition.IdleSeconds, 10, 86400},
		{"speaker.idle_seconds", c.Speaker.IdleSeconds, 10, 86400},
		{"listen.pause_ms", c.Listen.PauseMS, 300, 3000},
		{"listen.follow_seconds", c.Listen.FollowSeconds, 0, 30},
		{"record.max_seconds", c.Record.MaxSeconds, 1, maxSeconds},
	} {
		if r.v < r.min || r.v > r.max {
			return c, fail("config", "%s must be %d to %d", r.key, r.min, r.max)
		}
	}
	if !slices.Contains([]string{"pl", "en", "auto"}, c.Recognition.Language) {
		return c, fail("config", "recognition.language must be pl, en or auto")
	}
	if c.Recognition.Engine != engineProgram && c.Recognition.Engine != engineCard {
		return c, fail("config", "recognition.engine must be program or card")
	}
	if c.Speaker.Engine != engineBrowser && c.Speaker.Engine != engineReverb {
		return c, fail("config", "speaker.engine must be browser or reverb")
	}
	if !voiceRe.MatchString(c.Speaker.Voice) {
		return c, fail("config", "speaker.voice is not a voice's name")
	}
	if c.Talk.Read != "all" && c.Talk.Read != "short" {
		return c, fail("config", "talk.read must be all or short")
	}
	if len(c.Listen.Words) == 0 || slices.ContainsFunc(c.Listen.Words, func(w string) bool { return len([]rune(bare(w))) < 3 || strings.ContainsAny(w, " \t\n") }) {
		return c, fail("config", "listen.words needs single words of at least 3 letters")
	}
	if c.Listen.Reach < 0 || c.Listen.Reach > 30 {
		return c, fail("config", "listen.reach must be 0 to 30")
	}
	if n := len(c.Listen.Name); n == 0 || n > 60 || len(c.Listen.Unlike) > 12 || slices.ContainsFunc(c.Listen.Unlike, func(w string) bool { return bare(w) == "" || len(w) > 60 }) {
		return c, fail("config", "listen.name and listen.unlike need words of at most 60 bytes, at most 12 of them")
	}
	for _, l := range c.Notices.Levels {
		if !slices.Contains(noticeLevels, l) {
			return c, fail("config", "notices.levels: %q is not one of %s", l, strings.Join(noticeLevels, ", "))
		}
	}
	if !hourRe.MatchString(c.Notices.QuietFrom) || !hourRe.MatchString(c.Notices.QuietTo) {
		return c, fail("config", "notices.quiet_from and notices.quiet_to must be times such as 22:00")
	}
	if c.Talk.Rate < 0.5 || c.Talk.Rate > 2 {
		return c, fail("config", "talk.rate must be 0.5 to 2")
	}
	if len(c.Recognition.Prompt) > 600 {
		return c, fail("config", "recognition.prompt is longer than 600 bytes")
	}
	for _, f := range []struct {
		key  string
		path *string
	}{{"recognition.program", &c.Recognition.Program}, {"recognition.model", &c.Recognition.Model}, {"recognition.speech_model", &c.Recognition.SpeechModel}, {"recognition.python", &c.Recognition.Python}, {"recognition.card_model", &c.Recognition.CardModel}, {"speaker.python", &c.Speaker.Python}, {"speaker.model", &c.Speaker.Model}} {
		if f.key == "recognition.speech_model" && *f.path == "" {
			continue
		}
		if !strings.HasPrefix(*f.path, "~/") && !filepath.IsAbs(*f.path) {
			return c, fail("config", "%s must be an absolute path or start with ~/", f.key)
		}
	}
	for _, m := range []struct{ key, name string }{{"modules.assistant", c.Modules.Assistant}, {"modules.tasks", c.Modules.Tasks}} {
		if !nameRe.MatchString(m.name) || m.name == "voice" {
			return c, fail("config", "%s: %q is not another module's name", m.key, m.name)
		}
	}
	return c, nil
}

// tongue is the language answers are read in.
func (c Config) tongue() string {
	if c.Recognition.Language == "en" {
		return "en"
	}
	return "pl"
}

// home expands a leading ~/ of a configured path.
func home(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return filepath.Join(os.Getenv("HOME"), rest)
	}
	return path
}

// human refuses everybody the human did not name: a sentence passed on from
// here counts as the human's own.
func (c Config) human() error {
	actor := os.Getenv("KOMBINAT_ACTOR")
	if actor == "" || slices.Contains(c.Gates.HumanActors, actor) { // empty: run without the core
		return nil
	}
	return fail("forbidden", "%s may not speak for the human (gates.human_actors)", clean(actor, 80))
}
