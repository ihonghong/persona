package deepseekspeech

import "time"

const (
	vadFrameSamples = sampleRate / 50 // 20 ms
	vadFrameBytes   = vadFrameSamples * 2
	vadMinRMS       = 250.0 // ~ -42 dBFS: above digital silence and gentle room hiss
	vadFloorMargin  = 2.0   // ~ 6 dB above the learned noise floor
	vadFloorSeconds = 6
)

// noiseFloor estimates the room's quietest level over the last vadFloorSeconds seconds
// on the recording clock, so steady background noise stops triggering voice detection.
type noiseFloor struct {
	sec [vadFloorSeconds]int64
	low [vadFloorSeconds]float64
	set [vadFloorSeconds]bool
}

func (f *noiseFloor) add(sec int64, ms float64) float64 {
	i := int(((sec % vadFloorSeconds) + vadFloorSeconds) % vadFloorSeconds)
	if !f.set[i] || f.sec[i] != sec {
		f.sec[i], f.low[i], f.set[i] = sec, ms, true
	} else if ms < f.low[i] {
		f.low[i] = ms
	}
	level := f.low[i]
	for k := range vadFloorSeconds {
		if !f.set[k] || sec < f.sec[k] || sec-f.sec[k] >= vadFloorSeconds {
			return 0
		}
		level = min(level, f.low[k])
	}
	return level
}

func meanSquare(pcm []byte) float64 {
	n := len(pcm) / 2
	if n == 0 {
		return 0
	}
	var sum float64
	for i := 0; i < n; i++ {
		v := float64(int16(uint16(pcm[2*i]) | uint16(pcm[2*i+1])<<8))
		sum += v * v
	}
	return sum / float64(n)
}

// energyVAD tracks 20 ms PCM16LE frames on the recording clock to distinguish speech from
// pauses without pulling in native dependencies.
type energyVAD struct {
	floor       noiseFloor
	carry       []byte
	lastVoiced  int64 // end sample of the most recent voiced frame
	hasVoiced   bool
	utterSpeech int64 // voiced samples accumulated in the current utterance
}

func (v *energyVAD) reset() {
	v.carry = nil
	v.hasVoiced = false
	v.lastVoiced = 0
	v.utterSpeech = 0
}

func (v *energyVAD) clearUtterance() {
	v.utterSpeech = 0
}

// feed processes pcm starting at startSample and returns whether any frame in pcm was
// voiced, plus how many samples have elapsed since the last voiced frame at endSample.
func (v *energyVAD) feed(startSample int64, pcm []byte) (voicedNow bool, quietSamples int64) {
	firstSample := startSample - int64(len(v.carry)/2)
	buf := pcm
	if len(v.carry) > 0 {
		buf = make([]byte, len(v.carry)+len(pcm))
		copy(buf, v.carry)
		copy(buf[len(v.carry):], pcm)
		v.carry = nil
	}
	whole := len(buf) / vadFrameBytes * vadFrameBytes
	for off := 0; off < whole; off += vadFrameBytes {
		fs := firstSample + int64(off/2)
		ms := meanSquare(buf[off : off+vadFrameBytes])
		floor := v.floor.add(fs/sampleRate, ms)
		if ms > vadMinRMS*vadMinRMS && ms > vadFloorMargin*vadFloorMargin*floor {
			voicedNow = true
			v.hasVoiced = true
			v.lastVoiced = fs + vadFrameSamples
			v.utterSpeech += vadFrameSamples
		}
	}
	if whole < len(buf) {
		v.carry = append([]byte(nil), buf[whole:]...)
	}
	endSample := startSample + int64(len(pcm)/2)
	if !v.hasVoiced {
		return false, endSample - firstSample
	}
	return voicedNow, max(endSample-v.lastVoiced, 0)
}

func durationToSamples(d time.Duration) int64 {
	return int64(d) * sampleRate / int64(time.Second)
}
