package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/iqbal-hamdani/go-backend/internal/storage"
)

// UploadRole identifies which kind of authenticated caller is requesting a
// presigned upload. It is always derived from the route's auth middleware,
// never from the request body.
type UploadRole string

const (
	UploadRoleOwner  UploadRole = "owner"
	UploadRoleTenant UploadRole = "tenant"
)

// Domain errors for the upload module, mapped to VALIDATION_ERROR by handlers.
var (
	ErrUnknownUploadCategory     = errors.New("unknown upload category")
	ErrCategoryNotAllowedForRole = errors.New("upload category is not allowed for this caller")
)

// uploadCategory describes one allowed kind of direct upload. All categories
// currently share the image allow-list enforced via the presigned POST policy's
// exact content-type condition.
type uploadCategory struct {
	// folder is the category's top-level folder in the shared bucket. It is the
	// first segment of every object key issued for this category.
	folder  string
	roles   map[UploadRole]bool
	maxSize int64
}

// uploadCategories is the allow-list of categories the API will presign. Each
// category maps to its own top-level folder in the shared bucket, so proofs,
// room photos and generic images never mix in one tree.
var uploadCategories = map[string]uploadCategory{
	// Owners may presign a proof too: they record payments on a tenant's behalf
	// when the receipt arrives out of band (WhatsApp, in person). An owner key
	// has no tenant segment, so it is validated by its own rule on submit.
	"payment-proof": {folder: storage.FolderPaymentProofs, roles: map[UploadRole]bool{UploadRoleTenant: true, UploadRoleOwner: true}, maxSize: storage.MaxProofFileSize},
	"room-photo":    {folder: storage.FolderRoomPhotos, roles: map[UploadRole]bool{UploadRoleOwner: true}, maxSize: storage.MaxProofFileSize},
	"image":         {folder: storage.FolderImages, roles: map[UploadRole]bool{UploadRoleOwner: true, UploadRoleTenant: true}, maxSize: storage.MaxProofFileSize},
}

// PresignUploadResult is everything the frontend needs to upload one file
// directly to the object store: POST url + policy form fields (sent as
// multipart fields before the file), plus the key to reference afterwards.
type PresignUploadResult struct {
	ObjectKey string            `json:"object_key"`
	UploadURL string            `json:"upload_url"`
	Fields    map[string]string `json:"fields"`
	ExpiresAt time.Time         `json:"expires_at"`
	MaxSize   int64             `json:"max_size_bytes"`
}

// UploadService issues presigned POST policies for direct-to-storage uploads.
type UploadService interface {
	// PresignUpload validates the category/content type for the caller and
	// returns a short-lived POST policy locked to a server-generated key.
	// ownerID is always the token-derived owner; tenantID is set only for
	// tenant callers.
	PresignUpload(ctx context.Context, role UploadRole, ownerID, tenantID, category, contentType string) (*PresignUploadResult, error)
}

type uploadService struct {
	store storage.Store
	ttl   time.Duration
	now   func() time.Time
}

// NewUploadService wires the service to the object store with the presign TTL.
func NewUploadService(store storage.Store, ttl time.Duration) UploadService {
	return &uploadService{store: store, ttl: ttl, now: time.Now}
}

func (s *uploadService) PresignUpload(ctx context.Context, role UploadRole, ownerID, tenantID, category, contentType string) (*PresignUploadResult, error) {
	cat, ok := uploadCategories[category]
	if !ok {
		return nil, ErrUnknownUploadCategory
	}
	if !cat.roles[role] {
		return nil, ErrCategoryNotAllowedForRole
	}

	ext, ok := storage.ExtensionForContentType(contentType)
	if !ok {
		return nil, storage.ErrUnsupportedContentType
	}

	id := uuid.NewString()
	var key string
	switch role {
	case UploadRoleTenant:
		key = storage.TenantUploadKey(cat.folder, ownerID, tenantID, id, ext)
	default:
		key = storage.OwnerUploadKey(cat.folder, ownerID, id, ext)
	}

	url, fields, err := s.store.PresignPost(ctx, key, contentType, cat.maxSize, s.ttl)
	if err != nil {
		return nil, err
	}

	return &PresignUploadResult{
		ObjectKey: key,
		UploadURL: url,
		Fields:    fields,
		ExpiresAt: s.now().UTC().Add(s.ttl),
		MaxSize:   cat.maxSize,
	}, nil
}
