package social

import (
	"context"
	"crypto/ed25519"

	"github.com/qiangli/yoke/pkg/social/card"
)

// EnrollDirectoryKey proves possession of signingPriv to the independent
// pretrusted issuer and returns the issuer-signed binding verified against
// issuerPub.
func EnrollDirectoryKey(ctx context.Context, issuerURL, issuerToken, directoryOrigin, person string, issuerPub ed25519.PublicKey, signingPriv ed25519.PrivateKey) (card.SignedEnrollment, error) {
	return card.EnrollDirectoryKey(ctx, issuerURL, issuerToken, directoryOrigin, person, issuerPub, signingPriv)
}

// FetchDirectoryEnrollment retrieves and cryptographically verifies the
// publisher's binding from the buyer's pretrusted independent issuer without
// transmitting any buyer credentials.
func FetchDirectoryEnrollment(ctx context.Context, issuerURL string, issuerPub ed25519.PublicKey, directoryOrigin, person string) (card.SignedEnrollment, error) {
	return card.FetchDirectoryEnrollment(ctx, issuerURL, issuerPub, directoryOrigin, person)
}
