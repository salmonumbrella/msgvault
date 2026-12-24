package pst

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"

	pstlib "github.com/mooijtech/go-pst/v6/pkg"
	"github.com/mooijtech/go-pst/v6/pkg/properties"
	"github.com/tinylib/msgp/msgp"
)

const propIDMessageClass = 0x001a
const propIDAttachData = 0x3701
const propIDRTFCompressed = 0x1009

// PtypObject stores a subnode ID and size, not the object's bytes. The
// subnode belongs to this attachment, outside the file's top-level node tree.
func embeddedMessage(att *pstlib.Attachment) (*pstlib.Message, error) {
	pc := att.PropertyContext
	r, err := pc.GetPropertyReader(propIDAttachData, att.LocalDescriptors)
	if err != nil {
		return nil, fmt.Errorf("open attached message reference: %w", err)
	}
	if r.Property.Type != pstlib.PropertyTypeObject || r.Size() != 8 {
		return nil, errors.New("invalid attached message reference")
	}
	var ref [8]byte
	if _, err := r.ReadAt(ref[:], 0); err != nil {
		return nil, fmt.Errorf("read attached message reference: %w", err)
	}
	id := pstlib.Identifier(binary.LittleEndian.Uint32(ref[:]))
	node, err := pstlib.FindLocalDescriptor(id, att.LocalDescriptors)
	if err != nil {
		return nil, fmt.Errorf("find attached message: %w", err)
	}
	// Give go-pst a private node tree rooted at the attachment so GetMessage
	// uses the same class mapping as it does for folder items.
	file := *pc.File
	file.NodeBTree = pstlib.NewBTreeStoreInMemory()
	file.NodeBTree.Load(pstlib.BTreeNode{
		Identifier: id, DataIdentifier: node.DataIdentifier,
		LocalDescriptorsIdentifier: node.LocalDescriptorsIdentifier,
	})
	msg, err := file.GetMessage(id)
	if err != nil {
		return nil, fmt.Errorf("open attached message: %w", err)
	}
	props, ok := msg.Properties.(*properties.Message)
	if !ok {
		return nil, ErrNotEmail
	}

	// Replay String8 as Unicode and check both encodings of the class.
	var classErr error
	cp := readCodepage(msg, propIDMessageCodepage)
	for _, prop := range msg.PropertyContext.Properties {
		if prop.HNID == 0 || (prop.Type != pstlib.PropertyTypeString8 && prop.ID != propIDMessageClass) {
			continue
		}
		reader, err := msg.PropertyContext.GetPropertyReader(prop.ID, msg.LocalDescriptors)
		if err != nil {
			return nil, fmt.Errorf("open string property %x: %w", prop.ID, err)
		}
		data, err := readPropertyBytes(reader, 0)
		if err != nil {
			return nil, fmt.Errorf("read string property %x: %w", prop.ID, err)
		}
		page := cp
		if prop.Type == pstlib.PropertyTypeString {
			page = 1200
		}
		value := decodeHTMLBody(data, page)
		if prop.ID == propIDMessageClass {
			if value != "" && value != "IPM.Note" && !strings.HasPrefix(value, "IPM.Note.") && value != "IPM.Post" && !strings.HasPrefix(value, "REPORT.") {
				classErr = ErrNotEmail
			}
			continue
		}
		field := msgp.AppendMapHeader(nil, 1)
		field = msgp.AppendString(field, fmt.Sprintf("%d%d", prop.ID, pstlib.PropertyTypeString))
		field = msgp.AppendString(field, value)
		if _, err := props.UnmarshalMsg(field); err != nil {
			return nil, fmt.Errorf("decode string property %x: %w", prop.ID, err)
		}
	}
	return msg, classErr
}

func readAttachedEmail(att *pstlib.Attachment, maxBytes int64, depth int) (AttachmentEntry, error) {
	// Bound recursion even for cyclic references in corrupt archives.
	if depth >= 32 {
		return AttachmentEntry{}, errors.New("attached messages nested too deeply")
	}
	msg, classErr := embeddedMessage(att)
	if msg == nil {
		return AttachmentEntry{}, classErr
	}
	entry, err := ExtractMessage(msg, "", maxBytes)
	if errors.Is(err, ErrBodyTooLarge) {
		return AttachmentEntry{}, ErrAttachmentsOverLimit
	}
	if err != nil {
		return AttachmentEntry{}, err
	}
	files, readErr := readAttachedContent(msg, entry, maxBytes, depth+1)
	raw, err := BuildRFC5322(entry, files)
	if err == nil && len(files) > 0 && maxBytes > 0 && int64(len(raw)) > maxBytes {
		// MIME encoding can push the files over budget. Keep the message text.
		readErr = errors.Join(readErr, ErrAttachmentsOverLimit)
		raw, err = BuildRFC5322(entry, nil)
	}
	if err != nil {
		return AttachmentEntry{}, err
	}
	if maxBytes > 0 && int64(len(raw)) > maxBytes {
		return AttachmentEntry{}, errors.Join(classErr, readErr, ErrAttachmentsOverLimit)
	}
	return AttachmentEntry{
		Filename: "attached-message.eml",
		MIMEType: "message/rfc822",
		Content:  raw,
		Size:     int32(len(raw)), // #nosec G115 -- PST metadata is int32. The limit uses the full length above.
	}, errors.Join(classErr, readErr)
}

// readAttachedContent reads an attached email's files and reports a body stored
// only as RTF, which msgvault doesn't read.
func readAttachedContent(msg *pstlib.Message, entry *MessageEntry, maxBytes int64, depth int) ([]AttachmentEntry, error) {
	files, err := readAttachments(msg, maxBytes, depth)
	_, rtfErr := msg.PropertyContext.GetPropertyByID(propIDRTFCompressed)
	if rtfErr == nil && entry.BodyText == "" && entry.BodyHTML == "" {
		err = errors.Join(err, errors.New("RTF body not imported"))
	}
	return files, err
}
