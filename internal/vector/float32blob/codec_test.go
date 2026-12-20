package float32blob

import (
	"bytes"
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
