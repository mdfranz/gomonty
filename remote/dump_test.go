package remote

import (
	"errors"
	"testing"

	monty "github.com/mdfranz/gomonty"
)

func TestOpenDump(t *testing.T) {
	state, suspensions, err := openDump(sealDump([]byte("state"), 7))
	if err != nil || string(state) != "state" || suspensions != 7 {
		t.Fatalf("round trip = %q, %d, %v", state, suspensions, err)
	}
	// A version 1 dump has no count.
	state, suspensions, err = openDump([]byte(dumpMagic + "\x01state"))
	if err != nil || string(state) != "state" || suspensions != 0 {
		t.Fatalf("version 1 = %q, %d, %v", state, suspensions, err)
	}
	for name, data := range map[string]string{
		"not remote":      "state",
		"no version":      dumpMagic,
		"truncated count": dumpMagic + "\x02\x01\x00\x00\x00\x00\x00\x00",
		"unknown version": dumpMagic + "\x0312345678state",
	} {
		if _, _, err := openDump([]byte(data)); !errors.Is(err, monty.ErrIncompatibleDump) {
			t.Errorf("%s: err = %v, want ErrIncompatibleDump", name, err)
		}
	}
}
