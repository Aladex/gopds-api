package api

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"gopds-api/database"
	"gopds-api/internal/uploadstore"
	"gopds-api/models"
	"gopds-api/services"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// The reader for uploads (plan Task 7.2): the catalog reader's three routes
// under the uploads group. The caller is resolved and authorized against the
// database before the preview service, and so its cache, is asked anything:
// the uploader for their own readable upload, a moderator (by the token's
// claim) for any upload with an artifact; anyone else gets the 404 a
// missing id gets. Refusals and answers are the catalog reader's.

// UploadPreviewService reads uploads' artifacts as previews.
type UploadPreviewService interface {
	LoadUpload(ctx context.Context, subj services.UploadPreviewSubject) ([]byte, error)
	ChunkUpload(ctx context.Context, subj services.UploadPreviewSubject, revision string, index int) ([]byte, error)
	ImageUpload(ctx context.Context, subj services.UploadPreviewSubject, revision string,
		ordinal int) ([]byte, string, error)
}

func (h *UploadsAPI) setupPreviewRoutes(g gin.IRouter) {
	g.GET("/:id/preview", h.previewManifest)
	g.GET("/:id/preview/chunk/:n", h.previewChunk)
	g.GET(models.UploadPreviewImageRoutePattern, h.previewImage)
}

// readerOf resolves :id as an upload the caller may read in the reader.
func (h *UploadsAPI) readerOf(c *gin.Context) (*models.Upload, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		uploadAbort(c, http.StatusNotFound, uploadCodeNotFound)
		return nil, false
	}
	ctx := c.Request.Context()
	up, err := database.GetOwnUpload(ctx, h.db, id, c.GetInt64("user_id"))
	readable := err == nil && models.OwnerMayRead(up)
	if errors.Is(err, database.ErrUploadNotFound) && c.GetBool("is_moderator") {
		up, err = database.GetUploadForModeration(ctx, h.db, id)
		readable = err == nil && up.ArtifactGeneration() != nil
	}
	if err != nil && !errors.Is(err, database.ErrUploadNotFound) {
		h.unavailable(c, "reading an upload for the reader", err)
		return nil, false
	}
	if !readable {
		uploadAbort(c, http.StatusNotFound, uploadCodeNotFound)
		return nil, false
	}
	return up, true
}

// previewSubject is the authorized upload's FB2 as the preview reads it.
func (h *UploadsAPI) previewSubject(c *gin.Context) (services.UploadPreviewSubject, bool) {
	up, ok := h.readerOf(c)
	if !ok {
		return services.UploadPreviewSubject{}, false
	}
	if h.preview == nil {
		uploadAbort(c, http.StatusServiceUnavailable, uploadCodeUnavailable)
		return services.UploadPreviewSubject{}, false
	}
	kind, _ := up.ArtifactKind(uploadFormatFB2)
	gen := *up.ArtifactGeneration()
	obj, err := database.UploadArtifact(c.Request.Context(), h.db, up.ID, kind, gen)
	if errors.Is(err, database.ErrUploadNotFound) {
		uploadAbort(c, http.StatusNotFound, uploadCodeNotFound)
		return services.UploadPreviewSubject{}, false
	}
	if err != nil {
		h.unavailable(c, "reading an artifact for the reader", err)
		return services.UploadPreviewSubject{}, false
	}
	var owner int64
	if up.UploaderID != nil {
		owner = *up.UploaderID
	}
	key := h.store.Key(obj.ObjectKey)
	return services.UploadPreviewSubject{PublicID: up.PublicID, Generation: gen, OwnerID: owner,
		Fingerprint: hex.EncodeToString(obj.SHA256),
		Load: func(ctx context.Context, maxBytes int64) ([]byte, error) {
			data, readErr := h.store.Read(ctx, key, maxBytes)
			if errors.Is(readErr, uploadstore.ErrObjectTooLarge) {
				return nil, fmt.Errorf("%w: %w", services.ErrFB2TooLarge, readErr)
			}
			return data, readErr
		}}, true
}

// previewManifest godoc
// @Summary Open an upload in the reader
// @Description The preview manifest with the first portion inline, for the uploader or a moderator
// @Tags uploads
// @Produce json
// @Param id path string true "Upload id"
// @Success 200 {object} models.PreviewManifestResponse
// @Failure 404 {object} httputil.HTTPError
// @Failure 503 {object} httputil.HTTPError
// @Router /api/uploads/{id}/preview [get]
func (h *UploadsAPI) previewManifest(c *gin.Context) {
	setNoCacheHeaders(c)
	subj, ok := h.previewSubject(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	manifestJSON, err := h.preview.LoadUpload(ctx, subj)
	if err != nil {
		mapPreviewError(c, err)
		return
	}
	var manifest services.PreviewManifest
	if uerr := json.Unmarshal(manifestJSON, &manifest); uerr != nil {
		mapPreviewError(c, fmt.Errorf("preview: cached manifest is unreadable: %w", uerr))
		return
	}
	first, err := h.preview.ChunkUpload(ctx, subj, manifest.Revision, 0)
	if err != nil {
		mapPreviewError(c, err)
		return
	}
	c.JSON(http.StatusOK, models.PreviewManifestResponse{Revision: manifest.Revision,
		ChunkCount: manifest.ChunkCount, TOC: convertTOC(manifest.TOC), Images: convertImages(manifest.Images),
		FirstChunk: string(first)})
}

// previewChunk godoc
// @Summary One portion of an upload in the reader
// @Tags uploads
// @Produce json
// @Param id path string true "Upload id"
// @Param n path int true "Portion"
// @Param revision query string true "Revision of the manifest"
// @Success 200 {object} models.PreviewChunkResponse
// @Failure 404 {object} httputil.HTTPError
// @Failure 410 {object} httputil.HTTPError
// @Router /api/uploads/{id}/preview/chunk/{n} [get]
func (h *UploadsAPI) previewChunk(c *gin.Context) {
	setNoCacheHeaders(c)
	subj, ok := h.previewSubject(c)
	if !ok {
		return
	}
	index, err := strconv.Atoi(c.Param("n"))
	if err != nil {
		uploadAbort(c, http.StatusBadRequest, uploadCodeInvalid)
		return
	}
	chunk, err := h.preview.ChunkUpload(c.Request.Context(), subj, c.Query("revision"), index)
	if err != nil {
		mapPreviewError(c, err)
		return
	}
	c.JSON(http.StatusOK, models.PreviewChunkResponse{Chunk: string(chunk)})
}

// previewImage godoc
// @Summary One picture of an upload in the reader
// @Tags uploads
// @Produce octet-stream
// @Param id path string true "Upload id"
// @Param n path int true "Picture"
// @Param revision query string true "Revision of the manifest"
// @Param g query int true "Artifact generation"
// @Success 200 {file} file
// @Failure 404 {object} httputil.HTTPError
// @Failure 410 {object} httputil.HTTPError
// @Router /api/uploads/{id}/preview/image/{n} [get]
func (h *UploadsAPI) previewImage(c *gin.Context) {
	setNoCacheHeaders(c)
	subj, ok := h.previewSubject(c)
	if !ok {
		return
	}
	ordinal, err := strconv.Atoi(c.Param("n"))
	if err != nil {
		uploadAbort(c, http.StatusBadRequest, uploadCodeInvalid)
		return
	}
	// A picture of another generation belongs to a book the upload no
	// longer serves.
	if gen, genErr := strconv.ParseInt(c.Query("g"), 10, 64); genErr != nil || gen != subj.Generation {
		mapPreviewError(c, fmt.Errorf("%w: generation %q, current is %d", services.ErrRevisionStale, c.Query("g"),
			subj.Generation))
		return
	}
	payload, mime, err := h.preview.ImageUpload(c.Request.Context(), subj, c.Query("revision"), ordinal)
	if err != nil {
		mapPreviewError(c, err)
		return
	}
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, mime, payload)
}
