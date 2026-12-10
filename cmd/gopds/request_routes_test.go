package main

import (
	"strings"
	"testing"

	"gopds-api/config"

	"github.com/gin-gonic/gin"
	"github.com/go-pg/pg/v10"
)

// requestRoutes lists the registered routes of the book requests, readers'
// and moderators'.
func requestRoutes(engine *gin.Engine) []string {
	var out []string
	for _, r := range engine.Routes() {
		if strings.HasPrefix(r.Path, "/api/requests") || strings.HasPrefix(r.Path, "/api/moderation/requests") {
			out = append(out, r.Method+" "+r.Path)
		}
	}
	return out
}

// While requests.audience is off, not one request route exists in the real
// route table; on, all fourteen do, alongside every other route.
func TestRequestRoutesFollowTheAudience(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previous := cfg
	t.Cleanup(func() { cfg = previous })
	// A pool that is never dialed: registering routes does not query.
	pool := pg.Connect(&pg.Options{Addr: "127.0.0.1:1"})
	t.Cleanup(func() { _ = pool.Close() })

	for _, c := range []struct {
		name string
		conf *config.Config
		want int
	}{
		{"no configuration", nil, 0},
		{"off", &config.Config{Requests: config.RequestsConfig{Audience: config.RequestsAudienceOff}}, 0},
		{"moderators", &config.Config{Requests: config.RequestsConfig{Audience: config.RequestsAudienceModerators}}, 14},
		{"everyone", &config.Config{Requests: config.RequestsConfig{Audience: config.RequestsAudienceEveryone}}, 14},
	} {
		cfg = c.conf
		engine := gin.New()
		setupRoutes(engine, nil, nil, pool, config.AuthorsConfig{})
		if got := requestRoutes(engine); len(got) != c.want {
			t.Errorf("%s: %d request routes %v, want %d", c.name, len(got), got, c.want)
		}
	}
}
