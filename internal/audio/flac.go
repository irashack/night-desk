package audio

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"io"
)

// FLAC encoding: Night Desk's image has no ffmpeg and the common MP3 and AAC
// encoders are LGPL or patent-encumbered C libraries, so the audio edition is
// FLAC, which Safari (iOS 11 and later), AVPlayer, Chrome and Firefox play.
// This is a small encoder for 16-bit mono: fixed linear predictors (orders 0
// to 4, the best per block), partitioned Rice residuals and constant blocks
// for silence. Speech compresses to roughly half of WAV.

const flacBlock = 4096

// EncodeFLAC writes samples as a 16-bit mono FLAC stream.
func EncodeFLAC(w io.Writer, samples []int16, rate int) error {
	var out bytes.Buffer
	out.WriteString("fLaC")
	// STREAMINFO, the only (so last) metadata block.
	si := make([]byte, 34)
	binary.BigEndian.PutUint16(si[0:], flacBlock)
	binary.BigEndian.PutUint16(si[2:], flacBlock)
	if len(samples) < flacBlock {
		binary.BigEndian.PutUint16(si[0:], uint16(max(16, len(samples))))
		binary.BigEndian.PutUint16(si[2:], uint16(max(16, len(samples))))
	}
	// Frame sizes left 0 (unknown). Then 20 bits rate, 3 bits channels-1,
	// 5 bits bits-per-sample-1, 36 bits total samples.
	total := uint64(len(samples))
	packed := uint64(rate)<<44 | uint64(0)<<41 | uint64(15)<<36 | total&(1<<36-1)
	binary.BigEndian.PutUint64(si[10:], packed)
	pcm := make([]byte, 2*len(samples))
	for i, s := range samples {
		binary.LittleEndian.PutUint16(pcm[2*i:], uint16(s))
	}
	sum := md5.Sum(pcm)
	copy(si[18:], sum[:])
	out.Write([]byte{0x80, 0, 0, 34})
	out.Write(si)
	for n, start := uint64(0), 0; start < len(samples); n, start = n+1, start+flacBlock {
		end := min(start+flacBlock, len(samples))
		writeFrame(&out, samples[start:end], rate, n)
	}
	_, err := w.Write(out.Bytes())
	return err
}

func writeFrame(out *bytes.Buffer, block []int16, rate int, number uint64) {
	var bw bitWriter
	bw.write(0x3FFE, 14)       // sync
	bw.write(0, 1)             // reserved
	bw.write(0, 1)             // fixed block size
	sizeCode := uint64(0b1100) // 4096
	if len(block) != flacBlock {
		sizeCode = 0b0111 // 16-bit (size-1) follows
	}
	bw.write(sizeCode, 4)
	rateCode := map[int]uint64{8000: 0b0100, 16000: 0b0101, 22050: 0b0110, 24000: 0b0111, 32000: 0b1000, 44100: 0b1001, 48000: 0b1010, 96000: 0b1011}[rate]
	bw.write(rateCode, 4) // 0: from STREAMINFO
	bw.write(0, 4)        // mono
	bw.write(0b100, 3)    // 16 bits per sample
	bw.write(0, 1)
	for _, b := range utf8Number(number) {
		bw.write(uint64(b), 8)
	}
	if sizeCode == 0b0111 {
		bw.write(uint64(len(block)-1), 16)
	}
	bw.write(uint64(crc8(bw.bytes())), 8)
	writeSubframe(&bw, block)
	bw.align()
	frame := bw.bytes()
	crc := crc16(frame)
	out.Write(frame)
	out.Write([]byte{byte(crc >> 8), byte(crc)})
}

func writeSubframe(bw *bitWriter, block []int16) {
	constant := true
	for _, s := range block[1:] {
		if s != block[0] {
			constant = false
			break
		}
	}
	if constant {
		bw.write(0, 1)
		bw.write(0, 6)
		bw.write(0, 1)
		bw.writeSigned(int64(block[0]), 16)
		return
	}
	bestOrder, bestBits := -1, 0
	var bestRes []int32
	var bestParams []int
	var bestPart int
	for order := 0; order <= 4 && order < len(block); order++ {
		res := residuals(block, order)
		part, params, bits := riceCost(res, len(block), order)
		bits += 16 * order
		if bestOrder < 0 || bits < bestBits {
			bestOrder, bestBits, bestRes, bestParams, bestPart = order, bits, res, params, part
		}
	}
	if bestBits >= 16*len(block) {
		bw.write(0, 1)
		bw.write(1, 6) // verbatim
		bw.write(0, 1)
		for _, s := range block {
			bw.writeSigned(int64(s), 16)
		}
		return
	}
	bw.write(0, 1)
	bw.write(uint64(0b001000|bestOrder), 6)
	bw.write(0, 1)
	for _, s := range block[:bestOrder] {
		bw.writeSigned(int64(s), 16)
	}
	method := 0
	for _, p := range bestParams {
		if p > 14 {
			method = 1
		}
	}
	bw.write(uint64(method), 2)
	bw.write(uint64(bestPart), 4)
	parts := 1 << bestPart
	per := len(block) >> bestPart
	pos := 0
	for i := 0; i < parts; i++ {
		n := per
		if i == 0 {
			n -= bestOrder
		}
		k := bestParams[i]
		if method == 0 {
			bw.write(uint64(k), 4)
		} else {
			bw.write(uint64(k), 5)
		}
		for _, r := range bestRes[pos : pos+n] {
			u := zigzag(r)
			q := u >> uint(k)
			for ; q >= 32; q -= 32 {
				bw.write(0, 32)
			}
			bw.write(1, int(q)+1) // q zeros then a one
			if k > 0 {
				bw.write(uint64(u)&(1<<uint(k)-1), k)
			}
		}
		pos += n
	}
}

// residuals are the prediction errors of FLAC's fixed predictor of order.
func residuals(b []int16, order int) []int32 {
	out := make([]int32, 0, len(b)-order)
	for i := order; i < len(b); i++ {
		x := func(k int) int32 { return int32(b[i-k]) }
		var p int32
		switch order {
		case 1:
			p = x(1)
		case 2:
			p = 2*x(1) - x(2)
		case 3:
			p = 3*x(1) - 3*x(2) + x(3)
		case 4:
			p = 4*x(1) - 6*x(2) + 4*x(3) - x(4)
		}
		out = append(out, x(0)-p)
	}
	return out
}

func zigzag(r int32) uint32 { return uint32(r<<1) ^ uint32(r>>31) }

// riceCost picks the partition order and per-partition Rice parameters that
// code res in the fewest bits.
func riceCost(res []int32, blockSize, order int) (part int, params []int, bits int) {
	bits = -1
	for p := 0; p <= 6; p++ {
		if blockSize%(1<<p) != 0 || blockSize>>p <= order {
			break
		}
		per := blockSize >> p
		total := 6 // method + partition order
		var ks []int
		pos := 0
		for i := 0; i < 1<<p; i++ {
			n := per
			if i == 0 {
				n -= order
			}
			k, b := bestRice(res[pos : pos+n])
			ks = append(ks, k)
			total += b
			pos += n
		}
		if bits < 0 || total < bits {
			part, params, bits = p, ks, total
		}
	}
	return part, params, bits
}

func bestRice(res []int32) (int, int) {
	var sum uint64
	for _, r := range res {
		sum += uint64(zigzag(r))
	}
	mean := sum / uint64(max(1, len(res)))
	guess := 0
	for mean > 1 && guess < 30 {
		mean >>= 1
		guess++
	}
	bestK, best := 0, -1
	for k := max(0, guess-1); k <= min(30, guess+1); k++ {
		b := 5 // parameter field
		for _, r := range res {
			b += int(zigzag(r)>>uint(k)) + 1 + k
		}
		if best < 0 || b < best {
			bestK, best = k, b
		}
	}
	return bestK, best
}

func utf8Number(n uint64) []byte {
	switch {
	case n < 0x80:
		return []byte{byte(n)}
	case n < 0x800:
		return []byte{0xC0 | byte(n>>6), 0x80 | byte(n&0x3F)}
	case n < 0x10000:
		return []byte{0xE0 | byte(n>>12), 0x80 | byte(n>>6&0x3F), 0x80 | byte(n&0x3F)}
	case n < 0x200000:
		return []byte{0xF0 | byte(n>>18), 0x80 | byte(n>>12&0x3F), 0x80 | byte(n>>6&0x3F), 0x80 | byte(n&0x3F)}
	default:
		return []byte{0xF8 | byte(n>>24), 0x80 | byte(n>>18&0x3F), 0x80 | byte(n>>12&0x3F), 0x80 | byte(n>>6&0x3F), 0x80 | byte(n&0x3F)}
	}
}

func crc8(b []byte) byte {
	var c byte
	for _, x := range b {
		c ^= x
		for i := 0; i < 8; i++ {
			if c&0x80 != 0 {
				c = c<<1 ^ 0x07
			} else {
				c <<= 1
			}
		}
	}
	return c
}

func crc16(b []byte) uint16 {
	var c uint16
	for _, x := range b {
		c ^= uint16(x) << 8
		for i := 0; i < 8; i++ {
			if c&0x8000 != 0 {
				c = c<<1 ^ 0x8005
			} else {
				c <<= 1
			}
		}
	}
	return c
}

type bitWriter struct {
	buf  []byte
	acc  uint64
	nacc int
}

func (w *bitWriter) write(v uint64, n int) {
	for n > 0 {
		take := min(n, 56-w.nacc)
		if take <= 0 {
			w.flush()
			continue
		}
		w.acc = w.acc<<uint(take) | (v>>uint(n-take))&(1<<uint(take)-1)
		w.nacc += take
		n -= take
		w.flush()
	}
}

func (w *bitWriter) writeSigned(v int64, n int) { w.write(uint64(v)&(1<<uint(n)-1), n) }

func (w *bitWriter) flush() {
	for w.nacc >= 8 {
		w.buf = append(w.buf, byte(w.acc>>uint(w.nacc-8)))
		w.nacc -= 8
		w.acc &= 1<<uint(w.nacc) - 1
	}
}

func (w *bitWriter) align() {
	if w.nacc%8 != 0 {
		w.write(0, 8-w.nacc%8)
	}
}

// bytes returns the whole bytes written so far.
func (w *bitWriter) bytes() []byte { return w.buf }
