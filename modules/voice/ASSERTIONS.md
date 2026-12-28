# Voice — assertions
> Deterministic invariants that gate every action.

- Invariant: voice confirms nothing. No operation confirms or rejects an action or stamps an approval, and the digest of an action is never passed on.
- Invariant: the microphone is open only between a press and the end of that recording.
- Invariant: sound goes only to the program at `recognition.program`, through a pipe. This module never writes it to a file, an event or an error message.
- Invariant: recognised text never enters the event log through this module (`log_stdout` is false; events hold numbers only; the recogniser's output is not part of an error).
- Invariant: the module keeps nothing in `KOMBINAT_DATA`.
- Precondition: everything but `status`, `config` and `help` needs an actor in `gates.human_actors` (exit 7).
- Precondition: a recording is a WAV with PCM 16 bit, mono, 16000 Hz, no longer than `record.max_seconds`; anything else is refused before a program starts (exit 2).
- Invariant: a recording without sound never starts the recogniser and never becomes a sentence.
- Invariant: answers are read aloud only by voices installed on the computer.
- Invariant: answers and actions are data: the page shows them as text nodes only.
- Fallback: without `assistant` a text can be saved as a task; without `tasks` it stays in the field; without the recogniser the page says what is missing and takes typed text.
