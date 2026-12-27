package config

import (
	"encoding/json/v2"
	"errors"
	"time"
)

// Filesystems holds file storage settings, mapping disk names to their
// backing storage configuration.
type Filesystems struct {
	// Default names the disk in [Filesystems.Disks] that storage.From returns,
	// read from FILESYSTEM_DISK.
	Default string
	// Disks maps disk names to their configuration. [FromEnv] defines local and
	// public, adds s3 when AWS_BUCKET is set, and on Laravel Cloud adds a disk
	// for each bucket attached to the environment. Register additional disks
	// by adding entries to this map:
	//
	//	cfg.Filesystems.Disks["documents"] = config.LocalDisk{Root: "storage/app/documents"}
	Disks map[string]Disk
}

// Disk configures where a named storage disk keeps its files. The supported
// implementations are [LocalDisk], [S3Disk], [CloudDisk], [ReadThroughDisk],
// and [CustomDisk].
type Disk interface {
	disk()
}

// LocalDisk stores files in a directory on the local filesystem. Storage
// operations reject paths that escape [LocalDisk.Root].
type LocalDisk struct {
	// Root is the directory that holds the disk's files. A relative path
	// resolves against [App.BasePath].
	Root string
	// Mount is the URL path prefix that serves files from this disk, such as
	// /storage. When [LocalDisk.Public] is false, only signed temporary URLs
	// can access files under Mount. When empty, the HTTP server does not serve
	// files from this disk.
	Mount string
	// Public allows unauthenticated downloads at [LocalDisk.Mount] and enables
	// public file URLs for the disk.
	Public bool
}

// S3Disk stores files in an Amazon S3 bucket or an S3-compatible service such
// as Cloudflare R2 or MinIO.
type S3Disk struct {
	// Bucket is the bucket name, read from AWS_BUCKET.
	Bucket string
	// Region is the bucket's AWS region, read from AWS_DEFAULT_REGION. When
	// empty, the disk resolves the region using the standard AWS chain
	// (AWS_REGION, the AWS profile, or EC2 instance metadata) and falls back to
	// us-east-1. Disks with a custom [S3Disk.Endpoint] skip instance metadata.
	// If instance metadata fails on the first request, the disk uses us-east-1
	// and retries one minute later.
	Region string
	// Endpoint is the service URL for S3-compatible providers, read from
	// AWS_ENDPOINT. When empty, the disk uses Amazon S3.
	Endpoint string
	// PathStyle places the bucket name in the URL path instead of the host,
	// read from AWS_USE_PATH_STYLE_ENDPOINT. Enable this for services such as
	// MinIO.
	PathStyle bool
	// URL is the base URL for public file links, such as a CDN origin, read
	// from AWS_URL. When empty, Laravel builds URLs from the bucket itself.
	URL string
	// Credentials holds explicit AWS keys for signing requests. When the access
	// key ID or secret access key is empty, the disk resolves credentials using
	// the standard AWS chain: environment variables, shared config and
	// credentials files (including role assumption, AWS SSO, and
	// credential_process), web identity tokens, ECS container credentials, and
	// EC2 instance metadata. Temporary credentials refresh a few minutes before
	// expiry, and refreshed SSO tokens write back to ~/.aws/sso/cache. If no
	// credentials are found, the application still starts, and disk operations
	// return an error listing the locations checked.
	Credentials AWSCredentials
	// ConnectTimeout limits how long opening a TCP connection may take.
	// Zero keeps the default of 30 seconds.
	ConnectTimeout time.Duration
	// Timeout limits each S3 request, including sending the request body
	// but excluding reads of a downloaded file. Zero sets no limit.
	Timeout time.Duration
	// ServerSideEncryption is the encryption to request for every file the disk
	// writes or copies and for uploads through its temporary URLs, such as
	// AES256 or aws:kms. When empty, the bucket's default applies.
	ServerSideEncryption string
	// KMSKeyID is the ID, ARN, or alias of the KMS key to encrypt files with.
	// S3 accepts a key only when [S3Disk.ServerSideEncryption] is a KMS
	// encryption, such as aws:kms. When empty, S3 uses the AWS managed key.
	KMSKeyID string
	// BucketKeyEnabled encrypts files with an S3 Bucket Key, which makes fewer
	// requests to KMS. When false, the bucket's own setting applies.
	BucketKeyEnabled bool
	// StorageClass is the storage class of every file the disk writes or copies
	// and of uploads through its temporary URLs, such as STANDARD_IA. When
	// empty, S3 uses STANDARD.
	StorageClass string
}

// AWSCredentials holds the keys used to sign requests to AWS services such as
// S3, SQS, and SES.
type AWSCredentials struct {
	// AccessKeyID is the AWS access key ID, read from AWS_ACCESS_KEY_ID.
	AccessKeyID string
	// SecretAccessKey is the AWS secret access key, read from
	// AWS_SECRET_ACCESS_KEY.
	SecretAccessKey string
	// SessionToken is the optional session token for temporary credentials,
	// read from AWS_SESSION_TOKEN.
	SessionToken string
}

func awsCredentialsFromEnv(env *Env) AWSCredentials {
	return AWSCredentials{
		AccessKeyID:     env.String("AWS_ACCESS_KEY_ID", ""),
		SecretAccessKey: env.String("AWS_SECRET_ACCESS_KEY", ""),
		SessionToken:    env.String("AWS_SESSION_TOKEN", ""),
	}
}

// CloudDisk stores files in a Laravel Cloud Object Storage bucket. On Laravel
// Cloud, [FromEnv] registers one CloudDisk for each bucket attached to the
// environment under the disk name configured in the dashboard, so you only
// need to construct a CloudDisk manually to reach a bucket from outside
// Laravel Cloud. Requests use path-style S3 URLs and do not modify object
// ACLs, because bucket visibility governs all files in the bucket.
type CloudDisk struct {
	// Bucket is the bucket name.
	Bucket string
	// Endpoint is the bucket's S3-compatible endpoint URL without the bucket
	// name, such as https://<account>.r2.cloudflarestorage.com.
	Endpoint string
	// Region is the signing region for requests. When empty, it defaults to
	// auto.
	Region string
	// Credentials holds the bucket access keys from the Laravel Cloud
	// dashboard.
	Credentials AWSCredentials
	// URL is the base URL for a public bucket, such as
	// https://avatars.laravel.cloud. When empty, the bucket is private and
	// files are accessible only through temporary URLs.
	URL string
}

// ReadThroughDisk reads from a fallback disk while you migrate files to a
// primary disk. Reads check [ReadThroughDisk.Primary] first and fall back to
// [ReadThroughDisk.Fallback], writes go to Primary, and deletes remove files
// from both disks.
type ReadThroughDisk struct {
	// Primary names the destination disk that files are migrating to.
	Primary string
	// Fallback names the source disk that files are migrating from.
	Fallback string
	// Promotion controls whether a read satisfied by [ReadThroughDisk.Fallback]
	// copies the file to [ReadThroughDisk.Primary].
	Promotion Promotion
}

// Promotion controls whether a [ReadThroughDisk] copies a file read from its
// fallback disk onto its primary disk.
type Promotion int

const (
	// PromoteBestEffort copies the file to the primary disk and reports any
	// copy error while still returning the file from the read. This is the
	// default.
	PromoteBestEffort Promotion = iota
	// PromoteRequired copies the file to the primary disk and fails the read if
	// the copy returns an error.
	PromoteRequired
	// PromoteNever leaves the file on the fallback disk without copying it.
	PromoteNever
)

// CustomDisk stores files using a custom storage driver registered by name
// through laravel.Registrar.StorageDriver or laravel.Options.StorageDrivers.
type CustomDisk struct {
	// Driver names the registered storage driver.
	Driver string
	// Settings holds optional per-disk configuration passed to the driver's
	// factory function, such as a bucket name or credentials struct.
	Settings any
}

func (LocalDisk) disk()       {}
func (S3Disk) disk()          {}
func (CloudDisk) disk()       {}
func (ReadThroughDisk) disk() {}
func (CustomDisk) disk()      {}

func filesystemsFromEnv(env *Env) Filesystems {
	disks := map[string]Disk{
		"local":  LocalDisk{Root: "storage/app/private", Mount: "/storage/private/local"},
		"public": LocalDisk{Root: "storage/app/public", Mount: "/storage", Public: true},
	}
	if bucket := env.String("AWS_BUCKET", ""); bucket != "" {
		disks["s3"] = S3Disk{
			Bucket:      bucket,
			Region:      env.String("AWS_DEFAULT_REGION", ""),
			Endpoint:    env.String("AWS_ENDPOINT", ""),
			PathStyle:   env.Bool("AWS_USE_PATH_STYLE_ENDPOINT", false),
			URL:         env.String("AWS_URL", ""),
			Credentials: awsCredentialsFromEnv(env),
		}
	}

	filesystems := Filesystems{Default: env.String("FILESYSTEM_DISK", "local"), Disks: disks}
	described, ok := env.Lookup("LARAVEL_CLOUD_DISK_CONFIG")
	if !ok {
		return filesystems
	}
	buckets, err := cloudDisksFromJSON(described)
	if err != nil {
		// The description holds credentials, so the problem doesn't quote it.
		env.record("LARAVEL_CLOUD_DISK_CONFIG", errors.New("config: LARAVEL_CLOUD_DISK_CONFIG isn't Laravel Cloud's JSON description of the environment's buckets"))
		return filesystems
	}

	for _, bucket := range buckets {
		if bucket.IsDefault {
			filesystems.Default = bucket.Disk
		}
		disks[bucket.Disk] = CloudDisk{
			Bucket:      bucket.Bucket,
			Endpoint:    bucket.Endpoint,
			Region:      bucket.Region,
			Credentials: AWSCredentials{AccessKeyID: bucket.AccessKeyID, SecretAccessKey: bucket.AccessKeySecret},
			URL:         bucket.URL,
		}
	}

	return filesystems
}

// cloudBucket is one bucket in LARAVEL_CLOUD_DISK_CONFIG.
type cloudBucket struct {
	Disk            string `json:"disk"`
	Bucket          string `json:"bucket"`
	Endpoint        string `json:"endpoint"`
	Region          string `json:"region"`
	AccessKeyID     string `json:"access_key_id"`
	AccessKeySecret string `json:"access_key_secret"`
	URL             string `json:"url"`
	IsDefault       bool   `json:"is_default"`
}

// cloudDisksFromJSON reads Laravel Cloud's description of the buckets
// attached to an environment. A description that's missing a bucket's
// name, endpoint, or keys adds no disks.
func cloudDisksFromJSON(described string) ([]cloudBucket, error) {
	var buckets []cloudBucket
	if err := json.Unmarshal([]byte(described), &buckets); err != nil {
		return nil, err
	}
	for _, bucket := range buckets {
		if bucket.Disk == "" || bucket.Bucket == "" || bucket.Endpoint == "" || bucket.AccessKeyID == "" || bucket.AccessKeySecret == "" {
			return nil, errors.New("a bucket is missing its disk, bucket, endpoint, or keys")
		}
	}

	return buckets, nil
}
