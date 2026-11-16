# meetctl

**Record an in-person meeting on your Mac and get a transcript with speaker names, plus
notes: summary, decisions, action items.** Built for teams that speak **Mongolian with
English mixed in**, as most Mongolian tech teams do ("маргааш deploy хийнэ, API-гаа шалгаарай").

```sh
meetctl start -t "Weekly sync" -p "Bat, Sarnai"
# … the meeting …
meetctl stop
```

```markdown
**[03:12] Bat:** Payment webhook-оо дуусгахад дахиад 2 өдөр хэрэгтэй, тэгээд Friday deploy хийе.
**[03:20] Sarnai:** За, тэгвэл би design review-гаа Thursday гэхэд дуусгачихъя.

## Хийх ажлууд
- [ ] **Bat**: payment webhook дуусгах (~Лхагва)
- [ ] **Sarnai**: design review (Пүрэв гэхэд)
```

## Why it exists

No single speech recogniser handles Mongolian mixed with English:

- **[Chimege](https://chimege.com)** is very good at Mongolian, but English words come out as
  Cyrillic phonetics ("Эй Пи Ай", "деплой").
- **Whisper** is very good at English, but weak at Mongolian.

meetctl runs **both on every speaker turn**. Then **Claude** combines them into what was
actually said: Mongolian in Cyrillic, English words in Latin, nothing translated. Claude
also writes the notes, in Mongolian, English, or both.

## How it works

```
Mac mic ─ ffmpeg ─▶ audio.wav
                      │  high-pass + level evening (far speakers as loud as near ones)
                      ▼
        who spoke when: sherpa-onnx (pyannote segmentation 3.0 + WeSpeaker), local
                      │  speaker voice prints ↔ saved voices  →  names
                      ▼
        each turn ──▶ Chimege (Mongolian)  ┐
                 └──▶ Whisper (English)    ┴─▶ Claude merges ─▶ transcript.md
                                                     Claude ─▶ notes.md ─▶ Telegram (optional)
```

- **Speaker names.** Save a teammate's voice once (`meetctl enroll Bat`) and they are named
  in every meeting after that. Unknown voices become "Speaker 2". Claude may guess a name
  from context ("Bat, can you…"), shown as `Speaker 2 (Bat?)`.
- **Resumable.** Each meeting is a folder. Every stage saves its output there and is
  skipped once done, so a failed run continues where it stopped and paid work is never repeated.
- **Claude through Claude Code.** Claude is called as `claude -p` on your Claude
  subscription. No Anthropic API key is needed.

## Install

macOS (Apple Silicon recommended), with [Homebrew](https://brew.sh) and Go 1.24+:

```sh
brew install ffmpeg whisper-cpp uv
go install github.com/orshih6/meetctl/cmd/meetctl@latest
meetctl setup          # checks everything, downloads models (~900 MB)
```

You also need:

- **[Claude Code](https://claude.com/claude-code)**, logged in (run `claude` once).
- **A Chimege token** from [console.chimege.com](https://console.chimege.com) (paid per
  minute of audio). Without it meetctl still runs, but only English comes out well.
- **Microphone access** for your terminal app: System Settings → Privacy & Security →
  Microphone. `meetctl status` warns you if the mic is giving silence.

Put keys in `~/.meetctl/env`:

```sh
CHIMEGE_TOKEN=...
# optional: get the summary + notes on Telegram
TELEGRAM_BOT_TOKEN=...
TELEGRAM_CHAT_ID=...
```

## Use

```sh
meetctl enroll Bat                  # once per person: talk ~25 s at your usual seat
meetctl devices                     # which microphone is used (default: the MacBook mic)

meetctl start -t "Weekly sync" -p "Bat, Sarnai" -n 3   # -n: how many people will talk
meetctl status                      # recording? is the mic hearing anything?
meetctl stop                        # stop → transcript + notes (stop -b: in the background)

meetctl list
meetctl show                        # latest notes   (--transcript for the transcript)
```

`meetctl record` does the same in the foreground: it records until Ctrl+C, then processes.

### Fixing a result

```sh
meetctl process --speakers 3        # the speaker split found too many or too few people
meetctl process --redo notes        # rewrite the notes (also: diarize, transcribe, merge)
meetctl process --notes en          # notes language: mn, en or both (default)
```

### Files in each meeting folder

| File | |
|---|---|
| `audio.wav`, `clean.wav` | raw recording (16 kHz mono) and the levelled copy |
| `diarization.json`, `speakers.json` | who spoke when; speaker → name |
| `segments.json` | per turn: Chimege text, Whisper text, merged text |
| `transcript.md`, `notes.md` | the results |

## Use with Claude Code

meetctl calls Claude on its own, and Claude Code can also *drive* meetctl. Install the
skill:

```sh
mkdir -p ~/.claude/skills/meetctl
curl -fsSL https://raw.githubusercontent.com/orshih6/meetctl/main/skills/meetctl/SKILL.md \
  -o ~/.claude/skills/meetctl/SKILL.md
```

Then in Claude Code: *"start recording the meeting"*, *"stop it"*, *"what did we decide
about the deploy?"*, *"who has action items from Monday's sync?"*.

## Settings

Read from the environment, then `~/.meetctl/env`, then any files listed in
`MEETCTL_ENV_FILES` (colon separated, e.g. a `.env` you already keep). Env files are read as
`KEY=VALUE` lines and never executed.

| Key | Default | |
|---|---|---|
| `CHIMEGE_TOKEN` | | Mongolian speech recognition |
| `TELEGRAM_BOT_TOKEN`, `TELEGRAM_CHAT_ID` | | send summaries to Telegram |
| `MEETCTL_DEVICE` | MacBook mic | microphone name, or part of it |
| `MEETCTL_MEETINGS_DIR` | `~/meetings` | |
| `MEETCTL_NOTES_LANG` | `both` | `mn`, `en` or `both` |
| `MEETCTL_CLAUDE_MODEL` | `opus` | model for merging and notes |
| `MEETCTL_CLUSTER_THRESHOLD` | `0.5` | lower finds more speakers |
| `MEETCTL_VOICE_THRESHOLD` | `0.55` | similarity needed to name a speaker |
| `MEETCTL_WHISPER_MODEL` | `~/.meetctl/models/ggml-large-v3-turbo-q8_0.bin` | reuse a model you already have |
| `MEETCTL_HOME` | `~/.meetctl` | models, voices, state |

## Privacy

- Recording, speaker detection and Whisper run **on your Mac**.
- Each speech turn's audio goes to **Chimege** (Mongolian cloud API) for transcription.
- The **text** of the transcript goes to **Claude** (through Claude Code) for merging and notes.
- With Telegram configured, the summary and `notes.md` go to your bot chat.
- Recordings and voice prints stay in `~/meetings` and `~/.meetctl`. Delete them whenever you like.

**Tell people they are being recorded.** In many places it is required by law, and it is
the decent thing to do anyway.

## Tips and limits

- Put the laptop in the middle of the table. For big rooms or more than ~5 people, a USB
  conference speakerphone improves results more than any setting.
- Passing `-n` (how many people will talk) makes the speaker split much more reliable.
- Overlapping speech is the weak spot.
- Processing takes a few minutes per hour of audio on an M-series Mac. `stop -b` runs it in
  the background and keeps the Mac awake.
- macOS only (recording uses AVFoundation via ffmpeg).

## Development

```sh
go build -o meetctl ./cmd/meetctl
gofmt -l . && go vet ./... && go test ./...
```

`internal/diarize/diarize.py` is embedded in the binary and run with `uv run --script`,
so its Python dependencies stay in uv's cache.

## License

MIT, see [LICENSE](LICENSE).

## Credits

Built on [sherpa-onnx](https://github.com/k2-fsa/sherpa-onnx) (diarization, Apache-2.0)
with the [pyannote segmentation 3.0](https://huggingface.co/pyannote/segmentation-3.0)
and [WeSpeaker](https://github.com/wenet-e2e/wespeaker) models,
[whisper.cpp](https://github.com/ggml-org/whisper.cpp), [Chimege](https://chimege.com)
and [Claude Code](https://claude.com/claude-code). Models are downloaded from their
publishers by `meetctl setup`, not bundled.
