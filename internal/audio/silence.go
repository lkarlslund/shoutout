package audio

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os/exec"
	"strconv"
)

// silenceThreshold is about -140 dBFS. Capture follows the desktop volume, so
// quiet music at a low volume setting is far below ordinary silence thresholds.
// Applications that emit no sound produce exact zeros.
const silenceThreshold = 1e-7

// standbyCaptureLatencyMS trades a little wake-up time for fewer wakeups.
const standbyCaptureLatencyMS = 100

// captureCommand records the ShoutOut output without appearing as an application.
func captureCommand(ctx context.Context, latencyMS int) *exec.Cmd {
	return exec.CommandContext(ctx, "parec", "--device="+SinkName+".monitor", "--format=float32le", "--rate=48000", "--channels=2", "--latency-msec="+strconv.Itoa(latencyMS), "--property=application.name=ShoutOut", "--property=node.dont-reconnect=true", "--property=node.virtual=true", "--property=media.role=filter")
}

func audible(b []byte) bool {
	for i := 0; i+4 <= len(b); i += 4 {
		v := math.Float32frombits(binary.LittleEndian.Uint32(b[i:]))
		if v > silenceThreshold || v < -silenceThreshold {
			return true
		}
	}
	return false
}

// WaitForAudio returns nil once applications play sound through the ShoutOut
// output. It only listens locally and never contacts a receiver.
func WaitForAudio(parent context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	cmd := captureCommand(ctx, standbyCaptureLatencyMS)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return fmt.Errorf("start standby capture: %w", err)
	}
	defer func() { cancel(); cmd.Wait() }()
	buf := make([]byte, 48000*2*4*standbyCaptureLatencyMS/1000)
	for {
		if _, err = io.ReadFull(out, buf); err != nil {
			if parent.Err() != nil {
				return parent.Err()
			}
			return fmt.Errorf("standby capture: %w", err)
		}
		if audible(buf) {
			return nil
		}
	}
}
