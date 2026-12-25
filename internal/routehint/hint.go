// Package routehint authenticates callback addresses independently of either TCP connection.
package routehint

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
)

const Port = 19101
const Wake = "GMHA-ROUTE-1"
const Query = "GMHA-QUERY-1 "

func LoadKey(dir string) (ed25519.PrivateKey, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "manager-route.seed")
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		b = make([]byte, ed25519.SeedSize)
		rand.Read(b)
		f, e := os.CreateTemp(dir, ".route-*")
		if e != nil {
			return nil, e
		}
		defer os.Remove(f.Name())
		_, e = f.Write(b)
		closeErr := f.Close()
		if e != nil {
			return nil, e
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if e = os.Link(f.Name(), path); e != nil && !os.IsExist(e) {
			return nil, e
		}
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, err
	}
	if len(b) != ed25519.SeedSize {
		return nil, errors.New("invalid manager route key")
	}
	return ed25519.NewKeyFromSeed(b), nil
}

func Public(k ed25519.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(k.Public().(ed25519.PublicKey))
}

type Route struct{ Machine, GRPC, Web string }

func (r Route) Sign(key ed25519.PrivateKey, challenge string) []byte {
	b, _ := json.Marshal(r)
	return append(ed25519.Sign(key, append([]byte(challenge), b...)), b...)
}

func Verify(key, challenge, machine, source string, packet []byte) (Route, bool) {
	var r Route
	pub, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(pub) != ed25519.PublicKeySize || challenge == "" || len(packet) <= ed25519.SignatureSize {
		return r, false
	}
	body := packet[ed25519.SignatureSize:]
	if !ed25519.Verify(pub, append([]byte(challenge), body...), packet[:ed25519.SignatureSize]) || json.Unmarshal(body, &r) != nil {
		return r, false
	}
	host, _, e := net.SplitHostPort(r.GRPC)
	web, _, w := net.SplitHostPort(r.Web)
	return r, e == nil && w == nil && host == source && web == source && r.Machine == machine && net.ParseIP(source).IsPrivate()
}
func Challenge() string {
	var nonce [24]byte
	rand.Read(nonce[:])
	return Query + base64.RawStdEncoding.EncodeToString(nonce[:])
}
func IsQuery(q string) bool { return len(q) == len(Query)+32 && strings.HasPrefix(q, Query) }
