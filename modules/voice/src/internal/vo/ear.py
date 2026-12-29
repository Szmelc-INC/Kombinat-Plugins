"""Recognises speech with Whisper on the graphics card: one JSON order per line in, one JSON answer per line out; ends with its input."""
import base64
import json
import os
import sys

model_dir, language = sys.argv[1:3]
answers = os.fdopen(os.dup(1), "w", encoding="utf-8")
os.dup2(2, 1)  # whatever a library prints must not mix with the answers


def answer(doc):
    answers.write(json.dumps(doc) + "\n")
    answers.flush()


import numpy as np  # noqa: E402
import torch  # noqa: E402
from transformers import WhisperForConditionalGeneration, WhisperProcessor, logging  # noqa: E402

logging.set_verbosity_error()
RATE = 16000
# What may stand before the wake word.
BEFORE = ("", " Hej", " Dobra,", " No dobra,", " Okej,", " Słuchaj,") if language != "en" else ("", " Hey", " Okay,", " So,")

processor = WhisperProcessor.from_pretrained(model_dir)
model = WhisperForConditionalGeneration.from_pretrained(model_dir, dtype=torch.float16, attn_implementation="sdpa").to("cuda").eval()
tok = processor.tokenizer
one = tok.convert_tokens_to_ids
END = tok.eos_token_id
LANGUAGES = {code: one(f"<|{code}|>") for code in ("pl", "en")}


def ids(text):
    return tok(text, add_special_tokens=False).input_ids


def begin(lang, prompt=""):
    old = [one("<|startofprev|>")] + ids(" " + prompt)[-200:] if prompt else []
    return old + [one("<|startoftranscript|>"), lang, one("<|transcribe|>"), one("<|notimestamps|>")]


def listen(pcm):
    f = processor.feature_extractor(pcm, sampling_rate=RATE, return_tensors="pt", device="cuda").input_features
    return model.model.encoder(f.to("cuda", torch.float16)).last_hidden_state


def spoken_language(sound):
    if language in LANGUAGES:
        return LANGUAGES[language]
    out = model(encoder_outputs=(sound,), decoder_input_ids=torch.tensor([[one("<|startoftranscript|>")]], device="cuda")).logits[0, -1]
    return max(LANGUAGES.values(), key=lambda t: float(out[t]))


def scores(sound, start, texts):
    """How well each text fits the beginning, as the distance in log probability to the likeliest first word (0 or less)."""
    parts = [ids(t) for t in texts]
    longest = max(map(len, parts))
    rows = torch.tensor([start + p + [END] * (longest - len(p)) for p in parts], device="cuda")
    out = model(encoder_outputs=(sound.expand(len(rows), -1, -1),), decoder_input_ids=rows).logits[:, len(start) - 1:].float()
    out[:, :, END + 1:] = -1e9
    out = out.log_softmax(-1)
    best = float(out[0, 0].max())
    return [float(sum(out[i, n, t] for n, t in enumerate(p))) - best for i, p in enumerate(parts)]


def write(sound, start, limit):
    row, past, words = torch.tensor([start], device="cuda"), None, []
    while len(words) < limit:
        out = model(encoder_outputs=(sound,), decoder_input_ids=row, past_key_values=past, use_cache=True)
        last = out.logits[0, -1].float()
        last[END + 1:] = -1e9
        word = int(last.argmax())
        if word == END:
            break
        words.append(word)
        if len(words) >= 24 and words[-8:] == words[-16:-8] == words[-24:-16]:  # it goes round in circles
            words = words[:-16]
            break
        past, row = out.past_key_values, torch.tensor([[word]], device="cuda")
    return tok.decode(words).strip()


@torch.inference_mode()
def hear(order):
    pcm = np.frombuffer(base64.b64decode(order["pcm"]), dtype="<i2").astype("float32") / 32768
    sound = listen(np.concatenate([np.zeros(RATE * 3 // 10, "float32"), pcm]))
    lang = spoken_language(sound)
    if order.get("name"):
        texts = [b + " " + order["name"] for b in BEFORE] + [" " + x for x in order.get("unlike") or []]
        got = scores(sound, begin(lang), texts)
        return {"score": max(got[:len(BEFORE)]), "rival": max(got[len(BEFORE):], default=-99.0)}
    return {"text": write(sound, begin(lang, order.get("prompt", "")), 20 + len(pcm) * 14 // RATE)}


for _ in range(2):  # the first ones are slow
    quiet = base64.b64encode(np.zeros(RATE, "<i2").tobytes()).decode()
    hear({"pcm": quiet, "name": "Claude"})
    hear({"pcm": quiet})
answer({"ready": True})
for line in sys.stdin:
    try:
        answer(hear(json.loads(line)))
    except Exception as err:  # the kind only: a message could hold the text
        torch.cuda.empty_cache()
        answer({"error": type(err).__name__})
