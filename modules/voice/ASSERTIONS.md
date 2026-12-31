# Voice — assertions
> Deterministic invariants that gate every action.

- Precondition: an action runs without a click only with `talk.do_at_once` on, only when the assistant itself calls it `low` risk and open, and only while the assistant lists `module:voice` in `gates.low_risk_actors`. Nothing here confirms high risk, rejects an action or stamps an approval, and the digest of an action never reaches the page.
- Invariant: the microphone is open only between a press and the end of that recording, or while the human has the switch for listening on; the switch starts off, and away from the page a sign says that it is on.
- Invariant: while listening, a sentence without the wake word is dropped after the check of at most 4 seconds of it: its text leaves neither the module nor an event. Exceptions: `listen.follow_seconds` after an answer, and 9 seconds after the wake word alone.
- Invariant: while an answer is made or read, nothing is listened to.
- Invariant: sound goes only to the program at `recognition.program` or `recognition.python`, through a pipe and, on the way to the worker, a socket for its owner alone. This module never writes it to a file, an event or an error message.
- Invariant: recognised text never enters the event log through this module (`log_stdout` is false; events hold numbers only; the recogniser's output is not part of an error).
- Invariant: the module keeps nothing in `KOMBINAT_DATA`; only the worker's two sockets are there, for their owner alone.
- Precondition: everything but `status`, `config` and `help` needs an actor in `gates.human_actors` (exit 7).
- Precondition: a recording is a WAV with PCM 16 bit, mono, 16000 Hz, no longer than `record.max_seconds`; anything else is refused before a program starts (exit 2).
- Invariant: a recording without sound never starts the recogniser and never becomes a sentence.
- Invariant: answers are read aloud only on this computer: by an installed voice, or by the program of `speaker.*`, which runs offline and gets the text through a pipe. Neither text nor sound is written to a file, an event or an error.
- Invariant: the programs on the graphics card leave it after `speaker.idle_seconds` and `recognition.idle_seconds` and end with the worker.
- Invariant: a notification's title is only read aloud: it never reaches the assistant, a task, the talks on the page or an event, and while a window reads, neither it nor another window of the same browser listens.
- Invariant: notices are off until the human switches them on; nothing older than the watch, or than 5 minutes, and nothing from the silent hours is said, unless the human switched the night on.
- Invariant: `resume` never makes the browser ask for the microphone, and opens it only when the human's switch for listening is on.
- Invariant: answers and actions are data: the page shows them as text nodes only.
- Fallback: without `assistant` a text can be saved as a task; without `tasks` it stays in the field; without the recogniser the page says what is missing and takes typed text.
