package pst

import (
	"bytes"
	"fmt"

	pstlib "github.com/mooijtech/go-pst/v6/pkg"
	"github.com/mooijtech/go-pst/v6/pkg/properties"
	"github.com/rotisserie/eris"
	"github.com/tinylib/msgp/msgp"
)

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
	return decodeHTMLBody(data, cp), nil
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
	if len(fields) == 0 {
		return nil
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
func GetMessageIterator(folder *pstlib.Folder) (MessageIterator, error) {
	if folder.File.FormatType != pstlib.FormatTypeANSI {
		it, err := folder.GetMessageIterator()
		if err != nil {
			return nil, fmt.Errorf("message iterator: %w", err)
		}
		return &it, nil
	}
	if folder.MessageCount == 0 || folder.Identifier.GetType() == pstlib.IdentifierTypeSearchFolder {
		return nil, pstlib.ErrMessagesNotFound
	}
	table, err := folder.GetMessageTableContext()
	if err != nil {
		return nil, fmt.Errorf("message table: %w", err)
	}
	return &ansiIterator{file: folder.File, table: table}, nil
}

type ansiIterator struct {
	file    *pstlib.File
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
	// GetMessageTableContext requests only PidTagLtpRowId.
	if len(row) != 1 {
		it.err = fmt.Errorf("expected one message identifier, got %d", len(row))
		return false
	}
	r, err := it.table.GetPropertyReader(row[0])
	if err != nil {
		it.err = err
		return false
	}
	id, err := r.GetInteger32()
	if err != nil {
		it.err = err
		return false
	}
	it.current, it.err = loadANSIMessage(it.file, pstlib.Identifier(id))
	return it.err == nil
}

func loadANSIMessage(file *pstlib.File, id pstlib.Identifier) (*pstlib.Message, error) {
	if id.GetType() != pstlib.IdentifierTypeNormalMessage {
		return nil, pstlib.ErrMessageIdentifierTypeInvalid
	}
	node, err := file.GetNodeBTreeNode(id)
	if err != nil {
		return nil, fmt.Errorf("message node: %w", err)
	}
	block, err := file.GetBlockBTreeNode(node.DataIdentifier)
	if err != nil {
		return nil, fmt.Errorf("message block: %w", err)
	}
	heap, err := file.GetHeapOnNode(block)
	if err != nil {
		return nil, fmt.Errorf("message heap: %w", err)
	}
	descriptors, err := file.GetLocalDescriptors(node)
	if err != nil {
		return nil, fmt.Errorf("message descriptors: %w", err)
	}
	pc, err := file.GetPropertyContext(heap)
	if err != nil {
		return nil, fmt.Errorf("message properties: %w", err)
	}
	msg := &pstlib.Message{File: file, Identifier: id, PropertyContext: pc, LocalDescriptors: descriptors}
	cp := readCodepage(msg, propIDMessageCodepage)
	r, err := pc.GetPropertyReader(0x001a, descriptors)
	if err == nil {
		class, err := readText(r, cp)
		if err != nil {
			return nil, fmt.Errorf("read message class: %w", err)
		}
		// Match the non-mail classes in go-pst's GetMessage.
		switch class {
		case "IPM.Appointment", "IPM.Schedule.Meeting", "IPM.Schedule.Meeting.Request",
			"IPM.OLE.CLASS.{00061055-0000-0000-C000-000000000046}", "IPM.Contact",
			"IPM.AbchPerson", "IPM.Task", "IPM.Activity", "IPM.Post.Rss", "IPM.DistList":
			return msg, nil
		}
	} else if !eris.Is(err, pstlib.ErrPropertyNotFound) && !eris.Is(err, pstlib.ErrPropertyNoData) {
		return nil, fmt.Errorf("open message class: %w", err)
	}
	msg.Properties = &properties.Message{}
	if err := pc.Populate(msg.Properties, descriptors); err != nil {
		return nil, fmt.Errorf("populate message: %w", err)
	}
	if err := hydrateString8(msg.Properties, pc, descriptors, cp); err != nil {
		return nil, err
	}
	return msg, nil
}
