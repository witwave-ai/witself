package apppacker

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"math"
	"testing"
)

func TestArchiveSize(t *testing.T) {
	for _, row := range []struct{ n, want int64 }{
		{0, 0}, {1, 2073}, {64000, 65566}, {2147317760, 2147483146}, {2147317761, 0},
		{2147483649, 0}, {math.MaxInt64 - (1 << 30), 0}, {math.MaxInt64, 0},
	} {
		got, ok := archiveSize(row.n)
		if ok != (row.want != 0) || int64(got) != row.want {
			t.Fatalf("archive size or acceptance differs for %d", row.n)
		}
	}
	if raw, err := Pack(nil); raw != nil || err != ErrAppPacker || err.Error() != "invalid application archive input" {
		t.Fatal("empty program did not give the fixed refusal")
	}
}

func TestPackFormat(t *testing.T) {
	for _, n := range []int{1, 511, 512, 513, 8192, 8704, 8705, 10240, 63488, 63489, 65534, 65535, 65536, 131072} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			program := make([]byte, n)
			for i := range program {
				program[i] = byte(i*17 + 1)
			}
			raw, err := Pack(program)
			if err != nil {
				t.Fatal("valid application refused")
			}
			if len(raw) < 20 || !bytes.Equal(raw[:10], []byte{31, 139, 8, 0, 0, 0, 0, 0, 0, 0}) {
				t.Fatal("gzip header differs")
			}
			// Decode stored blocks independently of compress/flate.
			stream := raw[10:]
			le := binary.LittleEndian
			var plain []byte
			for len(stream) > 10 {
				if len(stream) < 15 || stream[0] != 0 {
					t.Fatal("expected nonfinal stored block")
				}
				size := le.Uint16(stream[1:])
				if size == 0 || le.Uint16(stream[3:]) != ^size || int(size) != min(65535, len(stream)-15) {
					t.Fatal("stored block length or complement differs")
				}
				plain = append(plain, stream[5:5+int(size)]...)
				stream = stream[5+int(size):]
			}
			if len(stream) != 10 || stream[0] != 3 || stream[1] != 0 ||
				le.Uint32(stream[2:]) != crc32.ChecksumIEEE(plain) || le.Uint32(stream[6:]) != uint32(len(plain)) {
				t.Fatal("fixed EOF block or gzip trailer differs")
			}
			if len(plain) != 512+((n+511)&^511)+1024 || !bytes.Equal(plain[:512], wantHeader(n)) {
				t.Fatal("USTAR header, checksum or archive length differs")
			}
			if !bytes.Equal(plain[512:512+n], program) || len(bytes.Trim(plain[512+n:], "\x00")) != 0 {
				t.Fatal("program, padding or end blocks differ")
			}
		})
	}
}

func wantHeader(n int) []byte {
	h := make([]byte, 512)
	copy(h, "witself")
	copy(h[100:], "0000755\x000000000\x000000000\x00")
	copy(h[124:], fmt.Sprintf("%011o\x0000000000000\x00        0", n))
	copy(h[257:], "ustar\x0000")
	copy(h[329:], "0000000\x000000000\x00")
	sum := 0
	for _, b := range h {
		sum += int(b)
	}
	copy(h[148:], fmt.Sprintf("%06o\x00 ", sum))
	return h
}

func TestPackGolden(t *testing.T) {
	const want = "a27e2c07b40733426ef593fa05e9130d" + "e9fe7a41ccfaae5bf1b97157158de294"
	raw, err := Pack([]byte("witself\n"))
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != want {
		t.Fatal("application golden digest differs")
	}
}
