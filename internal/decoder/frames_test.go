package decoder

import (
	"bytes"
	"testing"
)

// frameSum returns the low byte of the sum of every byte in data.
func frameSum(data []byte) byte {
	var sum byte
	for _, b := range data {
		sum += b
	}
	return sum
}

// qnFrame builds a QN frame from its bytes before the checksum. The length
// byte counts the whole frame, checksum included.
func qnFrame(body ...byte) []byte {
	if len(body) < 2 {
		panic("qnFrame body must include opcode and length bytes")
	}
	body[1] = byte(len(body) + 1)
	return append(body, frameSum(body))
}

// leFuFrame builds a LeFu frame from payload bytes.
func leFuFrame(command byte, payload ...byte) []byte {
	frame := []byte{leFuMagic0, leFuMagic1, command, byte(len(payload) >> 8), byte(len(payload))}
	frame = append(frame, payload...)
	return append(frame, frameSum(frame))
}

func TestQNParseBasicMeasurement(t *testing.T) {
	t.Parallel()

	// 66.99 kg, status 0x01 (final), no impedance.
	frame := qnFrame(0x10, 0x0B, 0xFF, 0x1A, 0x2B, 0x01, 0x00, 0x00, 0x00, 0x00)

	measurement, ok := qnParseMeasurement(frame)
	if !ok {
		t.Fatalf("frame not recognised: % x", frame)
	}
	if measurement.WeightKG != 66.99 {
		t.Errorf("weight = %v, want 66.99", measurement.WeightKG)
	}
	if !measurement.Stable || !measurement.Final {
		t.Errorf("stable=%v final=%v, want both true", measurement.Stable, measurement.Final)
	}
}

func TestQNParseBasicMeasurementSettling(t *testing.T) {
	t.Parallel()

	// Status 0x11 commits the weight while bioimpedance still runs: stable
	// but not final.
	frame := qnFrame(0x10, 0x0B, 0xFF, 0x10, 0x00, 0x11, 0x00, 0x00, 0x00, 0x00)

	measurement, ok := qnParseMeasurement(frame)
	if !ok {
		t.Fatalf("frame not recognised: % x", frame)
	}
	if !measurement.Stable {
		t.Error("settling measurement should be stable")
	}
	if measurement.Final {
		t.Error("settling measurement must not be final")
	}
	if measurement.WeightKG != 40.96 {
		t.Errorf("weight = %v, want 40.96", measurement.WeightKG)
	}
}

func TestQNParseExtendedMeasurement(t *testing.T) {
	t.Parallel()

	// Status 0x02 (stable with metrics); weight 82.31 kg at offset 5.
	frame := qnFrame(0x10, 0x0E, 0x02, 0xFE, 0x02, 0x20, 0x27, 0x02, 0x1C, 0x00,
		0x00, 0x01, 0x2C)

	measurement, ok := qnParseMeasurement(frame)
	if !ok {
		t.Fatalf("frame not recognised: % x", frame)
	}
	if measurement.WeightKG != 82.31 {
		t.Errorf("weight = %v, want 82.31", measurement.WeightKG)
	}
	if measurement.ImpedanceOhms != 540 {
		t.Errorf("impedance = %d, want 540", measurement.ImpedanceOhms)
	}
	if !measurement.Final {
		t.Error("extended stable measurement should be final")
	}
}

func TestQNParseRejectsNonMeasurement(t *testing.T) {
	t.Parallel()

	frame := qnFrame(0x12, 0x05, 0xFF, 0x01, 0x00)
	if _, ok := qnParseMeasurement(frame); ok {
		t.Error("unit request must not decode as a measurement")
	}
}

func TestQNFramerReassemblesAndResyncs(t *testing.T) {
	t.Parallel()

	first := qnFrame(0x10, 0x0B, 0xFF, 0x1A, 0x2B, 0x01, 0x00, 0x00, 0x00, 0x00)
	second := qnFrame(0x12, 0x05, 0xFF, 0x01, 0x00)

	// Garbage, then a frame split across two notifications, then another.
	stream := append([]byte{0xDE, 0xAD}, first...)
	stream = append(stream, second...)

	framer := &qnFramer{}
	if frames := framer.Feed(stream[:5]); len(frames) != 0 {
		t.Fatalf("partial frame decoded early: % x", frames)
	}
	frames := framer.Feed(stream[5:])
	if len(frames) != 2 {
		t.Fatalf("decoded %d frames, want 2: % x", len(frames), frames)
	}
	if !bytes.Equal(frames[0], first) {
		t.Errorf("first frame = % x, want % x", frames[0], first)
	}
	if !bytes.Equal(frames[1], second) {
		t.Errorf("second frame = % x, want % x", frames[1], second)
	}
}

func TestQNFramerRejectsBadChecksum(t *testing.T) {
	t.Parallel()

	frame := qnFrame(0x10, 0x0B, 0xFF, 0x1A, 0x2B, 0x01, 0x00, 0x00, 0x00, 0x00)
	frame[len(frame)-1] ^= 0xFF

	framer := &qnFramer{}
	if frames := framer.Feed(frame); len(frames) != 0 {
		t.Errorf("corrupt frame accepted: % x", frames)
	}
}

func TestQNBuildCommands(t *testing.T) {
	t.Parallel()

	initCommand := qnBuildMeasurementInitCommand(0xFF, qnEpochOffset+42)
	want := qnFrame(0x20, 0x08, 0xFF, 0x2A, 0x00, 0x00, 0x00)
	if !bytes.Equal(initCommand, want) {
		t.Errorf("init command = % x, want % x", initCommand, want)
	}

	unitCommand := qnBuildUnitCommand(0x0F)
	wantUnit := qnFrame(0x13, 0x09, 0x0F, qnUnitKilogram, 0x10, 0x00, 0x00, 0x00)
	if !bytes.Equal(unitCommand, wantUnit) {
		t.Errorf("unit command = % x, want % x", unitCommand, wantUnit)
	}

	profile := qnBuildWeightOnlyProfile()
	if profile[0] != 0xA0 || profile[1] != 0x0D {
		t.Errorf("profile header = % x, want a0 0d", profile[:2])
	}
	if profile[10] != 0x00 {
		t.Errorf("profile flags = %#x, want 0x00 to disable body fat", profile[10])
	}
	if frameSum(profile[:len(profile)-1]) != profile[len(profile)-1] {
		t.Error("profile checksum is invalid")
	}
}

func TestLeFuParseMeasurement(t *testing.T) {
	t.Parallel()

	// 50.00 kg, final, no resistance.
	frame := leFuFrame(leFuCmdMeasurement, 0x01, 0x00, 0x00, 0x13, 0x88, 0x00, 0x00)

	measurement, ok := leFuParseMeasurement(frame)
	if !ok {
		t.Fatalf("frame not recognised: % x", frame)
	}
	if measurement.WeightKG != 50.0 {
		t.Errorf("weight = %v, want 50", measurement.WeightKG)
	}
	if !measurement.Final {
		t.Error("final frame not marked final")
	}
}

func TestLeFuParseMeasurementSettling(t *testing.T) {
	t.Parallel()

	frame := leFuFrame(leFuCmdMeasurement, 0x10, 0x00, 0x00, 0x13, 0x88, 0x00, 0x00)

	measurement, ok := leFuParseMeasurement(frame)
	if !ok {
		t.Fatalf("frame not recognised: % x", frame)
	}
	if measurement.Final || measurement.Stable {
		t.Error("settling frame must not be final or stable")
	}
}

func TestLeFuParseExtendedMeasurement(t *testing.T) {
	t.Parallel()

	payload := []byte{
		0x01,                   // status: final
		0x01,                   // unattributed
		0x09,                   // user slot
		0x00, 0x00, 0x2A, 0xF8, // weight 110.00 kg
		0x01, 0x2C, // resistance 300 ohms
		0x00, 0x00, // BMI
		0x00, 0x00, // body fat
	}
	frame := leFuFrame(leFuCmdExtendedMeasurement, payload...)

	measurement, ok := leFuParseMeasurement(frame)
	if !ok {
		t.Fatalf("frame not recognised: % x", frame)
	}
	if measurement.WeightKG != 110.0 {
		t.Errorf("weight = %v, want 110", measurement.WeightKG)
	}
	if measurement.ImpedanceOhms != 300 {
		t.Errorf("impedance = %d, want 300", measurement.ImpedanceOhms)
	}
}

func TestLeFuFramerReassemblesFragments(t *testing.T) {
	t.Parallel()

	frame := leFuFrame(leFuCmdMeasurement, 0x01, 0x00, 0x00, 0x13, 0x88, 0x00, 0x00)
	stream := append([]byte{0xAD, 0x02, 0x00}, frame...)

	framer := &leFuFramer{}
	frames := framer.Feed(leFuStripFragmentHeader(stream))
	if len(frames) != 1 {
		t.Fatalf("decoded %d frames, want 1: % x", len(frames), frames)
	}
	if !bytes.Equal(frames[0], frame) {
		t.Errorf("frame = % x, want % x", frames[0], frame)
	}
}

func TestLeFuGuestProfileSkipsImpedance(t *testing.T) {
	t.Parallel()

	frame := leFuBuildGuestProfile()
	if len(frame) != 6+14 {
		t.Fatalf("frame length = %d, want 20", len(frame))
	}
	if frame[2] != leFuCmdGuestProfile {
		t.Errorf("command = %#x, want 0x96", frame[2])
	}
	if frame[len(frame)-2] != 0x06 {
		t.Errorf("profile trailer = %#x, want 0x06 (skip impedance)", frame[len(frame)-2])
	}
	if frameSum(frame[:len(frame)-1]) != frame[len(frame)-1] {
		t.Error("profile checksum is invalid")
	}
}

func TestBuildStateSaltDerivation(t *testing.T) {
	t.Parallel()

	deviceCfg := configForSalt(t, 20.0, 10.0, 20.0)

	state, _ := buildState(deviceCfg, Measurement{WeightKG: 25.5, Stable: true})
	if state["salt_kg"] != 5.5 {
		t.Errorf("salt_kg = %v, want 5.5", state["salt_kg"])
	}
	if state["salt_percent"] != 55.0 {
		t.Errorf("salt_percent = %v, want 55", state["salt_percent"])
	}
	if state["low_salt"] != "OFF" {
		t.Errorf("low_salt = %v, want OFF", state["low_salt"])
	}

	state, _ = buildState(deviceCfg, Measurement{WeightKG: 21.0, Stable: true})
	if state["salt_percent"] != 10.0 {
		t.Errorf("salt_percent = %v, want 10", state["salt_percent"])
	}
	if state["low_salt"] != "ON" {
		t.Errorf("low_salt = %v, want ON", state["low_salt"])
	}
}

func TestBuildStateClampsBelowTare(t *testing.T) {
	t.Parallel()

	deviceCfg := configForSalt(t, 20.0, 10.0, 20.0)

	state, _ := buildState(deviceCfg, Measurement{WeightKG: 18.0})
	if state["salt_kg"] != 0.0 {
		t.Errorf("salt_kg = %v, want 0", state["salt_kg"])
	}
	if state["salt_percent"] != 0.0 {
		t.Errorf("salt_percent = %v, want 0", state["salt_percent"])
	}
	if state["low_salt"] != "ON" {
		t.Errorf("low_salt = %v, want ON", state["low_salt"])
	}
}

func TestBuildStateWithoutCalibration(t *testing.T) {
	t.Parallel()

	deviceCfg := configForSalt(t, 0, 0, 20)

	state, _ := buildState(deviceCfg, Measurement{WeightKG: 25.5})
	if _, ok := state["salt_kg"]; ok {
		t.Error("salt_kg must be omitted without tare or capacity")
	}
	if _, ok := state["salt_percent"]; ok {
		t.Error("salt_percent must be omitted without capacity")
	}
}
