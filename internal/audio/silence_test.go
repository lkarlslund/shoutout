package audio

import (
	"encoding/binary"
	"math"
	"testing"
)

func TestAudible(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value float32
		want  bool
	}{
		{"zero", 0, false},
		{"negative zero", float32(math.Copysign(0, -1)), false},
		{"rounding noise", 1e-9, false},
		{"NaN", float32(math.NaN()), false},
		// -40 dBFS music at a 5% desktop volume, about 78 dB below full scale.
		{"quiet music at low volume", 1.2e-6, true},
		{"negative sample", -0.1, true},
	} {
		b := make([]byte, 64)
		binary.LittleEndian.PutUint32(b[60:], math.Float32bits(tc.value))
		if audible(b) != tc.want {
			t.Errorf("%s: audible = %v", tc.name, !tc.want)
		}
	}
}
