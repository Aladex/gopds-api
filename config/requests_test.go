package config

import (
	"strings"
	"testing"
	"time"
)

// Requests ship dark: with nothing configured the section is off, admits no
// one, and carries the values the plan pins.
func TestRequestsDefaultsOff(t *testing.T) {
	isolate(t)
	withEnv(t, requiredEnv)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Requests
	if r.Enabled() || r.Admits(true) || r.Admits(false) {
		t.Fatalf("requests are on by default: %+v", r)
	}
	want := RequestsConfig{
		Audience: RequestsAudienceOff, OpenPerUser: 10, NewPerDay: 3, MatchPoll: time.Minute,
		MatchGiveUp: 168 * time.Hour, MatchSweepEvery: 6 * time.Hour, AppearedWindow: 720 * time.Hour,
		MailPerUserPerDay: 5, TitleOnlyMatches: true,
	}
	if r != want {
		t.Fatalf("defaults\n got %+v\nwant %+v", r, want)
	}
}

func TestRequestsAudienceValues(t *testing.T) {
	for _, tc := range []struct {
		audience        string
		moderator, user bool
	}{
		{"moderators", true, false},
		{"everyone", true, true},
	} {
		t.Run(tc.audience, func(t *testing.T) {
			isolate(t)
			withEnv(t, requiredEnv, map[string]string{"GOPDS_REQUESTS_AUDIENCE": tc.audience})
			cfg, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			r := cfg.Requests
			if !r.Enabled() || r.Admits(true) != tc.moderator || r.Admits(false) != tc.user {
				t.Fatalf("%s: enabled=%v moderator=%v user=%v", tc.audience, r.Enabled(), r.Admits(true),
					r.Admits(false))
			}
		})
	}
	for _, bad := range []map[string]string{
		{"GOPDS_REQUESTS_AUDIENCE": "all"},
		{"GOPDS_REQUESTS_OPEN_PER_USER": "0"},
		{"GOPDS_REQUESTS_MATCH_SWEEP_EVERY": "-1s"},
	} {
		isolate(t)
		withEnv(t, requiredEnv, bad)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "requests.") {
			t.Errorf("%v: %v, want a requests error", bad, err)
		}
	}
	isolate(t)
	withEnv(t, requiredEnv, map[string]string{"GOPDS_REQUESTS_TITLE_ONLY_MATCHES": "false",
		"GOPDS_REQUESTS_NEW_PER_DAY": "7"})
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Requests.TitleOnlyMatches || cfg.Requests.NewPerDay != 7 {
		t.Errorf("environment not read: %+v", cfg.Requests)
	}
}
