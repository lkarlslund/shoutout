package service

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/lkarlslund/shoutout/internal/config"
)

// fakeReceiver implements enough of Cast to run a session without a speaker.
type fakeReceiver struct {
	mu       sync.Mutex
	launches int
	running  bool
	muted    bool
	level    float64
	commands []string
}

func (f *fakeReceiver) snapshot() (launches int, running, muted bool, commands []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.launches, f.running, f.muted, slices.Clone(f.commands)
}

func (f *fakeReceiver) listen(t *testing.T) int {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

func (f *fakeReceiver) serve(conn net.Conn) {
	defer conn.Close()
	for {
		var size [4]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return
		}
		b := make([]byte, binary.BigEndian.Uint32(size[:]))
		if _, err := io.ReadFull(conn, b); err != nil {
			return
		}
		fields := map[uint64]string{}
		for len(b) > 0 {
			tag, n := binary.Uvarint(b)
			b = b[n:]
			value, n := binary.Uvarint(b)
			b = b[n:]
			if tag&7 == 2 {
				fields[tag>>3] = string(b[:value])
				b = b[value:]
			}
		}
		var p struct {
			Type      string `json:"type"`
			RequestID int    `json:"requestId"`
			Volume    struct {
				Level *float64 `json:"level"`
				Muted *bool    `json:"muted"`
			} `json:"volume"`
		}
		if json.Unmarshal([]byte(fields[6]), &p) != nil || p.RequestID == 0 {
			continue
		}
		f.mu.Lock()
		switch p.Type {
		case "LAUNCH":
			f.launches++
			f.running = true
			f.commands = append(f.commands, p.Type)
		case "STOP":
			f.running = false
			f.commands = append(f.commands, p.Type)
		case "SET_VOLUME":
			if p.Volume.Level != nil {
				f.level = *p.Volume.Level
			}
			if p.Volume.Muted != nil {
				f.muted = *p.Volume.Muted
			}
			f.commands = append(f.commands, p.Type)
		}
		apps := []map[string]any{}
		if f.running {
			apps = append(apps, map[string]any{"appId": "CC1AD845", "transportId": "app", "sessionId": "session"})
		}
		var status any = map[string]any{"volume": map[string]any{"level": f.level, "muted": f.muted}, "applications": apps}
		f.mu.Unlock()
		if fields[4] == "urn:x-cast:com.google.cast.media" {
			status = []map[string]any{{"playerState": "PLAYING"}}
		}
		payload, _ := json.Marshal(map[string]any{"type": "STATUS", "requestId": p.RequestID, "status": status})
		frame := []byte{8, 0}
		for _, field := range []struct{ tag, value string }{{"\x12", fields[3]}, {"\x1a", fields[2]}, {"\x22", fields[4]}} {
			frame = append(frame, field.tag...)
			frame = binary.AppendUvarint(frame, uint64(len(field.value)))
			frame = append(frame, field.value...)
		}
		frame = append(frame, 40, 0, 50)
		frame = binary.AppendUvarint(frame, uint64(len(payload)))
		frame = append(frame, payload...)
		if _, err := conn.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(frame))), frame...)); err != nil {
			return
		}
	}
}

// startService runs the service with simulated desktop audio. Creating the
// returned file starts sound; removing it returns to silence.
func startService(t *testing.T, f *fakeReceiver, desktopMuted string, timeout int) (*Service, string) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg required for session test")
	}
	dir := t.TempDir()
	sound := filepath.Join(dir, "sound")
	scripts := map[string]string{
		"pactl": `#!/bin/sh
case "$*" in
*modules*) echo '[{"index":1,"name":"module-null-sink","argument":"shoutout.owner=shoutout"}]' ;;
*sinks*) echo '[{"index":1,"name":"shoutout","mute":` + desktopMuted + `,"volume":{}}]' ;;
subscribe) exec sleep 60 ;;
esac
`,
		"parec": `#!/bin/sh
while :; do
  if [ -e '` + sound + `' ]; then printf '\000\000\000\077%.0s' $(seq 9600); else head -c 38400 /dev/zero; fi || exit
  sleep 0.1
done
`,
	}
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("XDG_RUNTIME_DIR", dir)
	c := config.Default()
	c.Codec, c.SegmentMS = "aac-hls", 250
	c.Host, c.Port = "127.0.0.1", f.listen(t)
	c.IdleTimeoutSeconds = timeout
	media, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c.MediaPort = media.Addr().(*net.TCPAddr).Port
	media.Close()
	s := New(c, filepath.Join(dir, "config.json"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return s, sound
}

func waitState(t *testing.T, s *Service, want string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if s.Status().State == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("state %q never reached: %+v", want, s.Status())
}

func TestSilenceReleasesReceiverUntilAudio(t *testing.T) {
	f := &fakeReceiver{}
	s, sound := startService(t, f, "false", 3)
	waitState(t, s, "streaming")
	if err := os.WriteFile(sound, nil, 0600); err != nil {
		t.Fatal(err)
	}
	// Sound must hold the session open well past the timeout.
	time.Sleep(5 * time.Second)
	if launches, running, _, _ := f.snapshot(); launches != 1 || !running || s.Status().State != "streaming" {
		t.Fatalf("playing audio was interrupted: %d launches, running %v", launches, running)
	}
	if err := os.Remove(sound); err != nil {
		t.Fatal(err)
	}
	waitState(t, s, "standby")
	time.Sleep(time.Second)
	if launches, running, _, _ := f.snapshot(); launches != 1 || running || s.Status().State != "standby" {
		t.Fatalf("receiver not released: %d launches, running %v", launches, running)
	}
	if err := os.WriteFile(sound, nil, 0600); err != nil {
		t.Fatal(err)
	}
	waitState(t, s, "streaming")
	if launches, running, muted, _ := f.snapshot(); launches != 2 || !running || muted {
		t.Fatalf("audio did not restart streaming: %d launches, running %v, muted %v", launches, running, muted)
	}
}

func TestStandbyUnmutesReceiverAndFollowsSettings(t *testing.T) {
	f := &fakeReceiver{}
	s, _ := startService(t, f, "true", 1)
	waitState(t, s, "standby")
	_, running, muted, commands := f.snapshot()
	if running || muted {
		t.Fatalf("released receiver: running %v, muted %v", running, muted)
	}
	stop := slices.Index(commands, "STOP")
	if stop < 0 || stop == len(commands)-1 {
		t.Fatalf("receiver must be unmuted only after stopping: %v", commands)
	}
	c := s.Config()
	c.IdleTimeoutSeconds = 0
	if err := s.Update(c); err != nil {
		t.Fatal(err)
	}
	waitState(t, s, "streaming")
	time.Sleep(2 * time.Second)
	if s.Status().State != "streaming" {
		t.Fatal("disabled timeout still released the receiver")
	}
}
