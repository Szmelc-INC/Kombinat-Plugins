package vo

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// The one accepted format: what a page can record and what the recogniser
// needs, so nothing here converts sound.
const (
	sampleRate  = 16000
	bytesPerSec = sampleRate * 2
	// maxSeconds is what fits: a request is at most 1 MiB, base64 takes 4
	// bytes for 3, and 24 s are 1 024 060 of the 1 048 576 bytes.
	maxSeconds = 24
	// quiet is the loudest tenth of a second (RMS, full scale 1) that still
	// counts as silence. The recogniser invents sentences from silence.
	quiet = 0.004
	// checkSeconds are enough to find the wake word; the recogniser then looks at 10 seconds
	// of time instead of 30, which makes it more than twice as fast. It may say a short text
	// twice then, see once.
	checkSeconds = 4
	checkContext = "512"

	engineProgram = "program"
	engineCard    = "card"
	// unlikeBy is how much better than a word of listen.unlike the wake word must fit at least; it may be a little
	// worse, because a name that is said fits its own word almost perfectly.
	unlikeBy = -3
)

type heard struct {
	Text    string  `json:"text"`
	Silent  bool    `json:"silent"`
	Woken   bool    `json:"woken"`
	Seconds float64 `json:"seconds"`
	TookMS  int64   `json:"took_ms"`
}

// samples returns the sound data of a WAV file of the one accepted format.
func samples(wav []byte) ([]byte, error) {
	bad := func(why string) ([]byte, error) {
		return nil, fail("invalid", "not a usable recording (%s): want WAV, PCM 16 bit, mono, 16000 Hz", why)
	}
	if len(wav) < 12 || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		return bad("no WAV header")
	}
	known := false
	for rest := wav[12:]; len(rest) >= 8; {
		id, size := string(rest[:4]), uint64(binary.LittleEndian.Uint32(rest[4:8]))
		rest = rest[8:]
		if size > uint64(len(rest)) {
			return bad("cut off")
		}
		part := rest[:size]
		switch id {
		case "fmt ":
			if size < 16 || binary.LittleEndian.Uint16(part) != 1 || binary.LittleEndian.Uint16(part[2:]) != 1 ||
				binary.LittleEndian.Uint32(part[4:]) != sampleRate || binary.LittleEndian.Uint16(part[14:]) != 16 {
				return bad("another format")
			}
			known = true
		case "data":
			if !known || size == 0 || size%2 != 0 {
				return bad("no sound")
			}
			return part, nil
		}
		rest = rest[min(size+size%2, uint64(len(rest))):]
	}
	return bad("no sound")
}

// container writes samples as a WAV file with nothing else in it.
func container(pcm []byte) []byte {
	b := make([]byte, 0, 44+len(pcm))
	le := binary.LittleEndian
	b = append(b, "RIFF"...)
	b = le.AppendUint32(b, uint32(36+len(pcm)))
	b = append(b, "WAVEfmt "...)
	b = le.AppendUint32(b, 16)
	b = le.AppendUint16(b, 1)
	b = le.AppendUint16(b, 1)
	b = le.AppendUint32(b, sampleRate)
	b = le.AppendUint32(b, bytesPerSec)
	b = le.AppendUint16(b, 2)
	b = le.AppendUint16(b, 16)
	b = append(b, "data"...)
	b = le.AppendUint32(b, uint32(len(pcm)))
	return append(b, pcm...)
}

// loudest is the RMS of the loudest tenth of a second.
func loudest(pcm []byte) float64 {
	var top float64
	for step := bytesPerSec / 10; len(pcm) > 0; {
		part := pcm[:min(step, len(pcm))]
		pcm = pcm[len(part):]
		var sum float64
		for i := 0; i+1 < len(part); i += 2 {
			v := float64(int16(binary.LittleEndian.Uint16(part[i:]))) / 32768
			sum += v * v
		}
		top = max(top, math.Sqrt(sum/float64(len(part)/2)))
	}
	return top
}

// missing says what the recogniser lacks: "", "program" or "model", on the card "python" or "card_model".
func (c Config) missing() string {
	if c.Recognition.Engine == engineCard {
		if info, err := os.Stat(home(c.Recognition.Python)); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			return "python"
		}
		if info, err := os.Stat(filepath.Join(home(c.Recognition.CardModel), "model.safetensors")); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return "card_model"
		}
		return ""
	}
	if info, err := os.Stat(home(c.Recognition.Program)); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return "program"
	}
	if info, err := os.Stat(home(c.Recognition.Model)); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "model"
	}
	return ""
}

// finder says whether the model that tells speech from other sound is there.
func (c Config) finder() bool {
	info, err := os.Stat(home(c.Recognition.SpeechModel))
	return c.Recognition.SpeechModel != "" && err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// hear turns one recording into text. The sound goes to the program through a
// pipe: it is never written to a disk. With wake "check" only its beginning is
// looked at, and without the wake word the text goes nowhere; with "strip" the
// wake word is taken off. On the card a check gives no text.
func (c Config) hear(wav []byte, wake string) (heard, error) {
	if wake != "" && wake != "check" && wake != "strip" {
		return heard{}, fail("invalid", "wake must be check or strip")
	}
	pcm, err := samples(wav)
	if err != nil {
		return heard{}, err
	}
	h := heard{Seconds: math.Round(float64(len(pcm))/bytesPerSec*10) / 10}
	if len(pcm) > c.Record.MaxSeconds*bytesPerSec {
		return h, fail("invalid", "the recording has %.1f s, more than record.max_seconds (%d)", h.Seconds, c.Record.MaxSeconds)
	}
	switch c.missing() {
	case "program":
		return h, fail("config", "no recogniser at recognition.program (%s): see Setup in MODULE.md", c.Recognition.Program)
	case "model":
		return h, fail("config", "no model at recognition.model (%s): see Setup in MODULE.md", c.Recognition.Model)
	case "python":
		return h, fail("config", "no Python at recognition.python (%s): see Setup in MODULE.md", c.Recognition.Python)
	case "card_model":
		return h, fail("config", "no model at recognition.card_model (%s): see Setup in MODULE.md", c.Recognition.CardModel)
	}
	if c.Recognition.Engine == engineCard {
		return c.hearCard(pcm, h, wake)
	}
	var more []string
	if wake == "check" {
		pcm = pcm[:min(len(pcm), checkSeconds*bytesPerSec)]
		more = []string{"-ac", checkContext}
	}
	if h.Silent = loudest(pcm) < quiet; h.Silent {
		return h, nil
	}
	start := time.Now()
	out, err := c.recognise(container(pcm), more...)
	h.TookMS = time.Since(start).Milliseconds()
	if err != nil {
		return h, err
	}
	h.Text = c.spoken(out)
	if wake != "" {
		text, woken := c.called(once(h.Text))
		if wake == "check" && !woken {
			return heard{Silent: h.Text == "", Seconds: h.Seconds, TookMS: h.TookMS}, nil
		}
		if h.Woken = woken; woken {
			h.Text = text
		}
	}
	h.Silent = h.Text == "" && !h.Woken
	emit("heard", "voice", "a recording became text", map[string]any{"seconds": h.Seconds, "took_ms": h.TookMS, "characters": len([]rune(h.Text))})
	return h, nil
}

// woken says whether the beginning of a sentence sounds like the wake word: near enough to the likeliest
// beginning, and not clearly more like one of the words it must not be taken for.
func (c Config) woken(score, rival float64) bool {
	return score >= -c.Listen.Reach && score-rival > unlikeBy
}

// hearCard is hear with the program that stays loaded on the graphics card. Whether the wake word was said is
// measured, not read: a written text often leaves it out or spells it as another word.
func (c Config) hearCard(pcm []byte, h heard, wake string) (heard, error) {
	if h.Silent = loudest(pcm) < quiet; h.Silent {
		return h, nil
	}
	start := time.Now()
	if wake == "check" {
		part := pcm[:min(len(pcm), checkSeconds*bytesPerSec)]
		got, err := askCard(cardOrder{PCM: part, Name: c.Listen.Name, Unlike: c.Listen.Unlike})
		h.TookMS = time.Since(start).Milliseconds()
		if err != nil {
			return h, err
		}
		if h.Woken = c.woken(got.Score, got.Rival); h.Woken {
			emit("woken", "voice", "the wake word was heard", map[string]any{"took_ms": h.TookMS, "score": math.Round(got.Score*10) / 10})
		}
		return h, nil
	}
	got, err := askCard(cardOrder{PCM: pcm, Prompt: c.Recognition.Prompt})
	h.TookMS = time.Since(start).Milliseconds()
	if err != nil {
		return h, err
	}
	h.Text = c.spoken(got.Text)
	if wake != "" {
		text, named := c.called(once(h.Text))
		h.Woken = h.Woken || named
		if h.Woken {
			h.Text = text
		}
	}
	h.Silent = h.Text == "" && !h.Woken
	emit("heard", "voice", "a recording became text", map[string]any{"seconds": h.Seconds, "took_ms": h.TookMS, "characters": len([]rune(h.Text))})
	return h, nil
}

func (c Config) recognise(wav []byte, more ...string) (string, error) {
	threads := c.Recognition.Threads
	if threads == 0 {
		threads = min(8, runtime.NumCPU())
	}
	args := []string{"-m", home(c.Recognition.Model), "-l", c.Recognition.Language, "-t", strconv.Itoa(threads), "-nt", "-np", "-sns"}
	args = append(args, more...)
	if c.finder() {
		args = append(args, "--vad", "-vm", home(c.Recognition.SpeechModel))
	}
	if c.Recognition.Prompt != "" {
		args = append(args, "--prompt", c.Recognition.Prompt)
	}
	limit := time.Duration(c.Recognition.TimeoutSeconds) * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	// For sound from a pipe whisper-cli prints its text only when asked for a text file, which then is stdout.
	cmd := exec.CommandContext(ctx, home(c.Recognition.Program), append(args, "-otxt", "-f", "-")...)
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(wav)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "KOMBINAT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return "", fail("internal", "the recogniser took longer than %d s (recognition.timeout_seconds): record less, or use a smaller model", c.Recognition.TimeoutSeconds)
	case errors.As(err, &exit):
		// The log keeps this message: only the last line of its errors, never its output.
		last := strings.TrimSpace(errOut.String())
		return "", fail("internal", "the recogniser failed (exit %d): %s", exit.ExitCode(), clean(last[strings.LastIndexByte(last, '\n')+1:], 300))
	case err != nil:
		return "", fail("internal", "the recogniser did not run: %v", err)
	}
	return out.String(), nil
}

// spoken is the text without what the recogniser is known to invent.
func (c Config) spoken(out string) string {
	text := clean(out, maxText)
	if text == "[BLANK_AUDIO]" || bare(text) == "" {
		return ""
	}
	for _, p := range c.Recognition.Ignore {
		if bare(p) == bare(text) {
			return ""
		}
	}
	return text
}

// called takes the wake word off a sentence that begins with it, also after one
// other word ("hey Claude").
func (c Config) called(text string) (string, bool) {
	words := strings.Fields(text)
	isWake := func(w string) bool {
		return slices.ContainsFunc(c.Listen.Words, func(x string) bool { return bare(x) == bare(w) })
	}
	for i := range words[:min(2, len(words))] {
		if isWake(words[i]) {
			for i < len(words) && isWake(words[i]) {
				i++
			}
			return strings.Join(words[i:], " "), true
		}
	}
	return text, false
}

// once undoes a text that was said twice in a row.
func once(text string) string {
	words := strings.Fields(text)
	half := len(words) / 2
	if half > 0 && len(words)%2 == 0 && bare(strings.Join(words[:half], " ")) == bare(strings.Join(words[half:], " ")) {
		return strings.Join(words[:half], " ")
	}
	return text
}

// bare is a phrase for comparing: lower case, letters and digits only.
func bare(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

// clean makes one line of at most n characters without control and
// bidirectional characters.
func clean(s string, n int) string {
	s = strings.Join(strings.Fields(plain(s)), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n])
	}
	return s
}

// plain drops invalid bytes, control characters but line ends and tabs, and
// invisible format characters.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}
