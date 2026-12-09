package config

import (
	"errors"
	"os"
	"strings"
	"time"

	"github.com/spf13/viper"
)

// Who may upload books (uploads.audience). Off, no upload or moderation route
// exists, the approval runner and the mailer do not start and the coordinator
// idles.
const (
	UploadsAudienceOff        = "off"
	UploadsAudienceModerators = "moderators"
	UploadsAudienceEveryone   = "everyone"
)

// The values the uploads design pins.
const (
	uploadsMaxUploadBytes         = 64 << 20
	uploadsDailyPerUser           = 20
	uploadsOutstandingPerUser     = 20
	uploadsRetainedBytesPerUser   = 1 << 30
	uploadsGlobalStoredBytes      = 50 << 30
	uploadsGlobalOutstanding      = 500
	uploadsGlobalConcurrentIntake = 4
	uploadsIntakeReadTimeout      = 5 * time.Minute
	uploadsParserURL              = "http://upload-parser.booksdump.svc:8090"
	uploadsParserConcurrency      = 1
	uploadsJobDeadline            = 4 * time.Minute
	uploadsDraftExpiry            = 30 * 24 * time.Hour
	uploadsApprovalPollInterval   = 30 * time.Second
	uploadsStoragePrefix          = "uploads/"
)

// UploadsConfig is the user uploads section (plan 2026-12-09-user-uploads).
type UploadsConfig struct {
	// Audience is off, moderators or everyone.
	Audience string `mapstructure:"audience" yaml:"audience"`
	// MaxUploadBytes caps one uploaded file.
	MaxUploadBytes int64 `mapstructure:"max_upload_bytes" yaml:"max_upload_bytes"`
	// DailyPerUser, OutstandingPerUser and RetainedBytesPerUser are each
	// uploader's limits: uploads a day, uploads not final, and stored bytes
	// of uploads not approved.
	DailyPerUser         int   `mapstructure:"daily_per_user" yaml:"daily_per_user"`
	OutstandingPerUser   int   `mapstructure:"outstanding_per_user" yaml:"outstanding_per_user"`
	RetainedBytesPerUser int64 `mapstructure:"retained_bytes_per_user" yaml:"retained_bytes_per_user"`
	// GlobalStoredBytes and GlobalOutstanding each close intake on their own.
	GlobalStoredBytes int64 `mapstructure:"global_stored_bytes" yaml:"global_stored_bytes"`
	GlobalOutstanding int   `mapstructure:"global_outstanding" yaml:"global_outstanding"`
	// GlobalConcurrentIntake bounds the uploads being received at once.
	GlobalConcurrentIntake int `mapstructure:"global_concurrent_intake" yaml:"global_concurrent_intake"`
	// IntakeDir holds a body while it is received; IntakeReadTimeout bounds
	// receiving one.
	IntakeDir         string        `mapstructure:"intake_dir" yaml:"intake_dir"`
	IntakeReadTimeout time.Duration `mapstructure:"intake_read_timeout" yaml:"intake_read_timeout"`
	// ParserURL is the sandboxed parser the coordinator calls;
	// ParserConcurrency bounds the calls in flight.
	ParserURL         string `mapstructure:"parser_url" yaml:"parser_url"`
	ParserConcurrency int    `mapstructure:"parser_concurrency" yaml:"parser_concurrency"`
	// JobDeadline bounds one leased attempt; DraftExpiry withdraws a draft
	// left alone; ApprovalPollInterval paces the approval runner.
	JobDeadline          time.Duration `mapstructure:"job_deadline" yaml:"job_deadline"`
	DraftExpiry          time.Duration `mapstructure:"draft_expiry" yaml:"draft_expiry"`
	ApprovalPollInterval time.Duration `mapstructure:"approval_poll_interval" yaml:"approval_poll_interval"`
	// Storage is the uploads key, restricted to its prefix.
	Storage UploadStorageConfig `mapstructure:"storage" yaml:"storage"`
}

// UploadStorageConfig is the object store for uploads: its own key, which may
// write only under Prefix. Never the library key.
type UploadStorageConfig struct {
	Endpoint string `mapstructure:"endpoint" yaml:"endpoint"`
	Region   string `mapstructure:"region" yaml:"region"`
	Bucket   string `mapstructure:"bucket" yaml:"bucket"`
	// AccessKeyID and SecretAccessKey are best given through the environment.
	AccessKeyID     string `mapstructure:"access_key_id" yaml:"access_key_id" json:"-"`
	SecretAccessKey string `mapstructure:"secret_access_key" yaml:"secret_access_key" json:"-"`
	PathStyle       bool   `mapstructure:"path_style" yaml:"path_style"`
	// Prefix is where every upload object lives, as a directory.
	Prefix string `mapstructure:"prefix" yaml:"prefix"`
}

// Enabled reports whether anyone may upload.
func (c *UploadsConfig) Enabled() bool {
	return c.Audience == UploadsAudienceModerators || c.Audience == UploadsAudienceEveryone
}

// Admits reports whether a user may upload.
func (c *UploadsConfig) Admits(isModerator bool) bool {
	return c.Audience == UploadsAudienceEveryone || (c.Audience == UploadsAudienceModerators && isModerator)
}

func setUploadsDefaults() {
	viper.SetDefault("uploads.audience", UploadsAudienceOff)
	viper.SetDefault("uploads.max_upload_bytes", uploadsMaxUploadBytes)
	viper.SetDefault("uploads.daily_per_user", uploadsDailyPerUser)
	viper.SetDefault("uploads.outstanding_per_user", uploadsOutstandingPerUser)
	viper.SetDefault("uploads.retained_bytes_per_user", uploadsRetainedBytesPerUser)
	viper.SetDefault("uploads.global_stored_bytes", int64(uploadsGlobalStoredBytes))
	viper.SetDefault("uploads.global_outstanding", uploadsGlobalOutstanding)
	viper.SetDefault("uploads.global_concurrent_intake", uploadsGlobalConcurrentIntake)
	viper.SetDefault("uploads.intake_dir", os.TempDir())
	viper.SetDefault("uploads.intake_read_timeout", uploadsIntakeReadTimeout)
	viper.SetDefault("uploads.parser_url", uploadsParserURL)
	viper.SetDefault("uploads.parser_concurrency", uploadsParserConcurrency)
	viper.SetDefault("uploads.job_deadline", uploadsJobDeadline)
	viper.SetDefault("uploads.draft_expiry", uploadsDraftExpiry)
	viper.SetDefault("uploads.approval_poll_interval", uploadsApprovalPollInterval)
	viper.SetDefault("uploads.storage.path_style", true)
	viper.SetDefault("uploads.storage.prefix", uploadsStoragePrefix)
}

// validate refuses an unknown audience and any non-positive limit, on or off,
// so a bad value is reported when it is written. Storage is required when
// requireStorage is set (the coordinator) or uploads are on, and checked
// whenever any of it is given. The prefix is normalized to a directory.
func (c *UploadsConfig) validate(requireStorage bool) error {
	switch c.Audience {
	case UploadsAudienceOff, UploadsAudienceModerators, UploadsAudienceEveryone:
	default:
		return rangeError("uploads.audience", "off, moderators or everyone")
	}
	for _, l := range []configLimit{
		{"uploads.max_upload_bytes", c.MaxUploadBytes},
		{"uploads.daily_per_user", int64(c.DailyPerUser)},
		{"uploads.outstanding_per_user", int64(c.OutstandingPerUser)},
		{"uploads.retained_bytes_per_user", c.RetainedBytesPerUser},
		{"uploads.global_stored_bytes", c.GlobalStoredBytes},
		{"uploads.global_outstanding", int64(c.GlobalOutstanding)},
		{"uploads.global_concurrent_intake", int64(c.GlobalConcurrentIntake)},
		{"uploads.intake_read_timeout", int64(c.IntakeReadTimeout)},
		{"uploads.parser_concurrency", int64(c.ParserConcurrency)},
		{"uploads.job_deadline", int64(c.JobDeadline)},
		{"uploads.draft_expiry", int64(c.DraftExpiry)},
		{"uploads.approval_poll_interval", int64(c.ApprovalPollInterval)},
	} {
		if l.value <= 0 {
			return limitError(l.key, l.value)
		}
	}
	if !isHTTPURL(c.ParserURL) {
		return errors.New("uploads.parser_url must be a full http or https URL")
	}
	if c.IntakeDir == "" {
		return errors.New("uploads.intake_dir is required")
	}
	if requireStorage || c.Enabled() || c.Storage.given() {
		return c.Storage.validate()
	}
	return nil
}

func isHTTPURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// given reports whether any part of the section was written.
func (s *UploadStorageConfig) given() bool {
	return s.Endpoint != "" || s.Region != "" || s.Bucket != "" || s.AccessKeyID != "" || s.SecretAccessKey != ""
}

// validate names what is missing and never repeats a value.
func (s *UploadStorageConfig) validate() error {
	var missing []string
	for _, field := range []struct{ key, value string }{
		{"uploads.storage.endpoint", s.Endpoint},
		{"uploads.storage.region", s.Region},
		{"uploads.storage.bucket", s.Bucket},
		{"uploads.storage.access_key_id", s.AccessKeyID},
		{"uploads.storage.secret_access_key", s.SecretAccessKey},
	} {
		if field.value == "" {
			missing = append(missing, field.key)
		}
	}
	if len(missing) > 0 {
		return errors.New("uploads.storage is missing: " + strings.Join(missing, ", "))
	}
	if !isHTTPURL(s.Endpoint) {
		return errors.New("uploads.storage.endpoint must be a full http or https URL")
	}
	s.Prefix = KeyPrefix(s.Prefix)
	if s.Prefix == "" {
		return errors.New("uploads.storage.prefix is required: the uploads key writes under it alone")
	}
	return nil
}
