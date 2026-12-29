package vo

import (
	_ "embed"
	"net"
	"time"
)

const cardSocket = "listener.sock"

//go:embed ear.py
var earPy string

// cardOrder is one recording for the program on the card: with a name it measures how well the beginning fits the
// wake word, without one it writes the text.
type cardOrder struct {
	PCM    []byte   `json:"pcm"` // base64 in JSON
	Name   string   `json:"name,omitempty"`
	Unlike []string `json:"unlike,omitempty"`
	Prompt string   `json:"prompt,omitempty"`
}

type cardDoc struct {
	Text  string  `json:"text"`
	Score float64 `json:"score"`
	Rival float64 `json:"rival"`
	Error string  `json:"error"`
}

func askCard(o cardOrder) (cardDoc, error) {
	var got cardDoc
	if err := order(cardSocket, o, &got); err != nil {
		return got, fail("internal", "the recogniser: %v", err)
	}
	if got.Error != "" {
		return got, fail("internal", "the recogniser failed: %s", clean(got.Error, 300))
	}
	return got, nil
}

// wake lets the recogniser and the voice load, or stay loaded, while the page listens.
func (c Config) wake() error {
	c.warm()
	if c.Recognition.Engine != engineCard {
		return nil
	}
	conn, err := net.DialTimeout("unix", socket(cardSocket), time.Second)
	if err != nil {
		return fail("internal", "the recogniser's worker does not run")
	}
	conn.Close()
	warm(cardSocket)
	return nil
}
