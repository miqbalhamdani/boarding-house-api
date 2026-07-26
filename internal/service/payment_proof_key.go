package service

import (
	"fmt"
	"strings"

	"github.com/iqbal-hamdani/go-backend/internal/storage"
)

// Proof object keys are the isolation guarantee for uploaded files: the bytes go
// straight to the object store via a presigned POST, so the only thing the API
// gets to check is that the key the client hands back sits under the prefix its
// own token would have produced. These validators are that check — treat them as
// security code and change them only with tests in hand.

// validateTenantProofObjectKey enforces that key matches exactly
// payment-proofs/owners/{ownerID}/tenants/{tenantID}/{name}.{ext} with the
// token-derived IDs — the shape /tenant/uploads/presign issues.
func validateTenantProofObjectKey(key, ownerID, tenantID string) error {
	return validateProofKeyUnderPrefix(key,
		fmt.Sprintf("%s/owners/%s/tenants/%s/", storage.FolderPaymentProofs, ownerID, tenantID))
}

// validateOwnerProofObjectKey enforces that key matches exactly
// payment-proofs/owners/{ownerID}/{name}.{ext} — the shape /owner/uploads/presign
// issues. Because the single-segment rule below rejects any remaining slash, a
// tenant-scoped key (…/{ownerID}/tenants/…) does not satisfy this prefix even
// though it starts with it.
func validateOwnerProofObjectKey(key, ownerID string) error {
	return validateProofKeyUnderPrefix(key,
		fmt.Sprintf("%s/owners/%s/", storage.FolderPaymentProofs, ownerID))
}

// validateProofKeyUnderPrefix requires key to be prefix plus exactly one path
// segment with an allow-listed image extension. Anything else (another owner's
// or tenant's prefix, another category's folder, traversal, extra segments) is
// rejected.
func validateProofKeyUnderPrefix(key, prefix string) error {
	name, ok := strings.CutPrefix(key, prefix)
	if !ok || name == "" || strings.Contains(name, "/") || strings.Contains(name, "..") {
		return ErrInvalidProofObjectKey
	}
	base, ext, ok := strings.Cut(name, ".")
	if !ok || base == "" || !allowedProofExtension(ext) {
		return ErrInvalidProofObjectKey
	}
	return nil
}

// allowedProofExtension mirrors the storage allow-list's extensions.
func allowedProofExtension(ext string) bool {
	switch ext {
	case "jpg", "png", "webp":
		return true
	}
	return false
}
