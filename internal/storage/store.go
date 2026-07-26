// Package storage provides a private object-storage abstraction for
// payment-proof files (Module 10). Proof binaries are never stored in
// PostgreSQL; only the object key is persisted. Viewers receive short-lived
// presigned URLs rather than public links.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// MaxProofFileSize bounds a single uploaded proof file (5 MB).
const MaxProofFileSize = 5 * 1024 * 1024

// Top-level folders inside the shared application bucket. The upload category
// selects the folder, so every kind of file gets its own tree and unrelated
// objects never land under payment-proofs/. These names are part of the stored
// object keys: renaming one orphans the keys already persisted in the database.
const (
	FolderPaymentProofs = "payment-proofs"
	FolderRoomPhotos    = "room-photos"
	FolderImages        = "images"
)

// Validation errors, mapped by callers to VALIDATION_ERROR responses.
var (
	ErrUnsupportedContentType = errors.New("unsupported file type: only JPEG, PNG and WebP images are allowed")
	ErrFileTooLarge           = errors.New("file exceeds the 5MB maximum size")
	ErrEmptyFile              = errors.New("file is empty")
	// ErrObjectNotFound is returned by Stat when the key does not exist.
	ErrObjectNotFound = errors.New("object not found")
)

// allowedProofContentTypes maps an accepted sniffed MIME type to the file
// extension used when building the object key. This is an allow-list: any
// content type not present here (SVG, executables, octet-stream, …) is
// rejected by default.
var allowedProofContentTypes = map[string]string{
	"image/jpeg": "jpg",
	"image/png":  "png",
	"image/webp": "webp",
}

// ObjectInfo describes an existing object, as reported by Stat.
type ObjectInfo struct {
	Size        int64
	ContentType string
}

// Store is the private object-storage dependency the upload and manual-payment
// modules rely on.
type Store interface {
	// Put uploads content under key with the given content type.
	Put(ctx context.Context, key string, content io.Reader, size int64, contentType string) error
	// PresignGet returns a short-lived signed URL for viewing the object.
	PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
	// PresignPost returns a browser-usable POST URL and form fields locked to an
	// exact key, exact content type and a 1..maxSize byte length range, so the
	// frontend can upload directly to the object store without credentials.
	PresignPost(ctx context.Context, key, contentType string, maxSize int64, ttl time.Duration) (url string, fields map[string]string, err error)
	// Stat returns size and content type for an existing object, or
	// ErrObjectNotFound when the key does not exist.
	Stat(ctx context.Context, key string) (*ObjectInfo, error)
	// Remove best-effort deletes an object (used to clean up an orphaned row
	// when an upload fails after the DB insert).
	Remove(ctx context.Context, key string) error
}

// ExtensionForContentType returns the object-key extension for an allowed image
// content type. The allow-list is the same one DetectAndValidate enforces:
// anything not present (SVG, executables, octet-stream, …) is rejected.
func ExtensionForContentType(contentType string) (string, bool) {
	ext, ok := allowedProofContentTypes[contentType]
	return ext, ok
}

// AllowedContentType reports whether contentType is in the image allow-list.
func AllowedContentType(contentType string) bool {
	_, ok := allowedProofContentTypes[contentType]
	return ok
}

// DetectAndValidate sniffs the real content type from the file bytes (never the
// client-supplied filename or Content-Type header) and validates size and type.
// It returns the extension and canonical content type to use for the object.
//
// Content sniffing is the single enforcement point for "verify file content,
// not filename" and "reject SVG and executables": because the check is an
// allow-list, anything that does not sniff to an accepted image type is
// rejected regardless of how it is labelled.
func DetectAndValidate(content []byte) (ext string, contentType string, err error) {
	if len(content) == 0 {
		return "", "", ErrEmptyFile
	}
	if len(content) > MaxProofFileSize {
		return "", "", ErrFileTooLarge
	}

	ct := detectContentType(content)
	ext, ok := allowedProofContentTypes[ct]
	if !ok {
		return "", "", ErrUnsupportedContentType
	}
	return ext, ct, nil
}

// detectContentType returns the sniffed MIME type. It falls back to a RIFF/WEBP
// magic-byte check because Go's net/http.DetectContentType does not recognise
// WebP on all versions (it returns application/octet-stream instead).
func detectContentType(content []byte) string {
	if isWebP(content) {
		return "image/webp"
	}
	return http.DetectContentType(content)
}

// isWebP reports whether content begins with the RIFF....WEBP container header.
func isWebP(content []byte) bool {
	return len(content) >= 12 &&
		string(content[0:4]) == "RIFF" &&
		string(content[8:12]) == "WEBP"
}

// OwnerUploadKey builds the server-generated key for an owner upload. folder is
// the category's top-level folder (see FolderPaymentProofs and friends). The
// caller's original filename is never used; id is a server-generated UUID so
// keys cannot be guessed or overwritten.
//
//	{folder}/owners/{owner_id}/{id}.{ext}
func OwnerUploadKey(folder, ownerID, id, ext string) string {
	return fmt.Sprintf("%s/owners/%s/%s.%s", folder, ownerID, id, ext)
}

// TenantUploadKey builds the server-generated key for a tenant upload. The
// token-derived owner/tenant prefix is the isolation guarantee: a tenant can
// only ever be issued (and later reference) keys under their own prefix.
//
//	{folder}/owners/{owner_id}/tenants/{tenant_id}/{id}.{ext}
func TenantUploadKey(folder, ownerID, tenantID, id, ext string) string {
	return fmt.Sprintf("%s/owners/%s/tenants/%s/%s.%s", folder, ownerID, tenantID, id, ext)
}
