package pst

import (
	"encoding/binary"
	"errors"
	"fmt"

	pstlib "github.com/mooijtech/go-pst/v6/pkg"
	"github.com/mooijtech/go-pst/v6/pkg/properties"
	"github.com/tinylib/msgp/msgp"
)

const propIDAttachData = 0x3701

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

	// Populate keys strings by property ID and type. The generated message
	// decoder recognizes only Unicode keys, so replay String8 values as Unicode.
	cp := readCodepage(msg, propIDMessageCodepage)
	for _, prop := range msg.PropertyContext.Properties {
		if prop.Type != pstlib.PropertyTypeString8 || prop.HNID == 0 {
			continue
		}
		reader, err := msg.PropertyContext.GetPropertyReader(prop.ID, msg.LocalDescriptors)
		if err != nil {
			return nil, fmt.Errorf("open String8 property %x: %w", prop.ID, err)
		}
		data, err := readPropertyBytes(reader, 0)
		if err != nil {
			return nil, fmt.Errorf("read String8 property %x: %w", prop.ID, err)
		}
		value := decodeHTMLBody(data, cp)
		if prop.ID == 0x001a { // PidTagMessageClass
			// GetMessage defaults to email for String8. Match its non-mail classes.
			switch value {
			case "IPM.Appointment", "IPM.Schedule.Meeting", "IPM.Schedule.Meeting.Request",
				"IPM.OLE.CLASS.{00061055-0000-0000-C000-000000000046}", "IPM.Contact", "IPM.AbchPerson",
				"IPM.Task", "IPM.Activity", "IPM.Post.Rss", "IPM.DistList":
				return nil, ErrNotEmail
			}
			continue
		}
		field := msgp.AppendMapHeader(nil, 1)
		field = msgp.AppendString(field, fmt.Sprintf("%d%d", prop.ID, pstlib.PropertyTypeString))
		field = msgp.AppendString(field, value)
		if _, err := props.UnmarshalMsg(field); err != nil {
			return nil, fmt.Errorf("decode String8 property %x: %w", prop.ID, err)
		}
	}
	return msg, nil
}

func readAttachedEmail(att *pstlib.Attachment, maxBytes int64, depth int) (AttachmentEntry, error) {
	// Bound recursion even for cyclic references in corrupt archives.
	if depth >= 32 {
		return AttachmentEntry{}, errors.New("attached messages nested too deeply")
	}
	msg, err := embeddedMessage(att)
	if err != nil {
		return AttachmentEntry{}, err
	}
	entry, err := ExtractMessage(msg, "", maxBytes)
	if errors.Is(err, ErrBodyTooLarge) {
		return AttachmentEntry{}, ErrAttachmentsOverLimit
	}
	if err != nil {
		return AttachmentEntry{}, err
	}
	files, readErr := readAttachments(msg, maxBytes, depth+1)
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
		return AttachmentEntry{}, errors.Join(readErr, ErrAttachmentsOverLimit)
	}
	return AttachmentEntry{
		Filename: "attached-message.eml",
		MIMEType: "message/rfc822",
		Content:  raw,
		Size:     int32(len(raw)), // #nosec G115 -- PST metadata is int32. The limit uses the full length above.
	}, readErr
}
