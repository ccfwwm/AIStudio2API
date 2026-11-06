package mediatask

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type R2 struct {
	client       *s3.Client
	bucket, base string
	http         *http.Client
}

func NewR2(endpoint, bucket, region, key, secret, base string) (*R2, error) {
	for _, raw := range []string{endpoint, base} {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("R2 endpoint and public base must be HTTPS URLs")
		}
	}
	if bucket == "" || key == "" || secret == "" {
		return nil, fmt.Errorf("R2 bucket and credentials required")
	}
	if region == "" {
		region = "auto"
	}
	client := s3.New(s3.Options{Region: region, BaseEndpoint: aws.String(endpoint), UsePathStyle: true, Credentials: credentials.NewStaticCredentialsProvider(key, secret, ""), RetryMaxAttempts: 3})
	return &R2{client, bucket, strings.TrimRight(base, "/"), &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (r *R2) URL(key string) string { return r.base + "/" + key }
func (r *R2) Put(ctx context.Context, key, mime string, data []byte) error {
	_, err := r.client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(r.bucket), Key: aws.String(key), Body: bytes.NewReader(data), ContentType: aws.String(mime), CacheControl: aws.String("public, max-age=300, must-revalidate")})
	return err
}
func (r *R2) Verify(ctx context.Context, key, mime string, size int64) error {
	o, err := r.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(r.bucket), Key: aws.String(key)})
	if err != nil {
		return err
	}
	if aws.ToInt64(o.ContentLength) != size || !strings.EqualFold(strings.Split(aws.ToString(o.ContentType), ";")[0], mime) {
		return fmt.Errorf("R2 object metadata mismatch")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.URL(key), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err := r.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 206 {
		return fmt.Errorf("CDN verification returned HTTP %d", resp.StatusCode)
	}
	if strings.Split(resp.Header.Get("Content-Type"), ";")[0] != mime {
		return fmt.Errorf("CDN MIME mismatch")
	}
	if resp.StatusCode == 206 && !strings.HasSuffix(resp.Header.Get("Content-Range"), fmt.Sprintf("/%d", size)) {
		return fmt.Errorf("CDN length mismatch")
	}
	if resp.StatusCode == 200 && resp.ContentLength != size {
		return fmt.Errorf("CDN length mismatch")
	}
	_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, 1))
	return err
}
func (r *R2) Get(ctx context.Context, key, byteRange string) (io.ReadCloser, int64, error) {
	in := &s3.GetObjectInput{Bucket: aws.String(r.bucket), Key: aws.String(key)}
	if byteRange != "" {
		in.Range = aws.String(byteRange)
	}
	o, err := r.client.GetObject(ctx, in)
	if err != nil {
		return nil, 0, err
	}
	return o.Body, aws.ToInt64(o.ContentLength), nil
}
func (r *R2) Delete(ctx context.Context, key string) error {
	_, err := r.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(r.bucket), Key: aws.String(key)})
	return err
}
