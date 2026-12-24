package pst

import (
	"bytes"
	"io"
	"testing"

	pstlib "github.com/mooijtech/go-pst/v6/pkg"
	"github.com/mooijtech/go-pst/v6/pkg/properties"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHydrateString8(t *testing.T) {
	property := func(id uint16, value string) *pstlib.PropertyContext {
		// Page map at offset 2, with one allocation starting at offset 10.
		data := append([]byte{2, 0, 1, 0, 0, 0, 10, 0, byte(10 + len(value)), 0}, value...)
		block := io.NewSectionReader(bytes.NewReader(data), 0, int64(len(data)))
		return &pstlib.PropertyContext{
			File:       &pstlib.File{EncryptionType: pstlib.EncryptionTypeNone},
			HeapOnNode: &pstlib.HeapOnNode{Reader: pstlib.NewHeapOnNodeReader(pstlib.EncryptionTypeNone, *block)},
			Properties: []pstlib.Property{{ID: id, Type: pstlib.PropertyTypeString8, HNID: 32}},
		}
	}
	var msg properties.Message
	require.NoError(t, hydrateString8(&msg, property(0x0037, "\xcf\xf0\xe8\xe2\xe5\xf2"), nil, 1251))
	assert.Equal(t, "Привет", msg.GetSubject())
	for _, cp := range []int32{0, 1200, 1201, 50220, 50221, 50222, 52936} {
		require.NoError(t, hydrateString8(&msg, property(0x1000, "café"), nil, cp))
		assert.Equal(t, "café", msg.GetBody(), "code page %d", cp)
	}
	assert.Equal(t, "Привет", msg.GetSubject())
	require.NoError(t, hydrateString8(&msg, property(0x0037, "\xff\xfe"), nil, 1251))
	assert.Equal(t, "яю", msg.GetSubject())
	var att properties.Attachment
	require.NoError(t, hydrateString8(&att, property(0x3707, "caf\xe9.txt"), nil, 1252))
	assert.Equal(t, "café.txt", att.GetAttachLongFilename())
}
