package provider

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
)

const (
	bedrockPreludeSize = 12
	bedrockCRCSize     = 4
	// Leave room beyond the AWS payload limit while bounding allocations
	// from an upstream frame's length fields.
	maxBedrockEventSize = 32 << 20
)

// readBedrockEvent decodes one AWS Event Stream frame. Both CRCs use IEEE
// CRC-32, and the total length covers the prelude, headers, payload and CRC.
func readBedrockEvent(r io.Reader) (map[string]string, []byte, error) {
	var prelude [bedrockPreludeSize]byte
	if _, err := io.ReadFull(r, prelude[:]); err != nil {
		return nil, nil, err
	}
	if crc32.ChecksumIEEE(prelude[:8]) != binary.BigEndian.Uint32(prelude[8:]) {
		return nil, nil, fmt.Errorf("invalid event prelude checksum")
	}
	total := binary.BigEndian.Uint32(prelude[:4])
	headerSize := binary.BigEndian.Uint32(prelude[4:8])
	if total < bedrockPreludeSize+bedrockCRCSize || total > maxBedrockEventSize ||
		headerSize > total-bedrockPreludeSize-bedrockCRCSize {
		return nil, nil, fmt.Errorf("invalid event lengths: total %d, headers %d", total, headerSize)
	}
	rest := make([]byte, int(total)-bedrockPreludeSize)
	if _, err := io.ReadFull(r, rest); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, nil, err
	}
	storedCRC := binary.BigEndian.Uint32(rest[len(rest)-bedrockCRCSize:])
	message := rest[:len(rest)-bedrockCRCSize]
	if crc32.Update(crc32.ChecksumIEEE(prelude[:]), crc32.IEEETable, message) != storedCRC {
		return nil, nil, fmt.Errorf("invalid event message checksum")
	}
	headers, err := bedrockEventHeaders(message[:headerSize])
	return headers, message[headerSize:], err
}

// Bedrock's protocol headers are strings. Skip other valid AWS header
// types, which may carry extra metadata such as timestamps.
func bedrockEventHeaders(data []byte) (map[string]string, error) {
	headers := make(map[string]string)
	for len(data) > 0 {
		nameSize := int(data[0])
		if nameSize == 0 || len(data) < nameSize+2 {
			return nil, fmt.Errorf("invalid event header name")
		}
		kind := data[nameSize+1]
		name := data[1 : nameSize+1]
		data = data[nameSize+2:]
		var valueSize int
		switch kind {
		case 0, 1: // Boolean, encoded entirely in the type byte.
		case 2:
			valueSize = 1
		case 3:
			valueSize = 2
		case 4:
			valueSize = 4
		case 5, 8: // Int64 or timestamp.
			valueSize = 8
		case 6, 7: // Byte array or string.
			if len(data) < 2 {
				return nil, fmt.Errorf("missing event header value length")
			}
			valueSize = int(binary.BigEndian.Uint16(data[:2]))
			data = data[2:]
		case 9:
			valueSize = 16
		default:
			return nil, fmt.Errorf("invalid event header type %d", kind)
		}
		if len(data) < valueSize {
			return nil, fmt.Errorf("truncated event header value")
		}
		switch key := string(name); key {
		case ":message-type", ":event-type", ":exception-type", ":error-code", ":error-message":
			if _, exists := headers[key]; kind != 7 || exists {
				return nil, fmt.Errorf("invalid event header %q", key)
			}
			headers[key] = string(data[:valueSize])
		}
		data = data[valueSize:]
	}
	return headers, nil
}
