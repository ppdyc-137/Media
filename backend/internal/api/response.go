package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// Envelope 是自有管理 JSON 接口的统一响应包络。
type Envelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
	Warning string `json:"warning,omitempty"`
}

func respondOK(c *gin.Context, data any) {
	c.JSON(http.StatusOK, Envelope{
		Code:    0,
		Message: "ok",
		Data:    data,
	})
}

func respondOKWithWarning(c *gin.Context, data any, warning string) {
	c.JSON(http.StatusOK, Envelope{
		Code:    0,
		Message: "ok",
		Data:    data,
		Warning: warning,
	})
}

func respondError(c *gin.Context, httpStatus int, msg string) {
	c.JSON(httpStatus, Envelope{
		Code:    httpStatus,
		Message: msg,
	})
}
