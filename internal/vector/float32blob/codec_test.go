package float32blob

import (
	"bytes"
	"math"
	"slices"
	"testing"
)

func TestLittleEndianVector(t *testing.T) {
	vector := []float32{1, -2.5}
	blob := []byte{0, 0, 128, 63, 0, 0, 32, 192}
	if encoded := Encode(vector); !bytes.Equal(encoded, blob) {
		t.Fatalf("encoded %x, want %x", encoded, blob)
	}
	if decoded, err := Decode(blob, 2); err != nil || !slices.Equal(decoded, vector) {
		t.Fatalf("decoded %v, error %v", decoded, err)
	}
	if _, err := Decode(blob[:7], 2); err == nil {
		t.Fatal("accepted truncated vector")
	}
}

func TestFinite(t *testing.T) {
	if Finite(nil) || !Finite([]float32{0, math.MaxFloat32}) {
		t.Fatal("expected a nonempty finite vector")
	}
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if Finite([]float32{1, float32(value)}) {
			t.Fatalf("accepted %v", value)
		}
	}
}
