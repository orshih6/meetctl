# /// script
# requires-python = ">=3.10,<3.14"
# dependencies = ["sherpa-onnx>=1.12", "numpy>=1.26"]
# ///
"""Speaker diarization and voice embeddings for meetctl, with sherpa-onnx.

Embedded in the meetctl binary and run with `uv run --script`, so uv keeps
its own environment and nothing is installed globally. Input is always the
16 kHz mono 16-bit WAV meetctl records. Output is JSON on --out; progress
goes to stderr.

  diarize --wav meeting.wav --models DIR --out diarization.json [--speakers N] [--threshold T]
  embed   --wav voice.wav   --models DIR --out embedding.json
"""
import argparse
import json
import sys
import wave

import numpy as np
import sherpa_onnx

SEG_MODEL = "sherpa-onnx-pyannote-segmentation-3-0/model.onnx"
EMB_MODEL = "wespeaker_en_voxceleb_resnet34_LM.onnx"
RATE = 16000


def read_wav(path):
    with wave.open(path, "rb") as w:
        if w.getframerate() != RATE or w.getnchannels() != 1 or w.getsampwidth() != 2:
            sys.exit(f"{path}: want 16 kHz mono 16-bit WAV")
        data = w.readframes(w.getnframes())
    return np.frombuffer(data, dtype=np.int16).astype(np.float32) / 32768.0


def extractor(models, threads):
    cfg = sherpa_onnx.SpeakerEmbeddingExtractorConfig(
        model=f"{models}/{EMB_MODEL}", num_threads=threads
    )
    if not cfg.validate():
        sys.exit("invalid embedding model config")
    return sherpa_onnx.SpeakerEmbeddingExtractor(cfg)


def embed(ex, samples):
    stream = ex.create_stream()
    stream.accept_waveform(sample_rate=RATE, waveform=samples)
    stream.input_finished()
    v = np.array(ex.compute(stream), dtype=np.float32)
    n = np.linalg.norm(v)
    return v / n if n > 0 else v


def centroid(ex, samples, spans):
    """Mean of the embeddings of a speaker's longest turns, normalised."""
    spans = sorted(spans, key=lambda s: s[1] - s[0], reverse=True)
    vecs, weights = [], []
    for start, end in spans[:25]:
        if end - start < 1.0 and vecs:
            break
        clip = samples[int(start * RATE) : int(end * RATE)]
        if len(clip) < RATE // 2:
            continue
        vecs.append(embed(ex, clip))
        weights.append(min(end - start, 10.0))
    if not vecs:
        return None
    v = np.average(np.stack(vecs), axis=0, weights=weights)
    return v / np.linalg.norm(v)


def cmd_diarize(a):
    samples = read_wav(a.wav)
    cfg = sherpa_onnx.OfflineSpeakerDiarizationConfig(
        segmentation=sherpa_onnx.OfflineSpeakerSegmentationModelConfig(
            pyannote=sherpa_onnx.OfflineSpeakerSegmentationPyannoteModelConfig(
                model=f"{a.models}/{SEG_MODEL}"
            ),
            num_threads=a.threads,
        ),
        embedding=sherpa_onnx.SpeakerEmbeddingExtractorConfig(
            model=f"{a.models}/{EMB_MODEL}", num_threads=a.threads
        ),
        clustering=sherpa_onnx.FastClusteringConfig(
            num_clusters=a.speakers if a.speakers > 0 else -1, threshold=a.threshold
        ),
        min_duration_on=0.3,
        min_duration_off=0.5,
    )
    if not cfg.validate():
        sys.exit("invalid diarization config (models missing? run `meetctl setup`)")
    sd = sherpa_onnx.OfflineSpeakerDiarization(cfg)

    last = [-1]

    def progress(done, total):
        pct = int(100 * done / max(total, 1))
        if pct // 5 != last[0] // 5:
            last[0] = pct
            print(f"diarizing: {pct}%", file=sys.stderr, flush=True)
        return 0

    result = sd.process(samples, callback=progress).sort_by_start_time()
    segments = [
        {"start": round(r.start, 3), "end": round(r.end, 3), "speaker": int(r.speaker)}
        for r in result
    ]

    print("computing speaker voice prints", file=sys.stderr, flush=True)
    ex = extractor(a.models, a.threads)
    speakers = {}
    for spk in sorted({s["speaker"] for s in segments}):
        spans = [(s["start"], s["end"]) for s in segments if s["speaker"] == spk]
        c = centroid(ex, samples, spans)
        speakers[str(spk)] = {
            "seconds": round(sum(e - s for s, e in spans), 1),
            "embedding": None if c is None else [round(float(x), 6) for x in c],
        }

    out = {"duration": round(len(samples) / RATE, 3), "segments": segments, "speakers": speakers}
    with open(a.out, "w") as f:
        json.dump(out, f)


def cmd_embed(a):
    samples = read_wav(a.wav)
    if len(samples) < RATE * 3:
        sys.exit("voice sample is shorter than 3 seconds")
    ex = extractor(a.models, a.threads)
    # Several overlapping windows averaged, so one cough does not dominate.
    win, hop = RATE * 6, RATE * 3
    vecs = []
    for i in range(0, max(len(samples) - win, 0) + 1, hop):
        clip = samples[i : i + win]
        if np.sqrt(np.mean(clip**2)) < 0.003:  # near silence
            continue
        vecs.append(embed(ex, clip))
    if not vecs:
        sys.exit("no speech found in the voice sample")
    v = np.mean(np.stack(vecs), axis=0)
    v /= np.linalg.norm(v)
    with open(a.out, "w") as f:
        json.dump({"embedding": [round(float(x), 6) for x in v], "windows": len(vecs)}, f)


def main():
    p = argparse.ArgumentParser()
    sub = p.add_subparsers(dest="cmd", required=True)
    for name in ("diarize", "embed"):
        s = sub.add_parser(name)
        s.add_argument("--wav", required=True)
        s.add_argument("--models", required=True)
        s.add_argument("--out", required=True)
        s.add_argument("--threads", type=int, default=4)
        if name == "diarize":
            s.add_argument("--speakers", type=int, default=0)
            s.add_argument("--threshold", type=float, default=0.5)
    a = p.parse_args()
    {"diarize": cmd_diarize, "embed": cmd_embed}[a.cmd](a)


if __name__ == "__main__":
    main()
