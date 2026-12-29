package middleware

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// Limits are per minute and kept in memory, so each server process counts on
// its own. Move this to a shared store before relying on exact limits across
// several servers.
const rateWindow = time.Minute

type window struct {
	count int
	start time.Time
}

type counter struct {
	mu        sync.Mutex
	windows   map[string]*window
	lastSweep time.Time
}

var requests = &counter{windows: map[string]*window{}, lastSweep: time.Now()}

// Allow counts one event for key and reports whether it is within limit.
func Allow(key string, limit int) bool {
	now := time.Now()
	requests.mu.Lock()
	defer requests.mu.Unlock()
	if now.Sub(requests.lastSweep) > 2*rateWindow {
		for k, w := range requests.windows {
			if now.Sub(w.start) > rateWindow {
				delete(requests.windows, k)
			}
		}
		requests.lastSweep = now
	}
	w := requests.windows[key]
	if w == nil || now.Sub(w.start) >= rateWindow {
		requests.windows[key] = &window{count: 1, start: now}
		return true
	}
	w.count++
	return w.count <= limit
}

var sensitivePaths = map[string]int{
	"/api/v1/auth/login":             10,
	"/api/v1/auth/login-mfa":         10,
	"/api/v1/auth/login-backup-code": 10,
	"/api/v1/auth/register":          5,
	"/api/v1/auth/forgot-password":   5,
	"/api/v1/auth/reset-password":    10,
	"/api/v1/auth/verify-email":      10,
}

// RateLimit applies per-address limits. Signed-in users and API keys have their
// own limits in the auth middleware.
func RateLimit(perMinute int) gin.HandlerFunc {
	if perMinute <= 0 {
		perMinute = 300
	}
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		if strings.HasPrefix(path, "/health") || path == "/metrics" {
			c.Next()
			return
		}
		ip := c.ClientIP()
		ok := Allow("ip:"+ip, perMinute)
		if limit, found := sensitivePaths[path]; ok && found {
			ok = Allow("ip:"+ip+":"+path, limit)
		}
		if !ok {
			c.Header("Retry-After", "60")
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "Too many requests. Please try again in a minute."})
			return
		}
		c.Next()
	}
}
