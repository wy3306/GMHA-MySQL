// Package release defines the signed, platform-specific GMHA update feed.
package release

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"
)

const MaxCatalog = 64 << 10
const MaxBinary = 256 << 20

var filename = regexp.MustCompile(`^gmha-(manager|agent)-(V(?:0|[1-9][0-9]{0,7})\.(?:0|[1-9][0-9]{0,7})\.(?:0|[1-9][0-9]{0,7}))-(linux|darwin)-(amd64|arm64)\.bin$`)

type Artifact struct {
	Name      string `json:"name"`
	Component string `json:"component"`
	Version   string `json:"version"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
}

type Catalog struct {
	Published int64      `json:"published"`
	Items     []Artifact `json:"items"`
}

type envelope struct {
	Payload   json.RawMessage `json:"payload"`
	Signature []byte          `json:"signature"`
}

func Describe(name string, r io.Reader) (Artifact, error) {
	m := filename.FindStringSubmatch(name)
	if m == nil || m[1] == "agent" && m[3] != "linux" {
		return Artifact{}, fmt.Errorf("invalid package name %q", name)
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(r, MaxBinary+1))
	if err != nil {
		return Artifact{}, err
	}
	if n == 0 || n > MaxBinary {
		return Artifact{}, errors.New("invalid binary size")
	}
	return Artifact{name, m[1], m[2], m[3], m[4], n, hex.EncodeToString(h.Sum(nil))}, nil
}

func Sign(c Catalog, key []byte) ([]byte, error) {
	if len(key) != ed25519.PrivateKeySize {
		return nil, errors.New("invalid signing key")
	}
	b, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{b, ed25519.Sign(key, b)})
}

func Verify(raw []byte) (Catalog, error) { return verify(raw, PublicKey) }

func verify(raw []byte, public string) (Catalog, error) {
	var env envelope
	var c Catalog
	pub, err := hex.DecodeString(public)
	if err != nil || len(pub) != ed25519.PublicKeySize || len(raw) > MaxCatalog || json.Unmarshal(raw, &env) != nil || !ed25519.Verify(pub, env.Payload, env.Signature) {
		return c, errors.New("版本清单签名无效")
	}
	if json.Unmarshal(env.Payload, &c) != nil || c.Published <= 0 || c.Published > time.Now().Add(10*time.Minute).Unix() || len(c.Items) == 0 {
		return Catalog{}, errors.New("版本清单无效")
	}
	seen := map[string]bool{}
	for _, a := range c.Items {
		m := filename.FindStringSubmatch(a.Name)
		id := a.Component + "/" + a.OS + "/" + a.Arch
		hash, err := hex.DecodeString(a.SHA256)
		if m == nil || a.Component != m[1] || a.Version != m[2] || a.OS != m[3] || a.Arch != m[4] || a.Component == "agent" && a.OS != "linux" || seen[id] || a.Size <= 0 || a.Size > MaxBinary || err != nil || len(hash) != 32 {
			return Catalog{}, errors.New("版本制品信息无效")
		}
		seen[id] = true
	}
	return c, nil
}

func ValidName(name string) bool { return filename.MatchString(name) }
