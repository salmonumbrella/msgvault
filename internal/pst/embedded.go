package pst

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"

	pstlib "github.com/mooijtech/go-pst/v6/pkg"
	"github.com/mooijtech/go-pst/v6/pkg/properties"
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
	file := pc.File
	heap, err := file.GetHeapOnNodeFromLocalDescriptor(node)
	if err != nil {
		return nil, fmt.Errorf("open attached message: %w", err)
	}
	local, err := file.GetLocalDescriptorsFromIdentifier(node.LocalDescriptorsIdentifier)
	if err != nil {
		return nil, fmt.Errorf("open attached message subnodes: %w", err)
	}
	props, err := file.GetPropertyContext(heap)
	if err != nil {
		return nil, fmt.Errorf("open attached message properties: %w", err)
	}
	class, err := props.GetPropertyReader(0x001a, local) // PidTagMessageClass
	if err != nil {
		return nil, fmt.Errorf("open attached message class: %w", err)
	}
	var name string
	if class.Property.Type == pstlib.PropertyTypeString8 {
		name, err = class.GetString8(65001)
	} else {
		name, err = class.GetString()
	}
	if err != nil {
		return nil, fmt.Errorf("read attached message class: %w", err)
	}
	if name != "IPM.Note" && !strings.HasPrefix(name, "IPM.Note.") {
		return nil, ErrNotEmail
	}
	msg := &pstlib.Message{File: file, Identifier: id, PropertyContext: props, LocalDescriptors: local, Properties: &properties.Message{}}
	if err := props.Populate(msg.Properties, local); err != nil {
		return nil, fmt.Errorf("read attached message properties: %w", err)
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
	if err != nil {
		return AttachmentEntry{}, err
	}
	if maxBytes > 0 && int64(len(raw)) > maxBytes {
		return AttachmentEntry{}, ErrAttachmentsOverLimit
	}
	return AttachmentEntry{
		Filename: "attached-message.eml",
		MIMEType: "message/rfc822",
		Content:  raw,
		Size:     int32(len(raw)), // #nosec G115 -- PST metadata is int32. The limit uses the full length above.
	}, readErr
}
