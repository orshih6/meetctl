// Package audio reads and writes the one format meetctl uses everywhere:
// 16 kHz, mono, 16-bit PCM WAV.
package audio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"time"
)

// Rate is the sample rate of every file meetctl records and processes.
const Rate = 16000

// Read loads a 16 kHz mono 16-bit WAV. A recording cut off before ffmpeg
// wrote its header (power loss, kill -9) has a zero or bogus data size;
// the rest of the file is then taken as the data.
func Read(path string) ([]int16, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, fmt.Errorf("%s: not a WAV file", path)
	}
	pos := 12
	var gotFmt bool
	for pos+8 <= len(b) {
		id := string(b[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(b[pos+4 : pos+8]))
		body := pos + 8
		switch id {
		case "fmt ":
			if body+16 > len(b) {
				return nil, fmt.Errorf("%s: short fmt chunk", path)
			}
			channels := binary.LittleEndian.Uint16(b[body+2:])
			rate := binary.LittleEndian.Uint32(b[body+4:])
			bits := binary.LittleEndian.Uint16(b[body+14:])
			if channels != 1 || rate != Rate || bits != 16 {
				return nil, fmt.Errorf("%s: %d ch %d Hz %d-bit, want mono 16 kHz 16-bit", path, channels, rate, bits)
			}
			gotFmt = true
		case "data":
			if !gotFmt {
				return nil, fmt.Errorf("%s: data before fmt", path)
			}
			end := body + size
			if size == 0 || size == math.MaxUint32 || end > len(b) {
				end = len(b)
			}
			n := (end - body) / 2
			out := make([]int16, n)
			for i := range out {
				out[i] = int16(binary.LittleEndian.Uint16(b[body+2*i:]))
			}
			return out, nil
		}
		pos = body + size + size%2
	}
	return nil, errors.New(path + ": no data chunk")
}

// Encode returns samples as a complete WAV file.
func Encode(samples []int16) []byte {
	var buf bytes.Buffer
	dataLen := uint32(len(samples) * 2)
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, 36+dataLen)
	buf.WriteString("WAVEfmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16))
	binary.Write(&buf, binary.LittleEndian, uint16(1)) // PCM
	binary.Write(&buf, binary.LittleEndian, uint16(1)) // mono
	binary.Write(&buf, binary.LittleEndian, uint32(Rate))
	binary.Write(&buf, binary.LittleEndian, uint32(Rate*2))
	binary.Write(&buf, binary.LittleEndian, uint16(2))
	binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, dataLen)
	binary.Write(&buf, binary.LittleEndian, samples)
	return buf.Bytes()
}

// Write saves samples as a WAV file.
func Write(path string, samples []int16) error {
	return os.WriteFile(path, Encode(samples), 0o644)
}

// Index converts a time to a sample index clamped to [0, n].
func Index(t time.Duration, n int) int {
	i := int(t.Seconds() * Rate)
	return max(0, min(i, n))
}

// Seconds converts a sample index to seconds.
func Seconds(i int) float64 { return float64(i) / Rate }

// Duration is the length of n samples.
func Duration(n int) time.Duration {
	return time.Duration(float64(n) / Rate * float64(time.Second))
}

// QuietestPoint returns the centre of the quietest 100 ms window whose
// start lies in [from, to), the best place to cut a long turn in two.
func QuietestPoint(s []int16, from, to int) int {
	const win = Rate / 10
	const hop = Rate / 50
	from = max(0, from)
	to = min(to, len(s)-win)
	if to <= from {
		return min(max(from, 0), len(s))
	}
	best, bestE := from, math.MaxFloat64
	for i := from; i < to; i += hop {
		var e float64
		for _, v := range s[i : i+win] {
			f := float64(v)
			e += f * f
		}
		if e < bestE {
			best, bestE = i, e
		}
	}
	return best + win/2
}

// RMS is the root-mean-square level of s on a 0..1 scale.
func RMS(s []int16) float64 {
	if len(s) == 0 {
		return 0
	}
	var e float64
	for _, v := range s {
		f := float64(v) / 32768
		e += f * f
	}
	return math.Sqrt(e / float64(len(s)))
}
