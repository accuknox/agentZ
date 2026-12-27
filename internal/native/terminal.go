package native

import (
	"encoding/binary"
	"io"
)

// TerminalInput follows client WebSocket framing (RFC 6455 section 5.2) across reads.
type TerminalInput struct {
	io.Reader
	Wake    func() error
	header  []byte
	payload uint64
}

// Read wakes the Agent once per client data frame header it reads.
func (c *TerminalInput) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	for b := p[:n]; len(b) > 0; {
		if c.payload > 0 {
			skipped := min(c.payload, uint64(len(b)))
			c.payload -= skipped
			b = b[skipped:]
			continue
		}
		c.header = append(c.header, b[0])
		b = b[1:]
		size, payload := frameHeader(c.header)
		if len(c.header) < size {
			continue
		}
		// Opcodes 0x8 and above are control frames.
		if c.header[0]&0x08 == 0 {
			if wakeErr := c.Wake(); wakeErr != nil {
				return 0, wakeErr
			}
		}
		c.header, c.payload = c.header[:0], payload
	}
	return n, err
}

// frameHeader returns the size of the frame header that starts h and, once h
// holds all of it, the frame's payload length.
func frameHeader(h []byte) (int, uint64) {
	if len(h) < 2 {
		return 2, 0
	}
	length := h[1] & 0x7f
	size := 2
	switch length {
	case 126:
		size += 2
	case 127:
		size += 8
	}
	if h[1]&0x80 != 0 {
		size += 4
	}
	if len(h) < size {
		return size, 0
	}
	switch length {
	case 126:
		return size, uint64(binary.BigEndian.Uint16(h[2:]))
	case 127:
		return size, binary.BigEndian.Uint64(h[2:])
	}
	return size, uint64(length)
}
