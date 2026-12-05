package main

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func qrHash(q *QR) string {
	var b strings.Builder
	for y := 0; y < q.Size; y++ {
		for x := 0; x < q.Size; x++ {
			if q.Dark(x, y) {
				b.WriteByte('#')
			} else {
				b.WriteByte('.')
			}
		}
		b.WriteByte('\n')
	}
	h := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(h[:8])
}

// The golden hashes are of symbols that a real QR decoder (Chrome's
// BarcodeDetector) read back correctly: versions 1, 2, 4 and 8, which cover a
// single block, several blocks of mixed length, and version info.
func TestQRGolden(t *testing.T) {
	cases := []struct {
		text, want string
		size       int
	}{
		{"HELLO", "97850d9ee6b6f28e", 21},
		{"<ID=12345>ABCDEFGH", "aa047bccdea32a80", 25},
		{"https://example.com/some/longer/path?with=query&and=more", "91395836d9a92521", 33},
		{"x" + strings.Repeat("0123456789", 13), "77a7047c6590acce", 49},
	}
	for _, c := range cases {
		q, err := EncodeQR(c.text)
		if err != nil {
			t.Fatal(err)
		}
		if q.Size != c.size {
			t.Errorf("%.12q: size %d, want %d", c.text, q.Size, c.size)
		}
		if h := qrHash(q); h != c.want {
			t.Errorf("%.12q: matrix hash %s, want %s", c.text, h, c.want)
		}
	}
	if _, err := EncodeQR(strings.Repeat("x", 300)); err == nil {
		t.Error("want error for text that doesn't fit")
	}
}
