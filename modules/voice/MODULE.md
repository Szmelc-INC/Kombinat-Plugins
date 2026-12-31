# Voice
> Talk to Kombinat: say “Claude” or hold a button in the web panel, speak, and the text goes to the assistant or becomes a task. The answer is read aloud. On request it also says aloud what the notifications module reports. Version 0.6.0; entrypoints: api, cli, worker, and a page in the web panel.

## How it works
- Hold to talk: the button or the space bar. A press shorter than a third of a second records until the next press. The microphone is open only from the press to the end of the recording, and leaving the window ends it.
- Listening (a switch on the page, off at first, remembered by the browser): the microphone stays open and the page cuts the sound into sentences by loudness and pauses (`listen.pause_ms`). `hear` with `wake: "check"` looks at the first 4 seconds of a sentence; when it does not begin with one of `listen.words` (one word may stand before, as in “hey Claude”), nothing of it is answered. A longer sentence is then recognised whole (`wake: "strip"`). Two short tones say that the wake word was heard. The wake word alone gives 9 seconds for the sentence. After an answer the next sentence needs no wake word for `listen.follow_seconds`. It goes on on other pages of the panel and in a hidden window, with a sign in the bottom bar; closing or reloading the panel ends it until the panel calls `resume` (below) or the page `Voice` is opened again. Each sentence spoken in the room costs about 2 seconds of 8 processor threads and one run in the log; with recognition on the card a fifth of a second of the card and up to two runs for each run of words.
- Sound: the page records 16 kHz mono in the browser and builds a WAV file itself, so no converter is needed. The WAV travels inside one module run on the loopback address, and the recogniser reads it from a pipe. This module never writes sound to a disk or sends it off the computer; it is gone when the run ends. Browser speech recognition is not used, because it can send the sound to a cloud.
- Recognition on the processor (`recognition.engine = "program"`): `whisper-cli` of whisper.cpp, started for each recording. It loads its model each time; in exchange nothing holds memory between recordings and no server runs. A recording without a loud tenth of a second is not recognised at all, and a text that is only one of `recognition.ignore` counts as silence, because the model invents such sentences from noise. With the file `recognition.speech_model` the program first looks for speech (Silero VAD) and gives nothing for noise, music or a knock; such a check takes about half a second.
- Recognition on the card (`recognition.engine = "card"`): the worker keeps Whisper large-v3-turbo loaded on an NVIDIA card (about 2 GB), and a sentence takes 0.1 to 0.3 seconds. The page then looks for the wake word half a second after the first sound, while the sentence is still being said, again a little later, and again after each short pause in other talk; the tones come at once, and the text is recognised once, from the wake word on. Whether the word was said is not read from a text, which often leaves a name out or spells it otherwise: the model says how well the sound fits `listen.name`, alone or after “Hej”, “No dobra” and the like, compared with its likeliest beginning and with the words of `listen.unlike`. Measured with a synthetic voice: 22 of 22 sentences found, none of 36 similar ones (“Kod…”, “Klocki…”, “Klaudia…”) taken for it. The sound goes from the run to the worker through a socket for its owner only. When the program fails, the page says so; the next sentence starts it anew. `wake` loads it, and the voice of `speaker.engine = "reverb"`, and keeps both loaded while a page listens (it asks every 10 minutes, so set both `idle_seconds` above 600).
- Length: a request is at most 1 MiB in the panel, the core and a run. As base64 that is 24 seconds of 16 kHz, 16 bit, mono. The page counts down and stops there; the next recording is added to the same text, so a longer dictation is several recordings.
- The text lands in a field and can be corrected or typed. `Send` passes it to the assistant; with `Send at once` that happens without a second look. `Save as a task` puts it into the tasks module as an idea: the first line is the title, and a text too long for a title is kept whole as `body.prompt`.
- Answers: `turn` waits in the module until the assistant wrote something, at most 20 seconds a time, so the answer is here at once; the page reads it aloud, whole or, with `talk.read = "short"`, the assistant's short version, with a voice installed on the computer. Browsers can also offer voices that send the text to a cloud; those are never used. Without an installed voice for the language the page says so and stays silent. While the assistant still writes and shows parts of its answer, these are read at once and the rest follows; a browser's voice waits for the whole. A new recording stops the reading; so does Esc on every page of the panel (nothing else gets that key press) and, away from this page, a click on the sign in the bottom bar.
- A better voice (`speaker.engine = "reverb"`): the worker runs Reverb-TTS on an NVIDIA card. `say` already loads it, which takes about 10 seconds, so it is ready when the answer comes; then a sentence takes a fraction of a second. The page asks piece by piece (`speak`) and fetches the next one while one is heard. After `speaker.idle_seconds` the card's memory is free again. It is then the only voice: when it fails, the page says so and stays silent.
- Actions the assistant proposes are shown with their details and state, and a button opens this conversation on the assistant's own page (`#/m/ASSISTANT/voice%3Amain`), where the human decides by hand. With `talk.do_at_once`, actions of low risk (a new task, moving one, pausing) are carried out at once and the result is read (`do`); the assistant must allow it with `gates.low_risk_actors = ["module:voice"]`. High risk always waits for a click. Back on this page the new state is shown.
- Notices (two switches on the page, remembered by the browser: what is finished, and what needs the human or failed; `notices.enabled` is their first state): the panel follows `notifications.sent` in the log with one waiting request and says each notification of `notices.levels` in one sentence. With it, at least every 25 seconds, it looks for `review.submitted` and `projects.proposed`, and says that work, a question or a card waits; those events hold no title. A button says an example. Conversations with Claude Code come this way: the plugin `sessions` notifies when one waits, is finished or failed. It begins at the newest event, so nothing old is said; a series within 3 seconds becomes one sentence with counts and the last title; during a recording, a sentence, an answer or its follow-up time a notice waits, and after 5 minutes it is dropped. Other sound in the room, such as music, delays it by at most 10 seconds. In the silent hours nothing is said, also not later, unless the switch for the night is on. A title is only read: it goes to the voice (with `speaker.engine = "reverb"` through `speak`), never to the assistant.
- Several windows: of the windows of one browser one says notices, and only one speaks at a time; while it does, the others do not listen, so a title read aloud is no order there. The window of `desktop-windows` and a browser do not know of each other: switch notices on in one of them.
- Before the first click or key in a window browsers allow no sound: notices begin after it, and listening that was resumed without a click says so in the sign.
- Without the assistant everything but `Send` works: dictate and save as a task. Without the recogniser the page says what is missing and the field still takes typed text.
- Nothing is kept: no file, no history. The page holds the conversation until it is reloaded; what the assistant keeps is described there, and `New conversation` makes it forget.
- Who: a sentence passed on from here counts as the human's own, so only `gates.human_actors` may use anything but `status`, `config` and `help`. Agents and the shared token `api` are refused.
- Operations of the `api` entrypoint, one JSON request on stdin, `{"ok": true, "op": OP, "data": ...}` or `{"ok": false, "op": OP, "error": {"code", "message"}}` back: `status`; `config`; `hear` (`audio`: a WAV as base64; optional `wake`: `check` or `strip`) → `{text, silent, woken, seconds, took_ms}`; `wake` → `{engine}`; `say` (`text`, `locale`) → the assistant's `{turn, state}`; `turn` (`turn`; optional `wait`: 0–20 seconds to wait while it is pending; `known`: the `size` of the last look, so that a longer part ends the wait) → `{turn, state, answer, speech, problem, size, actions}`; `speak` (`text`, at most 240 characters) → `{rate, pcm}`, 16 bit mono as base64; `do` (`turn`, `action`) → `{state, result}`; `task` (`text`) → `{task}`; `forget`.
- Codes and exit codes: `internal` 1, `invalid` 2, `not_found` and `busy` 4, `config` 5, `forbidden` 7. The cli also exits 3: `status` when speech is not recognised yet, `hear` when nothing was heard.
- Events: `voice.woken` (time taken, the measured nearness; on the card only), `voice.heard` (seconds, time taken, number of characters), `voice.said` (turn, number of characters), `voice.did` (turn, action), `voice.task` (task id). A sentence without the wake word makes none. They never hold sound or text. A saved task's title is in the log through the tasks module, as always.

## Limits
- Each look for an answer is two module runs, and the core logs every run: one or two for an answer, but one every 1.5 seconds without the grant `events.read`.
- Esc works while the panel has the keyboard, not in other programs.
- The page needs the panel at `http://127.0.0.1` or `http://localhost`: browsers give the microphone to secure pages only.
- One recording at a time per page; two pages can run two recognisers at once.

## For the panel
`ui/page.js` declares `export async function resume(ctx)`. The panel calls it once per login, or when the module starts later (`interfaces-web` 0.7.0; an older panel does not, and then this waits for a visit to the page). It goes on with what this browser was told to do: listening, when the switch was on, and notices.
- `ctx` is that of `mount` without an element; `api`, `events`, `t`, `h`, `toast` and `lang` are used. It answers nothing and rejects when the module does not answer or the microphone does not open.
- A second call and a `mount` before, beside or after it change nothing: there is one ear and one watch. That needs one address of the file for both; another `?v=` is a second copy, which stops the first one.
- It never asks for the microphone: it opens it only where the browser already allows it. While the browser still holds sound back, it waits for the first click or key.
- `kombinat:logout`, `kombinat:voice-stop` (events of the document) and disabling the module end everything.

## A key for the whole of Windows (not built)
`desktop-windows` could offer it later. `RegisterHotKey` reports only the press, so the program would register the key, then watch `GetAsyncKeyState` until it is released, and tell its own window with two page events, for example `kombinat:talk` and `kombinat:talk-end`. This page would answer them as it answers the space bar. The window must also allow the microphone to the panel's address (`PermissionRequested` of WebView2), and this page must be open in it. The rest, recording included, stays here.

## Configuration
- `enabled` (boolean, default `false`) — whether the module is on before any `kombinat module enable` or `disable` ran.
- `recognition.engine` (`program` or `card`, default `program`) — whisper.cpp on the processor, or Whisper on an NVIDIA card.
- `recognition.python`, `recognition.card_model` (paths) — for the card: the Python with torch and transformers, and the directory of the model.
- `recognition.idle_seconds` (integer 10–86400, default `3600`) — when the recogniser leaves the card's memory.
- `recognition.program` (path, default `~/.local/share/kombinat-voice/whisper-cli`) — whisper.cpp's `whisper-cli`; absolute or starting with `~/`.
- `recognition.model` (path, default `~/.local/share/kombinat-voice/ggml-large-v3-turbo-q8_0.bin`) — its model file.
- `recognition.speech_model` (path, default `~/.local/share/kombinat-voice/silero-vad.bin`) — the small model that finds speech; `""` or a missing file turns that off.
- `recognition.language` (`pl`, `en` or `auto`, default `pl`) — the language you speak and get answers in. With `auto` the answers follow the panel's language.
- `recognition.threads` (integer 0–64, default `0`) — processor threads; `0` takes up to 8.
- `recognition.timeout_seconds` (integer 1–28, default `26`) — when to give up; the core ends every run after 30 seconds.
- `recognition.prompt` (string of at most 600 bytes) — names and words to expect; it steers the spelling. Add the names of your projects.
- `recognition.ignore` (array of phrases) — a text that is only one of these counts as silence; case and punctuation do not matter.
- `record.max_seconds` (integer 1–24, default `24`) — the longest recording.
- `talk.send_at_once` (boolean, default `false`) — send without correcting first; the page has a switch for the moment.
- `talk.do_at_once` (boolean, default `false`) — carry out proposed actions of low risk without a click.
- `talk.read` (`all` or `short`, default `all`) — read the whole answer, or the assistant's short version.
- `speaker.engine` (`browser` or `reverb`, default `browser`) — who reads aloud.
- `speaker.python`, `speaker.model` (paths), `speaker.voice` (string, default `pl_male_standard`) — the Python with `reverb-tts`, its files, and one of its voices.
- `speaker.idle_seconds` (integer 10–86400, default `300`) — when it leaves the card's memory.
- `listen.name` (string, default `Claude`) — the wake word as the page shows it.
- `listen.words` (array of words) — how the recogniser may write it.
- `listen.unlike` (array of at most 12 words) — for the card: words that sound like the wake word but are not it.
- `listen.reach` (number 0–30, default `12`) — for the card: how far the sound may be from the wake word. Compare `voice.woken` in the log before changing it.
- `listen.pause_ms` (integer 300–3000, default `900`) — the silence that ends a sentence.
- `listen.follow_seconds` (integer 0–30, default `6`) — how long after an answer no wake word is needed.
- `talk.speak` (boolean, default `true`) — read answers aloud; the page has a switch for the moment.
- `talk.voice` (string, default `Paulina`) — part of the name of the installed voice to prefer.
- `talk.rate` (number 0.5–2, default `1.0`) — how fast it speaks.
- `notices.enabled` (boolean, default `false`) — say notifications aloud in a browser whose switch was never touched.
- `notices.levels` (array of `info`, `attention`, `done`, `error`, `elevated`; default `["attention", "done", "error"]`) — which ones.
- `notices.quiet_from`, `notices.quiet_to` (`HH:MM`, defaults `22:00`, `07:00`) — the silent hours by the computer's clock; equal times mean none.
- `modules.assistant`, `modules.tasks` (module names, defaults `assistant`, `tasks`) — who answers and who keeps tasks.
- `gates.human_actors` (array, default `["cli", "web", "tui"]`) — who may speak for the human.

## Setup
1. Prerequisites: Go; for whisper.cpp git, cmake, a C++ compiler and curl; `interfaces-web` for the page; a browser on Chromium (Edge, Chrome). `tasks` and `assistant` are optional.
2. whisper.cpp v1.9.6 from its official repository, by commit, so git itself verifies what it gets. No root, everything in one directory:

   ```sh
   D=~/.local/share/kombinat-voice; mkdir -p "$D/src"; cd "$D/src"
   git init -q . && git fetch -q --depth 1 https://github.com/ggml-org/whisper.cpp 96ec4d9823e9d0211944172da35f9f29134af990 && git checkout -q FETCH_HEAD
   cmake -B "$D/build-cpu" -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF -DWHISPER_BUILD_TESTS=OFF -DWHISPER_BUILD_SERVER=OFF
   cmake --build "$D/build-cpu" --target whisper-cli -j 8
   cp "$D/build-cpu/bin/whisper-cli" "$D/whisper-cli"
   cp "$D/src/models/for-tests-silero-v6.2.0-ggml.bin" "$D/silero-vad.bin"
   ```

   With an NVIDIA card and the CUDA toolkit (`nvcc --version` answers) add `-DGGML_CUDA=ON` to the first `cmake`. The driver alone is not enough to build. Without the toolkit it runs on the processor.
3. The model, 874 188 075 bytes, from the model repository that whisper.cpp names, at a fixed revision:

   ```sh
   curl -fL -o "$D/model.part" https://huggingface.co/ggerganov/whisper.cpp/resolve/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-large-v3-turbo-q8_0.bin
   echo "317eb69c11673c9de1e1f0d459b253999804ec71ac4c23c17ecf5fbe24e259a1  $D/model.part" | sha256sum -c && mv "$D/model.part" "$D/ggml-large-v3-turbo-q8_0.bin"
   ```

   Why this one: the large-v3 family makes fewer mistakes in Polish than `medium` and `small`; `turbo` keeps its whole encoder and shortens the decoder, so it is much faster; and 8 bits halve the file, which counts because every recording loads it. On a slow computer: `ggml-large-v3-turbo-q5_0.bin` (574 041 195 bytes, sha256 `394221709cd5ad1f40c46e6031ca61bce88931e6e088c188294c6d5a55ffa7e2`). For another file set `recognition.model`.
4. Grants: `modules.call`; `worker` for the better voice and for recognition on the card; `events.read` for notices and for answers without delay. Add `"voice:*"` to `modules.grants` in `config/core.local.toml` (repeat the entries of `config/core.toml`: lists are replaced, not merged) and restart the core.
5. Enable: `kombinat module enable voice`.
6. Verify: `kombinat module run voice -- status` says `recognition: ready`, and `kombinat module run voice -- hear ~/.local/share/kombinat-voice/src/samples/jfk.wav` prints a sentence (the speech is English, so set `recognition.language` to `auto` for a fair test). Then open the page and allow the microphone when the browser asks.
7. Remove: disable the module and delete `~/.local/share/kombinat-voice`.

Recognition on an NVIDIA card (code Apache-2.0, model MIT; 1.6 GB) in the Python of the better voice below, or in any with `torch` and `transformers`:

```sh
D=~/.local/share/kombinat-voice/turbo; mkdir -p "$D"
R=https://huggingface.co/openai/whisper-large-v3-turbo/resolve/41f01f3fe87f28c78e2fbf8b568835947dd65ed9
for f in config.json generation_config.json preprocessor_config.json tokenizer.json tokenizer_config.json special_tokens_map.json added_tokens.json merges.txt vocab.json normalizer.json; do curl -fL -o "$D/$f" "$R/$f"; done
curl -fL -o "$D/model.part" "$R/model.safetensors"
echo "542566a422ae4f3fd23f1ba11add198fca01bbf82e66e6a2857b3f608b1eb9d1  $D/model.part" | sha256sum -c && mv "$D/model.part" "$D/model.safetensors"
```

Then `[recognition]` with `engine = "card"` in `config/voice.local.toml`, and restart the module.

The better voice, for Polish or English (code Apache-2.0, model CC BY-NC 4.0: not for commercial use; about 6 GB with PyTorch):

```sh
T=~/.local/share/kombinat-tts; mkdir -p "$T/reverb/model/int8" "$T/reverb/voices" "$T/reverb/codec"
python3 -m venv "$T/v-reverb" && "$T/v-reverb/bin/pip" install --only-binary :all: reverb-tts==1.0.1 torchaudio
R=https://huggingface.co/software-mansion/Reverb-TTS/resolve/v1.0.0; C=https://huggingface.co/eustlb/higgs-audio-v2-tokenizer/resolve/0e3a9177c2991016b8e5e17d23aa474ee665bef2
for f in model.safetensors config.json; do curl -fL -o "$T/reverb/model/int8/$f" "$R/model/safetensors/int8/$f"; done
for f in tokenizer.json tokenizer_config.json chat_template.jinja; do curl -fL -o "$T/reverb/model/$f" "$R/model/$f"; done
curl -fL -o "$T/reverb/voices/pl_male_standard.json" "$R/voices/pl_male_standard.json"
for f in model.safetensors config.json preprocessor_config.json; do curl -fL -o "$T/reverb/codec/$f" "$C/$f"; done
printf '%s\n' "5d57b29ecb504510eeda31c121ac6da2e3fb0bd162f222a58a5f825374edfcb5  $T/reverb/model/int8/model.safetensors" "fe7c5e8785e0a05833e1bfc3e002ec7f55af21e306b2e7154a448c1f54ccfb0d  $T/reverb/codec/model.safetensors" | sha256sum -c
```

Then `[speaker]` with `engine = "reverb"` in `config/voice.local.toml`, and restart the module.

Voices of the browser: Windows Settings, Time & language, Speech, Add voices, Polish; restart the browser afterwards.

## Agent setup
You may run `status` and tell the human what is missing. You may not use the rest: a sentence sent from here counts as the human's own. Never install the recogniser, change the grant or add yourself to `gates.human_actors` without the human. `ASSERTIONS.md` lists the invariants.
