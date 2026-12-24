package pst

import (
	"bytes"
	"encoding/binary"
	"fmt"

	pstlib "github.com/mooijtech/go-pst/v6/pkg"
	"github.com/mooijtech/go-pst/v6/pkg/properties"
	"github.com/rotisserie/eris"
	"github.com/tinylib/msgp/msgp"
)

func string8Codepage(cp int32) int32 {
	if htmlOnlyCodepage(cp) || codepageEncodings[cp] == nil {
		return 0
	}
	return cp
}

func readText(reader pstlib.PropertyReader, cp int32) (string, error) {
	if reader.Property.Type != pstlib.PropertyTypeString8 {
		value, err := reader.GetString()
		if err != nil {
			return "", fmt.Errorf("read Unicode string: %w", err)
		}
		return value, nil
	}
	data, err := readPropertyBytes(reader, 0)
	if err != nil {
		return "", err
	}
	return decodeCodepage(data, string8Codepage(cp)), nil
}

// go-pst's generated fields use the Unicode type suffix (31). Populate
// writes String8 under suffix 30, so replay just those fields after decoding.
// HTML has its own code page and size check in readHTMLBody.
func hydrateString8(dst msgp.Decodable, pc *pstlib.PropertyContext, descriptors []pstlib.LocalDescriptor, cp int32) error {
	fields := make(map[string]string)
	for _, p := range pc.Properties {
		if p.Type != pstlib.PropertyTypeString8 || p.ID == propIDHTML {
			continue
		}
		r, err := pstlib.NewPropertyReader(p, pc.HeapOnNode, pc.File, descriptors)
		if eris.Is(err, pstlib.ErrPropertyNoData) {
			continue
		}
		if err != nil {
			return fmt.Errorf("open property %x: %w", p.ID, err)
		}
		value, err := readText(r, cp)
		if err != nil {
			return fmt.Errorf("read property %x: %w", p.ID, err)
		}
		fields[fmt.Sprintf("%d%d", p.ID, pstlib.PropertyTypeString)] = value
	}
	data := msgp.AppendMapStrStr(nil, fields)
	if err := dst.DecodeMsg(msgp.NewReader(bytes.NewReader(data))); err != nil {
		return fmt.Errorf("decode String8 properties: %w", err)
	}
	return nil
}

// MessageIterator walks a folder's contents in table order.
type MessageIterator interface {
	Next() bool
	Value() *pstlib.Message
	Err() error
}

// GetMessageIterator bypasses go-pst's Unicode-only class lookup for ANSI
// files, where it prints a stack trace and treats even appointments as mail.
func (f *File) GetMessageIterator(folder *pstlib.Folder) (MessageIterator, error) {
	if folder.File.FormatType != pstlib.FormatTypeANSI {
		it, err := folder.GetMessageIterator()
		if err != nil {
			return nil, fmt.Errorf("message iterator: %w", err)
		}
		return &it, nil
	}
	table, err := folder.GetMessageTableContext()
	if err != nil {
		return nil, fmt.Errorf("message table: %w", err)
	}
	return &ansiIterator{file: f, table: table}, nil
}

type ansiIterator struct {
	file    *File
	table   pstlib.TableContext
	current *pstlib.Message
	err     error
}

func (it *ansiIterator) Value() *pstlib.Message { return it.current }
func (it *ansiIterator) Err() error             { return it.err }

func (it *ansiIterator) Next() bool {
	if it.err != nil || len(it.table.Properties) == 0 {
		return false
	}
	row := it.table.Properties[0]
	it.table.Properties = it.table.Properties[1:]
	id, err := it.messageID(row)
	if err != nil {
		it.err = err
		return false
	}
	it.current, err = it.file.loadANSIMessage(id)
	if err != nil {
		it.current = &pstlib.Message{Identifier: id, Properties: failedMessage{err}}
	}
	return true
}

// Carry a per-message failure through go-pst's msgp.Decodable field.
type failedMessage struct{ err error }

func (m failedMessage) DecodeMsg(*msgp.Reader) error { return m.err }

func (it *ansiIterator) messageID(row []pstlib.Property) (pstlib.Identifier, error) {
	// GetMessageTableContext requests only PidTagLtpRowId.
	if len(row) != 1 {
		return 0, fmt.Errorf("expected one message identifier, got %d", len(row))
	}
	r, err := it.table.GetPropertyReader(row[0])
	if err != nil {
		return 0, err
	}
	id, err := r.GetInteger32()
	return pstlib.Identifier(id), err
}

// ANSI folders have no code page. Use the first supported one recorded by a message
// in node ID order, leaving zero for heuristic decoding if none is available.
func archiveCodepage(file *pstlib.File) int32 {
	// go-pst's default in-memory store supports Scan beyond BTreeStore.
	nodes, ok := file.NodeBTree.(interface {
		Scan(func(pstlib.BTreeNode) bool)
	})
	if !ok {
		return 0
	}
	var cp int32
	nodes.Scan(func(node pstlib.BTreeNode) bool {
		if node.Identifier.GetType() == pstlib.IdentifierTypeNormalMessage {
			pc, err := messageProperties(file, node)
			if err == nil {
				// PidTagMessageCodepage is an inline integer, so no descriptors are needed.
				candidate := readCodepage(&pstlib.Message{PropertyContext: pc}, propIDMessageCodepage)
				cp = string8Codepage(candidate)
			}
		}
		return cp == 0
	})
	return cp
}

func messageProperties(file *pstlib.File, node pstlib.BTreeNode) (*pstlib.PropertyContext, error) {
	block, err := file.GetBlockBTreeNode(node.DataIdentifier)
	if err != nil {
		return nil, fmt.Errorf("message block: %w", err)
	}
	heap, err := file.GetHeapOnNode(block)
	if err != nil {
		return nil, fmt.Errorf("message heap: %w", err)
	}
	pc, err := file.GetPropertyContext(heap)
	if err != nil {
		return nil, fmt.Errorf("message properties: %w", err)
	}
	return pc, nil
}

func (f *File) ansiMessageCodepage(msg *pstlib.Message) int32 {
	cp := readCodepage(msg, propIDMessageCodepage)
	if cp == 0 && f.ansiCodepage != 0 {
		cp = f.ansiCodepage
		// HTML and attachments read the property again. Prepend the fallback
		// because go-pst returns the first match, even for a stored zero.
		pc := msg.PropertyContext
		pc.Properties = append([]pstlib.Property{{
			ID:   propIDMessageCodepage,
			Type: pstlib.PropertyTypeInteger32,
			Data: binary.LittleEndian.AppendUint32(nil, uint32(cp)),
		}}, pc.Properties...)
	}
	return cp
}

func (f *File) loadANSIMessage(id pstlib.Identifier) (*pstlib.Message, error) {
	if id.GetType() != pstlib.IdentifierTypeNormalMessage {
		return nil, pstlib.ErrMessageIdentifierTypeInvalid
	}
	file := f.pstFile
	node, err := file.GetNodeBTreeNode(id)
	if err != nil {
		return nil, fmt.Errorf("message node: %w", err)
	}
	pc, err := messageProperties(file, node)
	if err != nil {
		return nil, err
	}
	descriptors, err := file.GetLocalDescriptors(node)
	if err != nil {
		return nil, fmt.Errorf("message descriptors: %w", err)
	}
	msg := &pstlib.Message{File: file, Identifier: id, PropertyContext: pc, LocalDescriptors: descriptors}
	cp := f.ansiMessageCodepage(msg)
	if r, err := pc.GetPropertyReader(0x001a, descriptors); err == nil {
		// Like go-pst, assume mail when the class is unreadable.
		class, _ := readText(r, cp)
		// Match the non-mail classes in go-pst's GetMessage.
		switch class {
		case "IPM.Appointment", "IPM.Schedule.Meeting", "IPM.Schedule.Meeting.Request",
			"IPM.OLE.CLASS.{00061055-0000-0000-C000-000000000046}", "IPM.Contact",
			"IPM.AbchPerson", "IPM.Task", "IPM.Activity", "IPM.Post.Rss", "IPM.DistList":
			return msg, nil
		}
	}
	msg.Properties = &properties.Message{}
	if err := withoutString8(*pc).Populate(msg.Properties, descriptors); err != nil {
		return nil, fmt.Errorf("populate message: %w", err)
	}
	if err := hydrateString8(msg.Properties, pc, descriptors, cp); err != nil {
		return nil, err
	}
	return msg, nil
}

// Populate reads String8 values in full but discards them. Leave them to
// hydrateString8 and the size-limited HTML reader on the original context.
func withoutString8(pc pstlib.PropertyContext) *pstlib.PropertyContext {
	props := make([]pstlib.Property, 0, len(pc.Properties))
	for _, p := range pc.Properties {
		if p.Type != pstlib.PropertyTypeString8 {
			props = append(props, p)
		}
	}
	pc.Properties = props
	return &pc
}
