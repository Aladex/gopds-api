package config

import (
	"time"

	"github.com/spf13/viper"
)

// Who may file and vote on book requests (requests.audience). Off, no route
// exists and the matcher and the mailer do not start.
const (
	RequestsAudienceOff        = "off"
	RequestsAudienceModerators = "moderators"
	RequestsAudienceEveryone   = "everyone"
)

// RequestsConfig is the book requests section («Мам, купи», plan
// 2026-12-09-mom-buy).
type RequestsConfig struct {
	// Audience is off, moderators or everyone.
	Audience string `mapstructure:"audience" yaml:"audience"`
	// OpenPerUser bounds a reader's open filed requests; NewPerDay their new
	// requests in any 24 hours. Votes count toward neither.
	OpenPerUser int `mapstructure:"open_per_user" yaml:"open_per_user"`
	NewPerDay   int `mapstructure:"new_per_day" yaml:"new_per_day"`
	// MatchPoll paces the matcher; MatchGiveUp is how long a marked book may
	// stay unmatchable before its mark is retired; MatchSweepEvery how often
	// the sweep re-checks every open request.
	MatchPoll       time.Duration `mapstructure:"match_poll" yaml:"match_poll"`
	MatchGiveUp     time.Duration `mapstructure:"match_give_up" yaml:"match_give_up"`
	MatchSweepEvery time.Duration `mapstructure:"match_sweep_every" yaml:"match_sweep_every"`
	// AppearedWindow is how long a request stays in the «Появились» tab.
	AppearedWindow time.Duration `mapstructure:"appeared_window" yaml:"appeared_window"`
	// MailPerUserPerDay bounds the request mails one reader gets a day.
	MailPerUserPerDay int `mapstructure:"mail_per_user_per_day" yaml:"mail_per_user_per_day"`
	// TitleOnlyMatches lets the matcher propose by title alone for a request
	// without an author.
	TitleOnlyMatches bool `mapstructure:"title_only_matches" yaml:"title_only_matches"`
}

// Enabled reports whether anyone may file requests.
func (c *RequestsConfig) Enabled() bool {
	return c.Audience == RequestsAudienceModerators || c.Audience == RequestsAudienceEveryone
}

// Admits reports whether a user may file and vote.
func (c *RequestsConfig) Admits(isModerator bool) bool {
	return c.Audience == RequestsAudienceEveryone || (c.Audience == RequestsAudienceModerators && isModerator)
}

// The section's defaults (plan 2026-12-09-mom-buy, Task 2.3).
const (
	defaultRequestsOpenPerUser     = 10
	defaultRequestsNewPerDay       = 3
	defaultRequestsMatchGiveUp     = 7 * 24 * time.Hour
	defaultRequestsMatchSweepEvery = 6 * time.Hour
	defaultRequestsAppearedWindow  = 30 * 24 * time.Hour
	defaultRequestsMailPerUserDay  = 5
)

func setRequestsDefaults() {
	viper.SetDefault("requests.audience", RequestsAudienceOff)
	viper.SetDefault("requests.open_per_user", defaultRequestsOpenPerUser)
	viper.SetDefault("requests.new_per_day", defaultRequestsNewPerDay)
	viper.SetDefault("requests.match_poll", time.Minute)
	viper.SetDefault("requests.match_give_up", defaultRequestsMatchGiveUp)
	viper.SetDefault("requests.match_sweep_every", defaultRequestsMatchSweepEvery)
	viper.SetDefault("requests.appeared_window", defaultRequestsAppearedWindow)
	viper.SetDefault("requests.mail_per_user_per_day", defaultRequestsMailPerUserDay)
	viper.SetDefault("requests.title_only_matches", true)
}

// validate refuses an unknown audience and any non-positive limit, on or off,
// so a bad value is reported when it is written.
func (c *RequestsConfig) validate() error {
	switch c.Audience {
	case RequestsAudienceOff, RequestsAudienceModerators, RequestsAudienceEveryone:
	default:
		return rangeError("requests.audience", "off, moderators or everyone")
	}
	for _, l := range []configLimit{
		{"requests.open_per_user", int64(c.OpenPerUser)},
		{"requests.new_per_day", int64(c.NewPerDay)},
		{"requests.match_poll", int64(c.MatchPoll)},
		{"requests.match_give_up", int64(c.MatchGiveUp)},
		{"requests.match_sweep_every", int64(c.MatchSweepEvery)},
		{"requests.appeared_window", int64(c.AppearedWindow)},
		{"requests.mail_per_user_per_day", int64(c.MailPerUserPerDay)},
	} {
		if l.value <= 0 {
			return limitError(l.key, l.value)
		}
	}
	return nil
}
