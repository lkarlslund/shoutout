package config

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestReceiverProtocolRange(t *testing.T) {
	for _, v := range []float64{-0.01, 1.000001, 2, math.NaN(), math.Inf(1)} {
		c := Default()
		c.ReceiverVolume = v
		if c.Validate() == nil {
			t.Errorf("accepted unsafe volume %v", v)
		}
	}
	for _, v := range []float64{0, 0.01, 0.05, 0.5, 1} {
		c := Default()
		c.ReceiverVolume = v
		if err := c.Validate(); err != nil {
			t.Errorf("rejected %v: %v", v, err)
		}
	}
}
func TestPersistenceAndDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.json")
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.ReceiverVolume != 0.01 {
		t.Fatalf("unsafe defaults: %+v", c)
	}
	c.Host = "192.0.2.1"
	if err = Save(path, c); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil || got != c {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	c.ReceiverVolume = 1.01
	if Save(path, c) == nil {
		t.Fatal("saved unsafe config")
	}
	got, _ = Load(path)
	if got.ReceiverVolume != 0.01 {
		t.Fatal("invalid write replaced safe config")
	}
}

func TestRealtimeDelayBounds(t *testing.T) {
	for _, delay := range []int{0, 9, 10, 19, 20, 30, 39, 40, 100, 400, 1000, 1001} {
		c := Default()
		c.Codec = "cast-opus"
		c.TargetDelayMS = delay
		valid := delay >= 10 && delay <= 1000
		if (c.Validate() == nil) != valid {
			t.Fatalf("delay %d validation", delay)
		}
	}
}

func TestRemovedSettingsMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	old := []byte(`{"version":1,"codec":"cast-opus","receiver_volume":0.03,"target_delay_ms":60,"trim_db":-20,"buffer_ms":1000}`)
	if err := os.WriteFile(path, old, 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.ReceiverVolume != .03 || c.TargetDelayMS != 60 || c.Codec != "cast-opus" {
		t.Fatal("migration lost active settings")
	}
	if err := Save(path, c); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(saved, []byte("trim_db")) || bytes.Contains(saved, []byte("buffer_ms")) {
		t.Fatal("obsolete settings retained")
	}
}

func TestLegacyPresetKeepsPlaybackSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	c := Default()
	c.Preset = "music"
	c.Codec = "aac-hls"
	c.SegmentMS = 1000
	c.Bitrate = 320
	if err := Save(path, c); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	c.Preset = "custom"
	if got != c {
		t.Fatalf("migration changed playback: %+v", got)
	}
}

func TestIdleTimeout(t *testing.T) {
	for _, tc := range []struct {
		seconds int
		valid   bool
	}{{-1, false}, {0, true}, {1, true}, {3600, true}, {3601, false}} {
		c := Default()
		c.IdleTimeoutSeconds = tc.seconds
		if (c.Validate() == nil) != tc.valid {
			t.Errorf("idle timeout %d validation", tc.seconds)
		}
		if Default().RestartRequired(c) {
			t.Error("idle timeout change interrupts playback")
		}
	}
	// Existing configurations gain the default; an explicit zero is preserved.
	path := filepath.Join(t.TempDir(), "config.json")
	for content, want := range map[string]int{`{"version":1}`: 300, `{"version":1,"idle_timeout_seconds":0}`: 0} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if c, err := Load(path); err != nil || c.IdleTimeoutSeconds != want {
			t.Errorf("%s: timeout %d, %v", content, c.IdleTimeoutSeconds, err)
		}
	}
}
