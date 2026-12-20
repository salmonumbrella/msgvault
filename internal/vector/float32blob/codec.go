// Package float32blob encodes the little-endian float32 representation used
// by sqlite-vec and the archive's shared visual inputs.
package float32blob

import (
	"encoding/binary"
	"fmt"
	"math"
)

// Encode preserves all float32 bits. Callers enforce their own value policy.
func Encode(vector []float32) []byte {
	buf := make([]byte, 4*len(vector))
	for i, f := range vector {
		binary.LittleEndian.PutUint32(buf[4*i:], math.Float32bits(f))
	}
	return buf
}

// Decode checks the blob against the expected dimension before allocation.
func Decode(blob []byte, dimension int) ([]float32, error) {
	if len(blob)%4 != 0 || len(blob)/4 != dimension {
		return nil, fmt.Errorf("blob length %d does not match dimension %d", len(blob), dimension)
	}
	vector := make([]float32, dimension)
	for i := range vector {
		vector[i] = math.Float32frombits(binary.LittleEndian.Uint32(blob[4*i:]))
	}
	return vector, nil
}
