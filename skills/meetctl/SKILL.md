---
name: meetctl
description: "Use when the user wants to record an in-person meeting on the Mac, start/stop/check the meeting recorder, save a teammate's voice so they are named in transcripts, or ask about a past meeting: what was decided, who has which action item, what someone said, a summary or transcript (\"start recording the meeting\", \"stop the recording\", \"what did Bat say about the deploy?\", \"уулзалтыг бичиж эхлээрэй\"). Do it with the meetctl CLI."
---

# meetctl

Records in-person meetings with the Mac mic and makes a transcript with speaker names and
notes (Mongolian + English). Meetings are folders in `~/meetings/` (or `MEETCTL_MEETINGS_DIR`).

## Recording
- Start: `meetctl start -t "<title>" -p "<names, comma separated>" [-n <how many talk>]`.
  Add a title or people only if the user gave them. Report the mic level line; if it says
  silence, tell the user to allow microphone access for their terminal app.
- Check: `meetctl status`.
- Stop: `meetctl stop -b`. Processing runs in the background (a few minutes per hour of
  audio) and the notes arrive on Telegram if it is configured; tell the user that. Use
  plain `meetctl stop` only if they want to wait for the notes here.
- Never start a recording the user did not ask for.

## Voices
`meetctl enroll <name>` is interactive (waits for Enter, then records). Ask the user to run
it themselves (`! meetctl enroll Bat` in Claude Code), or use `--from <file>` with a
recording of only that person. `meetctl voices` lists, `meetctl voices rm <name>` deletes.

## Questions about meetings
`meetctl list`, then read `notes.md` / `transcript.md` in the meeting folder, or
`meetctl show [meeting] [--transcript]`. Answer from the transcript, quote the line with its
timestamp, and keep in mind that it comes from speech recognition: names written as
`Speaker 2 (Bat?)` are guesses.

## Fixing a bad result
- Wrong number of speakers: `meetctl process <meeting> --speakers N`.
- Re-run one stage: `--redo diarize|transcribe|merge|notes`. Transcribe costs Chimege
  minutes; merge and notes cost Claude usage. Ask before redoing transcribe on a long meeting.
