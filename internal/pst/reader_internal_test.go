package pst

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	pstlib "github.com/mooijtech/go-pst/v6/pkg"
	"github.com/mooijtech/go-pst/v6/pkg/properties"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/export"
	msgmime "go.kenn.io/msgvault/internal/mime"
)

func TestWalkFoldersRecursive_SearchFolderRecord(t *testing.T) {
	t.Run("search folder is skipped", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		folder := pstlib.Folder{
			Identifier:   1827,
			Name:         "All Messages",
			MessageCount: 2178,
		}
		var got []FolderEntry

		err := walkFoldersRecursive(&folder, "ROOT_FOLDER/Search Root", func(entry FolderEntry, _ *pstlib.Folder) error {
			got = append(got, entry)
			return nil
		}, nil)
		require.NoError(err)
		assert.Empty(got)

		_, err = folder.GetMessageIterator()
		require.ErrorIs(err, pstlib.ErrMessagesNotFound)
	})

	t.Run("normal folder with same name and count is visited", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		folder := pstlib.Folder{
			Identifier:   1826,
			Name:         "All Messages",
			MessageCount: 2178,
		}
		var got []FolderEntry

		err := walkFoldersRecursive(&folder, "ROOT_FOLDER/Search Root", func(entry FolderEntry, _ *pstlib.Folder) error {
			got = append(got, entry)
			return nil
		}, nil)
		require.NoError(err)
		require.Len(got, 1)
		assert.Equal("ROOT_FOLDER/Search Root/All Messages", got[0].Path)
		assert.Equal(int32(2178), got[0].MsgCount)
	})
}

func TestWalkFolders_MatchesLibraryTraversalWithoutSearchFolders(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	f, err := Open(filepath.Join("testdata", "support.pst"))
	require.NoError(err, "Open")
	defer func() { _ = f.Close() }()

	var got []pstlib.Identifier
	err = f.WalkFolders(func(_ FolderEntry, folder *pstlib.Folder) error {
		got = append(got, folder.Identifier)
		return nil
	})
	require.NoError(err, "WalkFolders")

	var all, want []pstlib.Identifier
	err = f.pstFile.WalkFolders(func(folder *pstlib.Folder) error {
		all = append(all, folder.Identifier)
		if folder.Identifier.GetType() != pstlib.IdentifierTypeSearchFolder {
			want = append(want, folder.Identifier)
		}
		return nil
	})
	require.NoError(err, "go-pst WalkFolders")
	require.Less(len(want), len(all))
	assert.Equal(want, got)
}

func TestExtractMessage_ThreadingProperties(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	id, parent, refs := "<message@example.test>", "<parent@example.test>", "<root@example.test> <parent@example.test>"
	entry, err := ExtractMessage(&pstlib.Message{Identifier: 123, Properties: &properties.Message{InternetMessageId: &id, InReplyToId: &parent, InternetReferences: &refs}}, "Inbox", 0)
	require.NoError(err)
	require.NotNil(entry)
	assert.Equal(id, entry.MessageID)
	assert.Equal(parent, entry.InReplyTo)
	assert.Equal(refs, entry.References)
}

func TestCollectSubFoldersKeepsReadableSiblings(t *testing.T) {
	names := []string{"Inbox", "", "Sent Items", ""}
	folders, rowErrs := collectSubFolders(len(names), func(i int) (pstlib.Folder, error) {
		if names[i] == "" {
			return pstlib.Folder{}, errors.New("bad name property")
		}
		return pstlib.Folder{Name: names[i]}, nil
	})
	if len(rowErrs) != 2 || rowErrs[1] == nil || rowErrs[3] == nil {
		t.Fatalf("rowErrs = %v, want entries 1 and 3", rowErrs)
	}
	if len(folders) != 2 || folders[0].Name != "Inbox" || folders[1].Name != "Sent Items" {
		t.Fatalf("folders = %+v, want Inbox and Sent Items", folders)
	}
}

func TestCleanSubject(t *testing.T) {
	for _, tc := range []struct{ subject, want string }{
		{"\x01\x05FW: First email", "FW: First email"},
		{"\x01", ""},
		{"RE: Hello", "RE: Hello"},
	} {
		entry, err := ExtractMessage(&pstlib.Message{Identifier: 123, Properties: &properties.Message{Subject: &tc.subject}}, "Inbox", 0)
		require.NoError(t, err)
		require.NotNil(t, entry)
		assert.Equal(t, tc.want, entry.Subject, "%q", tc.subject)
	}
}

func TestCollectAttachments(t *testing.T) {
	link, broken, good := "Budget.xlsx", "broken.pdf", "good.txt"
	path := "https://example.test/Budget"
	method := int32(7)
	get := func(i int) (*pstlib.Attachment, error) {
		switch i {
		case 0:
			return &pstlib.Attachment{Attachment: properties.Attachment{AttachMethod: &method, AttachLongFilename: &link, AttachLongPathname: &path}}, nil
		case 1:
			return nil, errors.New("bad row")
		case 2:
			return &pstlib.Attachment{Attachment: properties.Attachment{AttachMethod: &method}}, nil
		case 3:
			return &pstlib.Attachment{Attachment: properties.Attachment{AttachFilename: &broken}, PropertyContext: &pstlib.PropertyContext{}}, nil
		case 4:
			return attachmentWithData(6, pstlib.PropertyTypeObject, make([]byte, 8)), nil
		default:
			att := attachmentWithData(1, pstlib.PropertyTypeBinary, []byte("hello"))
			att.AttachFilename = &good
			return att, nil
		}
	}
	files, err := collectAttachments(6, get, 100, 0)
	require.ErrorContains(t, err, "unsupported embedded object")
	require.ErrorContains(t, err, "bad row")
	require.ErrorContains(t, err, broken)
	require.Len(t, files, 3)
	assert.Equal(t, link+".link.txt", files[0].Filename)
	assert.Equal(t, path, string(files[0].Content))
	assert.Equal(t, "attachment.link.txt", files[1].Filename)
	assert.Contains(t, string(files[1].Content), "No address")
	assert.Equal(t, good, files[2].Filename)
	assert.Equal(t, "hello", string(files[2].Content))
}

// attachmentWithData puts PidTagAttachData in the first allocation of a
// synthetic heap. Object values reference a subnode in the attachment.
func attachmentWithData(method int32, kind pstlib.PropertyType, data []byte) *pstlib.Attachment {
	block := append([]byte{2, 0, 1, 0, 0, 0, 10, 0, byte(10 + len(data)), 0}, data...)
	reader := io.NewSectionReader(bytes.NewReader(block), 0, int64(len(block)))
	return &pstlib.Attachment{
		Attachment: properties.Attachment{AttachMethod: &method},
		PropertyContext: &pstlib.PropertyContext{
			File:       &pstlib.File{},
			HeapOnNode: &pstlib.HeapOnNode{Reader: pstlib.NewHeapOnNodeReader(pstlib.EncryptionTypeNone, *reader)},
			Properties: []pstlib.Property{{ID: propIDAttachData, Type: kind, HNID: 0x20}},
		},
	}
}

func TestCollectAttachmentsBinaryOLE(t *testing.T) {
	files, err := collectAttachments(1, func(int) (*pstlib.Attachment, error) {
		return attachmentWithData(6, pstlib.PropertyTypeBinary, []byte("ole")), nil
	}, 100, 0)
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "ole", string(files[0].Content))
}

// Synthetic message heap with class, flags, body and Windows-1251 code page.
func attachedMessage(class string, body []byte, kind pstlib.PropertyType, flags byte) *pstlib.Attachment {
	return attachedMessageWithBody(class, body, kind, flags, 0x1000, kind)
}

func attachedMessageWithBody(class string, body []byte, kind pstlib.PropertyType, flags byte, bodyID uint16, bodyType pstlib.PropertyType) *pstlib.Attachment {
	block := []byte{
		0, 0, 0xec, 0xbc, 0x20, 0, 0, 0, 0, 0, 0, 0,
		0xb5, 2, 6, 0, 0x40, 0, 0, 0,
		0x1a, 0, byte(kind), 0, 0x60, 0, 0, 0,
		7, 14, 3, 0, flags, 0, 0, 0,
		byte(bodyID), byte(bodyID >> 8), byte(bodyType), byte(bodyType >> 8), 0x80, 0, 0, 0,
		0xfd, 0x3f, 3, 0, 0xe3, 4, 0, 0,
	}
	for _, c := range []byte(class) {
		block = append(block, c)
		if kind == pstlib.PropertyTypeString {
			block = append(block, 0)
		}
	}
	start := byte(len(block))
	block = append(block, body...)
	end := byte(len(block))
	block[0] = end
	block = append(block, 4, 0, 0, 0, 12, 0, 20, 0, 52, 0, start, 0, end, 0)
	att := attachmentWithData(5, pstlib.PropertyTypeObject, []byte{0x24, 1, 0, 0, end, 0, 0, 0})
	file := att.PropertyContext.File
	file.Reader = pstlib.NewDefaultReader(bytes.NewReader(block))
	file.BlockBTree = pstlib.NewBTreeStoreInMemory()
	file.BlockBTree.Load(pstlib.BTreeNode{Identifier: 4, Size: uint16(len(block))})
	att.LocalDescriptors = []pstlib.LocalDescriptor{{Identifier: 0x124, DataIdentifier: 4}}
	return att
}

func TestAttachedMessageString8(t *testing.T) {
	att := attachedMessage("IPM.Note", []byte{0xcc, 0xe8, 0xf0}, pstlib.PropertyTypeString8, 0)
	file, err := readAttachedEmail(att, 1024, 0)
	require.NoError(t, err)
	parsed, err := msgmime.Parse(file.Content)
	require.NoError(t, err)
	assert.Equal(t, "Мир\r\n", parsed.BodyText)
}

func TestAttachedMessageClass(t *testing.T) {
	for _, class := range []string{"IPM.Note.Custom", "IPM.Post", "REPORT.IPM.Note.NDR"} {
		t.Run(class, func(t *testing.T) {
			att := attachedMessage(class, []byte{'x', 0}, pstlib.PropertyTypeString, 0)
			_, err := readAttachedEmail(att, 1024, 0)
			require.NoError(t, err)
		})
	}
	for _, class := range []string{"IPM.StickyNote", "IPM.Contact.Business"} {
		t.Run(class, func(t *testing.T) {
			for _, kind := range []pstlib.PropertyType{pstlib.PropertyTypeString, pstlib.PropertyTypeString8} {
				att := attachedMessage(class, []byte{'x', 0}, kind, 0)
				file, err := readAttachedEmail(att, 1024, 0)
				assert.ErrorIs(t, err, ErrNotEmail, "type %v", kind)
				assert.NotEmpty(t, file.Content)
			}
		})
	}
}

func TestAttachedMessage(t *testing.T) {
	att := attachedMessage("IPM.Note", []byte{'H', 0, 'e', 0, 'l', 0, 'l', 0, 'o', 0}, pstlib.PropertyTypeString, 0)
	get := func(int) (*pstlib.Attachment, error) { return att, nil }
	files, err := collectAttachments(1, get, 1024, 0)
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "attached-message.eml", files[0].Filename)
	assert.Equal(t, "message/rfc822", files[0].MIMEType)
	raw, err := BuildRFC5322(&MessageEntry{BodyText: "Forward"}, files)
	require.NoError(t, err)
	outer, err := msgmime.Parse(raw)
	require.NoError(t, err)
	require.Len(t, outer.Attachments, 1)
	assert.Equal(t, "message/rfc822", outer.Attachments[0].ContentType)
	inner, err := msgmime.Parse(outer.Attachments[0].Content)
	require.NoError(t, err)
	assert.Equal(t, "Hello\r\n", inner.BodyText)
	assert.EqualValues(t, len(files[0].Content), files[0].Size)
	files, err = collectAttachments(1, get, 32, 0)
	require.ErrorIs(t, err, ErrAttachmentsOverLimit)
	assert.Empty(t, files)
	att.LocalDescriptors = nil
	files, err = collectAttachments(1, get, 0, 0)
	require.ErrorIs(t, err, pstlib.ErrLocalDescriptorNotFound)
	assert.Empty(t, files)
}

func TestAttachedMessageNonMail(t *testing.T) {
	for _, class := range []string{"IPM.Contact", "IPM.Schedule.Meeting"} {
		for _, kind := range []pstlib.PropertyType{pstlib.PropertyTypeString, pstlib.PropertyTypeString8} {
			att := attachedMessage(class, []byte{'x', 0}, kind, 0)
			_, err := readAttachedEmail(att, 1024, 0)
			assert.ErrorIs(t, err, ErrNotEmail, "%s type %v", class, kind)
		}
	}
}

func TestAttachedMessageMixedFailure(t *testing.T) {
	// The flags indicate attachments, but the attachment table is missing.
	att := attachedMessage("IPM.Note", []byte{'x', 0}, pstlib.PropertyTypeString, 0x10)
	_, err := readAttachedEmail(att, 32, 0)
	require.ErrorIs(t, err, ErrAttachmentsOverLimit)
	require.ErrorContains(t, err, "get attachment count")
}

func TestAttachedMessageWithFiles(t *testing.T) {
	f, err := Open(filepath.Join("testdata", "support.pst"))
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	// Point the embedded reference at the fixture message with two files.
	node, err := f.pstFile.GetNodeBTreeNode(2097540)
	require.NoError(t, err)
	// support.pst uses permuted bytes. This decodes to node 0x124 and size zero.
	att := attachmentWithData(5, pstlib.PropertyTypeObject, []byte{219, 54, 65, 65, 65, 65, 65, 65})
	att.PropertyContext.File = f.pstFile
	att.LocalDescriptors = []pstlib.LocalDescriptor{{Identifier: 0x124, DataIdentifier: node.DataIdentifier, LocalDescriptorsIdentifier: node.LocalDescriptorsIdentifier}}
	email, err := readAttachedEmail(att, 0, 0)
	require.NoError(t, err)
	raw, err := BuildRFC5322(&MessageEntry{BodyText: "Forward"}, []AttachmentEntry{email})
	require.NoError(t, err)
	outer, err := msgmime.Parse(raw)
	require.NoError(t, err)
	require.Len(t, outer.Attachments, 1)
	dir := t.TempDir()
	path, err := export.StoreAttachmentFile(dir, &outer.Attachments[0])
	require.NoError(t, err)
	stored, err := os.ReadFile(filepath.Join(dir, path))
	require.NoError(t, err)
	inner, err := msgmime.Parse(stored)
	require.NoError(t, err)
	require.Len(t, inner.Attachments, 2)
	original, err := f.pstFile.GetMessage(2097540)
	require.NoError(t, err)
	files, err := ReadAttachments(original, 0)
	require.NoError(t, err)
	require.Len(t, files, 2)
	for i, file := range files {
		assert.Equal(t, file.Filename, inner.Attachments[i].Filename)
		assert.Equal(t, file.Content, inner.Attachments[i].Content)
	}

	t.Run("keep text when encoded files exceed limit", func(t *testing.T) {
		siblings, err := collectAttachments(2, func(i int) (*pstlib.Attachment, error) {
			if i == 0 {
				return att, nil
			}
			return attachmentWithData(1, pstlib.PropertyTypeBinary, []byte("hello")), nil
		}, int64(len(stored)-1), 0)
		require.ErrorIs(t, err, ErrAttachmentsOverLimit)
		require.Len(t, siblings, 2)
		assert.Equal(t, "hello", string(siblings[1].Content))
		partial := siblings[0]
		require.NotEmpty(t, partial.Content)
		parsed, err := msgmime.Parse(partial.Content)
		require.NoError(t, err)
		assert.Empty(t, parsed.Attachments)
		require.NotEmpty(t, inner.BodyText)
		assert.Equal(t, inner.BodyText, parsed.BodyText)
	})
}

func TestAttachedMessageRTFOnly(t *testing.T) {
	att := attachedMessageWithBody("IPM.Note", []byte("rtf"), pstlib.PropertyTypeString, 0, 0x1009, pstlib.PropertyTypeBinary)
	file, err := readAttachedEmail(att, 1024, 0)
	assert.ErrorContains(t, err, "RTF body not imported")
	assert.NotEmpty(t, file.Content)
}
