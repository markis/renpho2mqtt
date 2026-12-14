package decoder

import "encoding/binary"

// --- QN (QingNiu) frame format ---------------------------------------------
//
// A frame starts with an opcode and a length byte that counts the whole frame
// (opcode through checksum). Byte 2 is a per-device vendor byte that is echoed
// back in replies. The checksum is the low byte of the sum of every byte
// before it. Frames arrive whole but may be coalesced or padded, so parsing
// resynchronizes on a valid length and checksum.
const (
	qnOpMeasurement       = 0x10
	qnOpUnitRequest       = 0x12
	qnOpMeasInitRequest   = 0x14
	qnOpPreMeasurement    = 0x21
	qnOpStoredMeasurement = 0x23

	qnLenBasicMeasurement        = 0x0B
	qnLenExtendedMeasurement     = 0x0E
	qnLenExtendedMeasurementLong = 0x0F
	qnLenExtendedPreMeasurement  = 0x05

	// qnEpochOffset is the scale's clock epoch: 2000-01-01 00:00:00 UTC.
	qnEpochOffset = 946656000

	// qnVendorDefault is Renpho's vendor byte. It is echoed until a frame
	// from the device reports the unit-specific value.
	qnVendorDefault = 0xFF

	qnMinFrameLen = 4
	qnMaxFrameLen = 32

	// Measurement status bytes.
	qnStatusFinal     = 0x01 // final reading, weight committed
	qnStatusCommitted = 0x11 // weight committed while bioimpedance runs
	qnStatusStable    = 0x01 // extended flavor: stable
	qnStatusMetrics   = 0x02 // extended flavor: stable with metrics

	// qnUnitKilogram is the display-unit byte for kilograms.
	qnUnitKilogram = 0x01
)

// qnFramer reassembles QN frames from arbitrary notification chunks.
type qnFramer struct {
	buffer []byte
}

// Feed appends a notification and returns every complete, checksum-valid
// frame it contains.
func (f *qnFramer) Feed(data []byte) [][]byte {
	f.buffer = append(f.buffer, data...)
	var frames [][]byte

	for len(f.buffer) >= qnMinFrameLen {
		length := int(f.buffer[1])
		if length < qnMinFrameLen || length > qnMaxFrameLen {
			f.buffer = f.buffer[1:]
			continue
		}
		if len(f.buffer) < length {
			return frames
		}
		frame := f.buffer[:length]
		if qnChecksum(frame) != frame[length-1] {
			f.buffer = f.buffer[1:]
			continue
		}
		frames = append(frames, append([]byte(nil), frame...))
		f.buffer = f.buffer[length:]
	}
	return frames
}

// qnChecksum returns the low byte of the sum of all frame bytes except the
// trailing checksum.
func qnChecksum(frame []byte) byte {
	var sum byte
	for _, b := range frame[:len(frame)-1] {
		sum += b
	}
	return sum
}

// qnParseMeasurement decodes a 0x10 measurement frame. It reports false for
// any other opcode or a frame too short to decode.
func qnParseMeasurement(frame []byte) (Measurement, bool) {
	if len(frame) < 6 || frame[0] != qnOpMeasurement {
		return Measurement{}, false
	}

	switch frame[1] {
	case qnLenBasicMeasurement:
		if len(frame) < qnLenBasicMeasurement {
			return Measurement{}, false
		}
		weight := float64(binary.BigEndian.Uint16(frame[3:5])) / 100.0
		status := frame[5]
		measurement := Measurement{
			WeightKG:      round2(weight),
			ImpedanceOhms: int(binary.BigEndian.Uint16(frame[6:8])),
		}
		// 0x11 commits the weight while bioimpedance still runs; 0x01 is
		// the final frame and carries the impedance.
		measurement.Stable = status == qnStatusFinal || status == qnStatusCommitted
		measurement.Final = status == qnStatusFinal
		return measurement, true

	case qnLenExtendedMeasurement, qnLenExtendedMeasurementLong:
		if len(frame) < 13 {
			return Measurement{}, false
		}
		// Offset 3 is the guest user id; the weight starts at offset 5.
		weight := float64(binary.BigEndian.Uint16(frame[5:7])) / 100.0
		status := frame[4]
		measurement := Measurement{
			WeightKG:      round2(weight),
			ImpedanceOhms: int(binary.BigEndian.Uint16(frame[7:9])),
		}
		measurement.Stable = status == qnStatusStable || status == qnStatusMetrics
		measurement.Final = measurement.Stable
		return measurement, true
	}

	return Measurement{}, false
}

// qnBuildUnitCommand replies to the scale's display-unit request in kilograms.
// Byte 4 stays 0x10, matching the command the official app sends.
func qnBuildUnitCommand(vendor byte) []byte {
	command := []byte{0x13, 0x09, vendor, qnUnitKilogram, 0x10, 0x00, 0x00, 0x00, 0x00}
	command[8] = qnChecksum(command)
	return command
}

// qnBuildMeasurementInitCommand replies to the measurement-init request with
// the current time. Without this reply the scale never starts measuring.
func qnBuildMeasurementInitCommand(vendor byte, unixSeconds int64) []byte {
	command := make([]byte, 8)
	command[0] = 0x20
	command[1] = 0x08
	command[2] = vendor
	//nolint:gosec // the delta is non-negative and far below 2^32 for any real clock
	binary.LittleEndian.PutUint32(command[3:7], uint32(unixSeconds-qnEpochOffset))
	command[7] = qnChecksum(command)
	return command
}

// qnBuildWeightOnlyProfile replies to the scale's user-profile request with a
// guest profile that disables body-fat calculation. Weight-only mode means the
// scale does not wait for a bioimpedance pass, which is what a scale under a
// tank can never provide.
func qnBuildWeightOnlyProfile() []byte {
	command := []byte{
		0xA0, 0x0D, // opcode, length
		0x02,       // profile sub-protocol
		0xFE,       // guest user id
		0xFF, 0xEE, // guest padding
		0x01,       // sex: male (unused with algorithm 0)
		0x00,       // age
		0x00, 0x00, // height in mm
		0x00, // flags: algorithm 0 disables body fat
		0x02, // trailer
		0x00, // checksum placeholder
	}
	command[12] = qnChecksum(command)
	return command
}

// qnBuildEndMeasurementCommand tells the scale the reading is complete.
func qnBuildEndMeasurementCommand(vendor byte) []byte {
	command := []byte{0x1F, 0x05, vendor, 0x10, 0x00}
	command[4] = qnChecksum(command)
	return command
}

// --- LeFu (0x55AA) frame format --------------------------------------------
//
// Layout: 55 AA | command | length (uint16 BE) | payload[length] | checksum.
// The checksum is the low byte of the sum of every preceding byte, and the
// total frame size is 6 + length. Extended-flavor frames longer than one
// notification are prefixed with a 3-byte fragment header.
const (
	leFuMagic0 = 0x55
	leFuMagic1 = 0xAA

	leFuCmdMeasurement         = 0x14
	leFuCmdExtendedMeasurement = 0x18
	leFuCmdGuestProfile        = 0x96

	leFuLenMeasurement         = 7
	leFuLenExtendedMeasurement = 13
	leFuMaxPayloadLen          = 64

	leFuStatusFinal     = 0x01
	leFuStatusPhaseMask = 0x0F

	leFuFragmentHeaderLen = 3

	// leFuModelExtended and leFuModelExtendedSibling advertise the extended
	// flavor that computes body composition on-device.
	leFuModelExtended        = 0x0031
	leFuModelExtendedSibling = 0x0030
)

// leFuFragmentMarkers are the first bytes of a fragmented notification.
var leFuFragmentMarkers = map[byte]bool{0xAD: true, 0xAE: true, 0xAF: true}

// leFuStripFragmentHeader removes the 3-byte fragment header some extended
// frames carry. Fragments are delivered in order, so the shared framer buffer
// reassembles them.
func leFuStripFragmentHeader(data []byte) []byte {
	if len(data) >= leFuFragmentHeaderLen && leFuFragmentMarkers[data[0]] {
		return data[leFuFragmentHeaderLen:]
	}
	return data
}

// leFuFramer reassembles LeFu frames from arbitrary notification chunks.
type leFuFramer struct {
	buffer []byte
}

// Feed appends a notification and returns every complete, checksum-valid
// frame it contains.
func (f *leFuFramer) Feed(data []byte) [][]byte {
	f.buffer = append(f.buffer, data...)
	var frames [][]byte

	for {
		start := -1
		for i := 0; i+1 < len(f.buffer); i++ {
			if f.buffer[i] == leFuMagic0 && f.buffer[i+1] == leFuMagic1 {
				start = i
				break
			}
		}
		if start < 0 {
			// Keep a trailing 0x55 in case the next notification starts
			// with 0xAA.
			if len(f.buffer) > 0 && f.buffer[len(f.buffer)-1] == leFuMagic0 {
				f.buffer = f.buffer[len(f.buffer)-1:]
			} else {
				f.buffer = nil
			}
			return frames
		}
		if start > 0 {
			f.buffer = f.buffer[start:]
		}
		if len(f.buffer) < 5 {
			return frames
		}

		length := int(binary.BigEndian.Uint16(f.buffer[3:5]))
		if length > leFuMaxPayloadLen {
			f.buffer = f.buffer[2:]
			continue
		}
		total := 6 + length
		if len(f.buffer) < total {
			return frames
		}
		frame := f.buffer[:total]
		var sum byte
		for _, b := range frame[:total-1] {
			sum += b
		}
		if sum != frame[total-1] {
			f.buffer = f.buffer[2:]
			continue
		}
		frames = append(frames, append([]byte(nil), frame...))
		f.buffer = f.buffer[total:]
	}
}

// leFuParseMeasurement decodes a 0x14 measurement and a 0x18 extended
// measurement frame. It reports false for any other command.
func leFuParseMeasurement(frame []byte) (Measurement, bool) {
	if len(frame) < 6 {
		return Measurement{}, false
	}
	payload := frame[5 : len(frame)-1]

	switch frame[2] {
	case leFuCmdMeasurement:
		if len(payload) < leFuLenMeasurement {
			return Measurement{}, false
		}
		status := payload[0]
		return Measurement{
			WeightKG:      round2(float64(binary.BigEndian.Uint32(payload[1:5])) / 100.0),
			ImpedanceOhms: int(binary.BigEndian.Uint16(payload[5:7])),
			Stable:        status&leFuStatusPhaseMask == leFuStatusFinal,
			Final:         status&leFuStatusPhaseMask == leFuStatusFinal,
		}, true

	case leFuCmdExtendedMeasurement:
		if len(payload) < leFuLenExtendedMeasurement {
			return Measurement{}, false
		}
		status := payload[0]
		return Measurement{
			WeightKG:      round2(float64(binary.BigEndian.Uint32(payload[3:7])) / 100.0),
			ImpedanceOhms: int(binary.BigEndian.Uint16(payload[7:9])),
			Stable:        status&leFuStatusPhaseMask == leFuStatusFinal,
			Final:         status&leFuStatusPhaseMask == leFuStatusFinal,
		}, true
	}

	return Measurement{}, false
}

// leFuIsExtendedModel reports whether an advertised model id uses the
// extended flavor.
func leFuIsExtendedModel(modelID uint16) bool {
	return modelID == leFuModelExtended || modelID == leFuModelExtendedSibling
}

// leFuBuildGuestProfile builds a plain guest profile that asks the scale to
// skip its bioimpedance pass. Extended-flavor scales will not start a
// measurement without a profile; a scale under a tank can never provide the
// impedance the pass needs anyway.
func leFuBuildGuestProfile() []byte {
	const (
		guestSlot = 9
		sexMale   = 1
	)
	payload := []byte{
		sexMale<<4 | guestSlot, // sex in bits 5:4, slot in bits 3:0
		0x07, 0xC6,             // birth year 1990
		0x01, 0x01, // birthday month, day
		0x06, 0xA4, // height 170.0 cm
		0x00, 0x00, 0x00, 0x00, // last known weight 0.00 kg
		0xA8 | 0x01, // flags: algorithm 3
		0xFF,        // guest marker
		0x06,        // trailer: skip the impedance pass
	}
	return leFuBuildFrame(leFuCmdGuestProfile, payload)
}

// leFuBuildFrame assembles a LeFu frame with its checksum.
func leFuBuildFrame(command byte, payload []byte) []byte {
	length := len(payload)
	frame := make([]byte, 0, 6+length)
	frame = append(frame, leFuMagic0, leFuMagic1, command,
		byte(length>>8), byte(length)) //nolint:gosec // payloads are fixed protocol bodies under 64 KiB
	frame = append(frame, payload...)
	var sum byte
	for _, b := range frame {
		sum += b
	}
	return append(frame, sum)
}

// round2 rounds a float to two decimal places.
func round2(value float64) float64 {
	return float64(int64(value*100+0.5)) / 100
}

// round1 rounds a float to one decimal place.
func round1(value float64) float64 {
	return float64(int64(value*10+0.5)) / 10
}
