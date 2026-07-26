package handler

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/iqbal-hamdani/go-backend/internal/server/middleware"
	"github.com/iqbal-hamdani/go-backend/internal/service"
	"github.com/iqbal-hamdani/go-backend/internal/storage"
	"github.com/iqbal-hamdani/go-backend/pkg/auth"
	"github.com/iqbal-hamdani/go-backend/pkg/response"
)

// UploadHandler exposes the presigned direct-upload endpoints for both the
// owner and tenant portals. The frontend POSTs the returned fields + file
// straight to the object store; the backend never proxies file bytes.
type UploadHandler struct {
	svc service.UploadService
	mgr *auth.Manager
}

// NewUploadHandler constructs an UploadHandler.
func NewUploadHandler(svc service.UploadService, mgr *auth.Manager) *UploadHandler {
	return &UploadHandler{svc: svc, mgr: mgr}
}

// Register attaches owner and tenant routes to the given router group.
func (h *UploadHandler) Register(rg *gin.RouterGroup) {
	owner := rg.Group("/owner")
	owner.Use(middleware.RequireOwner(h.mgr))
	owner.POST("/uploads/presign", h.PresignOwner)

	tenant := rg.Group("/tenant")
	tenant.Use(middleware.RequireTenant(h.mgr))
	tenant.POST("/uploads/presign", h.PresignTenant)
}

// PresignUploadRequest is the JSON body for POST .../uploads/presign.
type PresignUploadRequest struct {
	Category    string `json:"category"     binding:"required"`
	ContentType string `json:"content_type" binding:"required"`
}

func (h *UploadHandler) PresignOwner(c *gin.Context) {
	ownerID := middleware.OwnerIDFromContext(c)
	h.presign(c, service.UploadRoleOwner, ownerID, "")
}

func (h *UploadHandler) PresignTenant(c *gin.Context) {
	tenantID := middleware.TenantIDFromContext(c)
	ownerID := middleware.TenantOwnerIDFromContext(c)
	h.presign(c, service.UploadRoleTenant, ownerID, tenantID)
}

func (h *UploadHandler) presign(c *gin.Context, role service.UploadRole, ownerID, tenantID string) {
	var in PresignUploadRequest
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Error(c, http.StatusBadRequest, response.CodeValidation, "category and content_type are required", nil)
		return
	}

	result, err := h.svc.PresignUpload(c.Request.Context(), role, ownerID, tenantID, in.Category, in.ContentType)
	switch {
	case errors.Is(err, service.ErrUnknownUploadCategory),
		errors.Is(err, service.ErrCategoryNotAllowedForRole),
		errors.Is(err, storage.ErrUnsupportedContentType):
		response.Error(c, http.StatusBadRequest, response.CodeValidation, err.Error(), nil)
	case err != nil:
		response.Error(c, http.StatusInternalServerError, response.CodeInternal, "could not create upload URL", nil)
	default:
		response.Success(c, http.StatusOK, result, "Upload URL created")
	}
}
