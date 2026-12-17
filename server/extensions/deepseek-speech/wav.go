package deepseekspeech

import "encoding/binary"

const (
	sampleRate  = 16000
	bytesPerSec = sampleRate * 2 // mono PCM16LE at 16 kHz
)

func samplesToSec(n int64) float64 { return float64(n) / sampleRate }

func secToSamples(s float64) int64 { return int64(s * sampleRate) }

// encodeWAV wraps mono 16 kHz PCM16LE bytes in a standard 44-byte RIFF/WAVE header.
func encodeWAV(pcm []byte) []byte {
	n := len(pcm) &^ 1
	out := make([]byte, 44+n)
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(36+n))
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16) // PCM fmt chunk size
	binary.LittleEndian.PutUint16(out[20:22], 1)  // AudioFormat = PCM
	binary.LittleEndian.PutUint16(out[22:24], 1)  // NumChannels = mono
	binary.LittleEndian.PutUint32(out[24:28], sampleRate)
	binary.LittleEndian.PutUint32(out[28:32], bytesPerSec)
	binary.LittleEndian.PutUint16(out[32:34], 2)  // BlockAlign
	binary.LittleEndian.PutUint16(out[34:36], 16) // BitsPerSample
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], uint32(n))
	copy(out[44:], pcm[:n])
	return out
}

// parseWAVHeader checks whether buf starts with a RIFF/WAVE header and returns
// the offset of the raw PCM payload inside the "data" chunk and the sample rate.
func parseWAVHeader(buf []byte) (dataOffset int, rate int, ok bool) {
	if len(buf) < 44 || string(buf[0:4]) != "RIFF" || string(buf[8:12]) != "WAVE" {
		return 0, 0, false
	}
	pos := 12
	for pos+8 <= len(buf) {
		id := string(buf[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(buf[pos+4 : pos+8]))
		pos += 8
		if id == "fmt " && size >= 16 && pos+16 <= len(buf) {
			rate = int(binary.LittleEndian.Uint32(buf[pos+4 : pos+8]))
		}
		if id == "data" {
			return pos, rate, true
		}
		if size < 0 || pos+size > len(buf) {
			return 0, 0, false
		}
		pos += size
		if size%2 == 1 && pos < len(buf) {
			pos++
		}
	}
	return 0, 0, false
}
