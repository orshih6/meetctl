// Package recorder records the Mac's microphone with ffmpeg (avfoundation).
//
// ffmpeg is used rather than a native audio API on purpose: with Bluetooth
// and virtual devices around, native capture paths have delivered silence
// where ffmpeg did not.
package recorder

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Devices lists the avfoundation audio input devices by name.
func Devices(ctx context.Context) ([]string, error) {
	out, _ := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-f", "avfoundation", "-list_devices", "true", "-i", "").CombinedOutput()
	var devices []string
	inAudio := false
	re := regexp.MustCompile(`\]\s+\[(\d+)\]\s+(.+)$`)
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "AVFoundation audio devices") {
			inAudio = true
			continue
		}
		if strings.Contains(line, "AVFoundation video devices") {
			inAudio = false
			continue
		}
		if !inAudio {
			continue
		}
		if m := re.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			devices = append(devices, strings.TrimSpace(m[2]))
		}
	}
	if len(devices) == 0 {
		return nil, fmt.Errorf("ffmpeg listed no audio input devices (is ffmpeg installed? brew install ffmpeg)")
	}
	return devices, nil
}

// Resolve picks the input device. A requested name may be a substring
// ("iphone", "jabra"). With no request the Mac's built-in microphone is
// preferred over the system default, which is often a
// Bluetooth headset or a virtual BlackHole device.
func Resolve(ctx context.Context, want string) (string, error) {
	devices, err := Devices(ctx)
	if err != nil {
		return "", err
	}
	if want != "" {
		for _, d := range devices {
			if strings.EqualFold(d, want) {
				return d, nil
			}
		}
		for _, d := range devices {
			if strings.Contains(strings.ToLower(d), strings.ToLower(want)) {
				return d, nil
			}
		}
		return "", fmt.Errorf("no audio input matching %q; inputs are: %s", want, strings.Join(devices, ", "))
	}
	for _, d := range devices {
		l := strings.ToLower(d)
		if strings.Contains(l, "macbook") && strings.Contains(l, "microphone") {
			return d, nil
		}
	}
	for _, d := range devices {
		l := strings.ToLower(d)
		if strings.Contains(l, "built-in") || (strings.Contains(l, "microphone") && !strings.Contains(l, "blackhole")) {
			return d, nil
		}
	}
	return devices[0], nil
}

// Args are the ffmpeg arguments recording device to out as 16 kHz mono WAV.
func Args(device, out string, stats bool) []string {
	args := []string{"-hide_banner", "-nostdin", "-loglevel", "error"}
	if stats {
		args = append(args, "-stats")
	}
	return append(args,
		"-f", "avfoundation", "-i", ":"+device,
		"-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le",
		// Write as it records, so `meetctl status` can check the level and
		// a crash loses at most a moment.
		"-flush_packets", "1",
		"-y", out)
}

// StartDetached starts ffmpeg in its own session so it outlives the
// terminal, logging to logPath, plus caffeinate so the Mac does not sleep
// while it records. It returns ffmpeg's pid.
func StartDetached(device, out, logPath string) (int, error) {
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return 0, err
	}
	defer logf.Close()
	cmd := exec.Command("ffmpeg", Args(device, out, false)...)
	cmd.Stdout = logf
	cmd.Stderr = logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("starting ffmpeg: %w", err)
	}
	pid := cmd.Process.Pid
	cmd.Process.Release()
	KeepAwake(pid)
	return pid, nil
}

// KeepAwake runs caffeinate until pid exits (-i: no idle sleep, -m: keep
// disks up). Closing the lid on battery still sleeps the Mac.
func KeepAwake(pid int) {
	c := exec.Command("caffeinate", "-i", "-m", "-w", fmt.Sprint(pid))
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if c.Start() == nil {
		c.Process.Release()
	}
}

// Alive reports whether pid is a running process.
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

// Stop asks ffmpeg to finish (SIGINT makes it write the WAV header) and
// waits up to timeout for it to exit.
func Stop(pid int, timeout time.Duration) error {
	if !Alive(pid) {
		return nil
	}
	if err := syscall.Kill(pid, syscall.SIGINT); err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !Alive(pid) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	syscall.Kill(pid, syscall.SIGKILL)
	return fmt.Errorf("ffmpeg did not stop in %s; killed it (the WAV is still readable)", timeout)
}
