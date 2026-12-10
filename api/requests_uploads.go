package api

import (
	"errors"
	"net/http"

	"gopds-api/database"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// codeUploadSent refuses a link to an upload already sent for review.
const codeUploadSent = "upload_sent"

// resultLinked answers a link made.
const resultLinked = "linked"

// linkUpload is «У меня есть файл»: the caller links one of their own uploads
// to an open request, while the upload is still receiving, processing or a
// draft (plan Phase 5, review 09.12 A2). Another user's upload is not found.
func (h *RequestsAPI) linkUpload(c *gin.Context) {
	id, ok := publicID(c)
	if !ok {
		return
	}
	var b struct {
		UploadID string `json:"upload_id"`
	}
	if err := c.ShouldBindJSON(&b); err != nil {
		abortCode(c, http.StatusBadRequest, codeInvalid)
		return
	}
	upload, err := uuid.Parse(b.UploadID)
	if err != nil {
		abortCode(c, http.StatusNotFound, codeNotFound)
		return
	}
	err = database.LinkUpload(c.Request.Context(), h.db, id, c.GetInt64("user_id"), upload)
	switch {
	case err == nil:
		c.JSON(http.StatusCreated, gin.H{jsonKeyResult: resultLinked})
	case errors.Is(err, database.ErrUploadNotFound):
		abortCode(c, http.StatusNotFound, codeNotFound)
	case errors.Is(err, database.ErrUploadSent):
		abortCode(c, http.StatusConflict, codeUploadSent)
	default:
		requestError(c, err)
	}
}
