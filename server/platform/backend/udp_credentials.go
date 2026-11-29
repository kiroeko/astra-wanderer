package backend

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"net/http"
	"os"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// UDPAuthority issues GNS certificates for one host. The private key stays
// in the server process. Clients receive the public authority over HTTPS.
type UDPAuthority struct {
	key  ed25519.PrivateKey
	id   uint64
	root string
}

type UDPCredentials struct {
	Authority   string    `json:"authority"`
	Certificate []byte    `json:"certificate"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func GenerateUDPAuthority(path string) error {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = pem.Encode(file, &pem.Block{Type: "PRIVATE KEY", Bytes: encoded})
	return errors.Join(err, file.Close())
}

func LoadUDPAuthority(path string) (*UDPAuthority, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("provide a GNS Ed25519 PKCS#8 key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("invalid GNS authority key")
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("the GNS authority requires an Ed25519 key")
	}
	public := key.Public().(ed25519.PublicKey)
	digest := sha256.Sum256(public)
	authority := &UDPAuthority{key: key, id: binary.LittleEndian.Uint64(digest[:8])}
	root := authority.sign(public, "", 1577836800, 2147483647)
	authority.root = base64.StdEncoding.EncodeToString(root)
	return authority, nil
}

func UDPHostIdentity(node string) string { return udpIdentity("astra-h-", node) }

func udpIdentity(prefix, principal string) string {
	hash := sha256.Sum256([]byte(principal))
	return prefix + hex.EncodeToString(hash[:10])
}

func (a *UDPAuthority) HostCredentials(request []byte, node string) (UDPCredentials, error) {
	return a.issue(request, UDPHostIdentity(node), 24*time.Hour)
}

func (a *UDPAuthority) issue(request []byte, subject string, ttl time.Duration) (UDPCredentials, error) {
	key, err := requestedUDPKey(request)
	if err != nil {
		return UDPCredentials{}, err
	}
	now := time.Now().UTC().Truncate(time.Second)
	expiry := now.Add(ttl)
	return UDPCredentials{Authority: a.root, ExpiresAt: expiry,
		Certificate: a.sign(key, subject, uint32(now.Add(-time.Minute).Unix()), uint32(expiry.Unix()))}, nil
}

// The field numbers below are the pinned GNS certificate protocol, which is
// independent of Astra's wire.v1 game messages.
func (a *UDPAuthority) sign(key []byte, subject string, created, expires uint32) []byte {
	cert := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 1)
	cert = protowire.AppendBytes(protowire.AppendTag(cert, 2, protowire.BytesType), key)
	cert = protowire.AppendFixed32(protowire.AppendTag(cert, 8, protowire.Fixed32Type), created)
	cert = protowire.AppendFixed32(protowire.AppendTag(cert, 9, protowire.Fixed32Type), expires)
	// The standalone GNS interface uses AppID 0. GNS requires identity
	// certificates to carry an explicit AppID in the handshake.
	cert = protowire.AppendVarint(protowire.AppendTag(cert, 10, protowire.VarintType), 0)
	if subject != "" {
		cert = protowire.AppendString(protowire.AppendTag(cert, 12, protowire.BytesType), "str:"+subject)
	}
	envelope := protowire.AppendBytes(protowire.AppendTag(nil, 4, protowire.BytesType), cert)
	envelope = protowire.AppendFixed64(protowire.AppendTag(envelope, 5, protowire.Fixed64Type), a.id)
	return protowire.AppendBytes(protowire.AppendTag(envelope, 6, protowire.BytesType), ed25519.Sign(a.key, cert))
}

func requestedUDPKey(request []byte) ([]byte, error) {
	if len(request) > 1024 {
		return nil, ErrInvalid
	}
	field, kind, n := protowire.ConsumeTag(request)
	if n < 0 || field != 1 || kind != protowire.BytesType {
		return nil, ErrInvalid
	}
	cert, size := protowire.ConsumeBytes(request[n:])
	if size < 0 || n+size != len(request) {
		return nil, ErrInvalid
	}
	var key []byte
	var keyType uint64
	for len(cert) != 0 {
		field, kind, n := protowire.ConsumeTag(cert)
		if n < 0 {
			return nil, ErrInvalid
		}
		value := cert[n:]
		size := protowire.ConsumeFieldValue(field, kind, value)
		if size < 0 {
			return nil, ErrInvalid
		}
		switch {
		case field == 1 && kind == protowire.VarintType:
			keyType, _ = protowire.ConsumeVarint(value)
		case field == 2 && kind == protowire.BytesType:
			key, _ = protowire.ConsumeBytes(value)
		}
		// The issuer supplies the identity and all scope constraints.
		cert = value[size:]
	}
	if keyType != 1 || len(key) != ed25519.PublicKeySize {
		return nil, ErrInvalid
	}
	return key, nil
}

func (a *API) registerUDPCredentialRoutes() {
	a.Protect("POST /v1/network/udp-certificate", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if forwarded, err := a.routeHost(w, r, r.URL.Query().Get("node")); forwarded || err != nil {
			return err
		}
		if a.udpAuthority == nil {
			return ErrNotFound
		}
		if !a.rooms.LeaseActive() {
			return roomdirectory.ErrUnavailable
		}
		var input struct {
			Request []byte `json:"request"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		credentials, err := a.udpAuthority.issue(input.Request, udpIdentity("astra-c-", user.ID), 15*time.Minute)
		return Respond(w, credentials, err)
	})
}
