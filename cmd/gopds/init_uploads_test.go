package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"

	"gopds-api/config"
	"gopds-api/internal/objectstore"
	"gopds-api/internal/objectstore/s3test"
	"gopds-api/internal/uploadstore"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func librarySection(server *s3test.Server) config.StorageConfig {
	return config.StorageConfig{
		Endpoint: server.URL, Region: s3test.Region, Bucket: s3test.Bucket,
		AccessKeyID: s3test.AccessKey, SecretAccessKey: s3test.SecretKey, PathStyle: true,
		ArchivesPrefix: "archives", RequestTimeout: 2 * time.Second,
	}
}

func uploadsSection(server *s3test.Server, audience string) config.UploadsConfig {
	return config.UploadsConfig{
		Audience: audience, ApprovalPollInterval: time.Hour,
		Storage: config.UploadStorageConfig{
			Endpoint: server.URL, Region: s3test.Region, Bucket: s3test.Bucket,
			AccessKeyID: s3test.AccessKey, SecretAccessKey: s3test.SecretKey, PathStyle: true, Prefix: "uploads/",
		},
	}
}

// Off, nothing is built and nothing runs: production stays dark.
func TestApprovalsStayOffWhenUploadsAreOff(t *testing.T) {
	server := s3test.New(t)
	library, uploads := librarySection(server), uploadsSection(server, config.UploadsAudienceOff)
	runner := startUploadApprovals(nil, &uploads, &library)
	assert.Nil(t, runner)
	runner.Stop() // a runner that never started stops as nothing
	assert.Zero(t, server.Requests())
}

// On without the library in object storage, there is nowhere to publish:
// the runner does not start.
func TestApprovalsNeedTheLibraryStorage(t *testing.T) {
	server := s3test.New(t)
	uploads := uploadsSection(server, config.UploadsAudienceModerators)
	assert.Nil(t, startUploadApprovals(nil, &uploads, &config.StorageConfig{}))
	_, err := newArchivePublisher(&config.StorageConfig{})
	assert.Error(t, err)
}

// The library key the runner gets writes upload archives under the archives
// prefix and nothing else.
func TestArchivePublisherWritesOnlyUploadArchives(t *testing.T) {
	server := s3test.New(t)
	library := librarySection(server)
	pub, err := newArchivePublisher(&library)
	require.NoError(t, err)
	id := uuid.New()
	packed, err := uploadstore.PackArchive(id, []byte("<FictionBook/>"))
	require.NoError(t, err)
	sum := sha256.Sum256(packed)
	require.NoError(t, pub.Publish(context.Background(), id, packed, sum[:]))
	assert.Equal(t, []string{"archives/upload-" + id.String() + ".zip"}, server.Writes())
	assert.True(t, strings.HasPrefix(pub.Key(id), "archives/upload-"))

	client, err := archivePublisherClient(&library)
	require.NoError(t, err)
	for _, key := range []string{"archives/vvvoyna.zip", "uploads/x", "covers/x.jpg", "archives/upload-"} {
		err := client.Put(context.Background(), key, []byte("x"), "application/zip")
		assert.True(t, errors.Is(err, objectstore.ErrWriteRefused), "%s: %v", key, err)
	}
	assert.NoError(t, client.Put(context.Background(), "archives/upload-x.zip", []byte("x"), "application/zip"))
}

// The site reads upload objects; it never writes one.
func TestSiteUploadsKeyOnlyReads(t *testing.T) {
	server := s3test.New(t)
	uploads := uploadsSection(server, config.UploadsAudienceModerators)
	store, err := newUploadsReader(&uploads.Storage)
	require.NoError(t, err)
	server.Put("uploads/x/1/sent_fb2", []byte("книга"))
	got, err := store.Read(context.Background(), store.Key("x/1/sent_fb2"), 1024)
	require.NoError(t, err)
	assert.Equal(t, "книга", string(got))
	body := "other"
	sum := sha256.Sum256([]byte(body))
	err = store.Write(context.Background(), store.Key("x/1/sent_fb2"), func(context.Context) error { return nil },
		strings.NewReader(body), int64(len(body)), sum[:], "application/octet-stream")
	assert.True(t, errors.Is(err, objectstore.ErrWriteRefused), "%v", err)
	assert.Empty(t, server.Writes())
}
