package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// CORS allows the configured origin(s) plus, for Cloudflare Pages projects, any
// preview subdomain of them (every deploy gets a new hashed subdomain).
// Configured origins are normalized (spaces and trailing slashes trimmed).
func CORS(allowedOrigin string) gin.HandlerFunc {
	var allow []string
	for _, a := range strings.Split(allowedOrigin, ",") {
		if a = strings.TrimRight(strings.TrimSpace(a), "/"); a != "" {
			allow = append(allow, a)
		}
	}
	return func(c *gin.Context) {
		h := c.Writer.Header()
		if origin := c.GetHeader("Origin"); origin != "" {
			req := strings.TrimRight(origin, "/")
			for _, a := range allow {
				if a == "*" || a == req || IsPagesPreview(req, a) {
					h.Set("Access-Control-Allow-Origin", origin)
					h.Add("Vary", "Origin")
					break
				}
			}
		}
		h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-DriftWatch-Secret, X-DriftWatch-Agent-Key")
		h.Set("Access-Control-Max-Age", "300")
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// IsPagesPreview reports whether reqOrigin is a Cloudflare Pages preview
// subdomain of the allowed production origin: an allowed
// "https://driftwatch.pages.dev" also accepts "https://247bc5d9.driftwatch.pages.dev".
func IsPagesPreview(reqOrigin, allowed string) bool {
	const scheme = "https://"
	if !strings.HasPrefix(allowed, scheme) || !strings.HasPrefix(reqOrigin, scheme) {
		return false
	}
	host := strings.TrimPrefix(allowed, scheme)
	if !strings.HasSuffix(host, ".pages.dev") {
		return false
	}
	return strings.HasSuffix(reqOrigin, "."+host)
}
