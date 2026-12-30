/*
 * Copyright (c) 2021 Gilles Chehade <gilles@poolp.org>
 *
 * Permission to use, copy, modify, and distribute this software for any
 * purpose with or without fee is hereby granted, provided that the above
 * copyright notice and this permission notice appear in all copies.
 *
 * THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
 * WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
 * MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
 * ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
 * WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
 * ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
 * OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.
 */

package storage

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	"github.com/PlakarKorp/integrations/s3/common"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/encrypt"
)

// maxConfigSize bounds the CONFIG read: it holds a small serialized
// repository configuration, never anywhere near this size.
const maxConfigSize = 2 << 10

// defaultResponseHeaderTimeout bounds how long a request waits for the server
// to start answering: if the provider takes longer than this, minio-go gives up
// and retries the request. The response_header_timeout option overrides it.
const defaultResponseHeaderTimeout = 5 * time.Second

type Store struct {
	minioClient  *minio.Client
	host         string
	bucket       string
	prefixDir    string
	storageClass string
	ssec         encrypt.ServerSide
	isGlacier    bool
}

func init() {
	_ = integration.RegisterStore("s3", 0, NewStore)
}

func parseResponseHeaderTimeout(storeConfig map[string]string) (time.Duration, error) {
	value, ok := storeConfig["response_header_timeout"]
	if !ok || value == "" {
		return defaultResponseHeaderTimeout, nil
	}

	timeout, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("invalid response_header_timeout: %w", err)
	}
	// net/http takes zero or less as no timeout: a stalled request would then
	// hang forever.
	if timeout <= 0 {
		return 0, fmt.Errorf("invalid response_header_timeout: %q is not a positive duration", value)
	}
	return timeout, nil
}

func NewStore(ctx context.Context, proto string, storeConfig map[string]string) (integration.Store, error) {
	var accessKey string
	if tmp, ok := storeConfig["access_key"]; ok {
		accessKey = tmp
	}

	var secretAccessKey string
	if tmp, ok := storeConfig["secret_access_key"]; ok {
		secretAccessKey = tmp
	}

	useSsl := true
	if value, ok := storeConfig["use_tls"]; ok {
		tmp, err := strconv.ParseBool(value)
		if err != nil {
			return nil, errors.New("invalid use_tls value")
		}
		useSsl = tmp
	}

	insecure := false
	if value, ok := storeConfig["tls_insecure_no_verify"]; ok {
		tmp, err := strconv.ParseBool(value)
		if err != nil {
			return nil, errors.New("invalid tls_insecure_no_verify value")
		}
		insecure = tmp
	}

	storageClass := "STANDARD"
	if value, ok := storeConfig["storage_class"]; ok {
		storageClass = strings.ToUpper(value)
		if storageClass != "STANDARD" && storageClass != "REDUCED_REDUNDANCY" && storageClass != "STANDARD_IA" && storageClass != "ONEZONE_IA" && storageClass != "INTELLIGENT_TIERING" && storageClass != "GLACIER" && storageClass != "GLACIER_IR" && storageClass != "DEEP_ARCHIVE" {
			return nil, errors.New("invalid storage_class value")
		}
	}

	virtualHost := false
	if value, ok := storeConfig["virtual_host"]; ok {
		tmp, err := strconv.ParseBool(value)
		if err != nil {
			return nil, errors.New("invalid virtual_host value")
		}
		virtualHost = tmp
	}

	responseHeaderTimeout, err := parseResponseHeaderTimeout(storeConfig)
	if err != nil {
		return nil, err
	}

	endpoint := storeConfig["endpoint"]
	region := storeConfig["region"]

	var port string
	if tmp, ok := storeConfig["port"]; ok {
		port = tmp
	}

	var root string
	if tmp, ok := storeConfig["root"]; ok {
		root = tmp
	}

	var ssec encrypt.ServerSide
	if value, ok := storeConfig["sse_customer_key"]; ok && value != "" {
		keyBytes, err := base64.StdEncoding.DecodeString(value)
		if err != nil {
			return nil, fmt.Errorf("invalid sse_customer_key: must be base64-encoded: %w", err)
		}
		ssec, err = encrypt.NewSSEC(keyBytes)
		if err != nil {
			return nil, fmt.Errorf("invalid sse_customer_key: %w", err)
		}
	}

	u, err := url.Parse(storeConfig["location"])
	if err != nil {
		return nil, fmt.Errorf("parse location: %w", err)
	}

	var bucket, prefixDir, host string
	if virtualHost {
		if endpoint == "" {
			return nil, errors.New("missing endpoint when virtual_host=true")
		}

		bucket, host, err = common.SplitVirtualHost(u.Host, endpoint)
		if err != nil {
			return nil, err
		}

		prefixDir, err = common.VirtualHostPrefix(u.Path, root)
		if err != nil {
			return nil, err
		}
	} else {
		host, u.Path, err = common.PathStyleHost(u.Host, u.Path, endpoint)
		if err != nil {
			return nil, err
		}

		bucket, prefixDir, err = common.SplitPathStyle(u.Path, root)
		if err != nil {
			return nil, err
		}
	}

	host = common.WithPort(host, port)

	if bucket == "" || host == "" {
		return nil, errors.New("failed to parse the location: bucket name or host name are empty")
	}

	if !strings.HasPrefix(prefixDir, "/") {
		prefixDir = "/" + prefixDir
	}

	if !strings.HasSuffix(prefixDir, "/") {
		prefixDir += "/"
	}

	transport, err := minio.DefaultTransport(useSsl)
	if err != nil {
		return nil, fmt.Errorf("failed to create default transport: %w", err)
	}

	// All requests go to one host, so the per-host idle cap is the one that
	// bites: above it, each finished request drops its connection and the
	// next one redials.
	transport.MaxIdleConnsPerHost = transport.MaxIdleConns
	transport.ResponseHeaderTimeout = responseHeaderTimeout

	if useSsl && insecure {
		transport.TLSClientConfig.InsecureSkipVerify = true
	}

	creds := credentials.NewChainCredentials(
		[]credentials.Provider{
			&credentials.Static{Value: credentials.Value{AccessKeyID: accessKey, SecretAccessKey: secretAccessKey, SessionToken: "", SignerType: credentials.SignatureV4}},
			&credentials.IAM{},
		},
	)

	// Initialize minio client object.
	client, err := minio.New(host, &minio.Options{
		Creds:     creds,
		Secure:    useSsl,
		Transport: transport,
		Region:    region,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create minio client: %w", err)
	}

	client.SetAppInfo("plakar", "v1.1.0")

	return &Store{
		minioClient:  client,
		host:         host,
		bucket:       bucket,
		prefixDir:    prefixDir,
		storageClass: storageClass,
		ssec:         ssec,
		isGlacier:    storageClass == "GLACIER" || storageClass == "DEEP_ARCHIVE",
	}, nil
}

func (s *Store) realpath(path string) string {
	return strings.TrimPrefix(s.prefixDir+path, "/")
}

func (s *Store) Create(ctx context.Context, config []byte) error {
	exists, err := s.minioClient.BucketExists(ctx, s.bucket)
	if err != nil {
		return fmt.Errorf("check if bucket exists: %w", err)
	}
	if !exists {
		err = s.minioClient.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{})
		if err != nil {
			return fmt.Errorf("make bucket: %w", err)
		}
	}

	_, err = s.minioClient.StatObject(ctx, s.bucket, s.realpath("CONFIG"), minio.StatObjectOptions{ServerSideEncryption: s.ssec})
	if err != nil {
		if minio.ToErrorResponse(err).Code != "NoSuchKey" {
			return fmt.Errorf("stat object CONFIG: %w", err)
		}
	} else {
		return errors.New("bucket already initialized")
	}

	if err := s.checkObjectLockHistory(ctx); err != nil {
		return err
	}

	putObjectOptions := minio.PutObjectOptions{
		// Some providers (eg. BlackBlaze) return the error
		// "Unsupported header 'x-amz-checksum-algorithm'" if SendContentMd5
		// is not set.
		StorageClass:         s.storageClass,
		SendContentMd5:       true,
		ServerSideEncryption: s.ssec,
	}

	if s.isGlacier {
		_, err = s.minioClient.PutObject(ctx, s.bucket, s.realpath("CONFIG.frozen"), bytes.NewReader(config), int64(len(config)), putObjectOptions)
		if err != nil {
			return fmt.Errorf("put object CONFIG.frozen: %w", err)
		}
	}

	putObjectOptions.StorageClass = "STANDARD"
	_, err = s.minioClient.PutObject(ctx, s.bucket, s.realpath("CONFIG"), bytes.NewReader(config), int64(len(config)), putObjectOptions)
	if err != nil {
		return fmt.Errorf("put object CONFIG: %w", err)
	}

	return nil
}

// checkObjectLockHistory refuses creation if Object Lock is enabled and any
// version of CONFIG already exists, including delete markers: deleting every
// object from a locked bucket doesn't erase its history, so a second store
// created on top would make version recovery ambiguous between the two.
func (s *Store) checkObjectLockHistory(ctx context.Context) error {
	enabled, _, _, _, err := s.minioClient.GetObjectLockConfig(ctx, s.bucket)
	if err != nil {
		// Garage and other partial S3 implementations answer NotImplemented:
		// no Object Lock support means no lock history.
		switch minio.ToErrorResponse(err).Code {
		case "ObjectLockConfigurationNotFoundError", "NotImplemented":
			return nil
		}
		return fmt.Errorf("get object lock config: %w", err)
	}
	if enabled != "Enabled" {
		return nil
	}

	listCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	object, ok := <-s.minioClient.ListObjects(listCtx, s.bucket, minio.ListObjectsOptions{
		Prefix:       s.realpath("CONFIG"),
		WithVersions: true,
		MaxKeys:      1,
	})
	if !ok {
		return nil
	}
	if object.Err != nil {
		return fmt.Errorf("list CONFIG versions: %w", object.Err)
	}
	return errors.New("bucket already initialized: object lock is enabled and still holds CONFIG's version history; clear it or use a different bucket or prefix")
}

func (s *Store) Open(ctx context.Context) ([]byte, error) {
	exists, err := s.minioClient.BucketExists(ctx, s.bucket)
	if err != nil {
		return nil, fmt.Errorf("error checking if bucket exists: %w", err)
	}
	if !exists {
		return nil, errors.New("bucket does not exist")
	}

	object := common.NewRetryReader(ctx, -1, func(offset int64) (io.ReadCloser, error) {
		opts := minio.GetObjectOptions{ServerSideEncryption: s.ssec}
		if offset > 0 {
			if err := opts.SetRange(offset, 0); err != nil {
				return nil, err
			}
		}
		return s.minioClient.GetObject(ctx, s.bucket, s.realpath("CONFIG"), opts)
	})
	defer func() { _ = object.Close() }()

	data, err := io.ReadAll(io.LimitReader(object, maxConfigSize+1))
	if err != nil {
		return nil, fmt.Errorf("error reading object: %w", err)
	}
	if len(data) > maxConfigSize {
		return nil, fmt.Errorf("CONFIG object exceeds %d bytes", maxConfigSize)
	}

	return data, nil
}

func (p *Store) Ping(ctx context.Context) error {
	ok, err := p.minioClient.BucketExists(ctx, p.bucket)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("bucket does not exist")
	}
	return nil
}

func (s *Store) Origin() string        { return s.host }
func (s *Store) Root() string          { return path.Join("/", s.bucket, s.prefixDir) }
func (s *Store) Type() string          { return "s3" }
func (s *Store) Flags() location.Flags { return 0 }

func (s *Store) mode() integration.Mode {
	if s.isGlacier {
		return integration.ModeWrite
	}
	return integration.ModeRead | integration.ModeWrite
}

func (s *Store) Mode(ctx context.Context) (integration.Mode, error) {
	return s.mode(), nil
}

func (s *Store) Size(ctx context.Context) (int64, error) {
	return -1, nil
}

func (s *Store) List(ctx context.Context, res integration.StorageResource, _ integration.StorageFlag) iter.Seq2[*integration.StorageResourceEntry, error] {
	return func(yield func(*integration.StorageResourceEntry, error) bool) {
		var prefix string
		var prefixSize int

		switch res {
		case integration.StorageResourcePackfile:
			prefix = s.realpath("packfiles/")
			prefixSize = len(prefix) + 3 // prefix + len(%02x/) encoded
		case integration.StorageResourceState:
			prefix = s.realpath("states/")
			prefixSize = len(prefix) + 3 // prefix + len(%02x/) encoded
		case integration.StorageResourceLock:
			prefix = s.realpath("locks/")
			prefixSize = len(prefix)
		default:
			yield(nil, errors.ErrUnsupported)
			return
		}

		ctx, cancel := context.WithCancel(ctx)
		defer cancel()

		for object := range s.minioClient.ListObjectsIter(ctx, s.bucket, minio.ListObjectsOptions{
			Prefix:    prefix,
			Recursive: true,
		}) {
			if object.Err != nil {
				yield(nil, object.Err)
				return
			}

			if !strings.HasPrefix(object.Key, prefix) || len(object.Key) < prefixSize {
				continue
			}

			t, err := hex.DecodeString(object.Key[prefixSize:])
			if err != nil || len(t) != 32 {
				continue
			}

			entry := integration.StorageResourceEntry{
				MAC:   integration.MAC(t),
				Size:  object.Size,
				MTime: object.LastModified,
			}
			if !yield(&entry, nil) {
				return
			}
		}
	}
}

func (s *Store) Put(ctx context.Context, res integration.StorageResource, flag integration.StorageFlag, mac integration.MAC, rd io.Reader) (int64, error) {
	putObjectOptions := minio.PutObjectOptions{
		// Some providers (eg. BlackBlaze) return the error
		// "Unsupported header 'x-amz-checksum-algorithm'" if SendContentMd5
		// is not set.
		StorageClass:         s.storageClass,
		SendContentMd5:       true,
		ServerSideEncryption: s.ssec,

		// Without a part size, minio assumes a 5TiB object and allocates
		// a ~500MiB part buffer *per concurrent* Put which makes memory
		// balloon on large repositories. Cap so each Put buffers 16MiB
		// at most.
		PartSize: 16 << 20,
	}

	copyToGlacier := func(name string) error {
		src := minio.CopySrcOptions{
			Bucket:     s.bucket,
			Object:     name,
			Encryption: s.ssec,
		}

		dst := minio.CopyDestOptions{
			Bucket:     s.bucket,
			Object:     name + ".frozen",
			Encryption: s.ssec,

			ReplaceMetadata: true,
			UserMetadata: map[string]string{
				"x-amz-storage-class": s.storageClass,
			},
		}

		if _, err := s.minioClient.CopyObject(ctx, dst, src); err != nil {
			return fmt.Errorf("copy %s to %s failed with: %w", src.Object, dst.Object, err)
		}

		return nil
	}

	switch res {
	case integration.StorageResourcePackfile:
		hot := flag == integration.StorageHot
		name := s.realpath(fmt.Sprintf("packfiles/%02x/%016x", mac[0], mac))

		// Three paths here:
		// 1 - Normal path no glacier we just put the object.
		// 2 - This is glacier and the file is "hot", we push it to standard
		// storage (without extension), then Copy to Glacier with the extension
		// 3 - This is glacier and the file is not hot, we push directly to
		// glacier storage with extension.
		if s.isGlacier {
			if !hot {
				name += ".frozen"
			} else {
				putObjectOptions.StorageClass = "STANDARD"
			}
		}

		// Stream the packfile straight to S3 with an unknown length.
		// With PartSize set above, minio only buffers one part at a time,
		// removing the whole rationale for using buffer pools...
		info, err := s.minioClient.PutObject(ctx, s.bucket, name, rd, -1, putObjectOptions)
		if err != nil {
			return 0, fmt.Errorf("put %s object: %w", res, err)
		}

		if s.isGlacier && hot {
			if err := copyToGlacier(name); err != nil {
				return 0, err
			}
		}

		return info.Size, nil
	case integration.StorageResourceState:
		if s.isGlacier {
			putObjectOptions.StorageClass = "STANDARD"
		}

		name := s.realpath(fmt.Sprintf("states/%02x/%016x", mac[0], mac))
		info, err := s.minioClient.PutObject(ctx, s.bucket, name, rd, -1, putObjectOptions)
		if err != nil {
			return 0, fmt.Errorf("put %s object: %w", res, err)
		}

		if s.isGlacier {
			if err := copyToGlacier(name); err != nil {
				return 0, err
			}
		}

		return info.Size, nil
	case integration.StorageResourceLock:
		// Always keep those in hot storage
		if s.isGlacier {
			putObjectOptions.StorageClass = "STANDARD"
		}

		info, err := s.minioClient.PutObject(ctx, s.bucket, s.realpath(fmt.Sprintf("locks/%016x", mac)), rd, -1, putObjectOptions)
		if err != nil {
			return 0, fmt.Errorf("put %s object: %w", res, err)
		}
		return info.Size, nil
	default:
		return -1, errors.ErrUnsupported
	}
}

func (s *Store) Get(ctx context.Context, res integration.StorageResource, _ integration.StorageFlag, mac integration.MAC, rg *integration.Range) (io.ReadCloser, error) {
	var path string
	switch res {
	case integration.StorageResourcePackfile:
		path = s.realpath(fmt.Sprintf("packfiles/%02x/%016x", mac[0], mac))
	case integration.StorageResourceState:
		path = s.realpath(fmt.Sprintf("states/%02x/%016x", mac[0], mac))
	case integration.StorageResourceLock:
		path = s.realpath(fmt.Sprintf("locks/%016x", mac))
	default:
		return nil, errors.ErrUnsupported
	}

	if rg != nil && rg.Length == 0 {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}

	expected := int64(-1)
	if rg != nil {
		expected = int64(rg.Length)
	}

	return common.NewRetryReader(ctx, expected, func(offset int64) (io.ReadCloser, error) {
		opts := minio.GetObjectOptions{ServerSideEncryption: s.ssec}
		if rg != nil {
			start := int64(rg.Offset) + offset
			if err := opts.SetRange(start, int64(rg.Offset)+int64(rg.Length)-1); err != nil {
				return nil, err
			}
		} else if offset > 0 {
			if err := opts.SetRange(offset, 0); err != nil {
				return nil, err
			}
		}
		return s.minioClient.GetObject(ctx, s.bucket, path, opts)
	}), nil
}

func (s *Store) Delete(ctx context.Context, res integration.StorageResource, _ integration.StorageFlag, mac integration.MAC) error {
	var path string
	switch res {
	case integration.StorageResourcePackfile:
		path = s.realpath(fmt.Sprintf("packfiles/%02x/%016x", mac[0], mac))
	case integration.StorageResourceState:
		path = s.realpath(fmt.Sprintf("states/%02x/%016x", mac[0], mac))
	case integration.StorageResourceLock:
		path = s.realpath(fmt.Sprintf("locks/%016x", mac))
	default:
		return errors.ErrUnsupported
	}

	err := s.minioClient.RemoveObject(ctx, s.bucket, path, minio.RemoveObjectOptions{})
	if err != nil {
		return fmt.Errorf("remove %s object: %w", res, err)
	}
	return nil
}

func (s *Store) Close(ctx context.Context) error {
	return nil
}
