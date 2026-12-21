package remote

import (
	"bytes"
	"encoding/binary"
	"errors"

	monty "github.com/mdfranz/gomonty"
)

// A remote dump is the worker's opaque snapshot behind a short envelope, so a
// dump written by the native library, or by some other backend, is refused here
// by name instead of being sent to a worker as garbage. Version 2 adds the
// session's suspension count, which only the client keeps. It is not
// authenticated: load only dumps you trust.
const (
	dumpMagic   = "GMONTYR\x00"
	dumpVersion = byte(2)
)

func sealDump(state []byte, suspensions uint64) []byte {
	out := make([]byte, 0, len(dumpMagic)+1+8+len(state))
	out = append(out, dumpMagic...)
	out = append(out, dumpVersion)
	out = binary.LittleEndian.AppendUint64(out, suspensions)
	return append(out, state...)
}

// openDump returns the worker's bytes and the suspension count. A version 1
// dump has no count, so its session starts again from zero.
func openDump(data []byte) ([]byte, uint64, error) {
	incompatible := func(why string) ([]byte, uint64, error) {
		return nil, 0, errors.Join(monty.ErrIncompatibleDump, errors.New("remote: "+why))
	}
	rest, ok := bytes.CutPrefix(data, []byte(dumpMagic))
	if !ok {
		return incompatible("not a dump taken from a remote worker")
	}
	switch {
	case len(rest) >= 1 && rest[0] == 1:
		return rest[1:], 0, nil
	case len(rest) >= 9 && rest[0] == dumpVersion:
		return rest[9:], binary.LittleEndian.Uint64(rest[1:9]), nil
	}
	return incompatible("unsupported remote dump version")
}
