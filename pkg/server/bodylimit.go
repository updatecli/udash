package server

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// maxRequestBodySize is the largest body accepted by any endpoint but the one
// publishing pipeline reports. Searches and acknowledgements are a few kilobytes.
const maxRequestBodySize int64 = 1 << 20

// ErrRequestTooLarge is returned when a request body exceeds what the endpoint accepts.
const ErrRequestTooLarge = "request body too large"

// limitRequestBody caps how much of a request body the handlers may read, so that
// nobody, authenticated or not, can make the server buffer an arbitrarily large body.
//
// It must be installed before the routes are registered: gin only applies global
// middleware to the routes added after it.
func limitRequestBody(maxReportSize int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		limit := maxRequestBodySize
		if c.Request.Method == http.MethodPost && c.FullPath() == APIPrefix+"/pipeline/reports" {
			limit = maxReportSize
		}

		// A declared length is refused upfront, with a status saying why. A chunked
		// body has no declared length, so the reader enforces the same cap as it goes.
		if c.Request.ContentLength > limit {
			c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{errMessageType: ErrRequestTooLarge})
			return
		}

		if c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		}

		c.Next()
	}
}
