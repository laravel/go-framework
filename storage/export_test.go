package storage

import (
	"context"
	"errors"
	"net/http"

	"go.laravel.com/config"
)

// CreateBucket creates the bucket that cfg names, for tests against an
// S3-compatible server.
func CreateBucket(ctx context.Context, cfg config.S3Disk) error {
	opened, err := newS3(cfg)
	if err != nil {
		return err
	}
	s, ok := opened.(*s3)
	if !ok {
		return opened.(unavailable).err
	}
	_, err = s.send(ctx, http.MethodPut, "", nil, nil, http.NoBody, 0)
	if answered, ok := errors.AsType[*s3Error](err); ok && (answered.code == "BucketAlreadyOwnedByYou" || answered.code == "BucketAlreadyExists") {
		return nil
	}

	return err
}
