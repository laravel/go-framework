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
	res, err := s.do(ctx, http.MethodPut, "", nil, nil, http.NoBody, 0)
	var answered *s3Error
	if errors.As(err, &answered) && (answered.code == "BucketAlreadyOwnedByYou" || answered.code == "BucketAlreadyExists") {
		return nil
	}
	if err != nil {
		return err
	}

	return res.Body.Close()
}
