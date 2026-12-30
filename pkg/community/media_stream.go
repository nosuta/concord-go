package community

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"hash"
	"io"
)

// Streaming media decryption (CORD-02 §6, same cipher as DecryptMedia). The
// Web worker's wasm heap never shrinks, so a 32 MiB encrypted attachment
// must never sit in it whole: the caller feeds ciphertext chunks in and
// forwards each plaintext chunk to its sink (a browser Blob part on Web),
// keeping only a fixed-size buffer live. The GCM tag and the pointer hash
// are verified in Finish; plaintext written before a failed Finish must be
// discarded by the caller.

const mediaStreamBuf = 64 << 10

// MediaStreamDecryptor decrypts one media blob chunk by chunk. It accepts
// any nonce length DecryptMedia does (12-byte standard, 16-byte Vector).
type MediaStreamDecryptor struct {
	expected string
	w        io.Writer

	block   cipher.Block
	h       [16]byte // GHASH subkey H = E_K(0)
	j0      [16]byte
	counter [16]byte
	ks      [16]byte
	ksOff   int

	ghashY   [16]byte
	ghashBuf []byte // partial (<16 byte) ciphertext block awaiting GHASH
	tail     []byte // last up-to-16 input bytes, held back as the tag

	cipherLen  uint64
	plainBuf   []byte
	plainHash  hash.Hash
	cipherHash hash.Hash

	err      error
	finished bool
}

// NewMediaStreamDecryptor starts a streaming decryption writing plaintext
// to w. key/nonce/hash follow DecryptMedia's encodings; an empty hash
// accepts any plaintext (tag still verified), and a hash of either the
// plaintext or the ciphertext verifies, exactly as in DecryptMedia.
func NewMediaStreamDecryptor(w io.Writer, key, nonce, hash string) (*MediaStreamDecryptor, error) {
	if w == nil {
		return nil, errors.New("community: nil media decrypt writer")
	}
	rawKey, err := decodeMediaBytes(key)
	if err != nil || len(rawKey) != 32 {
		return nil, ErrMediaDecrypt
	}
	rawNonce, err := decodeMediaBytes(nonce)
	if err != nil || len(rawNonce) == 0 {
		return nil, ErrMediaDecrypt
	}
	block, err := aes.NewCipher(rawKey)
	if err != nil {
		return nil, ErrMediaDecrypt
	}
	// Validate the nonce length the same way DecryptMedia's GCM does.
	if _, err := cipher.NewGCMWithNonceSize(block, len(rawNonce)); err != nil {
		return nil, ErrMediaDecrypt
	}
	d := &MediaStreamDecryptor{
		expected:   hash,
		w:          w,
		block:      block,
		ksOff:      16,
		plainHash:  sha256.New(),
		cipherHash: sha256.New(),
	}
	block.Encrypt(d.h[:], make([]byte, 16))
	if len(rawNonce) == 12 {
		copy(d.j0[:], rawNonce)
		d.j0[15] = 1
	} else {
		// J0 = GHASH_H(nonce || pad || 0 || bits(len nonce)): the nonce is
		// the "ciphertext" of this GHASH, with empty AAD, so its bit length
		// goes in the second half of the length block.
		var y [16]byte
		d.ghashBlocks(&y, rawNonce)
		var lengths [16]byte
		binary.BigEndian.PutUint64(lengths[8:16], uint64(len(rawNonce))*8)
		d.ghashUpdate(&y, lengths[:])
		d.j0 = y
	}
	d.counter = d.j0
	gcmInc32(d.counter[:])
	return d, nil
}

// Write feeds the next ciphertext chunk (the blob's ciphertext||tag layout).
// All but the last 16 bytes seen so far are decrypted and written out; the
// retained tail is verified as the GCM tag by Finish.
func (d *MediaStreamDecryptor) Write(p []byte) (int, error) {
	if d.finished {
		return 0, ErrMediaDecrypt
	}
	if d.err != nil {
		return 0, d.err
	}
	processable := len(d.tail) + len(p) - 16
	if processable <= 0 {
		d.tail = append(d.tail, p...)
		return len(p), nil
	}
	// Consume from the retained tail first, then from p; the last 16 bytes
	// overall stay retained as the tag candidate.
	fromTail := min(processable, len(d.tail))
	if fromTail > 0 {
		if err := d.process(d.tail[:fromTail]); err != nil {
			d.err = err
			return 0, err
		}
	}
	rest := processable - fromTail
	if rest > 0 {
		if err := d.process(p[:rest]); err != nil {
			d.err = err
			return 0, err
		}
	}
	retained := append(d.tail[:0], d.tail[fromTail:]...)
	d.tail = append(retained, p[rest:]...)
	return len(p), nil
}

// process decrypts one ciphertext segment: it feeds GHASH and both hashes
// and writes the plaintext out.
func (d *MediaStreamDecryptor) process(seg []byte) error {
	if len(seg) == 0 {
		return nil
	}
	_, _ = d.cipherHash.Write(seg)
	d.cipherLen += uint64(len(seg))
	d.ghashCiphertext(seg)

	if cap(d.plainBuf) < len(seg) {
		d.plainBuf = make([]byte, len(seg))
	}
	plain := d.plainBuf[:len(seg)]
	for i, b := range seg {
		if d.ksOff == 16 {
			d.block.Encrypt(d.ks[:], d.counter[:])
			gcmInc32(d.counter[:])
			d.ksOff = 0
		}
		plain[i] = b ^ d.ks[d.ksOff]
		d.ksOff++
	}
	_, _ = d.plainHash.Write(plain)
	for len(plain) > 0 {
		n, err := d.w.Write(plain)
		if n > 0 {
			plain = plain[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

// Finish verifies the GCM tag over everything written and the pointer hash
// against the plaintext and ciphertext digests. It must be called exactly
// once, after the last Write.
func (d *MediaStreamDecryptor) Finish() error {
	if d.finished {
		return d.err
	}
	d.finished = true
	fail := func() error {
		d.err = ErrMediaDecrypt
		return d.err
	}
	if len(d.tail) != 16 {
		return fail()
	}
	if len(d.ghashBuf) > 0 {
		var block [16]byte
		copy(block[:], d.ghashBuf)
		d.ghashUpdate(&d.ghashY, block[:])
		d.ghashBuf = d.ghashBuf[:0]
	}
	// Length block: [bits(len AAD) || bits(len ciphertext)]; AAD is empty.
	var lengths [16]byte
	binary.BigEndian.PutUint64(lengths[8:16], d.cipherLen*8)
	d.ghashUpdate(&d.ghashY, lengths[:])

	var ej0 [16]byte
	d.block.Encrypt(ej0[:], d.j0[:])
	var tag [16]byte
	for i := range tag {
		tag[i] = d.ghashY[i] ^ ej0[i]
	}
	if subtle.ConstantTimeCompare(tag[:], d.tail) != 1 {
		return fail()
	}
	// A ciphertext hash covers the stored blob whole, tag included.
	_, _ = d.cipherHash.Write(d.tail)
	var plainSum, cipherSum [32]byte
	copy(plainSum[:], d.plainHash.Sum(nil))
	copy(cipherSum[:], d.cipherHash.Sum(nil))
	if !MediaDigestMatches(d.expected, plainSum) && !MediaDigestMatches(d.expected, cipherSum) {
		return fail()
	}
	return nil
}

// ghashCiphertext folds ciphertext into the message GHASH, buffering any
// partial final block.
func (d *MediaStreamDecryptor) ghashCiphertext(seg []byte) {
	if len(d.ghashBuf) > 0 {
		need := 16 - len(d.ghashBuf)
		if len(seg) < need {
			d.ghashBuf = append(d.ghashBuf, seg...)
			return
		}
		d.ghashBuf = append(d.ghashBuf, seg[:need]...)
		d.ghashUpdate(&d.ghashY, d.ghashBuf)
		d.ghashBuf = d.ghashBuf[:0]
		seg = seg[need:]
	}
	whole := len(seg) / 16 * 16
	if whole > 0 {
		d.ghashBlocks(&d.ghashY, seg[:whole])
	}
	d.ghashBuf = append(d.ghashBuf, seg[whole:]...)
}

// ghashBlocks folds whole 16-byte blocks into y.
func (d *MediaStreamDecryptor) ghashBlocks(y *[16]byte, blocks []byte) {
	for len(blocks) >= 16 {
		d.ghashUpdate(y, blocks[:16])
		blocks = blocks[16:]
	}
}

// ghashUpdate is one GHASH step: Y = (Y XOR block) * H in GF(2^128).
func (d *MediaStreamDecryptor) ghashUpdate(y *[16]byte, block []byte) {
	for i := 0; i < 16; i++ {
		y[i] ^= block[i]
	}
	*y = ghashMul(d.h, *y)
}

// ghashMul multiplies two GF(2^128) elements under the GCM polynomial
// x^128 + x^7 + x^2 + x + 1, bits processed most-significant first.
func ghashMul(h, x [16]byte) [16]byte {
	var z, v [16]byte
	v = h
	for i := 0; i < 16; i++ {
		for j := 7; j >= 0; j-- {
			if x[i]>>uint(j)&1 == 1 {
				for k := range z {
					z[k] ^= v[k]
				}
			}
			lsb := v[15] & 1
			for k := 15; k >= 1; k-- {
				v[k] = v[k]>>1 | v[k-1]<<7
			}
			v[0] >>= 1
			if lsb == 1 {
				v[0] ^= 0xe1
			}
		}
	}
	return z
}

// gcmInc32 increments the last 32 bits of a counter block, as GCM prescribes.
func gcmInc32(counter []byte) {
	v := binary.BigEndian.Uint32(counter[12:16]) + 1
	binary.BigEndian.PutUint32(counter[12:16], v)
}

// DecryptMediaStream is DecryptMedia over streams: it reads the
// ciphertext||tag blob from r, writes plaintext to w in fixed-size chunks,
// and verifies tag and hash exactly as DecryptMedia. Plaintext written
// before an error must be discarded by the caller.
func DecryptMediaStream(r io.Reader, w io.Writer, key, nonce, hash string) error {
	d, err := NewMediaStreamDecryptor(w, key, nonce, hash)
	if err != nil {
		return err
	}
	buf := make([]byte, mediaStreamBuf)
	for {
		n, readErr := r.Read(buf)
		if n > 0 {
			if _, err := d.Write(buf[:n]); err != nil {
				return err
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	return d.Finish()
}
