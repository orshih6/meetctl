# meetctl

Go CLI: record an in-person meeting on the Mac mic → diarize → Chimege + Whisper per
turn → Claude merges → notes → Telegram. See README.md for the flow and files.

Invariants:
- **No API keys for LLMs.** Claude runs via `claude -p` (internal/claude) with no tools
  and `ANTHROPIC_API_KEY` stripped, so it is billed to the user's Claude subscription.
- **Chimege is the Mongolian engine.** Whisper is forced to English on purpose: its job
  is English words and meaning, not Mongolian.
- Clips sent to Chimege must be 0.5–15 s (BuildSegments enforces 0.6–14 s + 0.15 s pad).
- Diarization is sherpa-onnx through `uv run --script` (diarize.py is embedded and
  written to ~/.meetctl/diarize.py). No HuggingFace token, no global pip installs.
- Audio is always 16 kHz mono s16 WAV. ffmpeg records with `-flush_packets 1` so
  `status` can read the level live and a crash loses almost nothing.
- Every pipeline stage is cached in the meeting folder; never redo paid work
  (Chimege, Claude) unless `--redo` asks for it.
- Env files are parsed as KEY=VALUE, never sourced. Keys are never written by meetctl.
- A wrong speaker name is worse than "Speaker N": keep the voice threshold conservative.
- Public repo: no personal paths, names, tokens or recordings in code, docs or tests.

Check before finishing: `gofmt -l . && go vet ./... && go test ./...`
Install locally: `go build -o ~/go/bin/meetctl ./cmd/meetctl`
