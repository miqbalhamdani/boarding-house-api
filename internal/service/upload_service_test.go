package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/iqbal-hamdani/go-backend/internal/storage"
)

func newUploadSvc(store *stubStore) UploadService {
	return NewUploadService(store, 15*time.Minute)
}

func TestPresignUpload_TenantPaymentProof(t *testing.T) {
	store := &stubStore{}
	svc := newUploadSvc(store)

	res, err := svc.PresignUpload(context.Background(), UploadRoleTenant, "owner-1", "tenant-1", "payment-proof", "image/jpeg")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Isolation: the key must carry the token-derived owner/tenant prefix.
	wantPrefix := "payment-proofs/owners/owner-1/tenants/tenant-1/"
	if !strings.HasPrefix(res.ObjectKey, wantPrefix) {
		t.Fatalf("key %q must start with %q", res.ObjectKey, wantPrefix)
	}
	if !strings.HasSuffix(res.ObjectKey, ".jpg") {
		t.Fatalf("key %q must end with the content type's extension", res.ObjectKey)
	}
	if res.UploadURL == "" || len(res.Fields) == 0 {
		t.Fatalf("result must include the POST url and policy fields: %+v", res)
	}
	if res.MaxSize != storage.MaxProofFileSize {
		t.Fatalf("max size %d, want %d", res.MaxSize, storage.MaxProofFileSize)
	}
	// The policy must be locked to the same key/type/size the result reports.
	if store.presignPostKey != res.ObjectKey || store.presignPostCT != "image/jpeg" ||
		store.presignPostMaxSize != storage.MaxProofFileSize || store.presignPostTTL != 15*time.Minute {
		t.Fatalf("policy conditions not forwarded: %+v", store)
	}
}

func TestPresignUpload_OwnerRoomPhoto(t *testing.T) {
	store := &stubStore{}
	svc := newUploadSvc(store)

	res, err := svc.PresignUpload(context.Background(), UploadRoleOwner, "owner-1", "", "room-photo", "image/png")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantPrefix := "room-photos/owners/owner-1/"
	if !strings.HasPrefix(res.ObjectKey, wantPrefix) {
		t.Fatalf("key %q must start with %q", res.ObjectKey, wantPrefix)
	}
	if !strings.HasSuffix(res.ObjectKey, ".png") {
		t.Fatalf("key %q must end with .png", res.ObjectKey)
	}
}

func TestPresignUpload_UniqueKeysPerCall(t *testing.T) {
	svc := newUploadSvc(&stubStore{})
	a, err := svc.PresignUpload(context.Background(), UploadRoleOwner, "owner-1", "", "image", "image/webp")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	b, err := svc.PresignUpload(context.Background(), UploadRoleOwner, "owner-1", "", "image", "image/webp")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if a.ObjectKey == b.ObjectKey {
		t.Fatalf("keys must be unique per presign call, got %q twice", a.ObjectKey)
	}
}

func TestPresignUpload_RejectsUnknownCategory(t *testing.T) {
	svc := newUploadSvc(&stubStore{})
	if _, err := svc.PresignUpload(context.Background(), UploadRoleOwner, "owner-1", "", "nope", "image/jpeg"); !errors.Is(err, ErrUnknownUploadCategory) {
		t.Fatalf("want ErrUnknownUploadCategory, got %v", err)
	}
}

func TestPresignUpload_RejectsRoleMismatch(t *testing.T) {
	svc := newUploadSvc(&stubStore{})
	// room-photo is owner-only. payment-proof is allowed for both roles, so it is
	// no longer a role-mismatch case — see TestPresignUpload_OwnerPaymentProof.
	if _, err := svc.PresignUpload(context.Background(), UploadRoleTenant, "owner-1", "tenant-1", "room-photo", "image/jpeg"); !errors.Is(err, ErrCategoryNotAllowedForRole) {
		t.Fatalf("tenant requesting room-photo: want ErrCategoryNotAllowedForRole, got %v", err)
	}
}

// Owners presign proofs too, for receipts that arrive out of band. The key has
// no tenant segment, which is what the owner-side submit validator expects.
func TestPresignUpload_OwnerPaymentProof(t *testing.T) {
	svc := newUploadSvc(&stubStore{})
	res, err := svc.PresignUpload(context.Background(), UploadRoleOwner, "owner-1", "", "payment-proof", "image/jpeg")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantPrefix := "payment-proofs/owners/owner-1/"
	if !strings.HasPrefix(res.ObjectKey, wantPrefix) {
		t.Fatalf("key %q must start with %q", res.ObjectKey, wantPrefix)
	}
	if strings.Contains(strings.TrimPrefix(res.ObjectKey, wantPrefix), "/") {
		t.Fatalf("owner proof key must carry no tenant segment: %q", res.ObjectKey)
	}
}

func TestPresignUpload_RejectsDisallowedContentType(t *testing.T) {
	svc := newUploadSvc(&stubStore{})
	for _, ct := range []string{"image/svg+xml", "application/octet-stream", "application/x-msdownload", ""} {
		if _, err := svc.PresignUpload(context.Background(), UploadRoleTenant, "owner-1", "tenant-1", "payment-proof", ct); !errors.Is(err, storage.ErrUnsupportedContentType) {
			t.Fatalf("content type %q: want ErrUnsupportedContentType, got %v", ct, err)
		}
	}
}

func TestPresignUpload_PropagatesStoreError(t *testing.T) {
	svc := newUploadSvc(&stubStore{presignPostErr: errors.New("minio down")})
	if _, err := svc.PresignUpload(context.Background(), UploadRoleTenant, "owner-1", "tenant-1", "payment-proof", "image/jpeg"); err == nil {
		t.Fatal("expected store error to propagate")
	}
}
