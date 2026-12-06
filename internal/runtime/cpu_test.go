package runtime

import (
	"errors"
	"strings"
	"testing"
)

func TestRestoreRefusal(t *testing.T) {
	// gVisor's own words, from a save made on a Ryzen 9600X restored on a Celeron J4125
	raw := errors.New(`runsc restore: exit status 128: starting container: restoring container "cairn-ws_c90cc922d15af370": failed to load kernel: incompatible FeatureSet: missing features: map[fma:{} avx:{} f16c:{} bmi1:{} avx2:{}]`)
	err := RestoreRefusal(raw)
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("not ErrUnsupported: %v", err)
	}
	if !strings.Contains(err.Error(), "(avx, avx2, bmi1, f16c, fma)") || !strings.Contains(err.Error(), "quick save") {
		t.Fatalf("message: %v", err)
	}
	other := errors.New("runsc restore: exit status 1: something else")
	if RestoreRefusal(other) != other {
		t.Fatal("an unrelated error was changed")
	}
}
