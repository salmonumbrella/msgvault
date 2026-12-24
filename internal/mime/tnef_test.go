package mime

import (
	"bytes"
	"strconv"
	"testing"

	"github.com/nlink-jp/mailparse/msgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil/email"
)

func TestTNEFAttachments(t *testing.T) {
	const level = msgtest.LevelAttachment
	start := msgtest.TNEFAttr(level, msgtest.AttAttachRendData, nil)
	title := msgtest.TNEFAttr(level, msgtest.AttAttachTitle, []byte("BUDGET~1.PDF"))
	data := msgtest.TNEFAttr(level, msgtest.AttAttachData, []byte("file"))
	long := msgtest.TNEFAttr(level, msgtest.AttAttachment, msgtest.TNEFProps(
		msgtest.TNEFProp{Tag: msgtest.Tag(0x3707, 0x1f), Value: msgtest.UTF16("budget report.pdf")},
	))
	inline := msgtest.TNEFAttr(level, msgtest.AttAttachment, msgtest.TNEFProps(
		msgtest.TNEFProp{Tag: msgtest.Tag(0x3707, 0x1f), Value: msgtest.UTF16("image.png")},
		msgtest.TNEFProp{Tag: msgtest.Tag(0x3712, 0x1f), Value: msgtest.UTF16("<image@example.com>")},
		msgtest.TNEFProp{Tag: msgtest.Tag(0x3714, 3), Value: uint32(4)},
	))
	for _, tc := range []struct {
		name    string
		stream  []byte
		names   []string
		partial bool
	}{
		{"long name", msgtest.TNEF(start, title, data, long), []string{"budget report.pdf"}, false},
		{"truncated", msgtest.TNEF(start, title, data, start[:5]), []string{"BUDGET~1.PDF"}, true},
		{"inline", msgtest.TNEF(start, data, inline), []string{"image.png"}, false},
		{"invalid", []byte("not TNEF"), nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := "winmail.dat"
			if tc.name == "long name" {
				name = "unknown.bin"
			}
			raw := email.NewMessage().Body("body").WithAttachment(name, fallbackContentType, tc.stream).Bytes()
			m, err := Parse(raw)
			require.NoError(t, err)
			require.Len(t, m.Attachments, 1)
			assert.Equal(t, tc.partial, m.AddWinmailFiles())
			require.Len(t, m.Attachments, len(tc.names)+1)
			parent := m.Attachments[0]
			assert.Equal(t, tc.stream, parent.Content)
			for i, want := range tc.names {
				file := m.Attachments[i+1]
				assert.Equal(t, want, file.Filename)
				assert.Equal(t, []byte("file"), file.Content)
				assert.Equal(t, "tnef:"+parent.PartKey+"/tnef/attach/"+strconv.Itoa(i), file.PartKey)
				if want == "image.png" {
					assert.True(t, file.IsInline)
					assert.Equal(t, "image@example.com", file.ContentID)
					assert.Equal(t, "inline", file.Disposition)
				} else {
					assert.Equal(t, "application/pdf", file.ContentType)
				}
			}
		})
	}
}

func TestTNEFMessagePartLimit(t *testing.T) {
	plain := Message{Attachments: make([]Attachment, 10_001)}
	assert.False(t, plain.AddWinmailFiles())
	require.Len(t, plain.Attachments, 10_001)

	const level = msgtest.LevelAttachment
	start := msgtest.TNEFAttr(level, msgtest.AttAttachRendData, nil)
	data := msgtest.TNEFAttr(level, msgtest.AttAttachData, []byte("x"))
	stream := msgtest.TNEF(bytes.Repeat(append(start, data...), 5_000))
	m := Message{Attachments: []Attachment{{Content: stream, PartKey: "mime:1"}, {Content: stream, PartKey: "mime:2"}}}
	assert.True(t, m.AddWinmailFiles())
	require.Len(t, m.Attachments, 10_000)
	assert.Equal(t, "mime:2", m.Attachments[1].PartKey)
	assert.Equal(t, "tnef:mime:2/tnef/attach/4997", m.Attachments[9_999].PartKey)
}

func TestTNEFStopsAtMessageLimit(t *testing.T) {
	// Keep a spare slot so a final slice truncation cannot hide an extra append.
	parts := make([]Attachment, 10_001)
	parts[0] = Attachment{Content: email.WinmailPDF(), PartKey: "mime:1"}
	parts[1] = Attachment{Content: email.WinmailPDF(), PartKey: "mime:2"}
	m := Message{Attachments: parts[:9_999]}
	assert.True(t, m.AddWinmailFiles())
	require.Len(t, m.Attachments, 10_000)
	assert.Equal(t, "tnef:mime:1/tnef/attach/0", m.Attachments[9_999].PartKey)
	assert.Empty(t, parts[10_000].PartKey)
}

func TestTNEFDirectAfterNested(t *testing.T) {
	const level = msgtest.LevelAttachment
	start := msgtest.TNEFAttr(level, msgtest.AttAttachRendData, nil)
	data := msgtest.TNEFAttr(level, msgtest.AttAttachData, []byte("x"))
	stream := msgtest.TNEF(start, msgtest.TNEFAttr(level, msgtest.AttAttachData, msgtest.TNEF(start, data)),
		start, msgtest.TNEFAttr(level, msgtest.AttAttachTitle, []byte("budget.pdf")), data)
	m := Message{Attachments: []Attachment{{Content: stream}}}
	m.AddWinmailFiles()
	parts := m.Attachments
	require.Len(t, parts, 3)
	assert.Equal(t, "budget.pdf", parts[2].Filename)
}

func TestTNEFEmbeddedMessage(t *testing.T) {
	const level = msgtest.LevelAttachment
	// PR_ATTACH_DATA_OBJ begins with the IMessage interface ID.
	iid := []byte{7, 3, 2, 0, 0, 0, 0, 0, 0xc0, 0, 0, 0, 0, 0, 0, 0x46}
	stream := msgtest.TNEF(msgtest.TNEFAttr(level, msgtest.AttAttachRendData, nil),
		msgtest.TNEFAttr(level, msgtest.AttAttachment, msgtest.TNEFProps(
			msgtest.TNEFProp{Tag: msgtest.Tag(0x3701, 0x0d), Value: append(iid, email.WinmailPDF()...)})))
	m := Message{Attachments: []Attachment{{Content: stream, PartKey: "mime:2"}}}
	m.AddWinmailFiles()
	parts := m.Attachments
	require.Len(t, parts, 2)
	assert.Equal(t, "budget.pdf", parts[1].Filename)
	assert.Equal(t, "tnef:mime:2/tnef/attach/0/tnef/attach/0", parts[1].PartKey)
}

func TestTNEFLargeWrapper(t *testing.T) {
	stream := msgtest.TNEF(msgtest.TNEFAttr(msgtest.LevelAttachment, msgtest.AttAttachRendData, nil),
		msgtest.TNEFAttr(msgtest.LevelAttachment, msgtest.AttAttachData, make([]byte, 64<<20)))

	m := Message{Attachments: []Attachment{{Content: stream}}}
	m.AddWinmailFiles()
	require.Len(t, m.Attachments, 2)
	assert.Len(t, m.Attachments[1].Content, 64<<20)
}
