package release

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

func TestSignedCatalog(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := Describe("gmha-agent-V1.2.3-linux-arm64.bin", strings.NewReader("test"))
	if err != nil {
		t.Fatal(err)
	}
	c := Catalog{time.Now().Unix(), []Artifact{a}}
	raw, err := Sign(c, key)
	if err != nil {
		t.Fatal(err)
	}
	check := func(raw []byte) error { _, err := verify(raw, hex.EncodeToString(pub)); return err }
	if err = check(raw); err != nil {
		t.Fatal(err)
	}
	if check(bytes.ReplaceAll(raw, []byte("1.2.3"), []byte("1.2.4"))) == nil {
		t.Fatal("accepted altered manifest")
	}
	if _, err = Verify(raw); err == nil {
		t.Fatal("accepted untrusted key")
	}
	for _, bad := range [][]Artifact{{a, a}, nil, {{Name: "../agent"}}} {
		raw, err = Sign(Catalog{c.Published, bad}, key)
		if err != nil || check(raw) == nil {
			t.Fatal("invalid manifest accepted")
		}
	}
}
