package bot

import (
	"encoding/binary"
	"errors"
	"io"
)

// OggOpusWriter muxes raw Opus packets into a minimal Ogg Opus stream, so a
// decrypted remote track can be saved and played back with any Ogg Opus
// decoder. It writes one packet per page and terminates the stream with an
// empty EOS page.
type OggOpusWriter struct {
	w        io.Writer
	serial   uint32
	seq      uint32
	granule  uint64
	channels int
	closed   bool
}

var (
	// ErrOggClosed reports a write after Close.
	ErrOggClosed = errors.New("bot: ogg writer closed")
)

// NewOggOpusWriter writes the OpusHead (BOS) and OpusTags pages and returns a
// writer ready for audio packets. channels is 1 or 2.
func NewOggOpusWriter(w io.Writer, channels int) (*OggOpusWriter, error) {
	if channels != 1 && channels != 2 {
		channels = 1
	}
	o := &OggOpusWriter{w: w, serial: 0x636f7264, channels: channels}
	if err := o.writePage(0x02, 0, [][]byte{opusHead(channels)}); err != nil {
		return nil, err
	}
	if err := o.writePage(0x00, 0, [][]byte{opusTags()}); err != nil {
		return nil, err
	}
	return o, nil
}

// WritePacket appends one Opus packet; samples is its duration in 48 kHz
// samples (20 ms = 960).
func (o *OggOpusWriter) WritePacket(packet []byte, samples uint32) error {
	if o.closed {
		return ErrOggClosed
	}
	o.granule += uint64(samples)
	return o.writePage(0x00, o.granule, [][]byte{packet})
}

// Close writes the end-of-stream page. It is idempotent.
func (o *OggOpusWriter) Close() error {
	if o.closed {
		return nil
	}
	o.closed = true
	return o.writePage(0x04, o.granule, nil)
}

func opusHead(channels int) []byte {
	head := make([]byte, 19)
	copy(head, "OpusHead")
	head[8] = 1 // version
	head[9] = byte(channels)
	binary.LittleEndian.PutUint16(head[10:], 0)     // pre-skip
	binary.LittleEndian.PutUint32(head[12:], 48000) // input sample rate
	binary.LittleEndian.PutUint16(head[16:], 0)     // output gain
	head[18] = 0                                    // channel mapping family
	return head
}

func opusTags() []byte {
	vendor := []byte("concord-av-bot")
	out := make([]byte, 0, 8+4+len(vendor)+4)
	out = append(out, "OpusTags"...)
	var n [4]byte
	binary.LittleEndian.PutUint32(n[:], uint32(len(vendor)))
	out = append(out, n[:]...)
	out = append(out, vendor...)
	binary.LittleEndian.PutUint32(n[:], 0) // user comment count
	out = append(out, n[:]...)
	return out
}

// writePage emits one Ogg page. Each packet is laced independently (its own
// 255-byte segments plus a terminating short segment), which is valid because
// Opus packets are far below the page size limit.
func (o *OggOpusWriter) writePage(headerType byte, granule uint64, packets [][]byte) error {
	var segments []byte
	var payload []byte
	for _, p := range packets {
		for len(p) >= 255 {
			segments = append(segments, 255)
			payload = append(payload, p[:255]...)
			p = p[255:]
		}
		segments = append(segments, byte(len(p)))
		payload = append(payload, p...)
	}
	header := make([]byte, 27+len(segments))
	copy(header, "OggS")
	header[4] = 0
	header[5] = headerType
	binary.LittleEndian.PutUint64(header[6:], granule)
	binary.LittleEndian.PutUint32(header[14:], o.serial)
	binary.LittleEndian.PutUint32(header[18:], o.seq)
	// CRC at 22 is filled below.
	header[26] = byte(len(segments))
	copy(header[27:], segments)

	page := append(header, payload...)
	binary.LittleEndian.PutUint32(page[22:], oggCRC(page))
	o.seq++
	_, err := o.w.Write(page)
	return err
}

var oggCRCTable [256]uint32

func init() {
	for i := 0; i < 256; i++ {
		r := uint32(i) << 24
		for j := 0; j < 8; j++ {
			if r&0x80000000 != 0 {
				r = (r << 1) ^ 0x04c11db7
			} else {
				r <<= 1
			}
		}
		oggCRCTable[i] = r
	}
}

func oggCRC(data []byte) uint32 {
	var crc uint32
	for _, b := range data {
		crc = (crc << 8) ^ oggCRCTable[byte(crc>>24)^b]
	}
	return crc
}
