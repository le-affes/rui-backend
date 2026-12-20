package runtime

import (
	"encoding/base64"
	"testing"
)

func TestParseCursorSecretRetainsRotatedKeys(t *testing.T) {
	current := base64.RawStdEncoding.EncodeToString([]byte("01234567890123456789012345678901"))
	previous := base64.RawStdEncoding.EncodeToString([]byte("abcdefghijklmnopqrstuvwxyz123456"))
	keys, err := parseCursorSecret(`{"current":"` + current + `","previous":["` + previous + `","` + current + `"]}`)
	if err != nil || len(keys) != 2 {
		t.Fatalf("keys=%d err=%v", len(keys), err)
	}
}
func TestParseCursorSecretRejectsWeakKey(t *testing.T) {
	if _, err := parseCursorSecret(base64.RawStdEncoding.EncodeToString([]byte("short"))); err == nil {
		t.Fatal("accepted weak key")
	}
}
