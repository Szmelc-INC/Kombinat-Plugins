package vo

import (
	"context"
	_ "embed"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const (
	engineBrowser = "browser"
	engineReverb  = "reverb"
	// maxSpoken is a piece of an answer: its sound must fit into the 1 MiB one run may answer.
	maxSpoken     = 240
	maxSound      = 740 << 10
	speakerSocket = "speaker.sock"
)

//go:embed reverb.py
var reverbPy string

// sound is what the voice made of a piece of text: 16 bit samples, mono, as base64.
type sound struct {
	Rate int    `json:"rate"`
	PCM  string `json:"pcm"`
}

type spokenOrder struct {
	Text  string  `json:"text"`
	Speed float64 `json:"speed"`
}

type spokenDoc struct {
	sound
	Error string `json:"error,omitempty"`
}

// speak asks the worker for the sound of a piece of an answer.
func (c Config) speak(text string) (any, error) {
	if c.Speaker.Engine == engineBrowser {
		return nil, fail("config", "speaker.engine is browser: the page speaks by itself")
	}
	text = clean(text, maxText)
	if n := len([]rune(text)); n == 0 || n > maxSpoken {
		return nil, fail("invalid", "a piece to speak needs 1 to %d characters", maxSpoken)
	}
	var got spokenDoc
	if err := order(speakerSocket, spokenOrder{text, c.Talk.Rate}, &got); err != nil {
		return nil, fail("internal", "the voice: %v", err)
	}
	if got.Error != "" {
		return nil, fail("internal", "the voice failed: %s", clean(got.Error, 300))
	}
	if raw, err := base64.StdEncoding.DecodeString(got.PCM); err != nil || len(raw) == 0 || len(raw) > maxSound || got.Rate < 8000 || got.Rate > 48000 {
		return nil, fail("internal", "the voice gave an unusable sound")
	}
	return got.sound, nil
}

// warm lets the voice load while the assistant still thinks. Nobody waits for it.
func (c Config) warm() {
	if c.Speaker.Engine == engineBrowser {
		return
	}
	warm(speakerSocket)
}

// Worker is the worker entrypoint: it keeps the programs that speak and recognise, each on its own socket.
func Worker(out, errOut io.Writer) int {
	c, err := loadConfig()
	if err != nil {
		fmt.Fprintln(errOut, "voice:", err)
		return exitCodes[codeOf(err)]
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	core := os.Getppid()
	var all []*helper
	if c.Speaker.Engine == engineReverb {
		all = append(all, &helper{name: "speak", socket: socket(speakerSocket), idle: c.Speaker.IdleSeconds, log: errOut,
			program: home(c.Speaker.Python), args: []string{"-I", "-c", reverbPy, home(c.Speaker.Model), c.Speaker.Voice, c.tongue()}})
	}
	if c.Recognition.Engine == engineCard {
		all = append(all, &helper{name: "listen", socket: socket(cardSocket), idle: c.Recognition.IdleSeconds, log: errOut,
			program: home(c.Recognition.Python), args: []string{"-I", "-c", earPy, home(c.Recognition.CardModel), c.Recognition.Language}})
	}
	for _, h := range all {
		if err := h.serve(); err != nil {
			fmt.Fprintln(errOut, "voice:", err)
			return 1
		}
		defer h.close()
		fmt.Fprintln(out, "voice: ready to", h.name)
	}
	for ctx.Err() == nil && os.Getppid() == core { // with nothing to do it stays: a worker that ends is started again
		pause(ctx, time.Second)
		for _, h := range all {
			h.rest()
		}
	}
	return 0
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
