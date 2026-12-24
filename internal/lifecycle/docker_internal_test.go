package lifecycle

import "testing"

func TestCappedBuffer(t *testing.T) {
	b := &cappedBuffer{limit: 5}
	n, err := b.Write([]byte("abc"))
	if err != nil || n != 3 || b.truncated || b.String() != "abc" {
		t.Fatalf("write 1: n=%d err=%v trunc=%v got=%q", n, err, b.truncated, b.String())
	}
	n, err = b.Write([]byte("defgh"))
	if err != nil || n != 5 || !b.truncated || b.String() != "abcde" {
		t.Fatalf("write 2: n=%d err=%v trunc=%v got=%q", n, err, b.truncated, b.String())
	}
	n, err = b.Write([]byte("more"))
	if err != nil || n != 4 || !b.truncated || b.String() != "abcde" {
		t.Fatalf("write 3: n=%d err=%v trunc=%v got=%q", n, err, b.truncated, b.String())
	}
}
