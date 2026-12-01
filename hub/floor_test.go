package hub

import "testing"

func TestHardFloor(t *testing.T) {
	for _, bad := range []int64{0, -1} {
		if checkFloor(bad) == nil {
			t.Fatal("accepted", bad)
		}
	}
	if err := checkFloor(hardFloorGB); err != nil {
		t.Fatal(err)
	}
	if err := placeCommand([]string{"-base", "/x", "-inbox", "i", "-media", "m", "-state", "s", "-labels", "alice-camera", "-min-free-gb", "0"}); err == nil || err.Error() != checkFloor(0).Error() {
		t.Fatal(err)
	}
}
