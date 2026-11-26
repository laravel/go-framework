package sqsqueue

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/crypt"
	"go.laravel.com/queue"
)

// IsCloudURL reports whether id, passed to queue:retry, is a Laravel Cloud
// dashboard URL for stored failed jobs.
func IsCloudURL(id string) bool {
	return strings.HasPrefix(id, "https://")
}

// CloudFailedJobs fetches and decrypts all paginated failed jobs from url on
// the Laravel Cloud dashboard using encrypter. If client is nil, a default
// HTTP client with a 10-second timeout is used.
func CloudFailedJobs(ctx context.Context, url string, encrypter *crypt.Encrypter, client *http.Client) ([]queue.FailedJob, error) {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	cipher := strings.ToUpper(encrypter.Cipher().String())

	var jobs []queue.FailedJob
	for next := url; next != ""; {
		version, body, err := fetch(ctx, client, next, cipher)
		if err != nil {
			return nil, err
		}
		decrypted, err := encrypter.DecryptString(body)
		if err != nil {
			return nil, fmt.Errorf("sqsqueue: Laravel Cloud's failed jobs couldn't be decrypted: %w", err)
		}
		page, err := readPage(version, decrypted)
		if err != nil {
			return nil, err
		}
		for _, job := range page.Data {
			jobs = append(jobs, queue.FailedJob{ID: queue.JobID(strings.Trim(string(job.ID), `"`)), Connection: job.Connection, Queue: job.Queue, Payload: []byte(job.Payload)})
		}
		next = page.Links.Next
	}

	return jobs, nil
}

type cloudPage struct {
	Data  []cloudJobRecord `json:"data"`
	Links struct {
		Next string `json:"next"`
	} `json:"links"`
}

type cloudJobRecord struct {
	// ID is a number or a string.
	ID         jsontext.Value `json:"id"`
	Connection string         `json:"connection"`
	Queue      string         `json:"queue"`
	Payload    string         `json:"payload"`
}

// readPage reads a page of failed jobs in the format the version names.
// Without a version, the body is a single job.
func readPage(version, body string) (cloudPage, error) {
	var page cloudPage
	var err error
	switch version {
	case "1":
		err = json.Unmarshal([]byte(body), &page)
	case "":
		var job cloudJobRecord
		err = json.Unmarshal([]byte(body), &job)
		page.Data = []cloudJobRecord{job}
	default:
		return cloudPage{}, fmt.Errorf("sqsqueue: unsupported payload version: %s", version)
	}
	if err != nil {
		return cloudPage{}, fmt.Errorf("sqsqueue: Laravel Cloud's failed jobs couldn't be read: %w", err)
	}

	return page, nil
}

// fetch gets a page, trying up to ten times with a backoff, except when
// the dashboard refuses.
func fetch(ctx context.Context, client *http.Client, url, cipher string) (version, body string, err error) {
	for attempt := 1; ; attempt++ {
		version, body, status, err := get(ctx, client, url, cipher)
		if err == nil && status/100 == 2 {
			return version, body, nil
		}
		if err == nil {
			err = fmt.Errorf("HTTP %d", status)
		}
		if status == http.StatusForbidden || attempt == 10 || ctx.Err() != nil {
			return "", "", fmt.Errorf("sqsqueue: Laravel Cloud's failed jobs couldn't be fetched from %s: %w", url, err)
		}
		select {
		case <-time.After(500 * time.Millisecond << (attempt - 1)):
		case <-ctx.Done():
		}
	}
}

func get(ctx context.Context, client *http.Client, url, cipher string) (version, body string, status int, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", "", 0, err
	}
	req.Header.Set("Cloud-Payload-Version", "1")
	req.Header.Set("Cloud-Encryption-Cipher", cipher)
	res, err := client.Do(req)
	if err != nil {
		return "", "", 0, err
	}
	defer res.Body.Close()
	read, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))

	return res.Header.Get("Cloud-Payload-Version"), string(read), res.StatusCode, err
}

// Retried notifies Laravel Cloud's event socket that a failed job stored in
// the dashboard has been re-dispatched onto its queue.
func Retried(ctx context.Context, cloud config.Cloud, logger *slog.Logger, job queue.FailedJob) {
	e := newEvents(cloud.Events, Options{Logger: logger})
	e.emit(ctx, map[string]any{"_cloud_event": "failed_job", "id": string(job.ID), "queue": job.Queue, "retried_at": timestamp()})
	if e.conn != nil {
		_ = e.conn.Close()
	}
}
