package bot

import "testing"

func TestTonePacketsParse(t *testing.T) {
	packets, err := TonePackets()
	if err != nil {
		t.Fatalf("parse tone: %v", err)
	}
	if len(packets) < 100 {
		t.Fatalf("tone packets = %d, want a full 3s/20ms stream", len(packets))
	}
	for i, p := range packets {
		if len(p) == 0 {
			t.Fatalf("packet %d is empty", i)
		}
	}
}
