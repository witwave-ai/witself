package trust

import (
	"bytes"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/hex"
	"encoding/pem"
	"slices"
)

// maxEmbeddedRootBytes is the component-set owner's limit for a public key file.
const maxEmbeddedRootBytes = 8192

// embeddedProductionRoot is the owner's production root: one public key block,
// checked in by the owner. The matching private key never leaves its device.
//
//go:embed production_root.txt
var embeddedProductionRoot string

// rootPurpose fixes which keys parseEmbeddedRoot may accept. The zero value is
// not a purpose and refuses.
type rootPurpose uint8

const (
	rootPurposeProduction rootPurpose = iota + 1
	// rootPurposeRehearsal admits the committed fixtures to tests of the parser.
	// Neither production provider uses it.
	rootPurposeRehearsal
)

// CheckedProductionRoots returns the production root compiled into this build.
// An input of exactly zero bytes gives nil and no error. One valid key gives a
// new slice. Any other input gives no roots and ReasonInvalidKey.
//
// A caller that can continue without a production root must use this function
// and stop on its error: ProductionRoots cannot tell a refused input from an
// empty one.
func CheckedProductionRoots() ([]PublicKey, error) {
	return parseEmbeddedRoot(rootPurposeProduction, []byte(embeddedProductionRoot))
}

// parseEmbeddedRoot accepts zero bytes or one canonical RSA-3072 PUBLIC KEY
// block. It repairs nothing, and every refusal is the same value-free reason.
func parseEmbeddedRoot(purpose rootPurpose, raw []byte) ([]PublicKey, error) {
	if purpose != rootPurposeProduction && purpose != rootPurposeRehearsal {
		return nil, ReasonInvalidKey
	}
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > maxEmbeddedRootBytes {
		return nil, ReasonInvalidKey
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "PUBLIC KEY" || len(block.Headers) != 0 || !bytes.Equal(raw, pem.EncodeToMemory(block)) {
		return nil, ReasonInvalidKey
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	key, ok := parsed.(*rsa.PublicKey)
	if err != nil || !ok {
		return nil, ReasonInvalidKey
	}
	root, err := PublicKeyFromRSA(key)
	digest := sha256.Sum256(block.Bytes)
	if err != nil || root.KeyID != hex.EncodeToString(digest[:]) {
		return nil, ReasonInvalidKey
	}
	if ids := rehearsalKeyIDs(); purpose == rootPurposeProduction && slices.Contains(ids[:], digest) {
		return nil, ReasonInvalidKey
	}
	return []PublicKey{root}, nil
}

// rehearsalKeyIDs returns the public SPKI digests of the committed rehearsal
// fixtures. Their private keys are public, so none may be a production root.
// The trust ceremony refuses the same five.
func rehearsalKeyIDs() [5][sha256.Size]byte {
	return [5][sha256.Size]byte{
		{0x67, 0xfb, 0x19, 0x6d, 0x0f, 0x7b, 0x25, 0xad, 0x22, 0xd9, 0x01, 0x63, 0x30, 0xbc, 0xaf, 0x53, 0x8f, 0xa8, 0xc3, 0x4d, 0xff, 0x29, 0x22, 0x08, 0xce, 0x7c, 0x7a, 0x03, 0xba, 0x43, 0x73, 0x5c},
		{0xe6, 0xed, 0xbb, 0x23, 0x41, 0x7b, 0xe7, 0xfa, 0x0a, 0xcb, 0x20, 0x6b, 0x07, 0x43, 0xe9, 0x20, 0xce, 0x39, 0xeb, 0x93, 0x4d, 0x43, 0x8b, 0x49, 0x96, 0xe6, 0x86, 0xe8, 0xba, 0x5a, 0x80, 0x3d},
		{0x57, 0xb9, 0x7d, 0xaf, 0xb8, 0x0a, 0x61, 0xbd, 0xcb, 0x15, 0x31, 0x51, 0xf8, 0x65, 0xb4, 0x0e, 0x5a, 0xb8, 0xb8, 0xd2, 0x27, 0xd3, 0xb0, 0x82, 0x93, 0x6c, 0xc9, 0xe1, 0x01, 0x89, 0x10, 0xdf},
		{0x78, 0xf0, 0xb6, 0x82, 0x01, 0x0a, 0x64, 0x73, 0x8b, 0x5e, 0xa4, 0x52, 0xb4, 0xc2, 0x31, 0x7b, 0x58, 0x9e, 0x97, 0xfb, 0x1f, 0xdf, 0xb9, 0x67, 0xa4, 0x3f, 0xa7, 0xb0, 0x54, 0xa4, 0x4c, 0x84},
		{0x15, 0x9f, 0xa7, 0x08, 0xa0, 0xd0, 0xa2, 0x3d, 0xc9, 0x47, 0xcf, 0x9e, 0xe8, 0xe0, 0xe8, 0x0e, 0xfa, 0x05, 0x16, 0xc4, 0xdd, 0xfe, 0xaa, 0xa9, 0x83, 0x9e, 0x7b, 0x43, 0x8a, 0x95, 0x05, 0x66},
	}
}
