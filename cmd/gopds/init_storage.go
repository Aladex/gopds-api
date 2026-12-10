package main

import (
	"context"
	"errors"
	"fmt"

	"gopds-api/api"
	"gopds-api/config"
	"gopds-api/internal/archivestore"
	"gopds-api/internal/coverstore"
	"gopds-api/internal/objectstore"
	"gopds-api/internal/uploadstore"
	"gopds-api/logging"
	"gopds-api/services/kindlesend"
	"gopds-api/services/uploadmail"

	"github.com/go-pg/pg/v10"
)

const (
	bytesInMB = 1 << 20
	bytesInGB = 1 << 30
)

// initializeStorage connects the archive and cover stores to object storage
// when the storage section is present. Without it the stores keep their
// defaults, which read the disk and nothing else. A section that passed
// validation and still cannot be used stops the start: running on half a
// library without saying so is worse.
func initializeStorage(c *config.StorageConfig, filesPath string) {
	if !c.Enabled() {
		return
	}
	retries := c.Retries
	if retries == 0 {
		retries = -1
	}
	thumbsPrefix := ""
	if c.ThumbsUpload {
		thumbsPrefix = config.KeyPrefix(c.ThumbsPrefix)
	}
	client, err := objectstore.New(&objectstore.Config{
		Endpoint:        c.Endpoint,
		Region:          c.Region,
		Bucket:          c.Bucket,
		AccessKeyID:     objectstore.Secret(c.AccessKeyID),
		SecretAccessKey: objectstore.Secret(c.SecretAccessKey),
		PathStyle:       c.PathStyle,
		RequestTimeout:  c.RequestTimeout,
		Retries:         retries,
		MaxActive:       c.MaxActiveRequests,
		WritePrefix:     thumbsPrefix,
	})
	if err != nil {
		logging.Errorf("Failed to set up object storage: %v", err)
		panic(err)
	}
	archives, err := archivestore.New(&archivestore.Config{
		Root:                filesPath,
		Client:              client,
		Prefix:              config.KeyPrefix(c.ArchivesPrefix),
		CacheDir:            c.CacheDir,
		BookCacheBytes:      c.BookCacheGB * bytesInGB,
		DirectoryCacheBytes: c.DirectoryCacheMB * bytesInMB,
		TempBudgetBytes:     c.TempBudgetGB * bytesInGB,
		ReadBudget:          c.BookReadTimeout,
	})
	if err != nil {
		logging.Errorf("Failed to set up the archive store: %v", err)
		panic(err)
	}
	archivestore.SetDefault(archives)
	coverstore.SetDefault(coverstore.New(client, config.KeyPrefix(c.CoversPrefix)).WithThumbs(thumbsPrefix))
	logging.Infof("Object storage enabled: bucket %s at %s", c.Bucket, c.Endpoint)
}

// newArchivePublisher builds the approval runner's way into the library: a
// second client on the library's own credentials whose write prefix is the
// archives prefix followed by "upload-", so that it can write an approved
// upload's archive and nothing else, and no other code gets it. Without the
// library in object storage there is nowhere to publish.
func newArchivePublisher(c *config.StorageConfig) (*uploadstore.ArchivePublisher, error) {
	client, err := archivePublisherClient(c)
	if err != nil {
		return nil, err
	}
	return uploadstore.NewArchivePublisher(client, config.KeyPrefix(c.ArchivesPrefix)), nil
}

// archivePublisherClient is the archive publisher's library client.
func archivePublisherClient(c *config.StorageConfig) (*objectstore.Client, error) {
	if !c.Enabled() {
		return nil, errors.New("publishing approved uploads needs the library in object storage (the storage section)")
	}
	client, err := objectstore.New(&objectstore.Config{
		Endpoint:        c.Endpoint,
		Region:          c.Region,
		Bucket:          c.Bucket,
		AccessKeyID:     objectstore.Secret(c.AccessKeyID),
		SecretAccessKey: objectstore.Secret(c.SecretAccessKey),
		PathStyle:       c.PathStyle,
		RequestTimeout:  c.RequestTimeout,
		Retries:         -1,
		MaxActive:       c.MaxActiveRequests,
		WritePrefix:     uploadstore.ArchiveWritePrefix(config.KeyPrefix(c.ArchivesPrefix)),
	})
	if err != nil {
		return nil, fmt.Errorf("the archive publisher's client: %w", err)
	}
	return client, nil
}

// newUploadsReader is the site's view of the upload objects, through the
// uploads key: it reads them and may write nothing.
func newUploadsReader(c *config.UploadStorageConfig) (*uploadstore.Store, error) {
	client, err := objectstore.New(&objectstore.Config{
		Endpoint:        c.Endpoint,
		Region:          c.Region,
		Bucket:          c.Bucket,
		AccessKeyID:     objectstore.Secret(c.AccessKeyID),
		SecretAccessKey: objectstore.Secret(c.SecretAccessKey),
		PathStyle:       c.PathStyle,
		Retries:         -1,
	})
	if err != nil {
		return nil, fmt.Errorf("the uploads reader's client: %w", err)
	}
	return uploadstore.New(client, config.KeyPrefix(c.Prefix)), nil
}

// startUploadApprovals starts the approval runner when uploads are on, and
// returns it for the shutdown to stop; off, or without what it needs, it
// returns nil and nothing runs.
func startUploadApprovals(db *pg.DB, uploads *config.UploadsConfig, library *config.StorageConfig) *api.ApprovalRunner {
	if !uploads.Enabled() {
		return nil
	}
	pub, err := newArchivePublisher(library)
	if err != nil {
		logging.Errorf("Upload approvals are off: %v", err)
		return nil
	}
	store, err := newUploadsReader(&uploads.Storage)
	if err != nil {
		logging.Errorf("Upload approvals are off: %v", err)
		return nil
	}
	runner := api.NewApprovalRunner(db, store, pub, uploads.ApprovalPollInterval)
	runner.Start(context.Background())
	logging.Info("Upload approval runner started")
	return runner
}

// newUploadsWriter is a store on the uploads key that may write under the
// uploads prefix and nowhere else: the site's intake writes originals with
// it, the coordinator its artifacts.
func newUploadsWriter(c *config.UploadStorageConfig) (*uploadstore.Store, error) {
	prefix := config.KeyPrefix(c.Prefix)
	client, err := objectstore.New(&objectstore.Config{
		Endpoint:        c.Endpoint,
		Region:          c.Region,
		Bucket:          c.Bucket,
		AccessKeyID:     objectstore.Secret(c.AccessKeyID),
		SecretAccessKey: objectstore.Secret(c.SecretAccessKey),
		PathStyle:       c.PathStyle,
		Retries:         -1,
		WritePrefix:     prefix,
	})
	if err != nil {
		return nil, fmt.Errorf("the uploads writer's client: %w", err)
	}
	return uploadstore.New(client, prefix), nil
}

// newUploadIntake is the site's upload intake when uploads are on; off, or
// without the uploads key, it is nil and no upload route is served.
func newUploadIntake(db *pg.DB, uploads *config.UploadsConfig) *api.UploadIntake {
	if !uploads.Enabled() {
		return nil
	}
	store, err := newUploadsWriter(&uploads.Storage)
	if err != nil {
		logging.Errorf("Upload intake is off: %v", err)
		return nil
	}
	return api.NewUploadIntake(db, store, uploads)
}

// newUploadsAPI is the uploader's and the moderators' routes when uploads
// are on; off, or without the uploads key, it is nil. It reads the store and
// never writes it; it reads books through preview and mails Kindle sends
// through the shared queue.
func newUploadsAPI(db *pg.DB, uploads *config.UploadsConfig, preview api.UploadPreviewService) *api.UploadsAPI {
	if !uploads.Enabled() {
		return nil
	}
	store, err := newUploadsReader(&uploads.Storage)
	if err != nil {
		logging.Errorf("Upload routes are off: %v", err)
		return nil
	}
	return api.NewUploadsAPI(db, store, uploads, kindlesend.Default(), preview)
}

// startUploadMailer sends the upload decision mails while uploads are on,
// started like the request mailer; the returned stop waits for its run.
func startUploadMailer(db *pg.DB, uploads *config.UploadsConfig, projectURL string) (stop func()) {
	if !uploads.Enabled() {
		return func() {}
	}
	m := uploadmail.New(db, uploads, projectURL)
	m.Start(context.Background())
	return m.Stop
}
