package main

import (
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/nosuta/concord-go/av/bot"
)

// oggRecorder saves each remote participant's decrypted Opus track to
// "<base>.<identity>.ogg".
type oggRecorder struct {
	base   string
	errw   io.Writer
	mu     sync.Mutex
	files  map[string]*oggFile
	closed bool
}

type oggFile struct {
	f *os.File
	w *bot.OggOpusWriter
}

func newOggRecorder(base string, errw io.Writer) *oggRecorder {
	return &oggRecorder{base: base, errw: errw, files: map[string]*oggFile{}}
}

func (r *oggRecorder) write(identity string, packet []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	rf := r.files[identity]
	if rf == nil {
		path := fmt.Sprintf("%s.%s.ogg", r.base, identity)
		f, err := os.Create(path)
		if err != nil {
			fmt.Fprintf(r.errw, "record: %v\n", err)
			return
		}
		channels := 1
		if len(packet) > 0 && packet[0]&0x04 != 0 {
			channels = 2
		}
		w, err := bot.NewOggOpusWriter(f, channels)
		if err != nil {
			_ = f.Close()
			fmt.Fprintf(r.errw, "record: %v\n", err)
			return
		}
		rf = &oggFile{f: f, w: w}
		r.files[identity] = rf
		fmt.Fprintf(r.errw, "recording %s -> %s\n", identity, path)
	}
	if err := rf.w.WritePacket(packet, 960); err != nil {
		fmt.Fprintf(r.errw, "record: %v\n", err)
	}
}

func (r *oggRecorder) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	for _, rf := range r.files {
		_ = rf.w.Close()
		_ = rf.f.Close()
	}
}
