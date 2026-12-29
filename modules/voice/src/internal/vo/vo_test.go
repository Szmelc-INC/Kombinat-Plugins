package vo

import (
	"encoding/base64"
	"encoding/binary"
	"strings"
	"testing"
	"unicode/utf8"
)

func tone(seconds float64, level int16) []byte {
	b := make([]byte, 0, int(seconds*bytesPerSec))
	for i := 0; i < int(seconds*sampleRate); i++ {
		v := level
		if i/20%2 == 0 {
			v = -level
		}
		b = binary.LittleEndian.AppendUint16(b, uint16(v))
	}
	return b
}

func TestSamples(t *testing.T) {
	pcm := tone(0.5, 3000)
	wav := container(pcm)
	if got, err := samples(wav); err != nil || string(got) != string(pcm) {
		t.Fatalf("own container: %v", err)
	}
	// An odd chunk before the sound, with its padding byte.
	extra := append(append(append([]byte{}, wav[:36]...), "LIST\x03\x00\x00\x00abc\x00"...), wav[36:]...)
	if got, err := samples(extra); err != nil || len(got) != len(pcm) {
		t.Fatalf("a chunk before the sound: %v", err)
	}
	stereo := append([]byte{}, wav...)
	stereo[22] = 2
	rate := append([]byte{}, wav...)
	binary.LittleEndian.PutUint32(rate[24:], 48000)
	huge := append([]byte{}, wav...)
	binary.LittleEndian.PutUint32(huge[40:], 1<<32-1)
	for name, bad := range map[string][]byte{"empty": nil, "text": []byte("hello, this is text"), "stereo": stereo, "rate": rate, "size": huge, "cut": wav[:200], "header": wav[:44], "no data": wav[:36]} {
		if _, err := samples(bad); codeOf(err) != "invalid" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestQuiet(t *testing.T) {
	if loudest(tone(1, 20)) >= quiet || loudest(append(tone(2, 0), tone(0.2, 1500)...)) < quiet {
		t.Fatal("silence and a short word are told apart wrongly")
	}
}

// The longest recording fits the panel, the core and a run, all at 1 MiB.
func TestLongestFits(t *testing.T) {
	audio := base64.StdEncoding.EncodeToString(container(make([]byte, maxSeconds*bytesPerSec)))
	body := `{"entrypoint":"api","stdin":"{\"op\":\"hear\",\"audio\":\"` + audio + `\"}"}`
	if len(body) > maxRequest {
		t.Fatalf("%d bytes", len(body))
	}
}

func TestSpoken(t *testing.T) {
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		" Dodaj zadanie.\n Kup farbę.\n": "Dodaj zadanie. Kup farbę.",
		"dziękuję za oglądanie!":         "",
		"[BLANK_AUDIO]":                  "",
		"Dziękuję za oglądanie planu.":   "Dziękuję za oglądanie planu.",
		"a\x1b[31mb\u202ec":              "a[31mbc",
	} {
		if got := c.spoken(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestCalled(t *testing.T) {
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		"Claude, pokaż moje zadania.": "pokaż moje zadania.",
		"Hej Klot, dodaj zadanie.":    "dodaj zadanie.",
		"Klot. Klot.":                 "",
		"Klot, stop. Klot, stop.":     "stop.",
	} {
		if got, ok := c.called(once(in)); !ok || got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "Kładłem to wczoraj.", "Kot do bramy jest na kartce.", "Wczoraj pytałem Claude o to."} {
		if got, ok := c.called(in); ok || got != in {
			t.Errorf("%q woke it: %q", in, got)
		}
	}
	if once("raz dwa raz") != "raz dwa raz" || once("tak tak") != "tak" {
		t.Error("once")
	}
}

func TestTitle(t *testing.T) {
	if got := titleOf("Kup  farbę\ni pędzel"); got != "Kup farbę" {
		t.Fatal(got)
	}
	for _, long := range []string{strings.Repeat("żółw ", 80), strings.Repeat("ż", 300)} {
		got := titleOf(long)
		if len(got) > maxTitle || !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
			t.Fatalf("%d bytes: %q", len(got), got)
		}
	}
}

func TestHuman(t *testing.T) {
	c, _ := loadConfig()
	for actor, ok := range map[string]bool{"web": true, "cli": true, "api": false, "module:worker": false} {
		t.Setenv("KOMBINAT_ACTOR", actor)
		if (c.human() == nil) != ok {
			t.Error(actor)
		}
	}
}

func TestWoken(t *testing.T) {
	c, _ := loadConfig()
	for _, x := range []struct {
		score, rival float64
		want         bool
	}{{0, -6, true}, {-11.4, -12.5, true}, {-10, -10.9, true}, {-9.4, 0, false}, {-13.6, -14.3, false}} {
		if c.woken(x.score, x.rival) != x.want {
			t.Errorf("%v", x)
		}
	}
}
