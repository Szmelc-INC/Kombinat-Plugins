"""Speaks with Reverb-TTS: one JSON order per line in, one JSON answer per line out; ends with its input."""
import base64
import json
import os
import sys

model, voice_name, language = sys.argv[1:4]
answers = os.fdopen(os.dup(1), "w", encoding="utf-8")
os.dup2(2, 1)  # whatever a library prints must not mix with the answers


def answer(doc):
    answers.write(json.dumps(doc) + "\n")
    answers.flush()


import numpy as np  # noqa: E402
from reverb_tts import TTS  # noqa: E402

tts = TTS.from_pretrained(model, codec=os.path.join(model, "codec"))
voice = tts.preset_voice(voice_name)
tts.generate("Raz, dwa, trzy.", voice, language, seed=1)  # the first one is slow
answer({"ready": True})
for line in sys.stdin:
    try:
        order = json.loads(line)
        audio = tts.generate(order["text"], voice, language, seed=3, speed=order["speed"])
        audio = audio / max(1e-6, float(np.abs(audio).max())) * 0.8
        answer({"rate": tts.sample_rate, "pcm": base64.b64encode((audio * 32767).astype("<i2").tobytes()).decode()})
    except Exception as err:  # the kind only: a message could hold the text
        answer({"error": type(err).__name__})
